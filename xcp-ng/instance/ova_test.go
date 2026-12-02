package instance_test

import (
	"archive/tar"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImportStoresMetadataXVA(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	imp := newImporter(t, sim, vm.UUID)

	got, err := runImport(imp)
	require.NoError(t, err)
	snapUUID := sim.Record(snapshotOf(t, sim, vm))["uuid"].(string)
	require.NoError(t, imp.Close(context.Background()))

	require.Contains(t, got, "/.vm-metadata-export.xva")
	tr := tar.NewReader(strings.NewReader(got["/.vm-metadata-export.xva"]))
	hdr, err := tr.Next()
	require.NoError(t, err)
	assert.Equal(t, "ova.xml", hdr.Name)
	ova, err := io.ReadAll(tr)
	require.NoError(t, err)

	// The source VM and its disk, without the snapshot we took.
	assert.Contains(t, string(ova), vm.UUID)
	assert.Contains(t, string(ova), vm.Disks[0].VDI.UUID)
	assert.NotContains(t, string(ova), snapUUID)
	assert.Equal(t, [][]any{{vm.UUID}}, sim.CallsTo("export_metadata"))
}

func TestImportFailsWhenMetadataCannotBeExported(t *testing.T) {
	for name, export := range map[string]simulator.HTTPInterceptor{
		"http error": func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
			http.Error(w, "VM_BAD_POWER_STATE", http.StatusInternalServerError)
		},
		"not a tar": func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
			_, _ = io.WriteString(w, "<html>oops</html>")
		},
		"no ova.xml": func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
			tw := tar.NewWriter(w)
			_ = tw.WriteHeader(&tar.Header{Name: "Ref:1/00000000", Mode: 0o644})
			_ = tw.Close()
		},
		"too large": func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
			_, _ = w.Write(make([]byte, 16<<20+1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			sim := simulator.New(t)
			vm := snapshottableVM(sim)
			sim.InterceptHTTP("export_metadata", export)
			imp := newImporter(t, sim, vm.UUID)

			got, err := runImport(imp)
			require.ErrorContains(t, err, "export metadata")
			require.NoError(t, imp.Close(context.Background()))

			assert.NotContains(t, got, "/.vm-metadata-export.xva")
			assert.Empty(t, sim.CallsTo("export_raw_vdi"))
			assert.Empty(t, sim.SnapshotsOf(vm.Ref))
		})
	}
}
