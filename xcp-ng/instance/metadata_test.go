package instance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runImportMetadata runs Import, reads every record, and returns the
// import metadata.
func runImportMetadata(t *testing.T, imp integration.Importer) (map[string]string, error) {
	t.Helper()
	records := make(chan *integration.Record)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for r := range records {
			_ = r.Close()
		}
	}()
	meta, err := imp.Import(context.Background(), records, nil)
	<-done
	require.NoError(t, imp.Close(context.Background()))
	return meta, err
}

func TestImportReturnsMetadata(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Record: map[string]any{
		"power_state":        "Running",
		"HVM_boot_params":    map[string]string{"firmware": "uefi", "order": "cd"},
		"platform":           map[string]string{"secureboot": "true", "cores-per-socket": "2"},
		"VCPUs_max":          4,
		"VCPUs_at_startup":   "2",
		"memory_static_min":  1 << 30,
		"memory_static_max":  4 << 30,
		"memory_dynamic_min": 2 << 30,
		"memory_dynamic_max": 4 << 30,
		"tags":               []string{"prod", "a,b"},
	}})
	// The metadata describes the VM: the snapshot's record is not read.
	sim.Intercept("VM.snapshot", func(params []any, next simulator.Handler) (any, error) {
		ref, err := next(params)
		sim.Update(ref.(string), map[string]any{
			"HVM_boot_params":  map[string]string{"firmware": "bios"},
			"VCPUs_max":        1,
			"VCPUs_at_startup": 1,
			"tags":             []string{"other"},
		})
		return ref, err
	})

	meta, err := runImportMetadata(t, newImporter(t, sim, vm.UUID))
	require.NoError(t, err)

	assert.Equal(t, map[string]string{
		"version":            "1",
		"vm_uuid":            vm.UUID,
		"firmware":           "uefi",
		"secureboot":         "true",
		"vcpus_max":          "4",
		"vcpus_at_startup":   "2",
		"cores_per_socket":   "2",
		"memory_static_min":  "1073741824",
		"memory_static_max":  "4294967296",
		"memory_dynamic_min": "2147483648",
		"memory_dynamic_max": "4294967296",
		"power_state":        "Running",
		"consistency":        "crash-consistent",
		"tags":               `["prod","a,b"]`,
	}, meta)
}

func TestImportMetadataDefaults(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Record: map[string]any{
		"power_state":     "Halted",
		"HVM_boot_params": map[string]string{},
		"platform":        map[string]string{},
	}})

	meta, err := runImportMetadata(t, newImporter(t, sim, vm.UUID))
	require.NoError(t, err)

	assert.Equal(t, "bios", meta["firmware"])
	assert.Equal(t, "[]", meta["tags"])
	assert.NotContains(t, meta, "secureboot")
	assert.NotContains(t, meta, "cores_per_socket")
}

func TestImportReturnsNoMetadataOnFailure(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	sim.InterceptHTTP("export_raw_vdi", func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
		http.Error(w, "VDI_IN_USE", http.StatusInternalServerError)
	})

	meta, err := runImportMetadata(t, newImporter(t, sim, vm.UUID))
	require.Error(t, err)
	assert.Nil(t, meta)
}

func TestImportBacksUpVMConfig(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Record: map[string]any{
		"HVM_boot_policy": "BIOS order",
		"NVRAM":           map[string]string{"EFI-variables": "base64=="},
	}})
	want, err := json.Marshal(sim.Record(vm.Ref))
	require.NoError(t, err)
	imp := newImporter(t, sim, vm.UUID)

	got, err := runImport(imp)
	require.NoError(t, err)
	require.NoError(t, imp.Close(context.Background()))

	// The whole record of the VM as read before the snapshot, fields we do
	// not decode included.
	assert.JSONEq(t, string(want), got["/.vm-config.json"])
}
