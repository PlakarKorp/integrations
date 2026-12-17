package k8s

import (
	"io/fs"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestValidateGroup(t *testing.T) {
	t.Parallel()

	suite := []struct {
		name    string
		group   string
		wantErr string
	}{
		{
			name:  "apigroup",
			group: "apps.k8s.io",
		},
		{
			name:  "two labels",
			group: "cert-manager.io",
		},
		{
			name:  "many labels",
			group: "snapshot.storage.k8s.io",
		},
		{
			name:  "empty is the core group",
			group: "",
		},
		{
			name:  "dotless legacy group",
			group: "apps",
		},
		{
			name:    "uppercase",
			group:   "Apps.k8s.io",
			wantErr: "invalid format",
		},
		{
			name:    "slash",
			group:   "apps.k8s.io/v1",
			wantErr: "invalid format",
		},
		{
			name:    "leading space",
			group:   " apps.k8s.io",
			wantErr: "invalid format",
		},
	}

	for _, test := range suite {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := validateGroup(test.group)

			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				require.ErrorContains(t, err, test.group, "the error mentions the offending group")
				return
			}

			require.NoError(t, err)
		})
	}
}

func TestValidateKind(t *testing.T) {
	t.Parallel()

	suite := []struct {
		name    string
		kind    string
		wantErr string
	}{
		{
			name: "kinds are camelcase",
			kind: "Deployment",
		},
		{
			name: "several words",
			kind: "VirtualMachineInstance",
		},
		{
			name: "digits",
			kind: "PodDisruptionBudgetV2",
		},
		{
			name:    "dot",
			kind:    "apps.Deployment",
			wantErr: "invalid format",
		},
		{
			name:    "slash",
			kind:    "apps/Deployment",
			wantErr: "invalid format",
		},
		{
			name:    "space",
			kind:    "Virtual Machine",
			wantErr: "invalid format",
		},
	}

	for _, test := range suite {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := validateKind(test.kind)

			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				require.ErrorContains(t, err, test.kind, "the error mentions the offending kind")
				return
			}

			require.NoError(t, err)
		})
	}
}

func TestParseGroupKind(t *testing.T) {
	t.Parallel()

	suite := []struct {
		name    string
		str     string
		want    schema.GroupKind
		wantErr string
	}{
		{
			name: "group and kind",
			str:  "apps.k8s.io/Deployment",
			want: schema.GroupKind{Group: "apps.k8s.io", Kind: "Deployment"},
		},
		{
			name:    "no separator",
			str:     "Deployment",
			wantErr: `invalid format for group/kind "Deployment"`,
		},
		{
			name:    "empty",
			str:     "",
			wantErr: `invalid format for group/kind ""`,
		},
		{
			name:    "too many separators",
			str:     "apps.k8s.io/v1/Deployment",
			wantErr: `invalid format for kind "v1/Deployment"`,
		},
		{
			name: "core group",
			str:  "/ConfigMap",
			want: schema.GroupKind{Group: "", Kind: "ConfigMap"},
		},
		{
			name: "dotless legacy group",
			str:  "batch/CronJob",
			want: schema.GroupKind{Group: "batch", Kind: "CronJob"},
		},
		{
			name:    "bad group",
			str:     "Apps/Deployment",
			wantErr: `invalid format for group "Apps"`,
		},
		{
			name:    "bad kind",
			str:     "apps.k8s.io/Deployment!",
			wantErr: `invalid format for kind "Deployment!"`,
		},
	}

	for _, test := range suite {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseGroupKind(test.str)

			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				require.Zero(t, got, "a rejected group/kind is never returned")
				return
			}

			require.NoError(t, err)
			require.Equal(t, test.want, got)
		})
	}
}

func TestParseIgnoreResources(t *testing.T) {
	t.Parallel()

	suite := []struct {
		name    string
		str     string
		want    map[schema.GroupKind]struct{}
		wantErr string
	}{
		{
			name: "empty",
			str:  "",
			want: map[schema.GroupKind]struct{}{},
		},
		{
			name: "only separators",
			str:  ";;",
			want: map[schema.GroupKind]struct{}{},
		},
		{
			name: "single",
			str:  "apps.k8s.io/Deployment",
			want: map[schema.GroupKind]struct{}{
				{Group: "apps.k8s.io", Kind: "Deployment"}: {},
			},
		},
		{
			name: "several",
			str:  "apps.k8s.io/Deployment;snapshot.storage.k8s.io/VolumeSnapshot",
			want: map[schema.GroupKind]struct{}{
				{Group: "apps.k8s.io", Kind: "Deployment"}:                 {},
				{Group: "snapshot.storage.k8s.io", Kind: "VolumeSnapshot"}: {},
			},
		},
		{
			name: "empty entries are skipped",
			str:  ";apps/Deployment;;cert-manager.io/Certificate;/ConfigMap;",
			want: map[schema.GroupKind]struct{}{
				{Group: "apps", Kind: "Deployment"}:             {},
				{Group: "cert-manager.io", Kind: "Certificate"}: {},
				{Group: "", Kind: "ConfigMap"}:                  {},
			},
		},
		{
			name: "duplicates are folded",
			str:  "apps.k8s.io/Deployment;cert-manager.io/Certificate;apps.k8s.io/Deployment",
			want: map[schema.GroupKind]struct{}{
				{Group: "apps.k8s.io", Kind: "Deployment"}:      {},
				{Group: "cert-manager.io", Kind: "Certificate"}: {},
			},
		},
		{
			name:    "one bad entry rejects the whole list",
			str:     "apps.k8s.io/Deployment;nope",
			wantErr: `invalid format for group/kind "nope"`,
		},
		{
			name:    "entries are not trimmed",
			str:     "apps.k8s.io/Deployment; cert-manager.io/Certificate",
			wantErr: `invalid format for group " cert-manager.io"`,
		},
	}

	for _, test := range suite {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseIgnoreResources(test.str)

			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				require.Nil(t, got, "a rejected list is never partially returned")
				return
			}

			require.NoError(t, err)

			// filters are funcs, so compare the kinds they cover
			gks := make(map[schema.GroupKind]struct{}, len(got))
			for gk, filter := range got {
				require.NotNil(t, filter, "%s/%s has no filter", gk.Group, gk.Kind)
				gks[gk] = struct{}{}
			}
			require.Equal(t, test.want, gks)
		})
	}
}

// testKubeconf is inline so that tests never read the developer's kubeconfig.
const testKubeconf = `
apiVersion: v1
kind: Config
clusters:
- cluster: {server: https://cluster.example}
  name: test
contexts:
- context: {cluster: test, user: test}
  name: test
current-context: test
users:
- name: test
  user: {token: t}
`

func TestNewSkipRootPermsAndTime(t *testing.T) {
	t.Parallel()
	newK8s := func(t *testing.T, options ...Options) *k8s {
		t.Helper()
		k, err := New(t.Context(), &integration.Options{}, "k8s+pvc", map[string]string{
			"location":   "k8s+pvc://cluster.example/ns/data",
			"kubeconfig": testKubeconf,
		}, true, options...)
		require.NoError(t, err)
		return k
	}

	t.Run("off by default", func(t *testing.T) {
		require.False(t, newK8s(t).skipRootPermsAndTime)
	})

	t.Run("set by the option", func(t *testing.T) {
		require.True(t, newK8s(t, WithSkipRootPermsAndTime(true)).skipRootPermsAndTime)
	})

	t.Run("the option can turn it back off", func(t *testing.T) {
		require.False(t, newK8s(t, WithSkipRootPermsAndTime(false)).skipRootPermsAndTime)
	})
}

func TestNewNodeAffinity(t *testing.T) {
	t.Parallel()

	zoneA := &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
			NodeSelectorTerms: []corev1.NodeSelectorTerm{{
				MatchExpressions: []corev1.NodeSelectorRequirement{{
					Key:      "topology.kubernetes.io/zone",
					Operator: corev1.NodeSelectorOpIn,
					Values:   []string{"eu-west-3a"},
				}},
			}},
		},
	}

	tests := []struct {
		name    string
		value   string
		want    *corev1.NodeAffinity
		wantErr string
	}{
		{
			name: "unset",
		},
		{
			name: "yaml",
			value: `
requiredDuringSchedulingIgnoredDuringExecution:
  nodeSelectorTerms:
    - matchExpressions:
        - key: topology.kubernetes.io/zone
          operator: In
          values: [eu-west-3a]
`,
			want: zoneA,
		},
		{
			name:  "json",
			value: `{"requiredDuringSchedulingIgnoredDuringExecution": {"nodeSelectorTerms": [{"matchExpressions": [{"key": "topology.kubernetes.io/zone", "operator": "In", "values": ["eu-west-3a"]}]}]}}`,
			want:  zoneA,
		},
		{
			name:    "malformed",
			value:   "requiredDuringSchedulingIgnoredDuringExecution: [",
			wantErr: "bad node_affinity",
		},
		{
			name:    "unknown field",
			value:   "requiredDuringScheduling: {}",
			wantErr: "bad node_affinity",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			k, err := New(t.Context(), &integration.Options{}, "k8s+pvc", map[string]string{
				"location":      "k8s+pvc://cluster.example/ns/data",
				"kubeconfig":    testKubeconf,
				"node_affinity": tt.value,
			}, false)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, k.nodeAffinity)
		})
	}
}

func TestNewRemoteHostRequiresKubeconfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	_, err := New(t.Context(), &integration.Options{}, "k8s", map[string]string{
		"location": "k8s://cluster.example/ns",
	}, false)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestNewData(t *testing.T) {
	t.Parallel()

	newImporter := func(t *testing.T, params map[string]string) (*k8s, error) {
		t.Helper()
		params["location"] = "k8s://cluster.example/test"
		params["kubeconfig"] = testKubeconf
		return New(t.Context(), &integration.Options{}, "k8s", params, false)
	}
	ack := location.FLAG_STREAM | location.FLAG_NEEDACK

	t.Run("backs up the data from snapshots by default", func(t *testing.T) {
		k, err := newImporter(t, map[string]string{"volume_snapshot_class": "snap"})
		require.NoError(t, err)
		require.Equal(t, "/test", k.Root())
		require.Equal(t, ack, k.Flags()&ack)
	})

	t.Run("needs a snapshot class for csi", func(t *testing.T) {
		_, err := newImporter(t, map[string]string{})
		require.ErrorContains(t, err, "volume_snapshot_class")
	})

	t.Run("backs up the live PVCs without csi", func(t *testing.T) {
		k, err := newImporter(t, map[string]string{"csi": "false"})
		require.NoError(t, err)
		require.Equal(t, "/test", k.Root())
		require.Equal(t, ack, k.Flags()&ack)
	})

	t.Run("backs up the manifests only without data", func(t *testing.T) {
		k, err := newImporter(t, map[string]string{"data": "false"})
		require.NoError(t, err)
		require.Equal(t, "/test", k.Root())
		require.Zero(t, k.Flags()&ack)
	})

	t.Run("rejects a bad boolean", func(t *testing.T) {
		_, err := newImporter(t, map[string]string{"data": "maybe"})
		require.ErrorContains(t, err, `bad data "maybe"`)
	})

	t.Run("does not apply to the exporter", func(t *testing.T) {
		k, err := New(t.Context(), &integration.Options{}, "k8s", map[string]string{
			"location":   "k8s://cluster.example/test",
			"kubeconfig": testKubeconf,
		}, true)
		require.NoError(t, err)
		require.Zero(t, k.Flags()&ack)
		require.NotZero(t, k.Flags()&location.FLAG_WALKDIRORDER)
	})
}

// Without CHOWN the in-pod exporter must not chown: it would try as root,
// fail, and abort the restore on the first directory.
func TestExporterConfigSkipOwnership(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		fsAccess string
		want     bool
	}{
		{"default", true},
		{"read", true},
		{"full", false},
	} {
		t.Run(tt.fsAccess, func(t *testing.T) {
			t.Parallel()

			exp, err := NewExporter(t.Context(), &integration.Options{}, "k8s+pvc", map[string]string{
				"location":   "k8s+pvc://cluster.example/ns/data",
				"kubeconfig": testKubeconf,
				"fs_access":  tt.fsAccess,
			})
			require.NoError(t, err)
			k := exp.(*k8s)

			_, skipped := k.exporterConfig("fs", fsPath)["skip_ownership"]
			require.Equal(t, tt.want, skipped)
			require.NotContains(t, k.exporterConfig("block", blockPath), "skip_ownership")
		})
	}
}
