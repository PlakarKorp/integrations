package xenapi_test

import (
	"context"
	"testing"

	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/xenapi"
	"github.com/stretchr/testify/require"
)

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
