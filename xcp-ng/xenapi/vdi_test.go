package xenapi_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
	"github.com/stretchr/testify/require"
)

func TestVDICreate(t *testing.T) {
	rpc := &fakeRPC{result: `"OpaqueRef:vdi-1"`}

	ref, err := xenapi.New(rpc).VDI.Create(context.Background(), xenapi.NewVDI{
		NameLabel:   "root",
		SR:          "OpaqueRef:sr-1",
		VirtualSize: 10737418240,
	})
	require.NoError(t, err)

	require.Equal(t, xenapi.VDIRef("OpaqueRef:vdi-1"), ref)
	require.Equal(t, "VDI.create", rpc.method)
	require.Len(t, rpc.params, 1)
	// XAPI wants every field, and maps rather than null.
	got, err := json.Marshal(rpc.params[0])
	require.NoError(t, err)
	require.JSONEq(t, `{
  "name_label": "root",
  "name_description": "",
  "SR": "OpaqueRef:sr-1",
  "virtual_size": 10737418240,
  "type": "user",
  "sharable": false,
  "read_only": false,
  "other_config": {},
  "xenstore_data": {},
  "sm_config": {},
  "tags": []
}`, string(got))
}

func TestVDIDestroy(t *testing.T) {
	rpc := &fakeRPC{}

	require.NoError(t, xenapi.New(rpc).VDI.Destroy(context.Background(), "OpaqueRef:vdi-1"))

	require.Equal(t, "VDI.destroy", rpc.method)
	require.Equal(t, []any{xenapi.VDIRef("OpaqueRef:vdi-1")}, rpc.params)
}

func TestVDIGetRecord(t *testing.T) {
	rpc := &fakeRPC{result: `{
  "uuid": "2b3c4d5e-0000-4000-8000-000000000002",
  "name_label": "root",
  "type": "user",
  "virtual_size": "10737418240",
  "physical_utilisation": 2147483648,
  "location": "2b3c4d5e-0000-4000-8000-000000000002",
  "sm_config": {"vhd-parent": "9f8e7d6c-0000-4000-8000-000000000009"},
  "SR": "OpaqueRef:sr-1",
  "snapshot_of": "OpaqueRef:vdi-source",
  "unknown_field": "ignored"
}`}

	vdi, err := xenapi.New(rpc).VDI.GetRecord(context.Background(), "OpaqueRef:vdi-1")
	require.NoError(t, err)

	require.Equal(t, "VDI.get_record", rpc.method)
	require.Equal(t, []any{xenapi.VDIRef("OpaqueRef:vdi-1")}, rpc.params)
	require.Equal(t, "2b3c4d5e-0000-4000-8000-000000000002", vdi.UUID)
	require.Equal(t, "root", vdi.NameLabel)
	require.Equal(t, "user", vdi.Type)
	require.EqualValues(t, 10737418240, vdi.VirtualSize)
	require.EqualValues(t, 2147483648, vdi.PhysicalUtilisation)
	require.Equal(t, "2b3c4d5e-0000-4000-8000-000000000002", vdi.Location)
	require.Equal(t, map[string]string{"vhd-parent": "9f8e7d6c-0000-4000-8000-000000000009"}, vdi.SMConfig)
	require.Equal(t, xenapi.SRRef("OpaqueRef:sr-1"), vdi.SR)
	require.Equal(t, xenapi.VDIRef("OpaqueRef:vdi-source"), vdi.SnapshotOf)
}

func TestVDIGetVBDs(t *testing.T) {
	rpc := &fakeRPC{result: `["OpaqueRef:vbd-1", "OpaqueRef:vbd-2"]`}

	vbds, err := xenapi.New(rpc).VDI.VBDs(context.Background(), "OpaqueRef:vdi-1")
	require.NoError(t, err)

	require.Equal(t, []xenapi.VBDRef{"OpaqueRef:vbd-1", "OpaqueRef:vbd-2"}, vbds)
	require.Equal(t, "VDI.get_VBDs", rpc.method)
	require.Equal(t, []any{xenapi.VDIRef("OpaqueRef:vdi-1")}, rpc.params)
}
