package simulator_test

import (
	"maps"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVMCreate(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)
	source := sim.Record(vm.Ref)
	source["name_label"] = "copy"

	ref := result[string](t, sim, "VM.create", session, source)

	got := sim.Record(ref)
	assert.Equal(t, "copy", got["name_label"])
	assert.Equal(t, source["platform"], got["platform"])
	assert.NotEqual(t, source["uuid"], got["uuid"])
	assert.Equal(t, "Halted", got["power_state"])
	assert.Empty(t, got["VBDs"])
	assert.Empty(t, got["VIFs"])
}

func TestVMStart(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{VIFs: []simulator.VIF{{}}, Record: map[string]any{"power_state": "Halted"}})
	session := login(t, sim)

	result[string](t, sim, "VM.start", session, vm.Ref, false, false)

	assert.Equal(t, "Running", sim.Record(vm.Ref)["power_state"])
	assert.Equal(t, true, sim.Record(vm.VIFs[0].Ref)["currently_attached"])

	_, desc := call(t, sim, "VM.start", session, vm.Ref, false, false)
	assert.Equal(t, []string{"VM_BAD_POWER_STATE", vm.Ref, "halted", "running"}, desc)
}

func TestVMSetBIOSStrings(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)

	for name, tc := range map[string]struct {
		strings map[string]string
		err     []string
	}{
		"empty value": {map[string]string{"bios-version": ""}, []string{"INVALID_VALUE", "bios-version", "Value provided is empty"}},
		"unknown key": {map[string]string{"oem-1": "Xen"}, []string{"INVALID_VALUE", "oem-1", "Unknown key"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, desc := call(t, sim, "VM.set_bios_strings", session, vm.Ref, tc.strings)
			assert.Equal(t, tc.err, desc)
		})
	}

	result[string](t, sim, "VM.set_bios_strings", session, vm.Ref, map[string]string{"bios-vendor": "Xen"})
	assert.Equal(t, map[string]any{"bios-vendor": "Xen"}, sim.Record(vm.Ref)["bios_strings"])

	_, desc := call(t, sim, "VM.set_bios_strings", session, vm.Ref, map[string]string{"bios-vendor": "Dell"})
	assert.Equal(t, "VM_BIOS_STRINGS_ALREADY_SET", desc[0])
}

func TestVBDCreate(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Record: map[string]any{"power_state": "Halted"}})
	session := login(t, sim)
	vdi := result[string](t, sim, "VDI.create", session, map[string]any{"SR": sim.LocalSR.Ref, "virtual_size": 4})
	vbd := map[string]any{
		"VM": vm.Ref, "VDI": vdi, "userdevice": "0", "bootable": true, "mode": "RW", "type": "Disk", "empty": false,
		"other_config": map[string]any{}, "qos_algorithm_type": "ionice", "qos_algorithm_params": map[string]any{"class": "7"},
	}

	ref := result[string](t, sim, "VBD.create", session, vbd)
	assert.Equal(t, "ionice", sim.Record(ref)["qos_algorithm_type"])
	assert.Equal(t, map[string]any{"class": "7"}, sim.Record(ref)["qos_algorithm_params"])

	assert.Equal(t, []any{ref}, sim.Record(vm.Ref)["VBDs"])
	assert.Equal(t, []any{ref}, sim.Record(vdi)["VBDs"])
	assert.Equal(t, true, sim.Record(ref)["bootable"])
	assertCreateErrors(t, sim, session, "VBD.create", vbd, "userdevice", "VDI")
}

func TestVIFCreate(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Record: map[string]any{"power_state": "Halted"}})
	session := login(t, sim)
	vif := map[string]any{
		"VM": vm.Ref, "network": sim.Network.Ref, "device": "0", "MAC": "aa:bb:cc:dd:ee:ff", "MTU": 1500,
		"other_config": map[string]any{}, "qos_algorithm_type": "", "qos_algorithm_params": map[string]any{},
	}

	ref := result[string](t, sim, "VIF.create", session, vif)

	assert.Equal(t, []any{ref}, sim.Record(vm.Ref)["VIFs"])
	assert.Equal(t, []any{ref}, sim.Record(sim.Network.Ref)["VIFs"])
	assert.Equal(t, "aa:bb:cc:dd:ee:ff", sim.Record(ref)["MAC"])
	assertCreateErrors(t, sim, session, "VIF.create", vif, "device", "network")
}

// assertCreateErrors calls method again with record, whose slot is taken by
// now, then with an unknown ref and without a required field.
func assertCreateErrors(t *testing.T, sim *simulator.Simulator, session, method string, record map[string]any, slot, refField string) {
	t.Helper()
	_, desc := call(t, sim, method, session, record)
	assert.Equal(t, []string{"DEVICE_ALREADY_EXISTS", "0"}, desc)

	unknown := maps.Clone(record)
	unknown[refField] = "OpaqueRef:nope"
	_, desc = call(t, sim, method, session, unknown)
	assert.Equal(t, []string{"HANDLE_INVALID", refField, "OpaqueRef:nope"}, desc)

	missing := maps.Clone(record)
	delete(missing, slot)
	_, desc = call(t, sim, method, session, missing)
	assert.Equal(t, []string{"INTERNAL_ERROR", `Server_helpers.Dispatcher_FieldNotFound("` + slot + `")`}, desc)
}

func TestNetworkGetByNameLabel(t *testing.T) {
	sim := simulator.New(t)
	a := sim.AddNetwork(simulator.Network{NameLabel: "prod"})
	b := sim.AddNetwork(simulator.Network{NameLabel: "prod"})
	session := login(t, sim)

	require.ElementsMatch(t, []string{a.Ref, b.Ref}, result[[]string](t, sim, "network.get_by_name_label", session, "prod"))
	require.Empty(t, result[[]string](t, sim, "network.get_by_name_label", session, "nope"))
}
