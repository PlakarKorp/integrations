package instance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// vmWithRecords sets up a VM and its snapshot, without disks, answering
// VM.get_record with the given records.
func vmWithRecords(f *fakeXAPI, vm, snap map[string]any) {
	vm["uuid"] = vmUUID
	vm["allowed_operations"] = []string{"snapshot"}
	snap["uuid"] = "snap-uuid"
	snap["is_a_snapshot"] = true

	f.returns("VM.get_by_uuid", "OpaqueRef:vm")
	f.returns("VM.snapshot", "OpaqueRef:snap")
	f.handle("VM.get_record", func(params []any) (any, []string) {
		switch params[0] {
		case "OpaqueRef:vm":
			return vm, nil
		case "OpaqueRef:snap":
			return snap, nil
		}
		return nil, []string{"HANDLE_INVALID", "VM", params[0].(string)}
	})
}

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
	f := newFakeXAPI(t)
	vmWithRecords(f,
		map[string]any{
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
		},
		// The metadata describes the VM: the snapshot's record is not read.
		map[string]any{
			"power_state":      "Halted",
			"HVM_boot_params":  map[string]string{"firmware": "bios"},
			"VCPUs_max":        1,
			"VCPUs_at_startup": 1,
			"tags":             []string{"other"},
		})

	meta, err := runImportMetadata(t, newImporter(t, f))
	require.NoError(t, err)

	assert.Equal(t, map[string]string{
		"version":            "1",
		"vm_uuid":            vmUUID,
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
	f := newFakeXAPI(t)
	vmWithRecords(f, map[string]any{"power_state": "Halted"}, map[string]any{})

	meta, err := runImportMetadata(t, newImporter(t, f))
	require.NoError(t, err)

	assert.Equal(t, "bios", meta["firmware"])
	assert.Equal(t, "[]", meta["tags"])
	assert.NotContains(t, meta, "secureboot")
	assert.NotContains(t, meta, "cores_per_socket")
}

func TestImportReturnsNoMetadataOnFailure(t *testing.T) {
	f := newFakeXAPI(t)
	snapshottableVM(f)
	f.exports(func(w http.ResponseWriter, _ string) {
		http.Error(w, "VDI_IN_USE", http.StatusInternalServerError)
	})

	meta, err := runImportMetadata(t, newImporter(t, f))
	require.Error(t, err)
	assert.Nil(t, meta)
}

func TestImportBacksUpVMConfig(t *testing.T) {
	f := newFakeXAPI(t)
	vm := map[string]any{
		"power_state":     "Running",
		"HVM_boot_policy": "BIOS order",
		"NVRAM":           map[string]string{"EFI-variables": "base64=="},
	}
	vmWithRecords(f, vm, map[string]any{"power_state": "Halted"})
	imp := newImporter(t, f)

	got, err := runImport(imp)
	require.NoError(t, err)
	require.NoError(t, imp.Close(context.Background()))

	// The whole record of the VM, fields we do not decode included.
	want, err := json.Marshal(vm)
	require.NoError(t, err)
	assert.JSONEq(t, string(want), got["/.vm-config.json"])
}
