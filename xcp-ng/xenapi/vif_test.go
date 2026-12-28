package xenapi_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
	"github.com/stretchr/testify/require"
)

// Trimmed from real get_record answers.
const (
	vifRecordJSON = `{
  "uuid": "2b8e1c0a-0000-4000-8000-000000000001",
  "device": "1",
  "MAC": "aa:bb:cc:dd:ee:ff",
  "MTU": 9000,
  "network": "OpaqueRef:net-1",
  "other_config": {"ethtool-tx": "off"},
  "locking_mode": "network_default",
  "ipv4_allowed": ["10.0.0.5"]
}`
	networkRecordJSON = `{
  "uuid": "3c9f2d1b-0000-4000-8000-000000000002",
  "name_label": "VLAN 20 - prod",
  "bridge": "xapi3",
  "MTU": 1500,
  "PIFs": ["OpaqueRef:pif-1", "OpaqueRef:pif-2"],
  "other_config": {"automatic": "false"},
  "purpose": []
}`
	pifRecordJSON = `{
  "uuid": "4d0a3e2c-0000-4000-8000-000000000003",
  "device": "eth1",
  "VLAN": 20,
  "network": "OpaqueRef:net-1",
  "host": "OpaqueRef:host-1"
}`
)

func TestVIFGetRecord(t *testing.T) {
	rpc := &fakeRPC{result: vifRecordJSON}

	vif, err := xenapi.New(rpc).VIF.GetRecord(context.Background(), "OpaqueRef:vif-1")
	require.NoError(t, err)

	require.Equal(t, "VIF.get_record", rpc.method)
	require.Equal(t, []any{xenapi.VIFRef("OpaqueRef:vif-1")}, rpc.params)
	require.Equal(t, "2b8e1c0a-0000-4000-8000-000000000001", vif.UUID)
	require.Equal(t, "1", vif.Device)
	require.Equal(t, "aa:bb:cc:dd:ee:ff", vif.MAC)
	require.Equal(t, xapi.Int64(9000), vif.MTU)
	require.Equal(t, xenapi.NetworkRef("OpaqueRef:net-1"), vif.Network)
	require.Equal(t, map[string]string{"ethtool-tx": "off"}, vif.OtherConfig)
	require.JSONEq(t, vifRecordJSON, string(vif.Raw))
}

func TestVIFGetAllRecords(t *testing.T) {
	rpc := &fakeRPC{result: `{"OpaqueRef:vif-1": {"MAC": "aa:bb:cc:dd:ee:ff", "currently_attached": true}}`}

	vifs, err := xenapi.New(rpc).VIF.GetAllRecords(context.Background())
	require.NoError(t, err)

	require.Equal(t, "VIF.get_all_records", rpc.method)
	require.Empty(t, rpc.params)
	require.Len(t, vifs, 1)
	require.Equal(t, "aa:bb:cc:dd:ee:ff", vifs["OpaqueRef:vif-1"].MAC)
	require.True(t, vifs["OpaqueRef:vif-1"].CurrentlyAttached)
}

func TestNetworkGetRecord(t *testing.T) {
	rpc := &fakeRPC{result: networkRecordJSON}

	network, err := xenapi.New(rpc).Network.GetRecord(context.Background(), "OpaqueRef:net-1")
	require.NoError(t, err)

	require.Equal(t, "network.get_record", rpc.method)
	require.Equal(t, []any{xenapi.NetworkRef("OpaqueRef:net-1")}, rpc.params)
	require.Equal(t, "3c9f2d1b-0000-4000-8000-000000000002", network.UUID)
	require.Equal(t, "VLAN 20 - prod", network.NameLabel)
	require.Equal(t, "xapi3", network.Bridge)
	require.Equal(t, xapi.Int64(1500), network.MTU)
	require.Equal(t, []xenapi.PIFRef{"OpaqueRef:pif-1", "OpaqueRef:pif-2"}, network.PIFs)
	require.Equal(t, map[string]string{"automatic": "false"}, network.OtherConfig)
	require.JSONEq(t, networkRecordJSON, string(network.Raw))
}

func TestPIFGetRecord(t *testing.T) {
	rpc := &fakeRPC{result: pifRecordJSON}

	pif, err := xenapi.New(rpc).PIF.GetRecord(context.Background(), "OpaqueRef:pif-1")
	require.NoError(t, err)

	require.Equal(t, "PIF.get_record", rpc.method)
	require.Equal(t, []any{xenapi.PIFRef("OpaqueRef:pif-1")}, rpc.params)
	require.Equal(t, "4d0a3e2c-0000-4000-8000-000000000003", pif.UUID)
	require.Equal(t, "eth1", pif.Device)
	require.Equal(t, xapi.Int64(20), pif.VLAN)
	require.Equal(t, xenapi.NetworkRef("OpaqueRef:net-1"), pif.Network)
	require.JSONEq(t, pifRecordJSON, string(pif.Raw))
}

// A decoded record encodes back to what XAPI sent, fields we do not decode
// included.
func TestRecordsEncodeAsReceived(t *testing.T) {
	for name, tc := range map[string]struct {
		raw    string
		record any
	}{
		"VIF":     {vifRecordJSON, &xenapi.VIFRecord{}},
		"network": {networkRecordJSON, &xenapi.NetworkRecord{}},
		"PIF":     {pifRecordJSON, &xenapi.PIFRecord{}},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, json.Unmarshal([]byte(tc.raw), tc.record))

			got, err := json.Marshal(tc.record)
			require.NoError(t, err)
			require.JSONEq(t, tc.raw, string(got))
		})
	}
}

func TestRecordsBuiltByHandEncodeTheirFields(t *testing.T) {
	got, err := json.Marshal(xenapi.PIFRecord{UUID: "u", Device: "eth0", VLAN: xenapi.NoVLAN, Network: "OpaqueRef:net-1"})
	require.NoError(t, err)

	require.JSONEq(t, `{"uuid": "u", "device": "eth0", "VLAN": -1, "network": "OpaqueRef:net-1"}`, string(got))
}

func TestVIFCreate(t *testing.T) {
	var vif xenapi.VIFRecord
	require.NoError(t, json.Unmarshal([]byte(vifRecordJSON), &vif))
	rpc := &fakeRPC{result: `"OpaqueRef:vif-2"`}

	ref, err := xenapi.New(rpc).VIF.Create(context.Background(), "OpaqueRef:vm-2", "OpaqueRef:net-2", vif)
	require.NoError(t, err)

	require.Equal(t, xenapi.VIFRef("OpaqueRef:vif-2"), ref)
	require.Equal(t, "VIF.create", rpc.method)
	require.Len(t, rpc.params, 1)
	got, err := json.Marshal(rpc.params[0])
	require.NoError(t, err)
	// Fields we do not decode are kept.
	require.JSONEq(t, `{
  "uuid": "2b8e1c0a-0000-4000-8000-000000000001",
  "device": "1",
  "MAC": "aa:bb:cc:dd:ee:ff",
  "MTU": 9000,
  "VM": "OpaqueRef:vm-2",
  "network": "OpaqueRef:net-2",
  "other_config": {"ethtool-tx": "off"},
  "locking_mode": "network_default",
  "ipv4_allowed": ["10.0.0.5"]
}`, string(got))
}

func TestVIFCreateFromAnEmptyRecord(t *testing.T) {
	var vif xenapi.VIFRecord
	require.NoError(t, json.Unmarshal([]byte("null"), &vif))
	rpc := &fakeRPC{}

	_, err := xenapi.New(rpc).VIF.Create(context.Background(), "OpaqueRef:vm-2", "OpaqueRef:net-2", vif)

	require.ErrorContains(t, err, "empty vif")
	require.Empty(t, rpc.method)
}

func TestVIFCreateChanged(t *testing.T) {
	var vif xenapi.VIFRecord
	require.NoError(t, json.Unmarshal([]byte(vifRecordJSON), &vif))
	vif.MAC, vif.LockingMode = "", xenapi.LockingModeDisabled
	rpc := &fakeRPC{result: `"OpaqueRef:vif-2"`}

	_, err := xenapi.New(rpc).VIF.Create(context.Background(), "OpaqueRef:vm-2", "OpaqueRef:net-2", vif)
	require.NoError(t, err)

	record := rpc.params[0].(map[string]any)
	require.Contains(t, record, "MAC")
	require.Empty(t, record["MAC"])
	require.Equal(t, "disabled", record["locking_mode"])
}

func TestNetworkGetByNameLabel(t *testing.T) {
	rpc := &fakeRPC{result: `["OpaqueRef:net-1", "OpaqueRef:net-2"]`}

	refs, err := xenapi.New(rpc).Network.GetByNameLabel(context.Background(), "prod")
	require.NoError(t, err)

	require.Equal(t, "network.get_by_name_label", rpc.method)
	require.Equal(t, []any{"prod"}, rpc.params)
	require.Equal(t, []xenapi.NetworkRef{"OpaqueRef:net-1", "OpaqueRef:net-2"}, refs)
}
