package xenapi_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
	"github.com/stretchr/testify/require"
)

// rpcFunc answers calls that depend on one another.
type rpcFunc func(method string, params []any) string

func (f rpcFunc) Call(_ context.Context, method string, out any, params ...any) error {
	return json.Unmarshal([]byte(f(method, params)), out)
}

func TestPoolGet(t *testing.T) {
	api := xenapi.New(rpcFunc(func(method string, params []any) string {
		if method == "pool.get_all" {
			return `["OpaqueRef:pool-1"]`
		}
		require.Equal(t, "pool.get_record", method)
		require.Equal(t, []any{xenapi.PoolRef("OpaqueRef:pool-1")}, params)
		return `{"uuid": "pool-uuid", "master": "OpaqueRef:host-1", "default_SR": "OpaqueRef:sr-1"}`
	}))

	pool, err := api.Pool.Get(context.Background())
	require.NoError(t, err)

	require.Equal(t, xenapi.PoolRecord{UUID: "pool-uuid", Master: "OpaqueRef:host-1", DefaultSR: "OpaqueRef:sr-1"}, pool)
}

func TestPoolGetFailsWithoutPool(t *testing.T) {
	_, err := xenapi.New(&fakeRPC{result: `[]`}).Pool.Get(context.Background())

	require.ErrorContains(t, err, "no pool")
}

func TestHostGetRecord(t *testing.T) {
	rpc := &fakeRPC{result: `{"uuid": "host-uuid", "address": "10.0.0.2", "hostname": "ignored"}`}

	host, err := xenapi.New(rpc).Host.GetRecord(context.Background(), "OpaqueRef:host-1")
	require.NoError(t, err)

	require.Equal(t, "host.get_record", rpc.method)
	require.Equal(t, xenapi.HostRecord{UUID: "host-uuid", Address: "10.0.0.2"}, host)
}

func TestPBDGetRecord(t *testing.T) {
	rpc := &fakeRPC{result: `{"uuid": "pbd-uuid", "host": "OpaqueRef:host-1", "SR": "OpaqueRef:sr-1", "currently_attached": true}`}

	pbd, err := xenapi.New(rpc).PBD.GetRecord(context.Background(), "OpaqueRef:pbd-1")
	require.NoError(t, err)

	require.Equal(t, "PBD.get_record", rpc.method)
	require.Equal(t, xenapi.PBDRecord{UUID: "pbd-uuid", Host: "OpaqueRef:host-1", SR: "OpaqueRef:sr-1", CurrentlyAttached: true}, pbd)
}

func TestSRPBDs(t *testing.T) {
	rpc := &fakeRPC{result: `["OpaqueRef:pbd-1", "OpaqueRef:pbd-2"]`}

	refs, err := xenapi.New(rpc).SR.PBDs(context.Background(), "OpaqueRef:sr-1")
	require.NoError(t, err)

	require.Equal(t, "SR.get_PBDs", rpc.method)
	require.Equal(t, []any{xenapi.SRRef("OpaqueRef:sr-1")}, rpc.params)
	require.Equal(t, []xenapi.PBDRef{"OpaqueRef:pbd-1", "OpaqueRef:pbd-2"}, refs)
}
