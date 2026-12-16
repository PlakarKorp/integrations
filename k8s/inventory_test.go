package k8s

import (
	"errors"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	kvcorev1 "kubevirt.io/api/core/v1"
	kubevirtfake "kubevirt.io/client-go/kubevirt/fake"
)

func newInventoryTest(objs ...runtime.Object) *inventory {
	return &inventory{
		clientset:  k8sfake.NewSimpleClientset(objs...),
		namespaces: []string{""},
	}
}

func nsObj(name string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func pvcObj(ns, name string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
}

func runInventoryList(t *testing.T, inv *inventory) ([]*integration.InventoryEntry, error) {
	t.Helper()

	entries := make(chan *integration.InventoryEntry)
	var got []*integration.InventoryEntry
	done := make(chan struct{})
	go func() {
		defer close(done)
		for e := range entries {
			got = append(got, e)
		}
	}()

	err := inv.List(t.Context(), entries)
	<-done
	return got, err
}

func TestInventoryListPVCs(t *testing.T) {
	t.Parallel()

	generated := pvcObj("ns1", "from-snap-abcde")
	generated.Labels = map[string]string{"plakar.io/generated-resource": "true"}

	inv := newInventoryTest(pvcObj("ns1", "pvc1"), pvcObj("ns2", "pvc2"), generated)

	entries, err := runInventoryList(t, inv)
	require.NoError(t, err)
	require.ElementsMatch(t, []*integration.InventoryEntry{
		clusterEntry(),
		{
			Class:     integration.ResourceClassBlockStorage,
			SubClass:  integration.ResourceSubClassPVC,
			URN:       "k8s:ns1:pvc1",
			Name:      "pvc1",
			Endpoints: []integration.HostEndpoint{{Type: integration.EndpointIdentifier, Endpoint: "/ns1/pvc1"}},
		},
		{
			Class:     integration.ResourceClassBlockStorage,
			SubClass:  integration.ResourceSubClassPVC,
			URN:       "k8s:ns2:pvc2",
			Name:      "pvc2",
			Endpoints: []integration.HostEndpoint{{Type: integration.EndpointIdentifier, Endpoint: "/ns2/pvc2"}},
		},
	}, entries, "PVCs created by plakar must not be inventoried")
}

func TestInventoryListPVCsFollowsContinueToken(t *testing.T) {
	t.Parallel()

	inv := newInventoryTest()
	clientset := inv.clientset.(*k8sfake.Clientset)

	calls := 0
	clientset.PrependReactor("list", "persistentvolumeclaims", func(clienttesting.Action) (bool, runtime.Object, error) {
		calls++
		list := &corev1.PersistentVolumeClaimList{}
		if calls == 1 {
			list.Items = []corev1.PersistentVolumeClaim{*pvcObj("ns1", "pvc1")}
			list.Continue = "page2"
		} else {
			list.Items = []corev1.PersistentVolumeClaim{*pvcObj("ns2", "pvc2")}
		}
		return true, list, nil
	})

	entries, err := runInventoryList(t, inv)
	require.NoError(t, err)
	require.Equal(t, 2, calls, "listPVC must follow the Continue token until it's empty")
	require.Len(t, entries, 3, "two PVCs plus the cluster itself")
}

func TestInventoryListPVCsError(t *testing.T) {
	t.Parallel()

	inv := newInventoryTest()
	clientset := inv.clientset.(*k8sfake.Clientset)
	clientset.PrependReactor("list", "persistentvolumeclaims", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver unreachable")
	})

	entries, err := runInventoryList(t, inv)
	require.ErrorContains(t, err, "apiserver unreachable")
	for _, e := range entries {
		require.NotEqual(t, integration.ResourceSubClassPVC, e.SubClass,
			"no PVC entry when the listing failed")
	}
}

func TestInventoryClose(t *testing.T) {
	t.Parallel()

	inv := newInventoryTest()
	require.NoError(t, inv.Close(t.Context()))
}

// clusterEntry is what listConfig emits for the cluster itself.
func clusterEntry() *integration.InventoryEntry {
	return &integration.InventoryEntry{
		Class:     integration.ResourceClassCompute,
		URN:       "k8s:cluster",
		Name:      "cluster",
		Endpoints: []integration.HostEndpoint{{Type: integration.EndpointIdentifier, Endpoint: "/"}},
	}
}

func TestInventoryListsTheCluster(t *testing.T) {
	t.Parallel()

	inv := newInventoryTest()

	entries, err := runInventoryList(t, inv)
	require.NoError(t, err)
	require.Equal(t, []*integration.InventoryEntry{clusterEntry()}, entries,
		"with no namespace given, the cluster itself is the only thing to back up")
}

func TestInventoryListsEachGivenNamespace(t *testing.T) {
	t.Parallel()

	inv := newInventoryTest()
	inv.namespaces = []string{"ns1", "ns2"}

	entries, err := runInventoryList(t, inv)
	require.NoError(t, err)
	require.ElementsMatch(t, []*integration.InventoryEntry{
		{
			Class:     integration.ResourceClassCompute,
			URN:       "k8s:ns-ns1",
			Name:      "ns1",
			Endpoints: []integration.HostEndpoint{{Type: integration.EndpointIdentifier, Endpoint: "/ns1"}},
		},
		{
			Class:     integration.ResourceClassCompute,
			URN:       "k8s:ns-ns2",
			Name:      "ns2",
			Endpoints: []integration.HostEndpoint{{Type: integration.EndpointIdentifier, Endpoint: "/ns2"}},
		},
	}, entries, "no cluster-wide entry when namespaces were given")
}

func TestInventoryListsAllNamespaces(t *testing.T) {
	t.Parallel()

	inv := newInventoryTest(nsObj("ns1"), nsObj("ns2"))

	entries, err := runInventoryList(t, inv)
	require.NoError(t, err)
	require.ElementsMatch(t, []*integration.InventoryEntry{
		clusterEntry(),
		{
			Class:     integration.ResourceClassCompute,
			URN:       "k8s:ns-ns1",
			Name:      "ns1",
			Endpoints: []integration.HostEndpoint{{Type: integration.EndpointIdentifier, Endpoint: "/ns1"}},
		},
		{
			Class:     integration.ResourceClassCompute,
			URN:       "k8s:ns-ns2",
			Name:      "ns2",
			Endpoints: []integration.HostEndpoint{{Type: integration.EndpointIdentifier, Endpoint: "/ns2"}},
		},
	}, entries, "with no namespace given, every namespace is listed alongside the cluster")
}

func TestInventoryListNamespacesFollowsContinueToken(t *testing.T) {
	t.Parallel()

	inv := newInventoryTest()
	clientset := inv.clientset.(*k8sfake.Clientset)

	calls := 0
	clientset.PrependReactor("list", "namespaces", func(clienttesting.Action) (bool, runtime.Object, error) {
		calls++
		list := &corev1.NamespaceList{}
		if calls == 1 {
			list.Items = []corev1.Namespace{*nsObj("ns1")}
			list.Continue = "page2"
		} else {
			list.Items = []corev1.Namespace{*nsObj("ns2")}
		}
		return true, list, nil
	})

	entries, err := runInventoryList(t, inv)
	require.NoError(t, err)
	require.Equal(t, 2, calls, "listNS must follow the Continue token until it's empty")
	require.Len(t, entries, 3, "two namespaces plus the cluster itself")
}

func TestInventoryListNamespacesError(t *testing.T) {
	t.Parallel()

	inv := newInventoryTest()
	clientset := inv.clientset.(*k8sfake.Clientset)
	clientset.PrependReactor("list", "namespaces", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver unreachable")
	})

	_, err := runInventoryList(t, inv)
	require.ErrorContains(t, err, "apiserver unreachable")
}

func TestInventoryReportsLabelsAsTags(t *testing.T) {
	t.Parallel()

	labels := map[string]string{
		"app":                   "db",
		"plakar.io/data-class":  "gold",
		"plakar.io/environment": "prod",
		"example.com/team":      "storage",
	}
	want := []string{
		"app=db",
		"example.com/team=storage",
		"plakar:data-class=gold",
		"plakar:environment=prod",
	}

	ns := nsObj("ns1")
	ns.Labels = labels
	pvc := pvcObj("ns1", "pvc1")
	pvc.Labels = labels
	vm := &kvcorev1.VirtualMachine{ObjectMeta: metav1.ObjectMeta{
		Name: "vm1", Namespace: "ns1", UID: "uid1", Labels: labels,
	}}

	inv := newInventoryTest(ns, pvc)
	inv.clientset.(*k8sfake.Clientset).Resources = []*metav1.APIResourceList{
		{GroupVersion: kvcorev1.GroupVersion.String()},
	}
	inv.kubevirtClient = kubevirtfake.NewSimpleClientset(vm)

	entries, err := runInventoryList(t, inv)
	require.NoError(t, err)

	tags := map[string][]string{}
	for _, e := range entries {
		tags[e.URN] = e.Tags
	}
	require.Equal(t, map[string][]string{
		"k8s:cluster":      nil,
		"k8s:ns-ns1":       want,
		"k8s:ns1:pvc1":     want,
		"k8s:ns1:vm1:uid1": want,
	}, tags, "labels are reported as sorted key=value tags, plakar.io/ becoming plakar:")
}
