package xenapi_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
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
  "qos_algorithm_type": "ionice",
  "qos_algorithm_params": {"class": "5"},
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
	require.Equal(t, "ionice", vbd.QoSAlgorithmType)
	require.Equal(t, map[string]string{"class": "5"}, vbd.QoSAlgorithmParams)
}

func TestVBDCreate(t *testing.T) {
	rpc := &fakeRPC{result: `"OpaqueRef:vbd-1"`}

	ref, err := xenapi.New(rpc).VBD.Create(context.Background(), xenapi.VBDRecord{
		VM: "OpaqueRef:vm-1", VDI: "OpaqueRef:vdi-1", Type: xenapi.VBDTypeDisk,
		Userdevice: "1", Bootable: true, Mode: "RW", Unpluggable: true,
	})
	require.NoError(t, err)

	require.Equal(t, xenapi.VBDRef("OpaqueRef:vbd-1"), ref)
	require.Equal(t, "VBD.create", rpc.method)
	require.Len(t, rpc.params, 1)
	got, err := json.Marshal(rpc.params[0])
	require.NoError(t, err)
	require.JSONEq(t, `{
  "VM": "OpaqueRef:vm-1",
  "VDI": "OpaqueRef:vdi-1",
  "userdevice": "1",
  "bootable": true,
  "mode": "RW",
  "type": "Disk",
  "unpluggable": true,
  "empty": false,
  "other_config": {},
  "qos_algorithm_type": "",
  "qos_algorithm_params": {}
}`, string(got))
}

func TestVBDCreateKeepsTheIOPriority(t *testing.T) {
	rpc := &fakeRPC{result: `"OpaqueRef:vbd-1"`}

	_, err := xenapi.New(rpc).VBD.Create(context.Background(), xenapi.VBDRecord{
		QoSAlgorithmType: "ionice", QoSAlgorithmParams: map[string]string{"class": "5"},
	})
	require.NoError(t, err)

	record := rpc.params[0].(map[string]any)
	require.Equal(t, "ionice", record["qos_algorithm_type"])
	require.Equal(t, map[string]string{"class": "5"}, record["qos_algorithm_params"])
}

func TestVBDDestroy(t *testing.T) {
	rpc := &fakeRPC{result: `""`}

	require.NoError(t, xenapi.New(rpc).VBD.Destroy(context.Background(), "OpaqueRef:vbd-1"))

	require.Equal(t, "VBD.destroy", rpc.method)
	require.Equal(t, []any{xenapi.VBDRef("OpaqueRef:vbd-1")}, rpc.params)
}
