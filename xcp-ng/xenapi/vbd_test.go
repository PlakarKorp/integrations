package xenapi_test

import (
	"context"
	"testing"

	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/xenapi"
	"github.com/stretchr/testify/require"
)

func TestVBDGetRecord(t *testing.T) {
	rpc := &fakeRPC{result: `{
  "uuid": "1a2b3c4d-0000-4000-8000-000000000001",
  "VM": "OpaqueRef:vm-1",
  "VDI": "OpaqueRef:vdi-1",
  "type": "Disk",
  "userdevice": "1",
  "bootable": true,
  "mode": "RW",
  "unpluggable": true,
  "other_config": {"owner": "true"},
  "unknown_field": "ignored"
}`}

	vbd, err := xenapi.New(rpc).VBD.GetRecord(context.Background(), "OpaqueRef:vbd-1")
	require.NoError(t, err)

	require.Equal(t, "VBD.get_record", rpc.method)
	require.Equal(t, []any{xenapi.VBDRef("OpaqueRef:vbd-1")}, rpc.params)
	require.Equal(t, "1a2b3c4d-0000-4000-8000-000000000001", vbd.UUID)
	require.Equal(t, xenapi.VMRef("OpaqueRef:vm-1"), vbd.VM)
	require.Equal(t, xenapi.VDIRef("OpaqueRef:vdi-1"), vbd.VDI)
	require.Equal(t, xenapi.VBDTypeDisk, vbd.Type)
	require.Equal(t, "1", vbd.Userdevice)
	require.True(t, vbd.Bootable)
	require.Equal(t, "RW", vbd.Mode)
	require.True(t, vbd.Unpluggable)
	require.Equal(t, map[string]string{"owner": "true"}, vbd.OtherConfig)
}
