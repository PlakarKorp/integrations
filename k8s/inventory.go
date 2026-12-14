package k8s

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	_ "embed"

	"github.com/PlakarKorp/integration-sdk"
	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	kvcorev1 "kubevirt.io/api/core/v1"
	"kubevirt.io/client-go/kubevirt"
)

//go:embed plugin/inventory/k8s.json
var Schema []byte

type inventory struct {
	namespaces     []string
	config         *rest.Config
	clientset      kubernetes.Interface
	kubevirtClient kubevirt.Interface
}

func NewInventory(ctx context.Context, params map[string]string) (integration.Inventory, error) {
	var (
		inv          inventory
		kubeconf     []byte
		kubeconfpath string
	)

	for k, v := range params {
		switch k {
		case "k8s_kubeconf":
			kubeconf = []byte(v)
		case "k8s_kubeconf_path":
			// this is just for ease of development
			kubeconfpath = v
		case "k8s_filter_namespaces":
			for ns := range strings.SplitSeq(v, ",") {
				ns = strings.TrimSpace(ns)
				if ns == "" {
					continue
				}
				inv.namespaces = append(inv.namespaces, ns)
			}
			slices.Sort(inv.namespaces)
			inv.namespaces = slices.Compact(inv.namespaces)
		}
	}

	if len(inv.namespaces) == 0 {
		inv.namespaces = append(inv.namespaces, "")
	}

	if len(kubeconf) == 0 && kubeconfpath != "" {
		var err error
		kubeconf, err = os.ReadFile(kubeconfpath)
		if err != nil {
			return nil, fmt.Errorf("failed to open %s: %w",
				kubeconfpath, err)
		}
	}

	if kubeconf != nil {
		config, err := clientcmd.RESTConfigFromKubeConfig(kubeconf)
		if err != nil {
			return nil, fmt.Errorf("failed to create config from kubeconfig: %w", err)
		}
		inv.config = config
	} else {
		config, err := rest.InClusterConfig()
		if err != nil {
			return nil, err
		}
		inv.config = config
	}

	// Create clientset
	clientset, err := kubernetes.NewForConfig(inv.config)
	if err != nil {
		return nil, err
	}
	inv.clientset = clientset

	kubevirtClient, err := kubevirt.NewForConfig(inv.config)
	if err != nil {
		return nil, err
	}
	inv.kubevirtClient = kubevirtClient

	return &inv, nil
}

func (inv *inventory) listConfig(ctx context.Context, resources chan<- *integration.InventoryEntry) error {
	for _, ns := range inv.namespaces {
		if ns == "" {
			// emit all namespaces in cluster mode
			resources <- &integration.InventoryEntry{
				Class: integration.ResourceClassCompute,
				URN:   "k8s:cluster",
				Name:  "cluster",
				Endpoints: []integration.HostEndpoint{{
					Type:     integration.EndpointIdentifier,
					Endpoint: "/",
				}},
			}

			return inv.listNS(ctx, resources)
		}

		name, endpoint := ns, "/"+ns
		resources <- &integration.InventoryEntry{
			Class: integration.ResourceClassCompute,
			URN:   "k8s:ns-" + name,
			Name:  name,
			Endpoints: []integration.HostEndpoint{{
				Type:     integration.EndpointIdentifier,
				Endpoint: endpoint,
			}},
		}
	}

	return nil
}

func (inv *inventory) listNS(ctx context.Context, resources chan<- *integration.InventoryEntry) error {
	var cont string

	for {
		ns, err := inv.clientset.CoreV1().Namespaces().List(ctx, metav1.ListOptions{
			Limit:    50,
			Continue: cont,
		})
		if err != nil {
			return fmt.Errorf("failed to list namespaces: %w", err)
		}

		for _, ns := range ns.Items {
			resources <- &integration.InventoryEntry{
				Class: integration.ResourceClassCompute,
				Tags:  labelTags(ns.Labels),
				URN:   "k8s:ns-" + ns.Name,
				Name:  ns.Name,
				Endpoints: []integration.HostEndpoint{{
					Type:     integration.EndpointIdentifier,
					Endpoint: "/" + ns.Name,
				}},
			}

		}

		cont = ns.Continue
		if cont == "" {
			break
		}

	}

	return nil
}

func (inv *inventory) listPVC(ctx context.Context, resources chan<- *integration.InventoryEntry) error {
	for _, ns := range inv.namespaces {
		if err := inv.listPVCInNs(ctx, ns, resources); err != nil {
			return err
		}
	}
	return nil
}

func (inv *inventory) listPVCInNs(ctx context.Context, ns string, resources chan<- *integration.InventoryEntry) error {
	var cont string

	for {
		pvcs, err := inv.clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{
			// Hide the PVCs we create from snapshots during a backup.
			LabelSelector: "plakar.io/generated-resource!=true",
			Limit:         50,
			Continue:      cont,
		})
		if err != nil {
			return fmt.Errorf("failed to list PVCs: %w", err)
		}

		for _, pvc := range pvcs.Items {
			resources <- &integration.InventoryEntry{
				Class:    integration.ResourceClassBlockStorage,
				SubClass: integration.ResourceSubClassPVC,
				Tags:     labelTags(pvc.Labels),
				URN:      "k8s:" + pvc.Namespace + ":" + pvc.Name,
				Name:     pvc.Name,
				Endpoints: []integration.HostEndpoint{{
					Type:     integration.EndpointIdentifier,
					Endpoint: "/" + pvc.Namespace + "/" + pvc.Name,
				}},
			}
		}

		cont = pvcs.Continue
		if cont == "" {
			break
		}
	}

	return nil
}

func (inv *inventory) listVM(ctx context.Context, resources chan<- *integration.InventoryEntry) error {
	_, err := inv.clientset.Discovery().ServerResourcesForGroupVersionWithContext(ctx,
		kvcorev1.GroupVersion.String())
	if apierrors.IsNotFound(err) || discovery.IsGroupDiscoveryFailedError(err) {
		// kubevirt is not installed
		return nil
	}

	for _, ns := range inv.namespaces {
		if err := inv.listVMInNs(ctx, ns, resources); err != nil {
			return err
		}
	}
	return nil
}

func (inv *inventory) listVMInNs(ctx context.Context, ns string, resources chan<- *integration.InventoryEntry) error {
	var cont string

	for {
		vms, err := inv.kubevirtClient.KubevirtV1().VirtualMachines(ns).List(ctx, metav1.ListOptions{
			Limit:    50,
			Continue: cont,
		})
		if err != nil {
			return fmt.Errorf("failed to list VMs: %w", err)
		}

		for _, vm := range vms.Items {
			resources <- &integration.InventoryEntry{
				Class: integration.ResourceClassCompute,
				Tags:  labelTags(vm.Labels),
				URN:   "k8s:" + vm.Namespace + ":" + vm.Name + ":" + string(vm.UID),
				Name:  vm.Name,
				Endpoints: []integration.HostEndpoint{{
					Type:     integration.EndpointIdentifier,
					Endpoint: "/" + vm.Namespace + "/" + vm.Name,
				}},
			}
		}

		cont = vms.Continue
		if cont == "" {
			break
		}
	}

	return nil
}

// labelTags reports labels as key=value tags.  Label keys cannot hold the
// ':' of the control plane's plakar:<name> tags, so plakar.io/<name> stands
// for them.
func labelTags(labels map[string]string) []string {
	if len(labels) == 0 {
		return nil
	}

	tags := make([]string, 0, len(labels))
	for k, v := range labels {
		if name, ok := strings.CutPrefix(k, "plakar.io/"); ok {
			k = "plakar:" + name
		}
		tags = append(tags, k+"="+v)
	}
	slices.Sort(tags)
	return tags
}

func (inv *inventory) List(ctx context.Context, resources chan<- *integration.InventoryEntry) error {
	defer close(resources)

	wg, ctx := errgroup.WithContext(ctx)

	wg.Go(func() error { return inv.listConfig(ctx, resources) })
	wg.Go(func() error { return inv.listPVC(ctx, resources) })
	wg.Go(func() error { return inv.listVM(ctx, resources) })

	return wg.Wait()
}

func (inv *inventory) Close(ctx context.Context) error {
	return nil
}
