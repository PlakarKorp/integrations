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
  "virtual_size": "10737418240",
  "unknown_field": "ignored"
}`}

	vdi, err := xenapi.New(rpc).VDI.GetRecord(context.Background(), "OpaqueRef:vdi-1")
	require.NoError(t, err)

	require.Equal(t, "VDI.get_record", rpc.method)
	require.Equal(t, []any{xenapi.VDIRef("OpaqueRef:vdi-1")}, rpc.params)
	require.Equal(t, "2b3c4d5e-0000-4000-8000-000000000002", vdi.UUID)
	require.EqualValues(t, 10737418240, vdi.VirtualSize)
}
