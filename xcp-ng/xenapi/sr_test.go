package xenapi_test

import (
	"context"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
	"github.com/stretchr/testify/require"
)

func TestSRGetRecord(t *testing.T) {
	rpc := &fakeRPC{result: `{
  "uuid": "3c4d5e6f-0000-4000-8000-000000000003",
  "name_label": "Local storage",
  "type": "ext",
  "sm_config": {"devserial": "scsi-1"},
  "unknown_field": "ignored"
}`}

	sr, err := xenapi.New(rpc).SR.GetRecord(context.Background(), "OpaqueRef:sr-1")
	require.NoError(t, err)

	require.Equal(t, "SR.get_record", rpc.method)
	require.Equal(t, []any{xenapi.SRRef("OpaqueRef:sr-1")}, rpc.params)
	require.Equal(t, "3c4d5e6f-0000-4000-8000-000000000003", sr.UUID)
	require.Equal(t, "Local storage", sr.NameLabel)
	require.Equal(t, "ext", sr.Type)
	require.Equal(t, map[string]string{"devserial": "scsi-1"}, sr.SMConfig)
}

func TestSRFreeSpace(t *testing.T) {
	api := xenapi.New(rpcFunc(func(method string, params []any) string {
		require.Equal(t, []any{xenapi.SRRef("OpaqueRef:sr-1")}, params)
		if method == "SR.get_physical_size" {
			return `"1000"`
		}
		require.Equal(t, "SR.get_physical_utilisation", method)
		return `300`
	}))

	free, err := api.SR.FreeSpace(context.Background(), "OpaqueRef:sr-1")
	require.NoError(t, err)

	require.EqualValues(t, 700, free)
}
