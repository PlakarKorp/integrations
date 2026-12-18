package k8s

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	sdkclient "github.com/PlakarKorp/integration-sdk/client"
	"github.com/PlakarKorp/integrations/k8s/mtls"
	vs "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/portforward"
	watchtools "k8s.io/client-go/tools/watch"
	"k8s.io/client-go/transport/spdy"
)

const (
	kubeletContainer = "kubelet"
	pubkeyPrefix     = "plakar-pubkey: "

	// heuristic to stop waiting indefinitely if there are issues
	// mounting the pvc (e.g. ReadWriteOnce already mounted.)
	podStartTimeout = 10 * time.Minute

	// path at which the PVC is exposed inside the pod.
	fsPath = "/data"

	// path at which a raw block PVC is exposed inside the pod.
	blockPath = "/dev/plakarvol"
)

var fatalWaiting = map[string]bool{
	"CrashLoopBackOff":           true,
	"ImagePullBackOff":           true,
	"InvalidImageName":           true,
	"CreateContainerConfigError": true,
	"CreateContainerError":       true,
}

// detached detach the given ctx so it's not immediately expired.
// intended for cleanups where we want to at least attempt to delete
// resources and not fail immediately.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
}

func snapshotReady(evt watch.Event) (bool, error) {
	if evt.Type == watch.Error {
		return false, apierrors.FromObject(evt.Object)
	}

	s, ok := evt.Object.(*vs.VolumeSnapshot)
	if !ok {
		return false, nil
	}

	if s.Status != nil && s.Status.Error != nil && s.Status.Error.Message != nil {
		return false, fmt.Errorf("%s", *s.Status.Error.Message)
	}

	return s.Status != nil && s.Status.ReadyToUse != nil && *s.Status.ReadyToUse, nil
}

func podReady(evt watch.Event) (bool, error) {
	if evt.Type == watch.Error {
		return false, apierrors.FromObject(evt.Object)
	}

	p, ok := evt.Object.(*corev1.Pod)
	if !ok {
		return false, nil
	}

	if evt.Type == watch.Deleted {
		return false, fmt.Errorf("pod %s/%s was deleted while starting",
			p.Namespace, p.Name)
	}

	if p.Status.Phase == corev1.PodFailed {
		return false, fmt.Errorf("pod %s/%s failed: %s %s", p.Namespace, p.Name,
			p.Status.Reason, p.Status.Message)
	}

	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name != kubeletContainer {
			continue
		}

		if t := cs.State.Terminated; t != nil {
			msg := strings.TrimSpace(t.Message)
			if msg == "" {
				msg = t.Reason
			}
			return false, fmt.Errorf("container %s exited with status %d: %s",
				cs.Name, t.ExitCode, msg)
		}

		if w := cs.State.Waiting; w != nil && fatalWaiting[w.Reason] {
			return false, fmt.Errorf("container %s is not starting: %s: %s",
				cs.Name, w.Reason, w.Message)
		}

		return cs.Ready, nil
	}
	return false, nil
}

// peerFingerprint reads the pod's log until it announces the public key it is
// serving with.  Call once the pod is ready.
func (k *k8s) peerFingerprint(ctx context.Context, pod *corev1.Pod) ([32]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	rc, err := k.clientset.CoreV1().Pods(pod.Namespace).
		GetLogs(pod.Name, &corev1.PodLogOptions{
			Container: kubeletContainer,
			Follow:    true,
		}).Stream(ctx)
	if err != nil {
		return [32]byte{}, fmt.Errorf("failed to read logs of %s/%s: %w",
			pod.Namespace, pod.Name, err)
	}
	defer func() { _ = rc.Close() }() // aborts the stream once we have what we came for

	scanner := bufio.NewScanner(io.LimitReader(rc, 64*1024))
	for scanner.Scan() {
		line, ok := strings.CutPrefix(scanner.Text(), pubkeyPrefix)
		if !ok {
			continue
		}
		return mtls.ParseFingerprint(strings.TrimSpace(line))
	}
	if err := scanner.Err(); err != nil {
		return [32]byte{}, fmt.Errorf("failed to scan logs of %s/%s: %w",
			pod.Namespace, pod.Name, err)
	}

	return [32]byte{}, fmt.Errorf("pod %s/%s never announced its public key",
		pod.Namespace, pod.Name)
}

func (k *k8s) getsnap(ctx context.Context, ns, name string) (*vs.VolumeSnapshot, error) {
	snap, err := k.snapClient.SnapshotV1().VolumeSnapshots(ns).Get(ctx, name,
		metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	ok, err := snapshotReady(watch.Event{Type: watch.Modified, Object: snap})
	if err != nil {
		return nil, err
	}
	if ok {
		return snap, err
	}
	return k.waitsnap(ctx, snap)
}

func (k *k8s) gensnap(ctx context.Context, ns, name string) (*vs.VolumeSnapshot, error) {
	snap := &vs.VolumeSnapshot{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "snap-" + name + "-",
			Namespace:    ns,
			Labels: map[string]string{
				"plakar.io/generated-resource": "true",
			},
		},
		Spec: vs.VolumeSnapshotSpec{
			Source: vs.VolumeSnapshotSource{
				PersistentVolumeClaimName: &name,
			},
			VolumeSnapshotClassName: &k.volumeSnapshotClass,
		},
	}

	snap, err := k.snapClient.SnapshotV1().VolumeSnapshots(ns).Create(ctx, snap,
		metav1.CreateOptions{})
	if err != nil {
		return nil, err
	}

	ready, err := k.waitsnap(ctx, snap)
	if err != nil {
		k.delsnap(ctx, snap)
		return nil, err
	}
	return ready, nil
}

func (k *k8s) waitsnap(ctx context.Context, snap *vs.VolumeSnapshot) (*vs.VolumeSnapshot, error) {
	lw := &cache.ListWatch{
		WatchFuncWithContext: func(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
			opts.FieldSelector = "metadata.name=" + snap.Name
			return k.snapClient.SnapshotV1().VolumeSnapshots(snap.Namespace).Watch(ctx, opts)
		},
	}

	evt, err := watchtools.Until(ctx, snap.ResourceVersion, lw, snapshotReady)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, err
	}

	ready, ok := evt.Object.(*vs.VolumeSnapshot)
	if !ok {
		return nil, fmt.Errorf("unexpected object %T from the snapshot watch", evt.Object)
	}

	return ready, nil
}

func (k *k8s) delsnap(ctx context.Context, snap *vs.VolumeSnapshot) {
	ctx, cancel := detached(ctx)
	defer cancel()

	err := k.snapClient.SnapshotV1().VolumeSnapshots(snap.ObjectMeta.Namespace).
		Delete(ctx, snap.Name, metav1.DeleteOptions{})
	if err != nil {
		log.Printf("failed to delete volumesnapshot %s/%s: %s",
			snap.Namespace, snap.Name, err)
	}
}

func cloneSize(orig *corev1.PersistentVolumeClaim, snap *vs.VolumeSnapshot) resource.Quantity {
	size := orig.Spec.Resources.Requests[corev1.ResourceStorage]

	if snap.Status != nil && snap.Status.RestoreSize != nil && size.Cmp(*snap.Status.RestoreSize) < 0 {
		size = *snap.Status.RestoreSize
	}

	return size.DeepCopy()
}

func (k *k8s) pvcFromSnap(ctx context.Context, ns string, snap *vs.VolumeSnapshot, orig *corev1.PersistentVolumeClaim) (*corev1.PersistentVolumeClaim, error) {
	apiGroup := "snapshot.storage.k8s.io"
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "from-snap-",
			Namespace:    ns,
			Labels: map[string]string{
				"plakar.io/generated-resource": "true",
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			DataSource: &corev1.TypedLocalObjectReference{
				APIGroup: &apiGroup,
				Kind:     "VolumeSnapshot",
				Name:     snap.Name,
			},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: cloneSize(orig, snap),
				},
			},
			AccessModes:      orig.Spec.AccessModes,
			StorageClassName: orig.Spec.StorageClassName,
			VolumeMode:       orig.Spec.VolumeMode,
		},
	}

	return k.clientset.CoreV1().PersistentVolumeClaims(ns).
		Create(ctx, pvc, metav1.CreateOptions{})
}

func (k *k8s) getpvc(ctx context.Context, ns, name string) (*corev1.PersistentVolumeClaim, error) {
	return k.clientset.CoreV1().PersistentVolumeClaims(ns).
		Get(ctx, name, metav1.GetOptions{})
}

func (k *k8s) delpvc(ctx context.Context, pvc *corev1.PersistentVolumeClaim) {
	ctx, cancel := detached(ctx)
	defer cancel()

	err := k.clientset.CoreV1().PersistentVolumeClaims(pvc.ObjectMeta.Namespace).
		Delete(ctx, pvc.Name, metav1.DeleteOptions{})
	if err != nil {
		log.Printf("failed to delete pvc %s/%s: %s",
			pvc.Namespace, pvc.Name, err)
	}
}

// podTrouble tries to guess why the pod didn't start in time.  In
// various cases (e.g. PVC ReadWriteOnce already mounted, or a volume
// mode that the mount cannot handle), these issues are below the pod,
// and can be retrieved only via events.
func (k *k8s) podTrouble(ctx context.Context, pod *corev1.Pod) string {
	events, err := k.clientset.CoreV1().Events(pod.Namespace).
		SearchWithContext(ctx, scheme.Scheme, pod)
	if err != nil {
		return fmt.Sprintf("phase %s (failed to read events: %s)",
			pod.Status.Phase, err)
	}

	var msgs []string
	for _, e := range events.Items {
		if e.Type != corev1.EventTypeWarning {
			continue
		}
		msg := strings.TrimSpace(e.Reason + ": " + e.Message)
		if !slices.Contains(msgs, msg) {
			msgs = append(msgs, msg)
		}
	}

	if len(msgs) == 0 {
		return fmt.Sprintf("phase %s, no warnings", pod.Status.Phase)
	}
	return strings.Join(msgs, "; ")
}

type fspod struct {
	cert  *tls.Certificate
	peer  [32]byte
	pod   *corev1.Pod
	block bool
}

func (k *k8s) fsServer(ctx context.Context, op, ns string, pvc *corev1.PersistentVolumeClaim, readOnly bool, args ...string) (*fspod, error) {
	cert, fp, err := mtls.Gencert()
	if err != nil {
		return nil, fmt.Errorf("failed to generate a certificate: %w", err)
	}

	block := pvc.Spec.VolumeMode != nil && *pvc.Spec.VolumeMode == corev1.PersistentVolumeBlock

	args = append(args, "-p", "8080", "-peer", mtls.Fingerprint(fp))

	container := corev1.Container{
		Name:  kubeletContainer,
		Image: k.kubeletImage,
		Args:  args,

		// use the tail of stderr in the container status
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,

		Ports: []corev1.ContainerPort{{
			Name:          "grpc",
			Protocol:      "TCP",
			ContainerPort: 8080,
		}},

		ReadinessProbe: &corev1.Probe{
			PeriodSeconds: 1,
			ProbeHandler: corev1.ProbeHandler{
				TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(8080)},
			},
		},

		// Using the smallest security context possible
		// setting it explicitly
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: new(false),
			//RunAsNonRoot: new(true), // => if there is no non-root user, this breaks
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
				Add:  k.kubeletCapas,
			},
			SeccompProfile: &corev1.SeccompProfile{
				Type: corev1.SeccompProfileTypeRuntimeDefault,
			},
			ReadOnlyRootFilesystem: new(true),
		},
	}

	if block {
		container.VolumeDevices = []corev1.VolumeDevice{{
			Name:       "snap",
			DevicePath: blockPath,
		}}
	} else {
		container.VolumeMounts = []corev1.VolumeMount{{
			Name:      "snap",
			MountPath: fsPath,
		}}
	}

	if len(k.kubeletCapas) > 0 {
		// The capabilities only apply to root.  Asking for root
		// explicitly makes an admission policy that would assign
		// another UID reject the pod rather than run it without them.
		container.SecurityContext.RunAsUser = new(int64(0))
		container.SecurityContext.RunAsGroup = new(int64(0))
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "plakar-" + op + "-",
			Namespace:    ns,
			Labels: map[string]string{
				"plakar.io/generated-resource": "true",
			},
		},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{{
				Name: "snap",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
						ClaimName: pvc.Name,
						ReadOnly:  readOnly,
					},
				},
			}},

			// we don't need to access the cluster from
			// this pod at all, it's there just to serve
			// grpc and read volumes.
			AutomountServiceAccountToken: new(false),

			// only there to be allowed root and capabilities by an
			// admission policy.
			ServiceAccountName: k.serviceAccount,

			// a restart is never useful: the new instance
			// generates a fresh keypair, so the fingerprint we
			// pinned no longer matches.  Let it fail instead.
			RestartPolicy: corev1.RestartPolicyNever,

			// Using the smallest security context possible
			// setting it explicitly
			SecurityContext: &corev1.PodSecurityContext{
				//RunAsNonRoot: new(true), // => if there is no non-root user, this breaks
				SeccompProfile: &corev1.SeccompProfile{
					Type: corev1.SeccompProfileTypeRuntimeDefault,
				},
			},
			Containers: []corev1.Container{container},
		},
	}

	if k.nodeAffinity != nil {
		pod.Spec.Affinity = &corev1.Affinity{NodeAffinity: k.nodeAffinity}
	}

	pod, err = k.clientset.CoreV1().Pods(ns).Create(ctx, pod, metav1.CreateOptions{})
	if err != nil {
		return nil, err
	}

	lw := &cache.ListWatch{
		WatchFuncWithContext: func(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
			opts.FieldSelector = "metadata.name=" + pod.Name
			return k.clientset.CoreV1().Pods(pod.Namespace).Watch(ctx, opts)
		},
	}

	// don't wait indefinitely for the pod to be ready: there are
	// cases where the pod might be stuck on creation and its
	// status not updated.
	wctx, cancel := context.WithTimeout(ctx, podStartTimeout)
	defer cancel()

	evt, err := watchtools.Until(wctx, pod.ResourceVersion, lw, podReady)
	if err != nil {
		k.delpod(ctx, pod)
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		if wctx.Err() != nil {
			return nil, fmt.Errorf("pod %s/%s did not start within %s: %s",
				pod.Namespace, pod.Name, podStartTimeout, k.podTrouble(ctx, pod))
		}
		return nil, err
	}

	ready, ok := evt.Object.(*corev1.Pod)
	if !ok {
		k.delpod(ctx, pod)
		return nil, fmt.Errorf("unexpected object %T from the pod watch", evt.Object)
	}

	peer, err := k.peerFingerprint(ctx, ready)
	if err != nil {
		k.delpod(ctx, pod)
		return nil, err
	}

	return &fspod{
		cert:  &cert,
		peer:  peer,
		pod:   ready,
		block: block,
	}, nil
}

func (k *k8s) delpod(ctx context.Context, pod *corev1.Pod) {
	ctx, cancel := detached(ctx)
	defer cancel()

	err := k.clientset.CoreV1().Pods(pod.Namespace).
		Delete(ctx, pod.Name, metav1.DeleteOptions{})
	if err != nil {
		log.Printf("failed to delete pod %s/%s: %s",
			pod.Namespace, pod.Name, err)
	}
}

// until Record.ID is available, keep records in a map.
type ackKey struct {
	pathname  string
	isXattr   bool
	xattrName string
	xattrType integration.Attribute
}

func keyOf(r *integration.Record) ackKey {
	return ackKey{r.Pathname, r.IsXattr, r.XattrName, r.XattrType}
}

func filter(ctx context.Context, imp integration.Importer, m *mux, done func(), fn func(*integration.Record) *integration.Record) error {
	var (
		size    = max(cap(m.records), 2)
		records = make(chan *integration.Record, size)
		results = make(chan *integration.Result, size)
		retch   = make(chan error, 1)
		rt      = newRoute()
	)
	defer close(rt.quit)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		_, err := imp.Import(ctx, records, results)
		retch <- err
	}()

	// the importer may be blocked sending a record: drain them.
	abort := func(err error) error {
		cancel()
		close(results)
		for range records {
		}
		<-retch
		return err
	}

	var (
		next     *integration.Record
		inflight = map[ackKey]*integration.Record{}
		eof      bool
	)
	for !eof || len(inflight) > 0 {
		// Keep at most one record to avoid unbounded memory usage,
		// and either receive or send it.  Always check for acks
		// though.  Remember that nil channel blocks forever.
		var (
			in  <-chan *integration.Record
			out chan<- *integration.Record
		)
		if next != nil {
			out = m.records
		} else if !eof {
			in = records
		}

		select {
		case record, ok := <-in:
			if !ok {
				eof = true
				if done != nil {
					done()
				}
			} else if next = fn(record); next == nil {
				results <- record.Ok()
			} else {
				inflight[keyOf(next)] = record
				m.expect(next, rt)
			}
		case out <- next:
			next = nil
		case result := <-rt.results:
			key := keyOf(&result.Record)
			record, found := inflight[key]
			if !found {
				return abort(fmt.Errorf("unexpected result for %s",
					result.Record.Pathname))
			}
			delete(inflight, key)
			results <- &integration.Result{Record: *record, Err: result.Err}
		case <-m.gone:
			return abort(fmt.Errorf("result channel early closed: %w",
				context.Cause(ctx)))
		case <-ctx.Done():
			return abort(context.Cause(ctx))
		}
	}

	close(results)
	return <-retch
}

func (k *k8s) consume(ctx context.Context, cert *tls.Certificate, peer [32]byte, dest, proto, podpath, prefix string, m *mux, done func()) error {
	if prefix == "" {
		prefix = "/"
	}

	cred := credentials.NewTLS(mtls.ClientTlsConfig(cert, peer))

	client, err := grpc.NewClient(dest, grpc.WithTransportCredentials(cred))
	if err != nil {
		return fmt.Errorf("failed to create a grpc client for %s: %w", dest, err)
	}
	defer func() { _ = client.Close() }()

	opts := &integration.Options{
		Hostname:        "plakar-pod",
		OperatingSystem: "linux",
		Architecture:    runtime.GOOS,
		CWD:             podpath,
		MaxConcurrency:  k.opts.MaxConcurrency,
		Excludes:        rebaseExcludes(k.opts.Excludes, prefix, podpath),
	}

	importer, err := sdkclient.NewImporter(ctx, client, opts, proto, map[string]string{
		"location":         proto + "://" + podpath,
		"dont_traverse_fs": "true",
	})
	if err != nil {
		return fmt.Errorf("failed to instantiate the importer: %w", err)
	}
	defer func() { _ = importer.Close(ctx) }()

	err = filter(ctx, importer, m, done, func(record *integration.Record) *integration.Record {
		if proto == "block" {
			newrecord := *record
			newrecord.Pathname = path.Join(prefix, record.Pathname)
			return &newrecord
		}

		if record.Pathname == "/" {
			return nil
		}

		newrecord := *record
		newrecord.Pathname = path.Join(prefix, strings.TrimPrefix(record.Pathname, fsPath))
		if newrecord.Pathname == "/" {
			newrecord.FileInfo.Lname = "/"
		}

		return &newrecord
	})
	if err != nil {
		return fmt.Errorf("failed to run the grpc importer: %w", err)
	}
	return nil
}

func (k *k8s) urlFor(ctx context.Context, pod *corev1.Pod) (string, chan struct{}, error) {
	port := pod.Spec.Containers[0].Ports[0].ContainerPort

	if k.portForward {
		u := k.clientset.CoreV1().RESTClient().Post().
			Resource("pods").
			Namespace(pod.Namespace).
			Name(pod.Name).
			SubResource("portforward").URL()

		transport, upgrader, err := spdy.RoundTripperFor(k.config)
		if err != nil {
			return "", nil, err
		}

		dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, "POST", u)

		var (
			stopChan  = make(chan struct{}, 1)
			readyChan = make(chan struct{}, 1)
		)

		p := fmt.Sprintf(":%d", port)
		pf, err := portforward.New(dialer, []string{p}, stopChan, readyChan, io.Discard, io.Discard)
		if err != nil {
			close(stopChan)
			return "", nil, err
		}

		errc := make(chan error, 1)
		go func() { errc <- pf.ForwardPorts() }()

		if err := waitForward(ctx, readyChan, errc); err != nil {
			close(stopChan)
			return "", nil, fmt.Errorf("port forward to pod %s/%s: %w", pod.Namespace, pod.Name, err)
		}
		ports, err := pf.GetPorts()
		if err != nil {
			close(stopChan)
			return "", nil, err
		}

		return fmt.Sprintf("localhost:%d", ports[0].Local), stopChan, nil
	}

	if pod.Status.PodIP == "" {
		return "", nil, fmt.Errorf("pod %s/%s has no IP", pod.Namespace, pod.Name)
	}
	return net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(int(port))), nil, nil
}

// waitForward waits for a port forward to be ready. ForwardPorts never
// signals ready when it fails to start, so its error and ctx end the wait too.
func waitForward(ctx context.Context, ready <-chan struct{}, errc <-chan error) error {
	select {
	case <-ready:
		return nil
	case err := <-errc:
		if err == nil {
			err = errors.New("port forward ended before it was ready")
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (k *k8s) podBackup(ctx context.Context, fp *fspod, prefix string, m *mux, done func()) error {
	url, stop, err := k.urlFor(ctx, fp.pod)
	if err != nil {
		return err
	}
	if stop != nil {
		defer close(stop)
	}

	proto, path := "fs", fsPath
	if fp.block {
		proto, path = "block", blockPath
	}

	return k.consume(ctx, fp.cert, fp.peer, url, proto, path, prefix, m, done)
}

func (k *k8s) podRestore(ctx context.Context, fp *fspod, records <-chan *integration.Record, results chan<- *integration.Result) error {
	url, stop, err := k.urlFor(ctx, fp.pod)
	if err != nil {
		return err
	}
	if stop != nil {
		defer close(stop)
	}

	cred := credentials.NewTLS(mtls.ClientTlsConfig(fp.cert, fp.peer))
	client, err := grpc.NewClient(url, grpc.WithTransportCredentials(cred))
	if err != nil {
		return fmt.Errorf("failed to create a grpc client for %s: %w", url, err)
	}
	defer func() { _ = client.Close() }()

	proto, path := "fs", fsPath
	if fp.block {
		proto, path = "block", blockPath
	}

	opts := &integration.Options{
		Hostname:        "plakar-pod",
		OperatingSystem: "linux",
		Architecture:    runtime.GOOS,
		CWD:             path,
		MaxConcurrency:  k.opts.MaxConcurrency,
	}
	exporter, err := sdkclient.NewExporter(ctx, client, opts, proto, k.exporterConfig(proto, path))
	if err != nil {
		return fmt.Errorf("failed to instantiate the exporter: %w", err)
	}
	defer func() { _ = exporter.Close(ctx) }()

	return exporter.Export(ctx, nil, records, results)
}

// exporterConfig is the configuration of the exporter running in the
// kubelet pod.
func (k *k8s) exporterConfig(proto, path string) map[string]string {
	config := map[string]string{
		"location": proto + "://" + path,
	}
	if proto != "fs" {
		return config
	}
	if k.skipRootPermsAndTime {
		config["skip_root_perms_and_time"] = "true"
	}
	// The exporter chowns whenever it runs as root, but root without
	// CHOWN fails, and a failed chown on a directory aborts the restore.
	if !slices.Contains(k.kubeletCapas, "CHOWN") {
		config["skip_ownership"] = "true"
	}
	return config
}

func (k *k8s) backupPvc(ctx context.Context, ns, name string, m *mux) error {
	var (
		pvc *corev1.PersistentVolumeClaim
		err error
	)

	switch k.proto {
	case "k8s+csi":
		orig, err := k.getpvc(ctx, ns, name)
		if err != nil {
			return fmt.Errorf("failed to get pvc %s/%s: %w", ns, name, err)
		}

		snap, err := k.gensnap(ctx, ns, name)
		if err != nil {
			return fmt.Errorf("failed to generate the snapshot: %w", err)
		}
		defer k.delsnap(ctx, snap)

		pvc, err = k.pvcFromSnap(ctx, ns, snap, orig)
		if err != nil {
			return fmt.Errorf("failed to generate the pvc from the snap: %w", err)
		}
		defer k.delpvc(ctx, pvc)

	case "k8s+pvc":
		pvc, err = k.getpvc(ctx, ns, name)
		if err != nil {
			return fmt.Errorf("failed to get PVC %s/%s: %w",
				ns, name, err)
		}

	default:
		return fmt.Errorf("unexpected protocol %q", k.proto)
	}

	fp, err := k.fsServer(ctx, "backup", ns, pvc, true)
	if err != nil {
		return fmt.Errorf("failed to create the pod: %w", err)
	}
	defer k.delpod(ctx, fp.pod)

	return k.podBackup(ctx, fp, "/", m, m.Close)
}

func (k *k8s) restorePvc(ctx context.Context, ns, name string, records <-chan *integration.Record, results chan<- *integration.Result) error {
	pvc, err := k.getpvc(ctx, ns, name)
	if err != nil {
		return fmt.Errorf("failed to get the PVC %s.%s: %w", ns, name, err)
	}

	fp, err := k.fsServer(ctx, "restore", ns, pvc, false, "-export")
	if err != nil {
		return fmt.Errorf("failed to run the pod: %w", err)
	}
	defer k.delpod(ctx, fp.pod)

	return k.podRestore(ctx, fp, records, results)
}
