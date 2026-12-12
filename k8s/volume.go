package k8s

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"path"
	"strings"
	"sync"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/k8s/tee"
	vs "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// volumeRestore restores the data of a PVC, one record at a time.
type volumeRestore struct {
	exp *tee.Exporter

	// the backed up PVC, as <ns>/<name>
	claim string

	// stripped from the data records
	prefix string
}

// startVolume creates the PVC described by the config.yaml record, in ns
// if set, then starts restoring its data from the records under prefix.
func (k *k8s) startVolume(ctx context.Context, record *integration.Record, ns, prefix string) (*volumeRestore, error) {
	b, err := io.ReadAll(record.Reader)
	if err != nil {
		return nil, fmt.Errorf("failed to read %q: %w", record.Pathname, err)
	}

	pvc, err := pvcfrom(b)
	if err != nil {
		return nil, fmt.Errorf("failed to parse %q as pvc: %w", record.Pathname, err)
	}

	claim := pvc.Namespace + "/" + pvc.Name

	// apply() is going to remap the manifest anyway, keep track of
	// the right namespace.
	if ns != "" {
		pvc.Namespace = ns
	}

	b, err = yaml.Marshal(pvc)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal %q as pvc: %w", record.Pathname, err)
	}

	if err := k.apply(ctx, record.Pathname, bytes.NewReader(b)); err != nil {
		return nil, fmt.Errorf("failed to apply pvc %q: %w", record.Pathname, err)
	}

	exp, err := k.exporterfor(ctx, pvc)
	if err != nil {
		return nil, fmt.Errorf("failed to restore pvc %q: %w", record.Pathname, err)
	}

	return &volumeRestore{exp: tee.New(ctx, exp), claim: claim, prefix: prefix}, nil
}

// push restores record, which must be under the prefix, and returns its
// result.  The error is set only if the exporter failed and can't take
// more records.
func (v *volumeRestore) push(record *integration.Record) (*integration.Result, error) {
	pathname := strings.TrimPrefix(record.Pathname, v.prefix)
	newrecord := *record
	newrecord.Pathname = pathname
	newrecord.FileInfo.Lname = path.Base(pathname)

	res, err := v.exp.Push(&newrecord)
	if err != nil {
		return record.Error(err), err
	}
	return &integration.Result{Record: *record, Err: res.Err}, nil
}

// wait closes the exporter and waits for it to be done.
func (v *volumeRestore) wait() error {
	return v.exp.Wait()
}

// volumePath splits a pathname under the <ns>/pvc/<name> directory of a
// volume: rest is config.yaml, data or under data/.  <ns> is missing when
// the restore started from inside the namespace.  Old backups never match:
// there pvc could only be a namespace, followed by a group and a Kind.
func volumePath(pathname string) (string, string, bool) {
	parts := strings.Split(strings.TrimPrefix(pathname, "/"), "/")
	for _, i := range []int{1, 0} {
		if len(parts) < i+3 || parts[i] != "pvc" {
			continue
		}

		rest := strings.Join(parts[i+2:], "/")
		if rest == "config.yaml" || parts[i+2] == "data" {
			return "/" + strings.Join(parts[:i+2], "/"), rest, true
		}
	}
	return "", "", false
}

// volume is a PVC to back up under dir, from a clone of snapshot.  err is
// why it can't be backed up.
type volume struct {
	dir      string
	pvc      *corev1.PersistentVolumeClaim
	snapshot *vs.VolumeSnapshot
	err      error
}

func (k *k8s) backupVolume(ctx context.Context, v volume, m *mux, sent func()) error {
	if v.err != nil {
		return v.err
	}

	pvc, err := k.pvcFromSnap(ctx, v.pvc.Namespace, v.snapshot, v.pvc)
	if err != nil {
		return fmt.Errorf("failed to clone %s: %w", v.dir, err)
	}
	defer k.delpvc(ctx, pvc)

	// manually fill the TypeMeta since it's left empty by
	// client-go.  Also, we need to recreate the original
	// claim, not the clone we're backing up.
	orig := *v.pvc
	orig.TypeMeta = metav1.TypeMeta{
		APIVersion: "v1",
		Kind:       "PersistentVolumeClaim",
	}

	content, err := yaml.Marshal(&orig)
	if err != nil {
		return fmt.Errorf("failed to marshal %s config: %w", v.dir, err)
	}

	fp, err := k.fsServer(ctx, "backup", pvc.Namespace, pvc, true)
	if err != nil {
		return fmt.Errorf("failed to create the pod for %s: %w", v.dir, err)
	}
	defer k.delpod(ctx, fp.pod)

	// only once the data is reachable: a config.yaml without data
	// would restore an empty PVC as if it were the backed up one.
	pathname := path.Join(v.dir, "config.yaml")
	if err := manifest(ctx, m, pathname, content); err != nil {
		return fmt.Errorf("failed to write %s: %w", pathname, err)
	}

	if err := k.podBackup(ctx, fp, path.Join(v.dir, "data"), m, sent); err != nil {
		return fmt.Errorf("failed to back up %s: %w", v.dir, err)
	}
	return nil
}

// streamVolumes backs up the volumes one after the other, then closes m
// and waits for all of them.  If a volume fails, don't stop the whole
// operation, just send an error.  All the errors are returned joined
// though.
func (k *k8s) streamVolumes(ctx context.Context, volumes []volume, m *mux) error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)

	for _, v := range volumes {
		if ctx.Err() != nil {
			break
		}

		sent := make(chan struct{})
		done := make(chan struct{})
		wg.Go(func() {
			defer close(done)

			err := k.backupVolume(ctx, v, m, func() { close(sent) })
			if err == nil {
				return
			}

			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()

			if err := m.send(ctx, integration.NewError(v.dir, err)); err != nil {
				log.Printf("failed to record the error for %s: %s", v.dir, err)
			}
		})

		// Start the next volume as soon as this one sent
		// everything: kloset may batch its results and until
		// more records come.  Wait for it even if ctx is
		// done, it may still be sending.
		select {
		case <-sent:
		case <-done:
		}
	}

	m.Close()
	wg.Wait()
	return errors.Join(errs...)
}
