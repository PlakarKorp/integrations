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
