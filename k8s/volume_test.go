package k8s

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestVolumePath(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		pathname, dir, rest string
		ok                  bool
	}{
		{"/test/pvc/data1/config.yaml", "/test/pvc/data1", "config.yaml", true},
		{"/test/pvc/data1/data", "/test/pvc/data1", "data", true},
		{"/test/pvc/data1/data/dir/file", "/test/pvc/data1", "data/dir/file", true},

		// restored from inside the namespace
		{"/pvc/data1/config.yaml", "/pvc/data1", "config.yaml", true},
		{"/pvc/data1/data/dir/file", "/pvc/data1", "data/dir/file", true},

		// a namespace called pvc
		{"/pvc/pvc/data1/config.yaml", "/pvc/pvc/data1", "config.yaml", true},

		// the tree above the volumes
		{"/test/pvc", "", "", false},
		{"/test/pvc/data1", "", "", false},

		// old backups, of a namespace called pvc too
		{"/pvc/_/ConfigMap/v1/data.yaml", "", "", false},
		{"/pvc/apps/Deployment/v1/web.yaml", "", "", false},
		{"/_/ConfigMap/v1/config.yaml", "", "", false},

		{"/test/resources/ConfigMap.v1/config.yaml", "", "", false},
		{"/pvc/resources/ConfigMap.v1/config.yaml", "", "", false},
		{"/test/pvc/data1/other", "", "", false},
		{"/test/pvc/data1/database", "", "", false},
	} {
		dir, rest, ok := volumePath(tc.pathname)
		require.Equal(t, tc.ok, ok, tc.pathname)
		require.Equal(t, tc.dir, dir, tc.pathname)
		require.Equal(t, tc.rest, rest, tc.pathname)
	}
}

func yamlRecord(pathname, content string) *integration.Record {
	return integration.NewRecord(pathname, "", integration.FileInfo{
		Lname: pathname,
		Lsize: int64(len(content)),
		Lmode: 0644,
	}, nil, func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(content)), nil
	})
}

func TestRestoreConfigAppliesOldBackupOfNamespacePvc(t *testing.T) {
	t.Parallel()

	k := newApplyTestK8s()
	captured := interceptApply(fakeDynamic(k), "configmaps")

	results, err := runRestoreConfig(t, k, yamlRecord("/pvc/_/ConfigMap/v1/data.yaml", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: data
  namespace: pvc
`))
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.NoError(t, results[0].Err)
	require.Equal(t, "data", captured.name)
}

func TestRestoreConfigRejectsDataWithoutConfig(t *testing.T) {
	t.Parallel()

	k := newApplyTestK8s()
	results, err := runRestoreConfig(t, k,
		yamlRecord("/test/pvc/data1/data/file", "not a manifest"))
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.ErrorContains(t, results[0].Err, "no config.yaml for /test/pvc/data1")
}

func TestSkipRestoreRestoredPVC(t *testing.T) {
	t.Parallel()

	k := newApplyTestK8s()
	k.restoredPVCs["test/data1"] = true

	pvc := schema.GroupVersionKind{Version: "v1", Kind: "PersistentVolumeClaim"}

	reason, err := k.skipRestore(pvc, metav1.ObjectMeta{Namespace: "test", Name: "data1"})
	require.NoError(t, err)
	require.NotEmpty(t, reason)

	reason, err = k.skipRestore(pvc, metav1.ObjectMeta{Namespace: "test", Name: "data2"})
	require.NoError(t, err)
	require.Empty(t, reason)

	reason, err = k.skipRestore(pvc, metav1.ObjectMeta{Namespace: "other", Name: "data1"})
	require.NoError(t, err)
	require.Empty(t, reason)
}

func TestVolumesOf(t *testing.T) {
	t.Parallel()

	pvc := func(ns, name string, phase corev1.PersistentVolumeClaimPhase, generated bool) corev1.PersistentVolumeClaim {
		p := corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Status:     corev1.PersistentVolumeClaimStatus{Phase: phase},
		}
		if generated {
			p.Labels = map[string]string{"plakar.io/generated-resource": "true"}
		}
		return p
	}

	volumes := volumesOf([]corev1.PersistentVolumeClaim{
		pvc("test", "data", corev1.ClaimBound, false),
		pvc("test", "pending", corev1.ClaimPending, false),
		pvc("test", "from-snap-x", corev1.ClaimBound, true),
		pvc("other", "db", corev1.ClaimBound, false),
	})

	var dirs []string
	for _, v := range volumes {
		require.Nil(t, v.snapshot, v.dir)
		dirs = append(dirs, v.dir)
	}
	require.Equal(t, []string{"/test/pvc/data", "/other/pvc/db"}, dirs)
}

func TestStreamVolumesRecordsFailures(t *testing.T) {
	t.Parallel()

	s := newSink(t, 2, 1, 1000)
	m := newMux(s.Records, s.Results)

	k := &k8s{}
	err := k.streamVolumes(t.Context(), []volume{
		{dir: "/test/pvc/a", err: errors.New("no snapshot")},
		{dir: "/test/pvc/b", err: errors.New("pod never started")},
	}, m)
	require.ErrorContains(t, err, "no snapshot")
	require.ErrorContains(t, err, "pod never started")

	// both recorded, and Records closed so kloset flushes them
	for !slices.Equal([]string{"/test/pvc/a", "/test/pvc/b"}, slices.Sorted(slices.Values(s.paths()))) {
		time.Sleep(10 * time.Millisecond)
	}
	require.ErrorIs(t, m.send(t.Context(), mkrecords("/late")[0]), errMuxClosed)
}
