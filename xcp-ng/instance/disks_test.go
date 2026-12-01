package instance_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImportBacksUpDisks(t *testing.T) {
	f := newFakeXAPI(t)
	snapshottableVM(f)
	imp := newImporter(t, f)

	got, err := runImport(imp)
	require.NoError(t, err)
	require.NoError(t, imp.Close(context.Background()))

	// Only the disk, never the CD drives.
	require.ElementsMatch(t, []string{"/.vm-config.json", "/block-storage/disk-0/.METADATA.json", "/block-storage/disk-0/disk.raw"}, keys(got))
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
	assert.Equal(t, "vdi-source-uuid", meta.VDI["uuid"])
	assert.Equal(t, "root", meta.VDI["name_label"])
	assert.Equal(t, "vdi-disk-uuid", meta.SnapshotVDI["uuid"])
	assert.Equal(t, map[string]any{"vhd-parent": "parent-uuid"}, meta.SnapshotVDI["sm_config"])
	assert.Equal(t, "ext", meta.SR["type"])

	assert.Equal(t, [][]any{{"vdi-disk-uuid"}}, f.paramsOf("export_raw_vdi"))
	called := f.called()
	assert.Less(t, slices.Index(called, "export_raw_vdi"), slices.Index(called, "VDI.destroy"), called)
}

func TestImportFailsWhenDiskCannotBeBackedUp(t *testing.T) {
	for name, export := range map[string]func(w http.ResponseWriter, vdiUUID string){
		"http error": func(w http.ResponseWriter, _ string) {
			http.Error(w, "VDI_IN_USE", http.StatusInternalServerError)
		},
		"truncated": func(w http.ResponseWriter, _ string) {
			_, _ = io.WriteString(w, diskContents[:3])
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeXAPI(t)
			snapshottableVM(f)
			f.exports(export)
			imp := newImporter(t, f)

			_, err := runImport(imp)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "disk 0")
			require.NoError(t, imp.Close(context.Background()))

			assert.Equal(t, [][]any{{"OpaqueRef:snap"}}, f.paramsOf("VM.destroy"))
		})
	}
}

func TestImportFailsWhenDiskIsNotReadToTheEnd(t *testing.T) {
	f := newFakeXAPI(t)
	snapshottableVM(f)
	imp := newImporter(t, f)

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
	f := newFakeXAPI(t)
	snapshottableVM(f)
	f.returns("VBD.get_record", map[string]any{"type": "Disk", "VDI": "OpaqueRef:vdi-disk", "userdevice": "../x"})
	imp := newImporter(t, f)

	got, err := runImport(imp)

	require.ErrorContains(t, err, "userdevice")
	assert.Empty(t, got)
	assert.Empty(t, f.paramsOf("export_raw_vdi"))
	require.NoError(t, imp.Close(context.Background()))
}

func TestImportStopsWithContext(t *testing.T) {
	f := newFakeXAPI(t)
	snapshottableVM(f)
	imp := newImporter(t, f)
	ctx, cancel := context.WithCancel(context.Background())

	// The disk is never read: Import must not hang waiting for it.
	records := make(chan *integration.Record)
	go func() {
		<-records // .METADATA.json
		<-records // disk.raw
		cancel()
	}()
	_, err := imp.Import(ctx, records, nil)

	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, imp.Close(context.Background()))
	assert.Equal(t, [][]any{{"OpaqueRef:snap"}}, f.paramsOf("VM.destroy"))
}

func TestImportStoresNullVDIWhenSnapshotIsUnlinked(t *testing.T) {
	f := newFakeXAPI(t)
	snapshottableVM(f)
	f.returns("VDI.get_record", map[string]any{
		"uuid": "vdi-disk-uuid", "virtual_size": len(diskContents),
		"SR": "OpaqueRef:sr", "snapshot_of": "OpaqueRef:NULL",
	})
	imp := newImporter(t, f)

	got, err := runImport(imp)
	require.NoError(t, err)
	require.NoError(t, imp.Close(context.Background()))

	var meta map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(got["/block-storage/disk-0/.METADATA.json"]), &meta))
	assert.JSONEq(t, "null", string(meta["vdi"]))
	assert.Equal(t, [][]any{{"OpaqueRef:vdi-disk"}}, f.paramsOf("VDI.get_record"))
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
