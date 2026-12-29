package instance_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImportBacksUpDisks(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	imp := newImporter(t, sim, vm.UUID)

	got, err := runImport(imp)
	require.NoError(t, err)
	snapVDIs := sim.SnapshotsOf(vm.Disks[0].VDI.Ref)
	require.Len(t, snapVDIs, 1)
	snapVDI := sim.Record(snapVDIs[0])
	require.NoError(t, imp.Close(context.Background()))

	// Only the disk, never the CD drives.
	require.ElementsMatch(t, []string{"/.vm-config.json", "/.vm-metadata-export.xva", "/.nics.json", "/.disks.json", "/block-storage/disk-0/.METADATA.json", "/block-storage/disk-0/disk.raw"}, keys(got))
	require.JSONEq(t, `["0"]`, got["/.disks.json"])
	assert.Equal(t, diskContents, got["/block-storage/disk-0/disk.raw"])

	var meta struct {
		Format      string         `json:"format"`
		Transport   string         `json:"transport"`
		VBD         map[string]any `json:"vbd"`
		VDI         map[string]any `json:"vdi"`
		SnapshotVDI map[string]any `json:"snapshot_vdi"`
		SR          map[string]any `json:"sr"`
	}
	require.NoError(t, json.Unmarshal([]byte(got["/block-storage/disk-0/.METADATA.json"]), &meta))
	assert.Equal(t, "raw", meta.Format)
	assert.Equal(t, "http", meta.Transport)
	assert.Equal(t, "0", meta.VBD["userdevice"])
	assert.Equal(t, vm.Disks[0].VDI.UUID, meta.VDI["uuid"])
	assert.Equal(t, "root", meta.VDI["name_label"])
	assert.Equal(t, snapVDI["uuid"], meta.SnapshotVDI["uuid"])
	assert.Equal(t, map[string]any{"vhd-parent": "parent-uuid"}, meta.SnapshotVDI["sm_config"])
	assert.Equal(t, sim.LocalSR.UUID, meta.SR["uuid"])
	assert.Equal(t, "ext", meta.SR["type"])

	// The snapshot's disk is exported, not the VM's own.
	assert.Equal(t, [][]any{{snapVDI["uuid"]}}, sim.CallsTo("export_raw_vdi"))
	calls := called(sim)
	assert.Less(t, slices.Index(calls, "export_raw_vdi"), slices.Index(calls, "VDI.destroy"), calls)
}

func TestImportFailsWhenDiskCannotBeBackedUp(t *testing.T) {
	for name, export := range map[string]simulator.HTTPInterceptor{
		"http error": func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
			http.Error(w, "VDI_IN_USE", http.StatusInternalServerError)
		},
		"truncated": func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
			_, _ = io.WriteString(w, diskContents[:3])
		},
	} {
		t.Run(name, func(t *testing.T) {
			sim := simulator.New(t)
			vm := snapshottableVM(sim)
			sim.InterceptHTTP("export_raw_vdi", export)
			imp := newImporter(t, sim, vm.UUID)

			_, err := runImport(imp)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "disk 0")
			require.NoError(t, imp.Close(context.Background()))

			assert.Empty(t, sim.SnapshotsOf(vm.Ref))
		})
	}
}

func TestImportFailsWhenDiskIsNotReadToTheEnd(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	imp := newImporter(t, sim, vm.UUID)

	_, err := runImportWith(imp, func(r *integration.Record) (string, error) {
		if r.FileInfo.Lname == "disk.raw" {
			buf := make([]byte, 3)
			_, err := r.Reader.Read(buf)
			return string(buf), err
		}
		data, err := io.ReadAll(r.Reader)
		return string(data), err
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "disk 0")
	require.NoError(t, imp.Close(context.Background()))
}

func TestImportRejectsUnexpectedUserdevice(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Disks: []simulator.Disk{{Userdevice: "../x", Contents: []byte(diskContents)}}})
	imp := newImporter(t, sim, vm.UUID)

	got, err := runImport(imp)

	require.ErrorContains(t, err, "userdevice")
	assert.Empty(t, got)
	assert.Empty(t, sim.CallsTo("export_raw_vdi"))
	require.NoError(t, imp.Close(context.Background()))
}

func TestImportStopsWithContext(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	imp := newImporter(t, sim, vm.UUID)
	ctx, cancel := context.WithCancel(context.Background())

	// The disk is never read: Import must not hang waiting for it.
	records := make(chan *integration.Record)
	go func() {
		<-records // .vm-config.json
		<-records // .vm-metadata-export.xva
		<-records // nics.json
		<-records // disks.json
		<-records // .METADATA.json
		<-records // disk.raw
		cancel()
	}()
	_, err := imp.Import(ctx, records, nil)

	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, imp.Close(context.Background()))
	assert.Empty(t, sim.SnapshotsOf(vm.Ref))
}

func TestImportStoresNullVDIWhenSnapshotIsUnlinked(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	var snapVDI string
	sim.Intercept("VM.snapshot", func(params []any, next simulator.Handler) (any, error) {
		ref, err := next(params)
		snapVDI = sim.SnapshotsOf(vm.Disks[0].VDI.Ref)[0]
		sim.Update(snapVDI, map[string]any{"snapshot_of": simulator.NullRef})
		return ref, err
	})
	imp := newImporter(t, sim, vm.UUID)

	got, err := runImport(imp)
	require.NoError(t, err)
	require.NoError(t, imp.Close(context.Background()))

	var meta map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(got["/block-storage/disk-0/.METADATA.json"]), &meta))
	assert.JSONEq(t, "null", string(meta["vdi"]))
	assert.Equal(t, [][]any{{snapVDI}}, sim.CallsTo("VDI.get_record"))
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
