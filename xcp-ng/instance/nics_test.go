package instance_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImportBacksUpNICs(t *testing.T) {
	sim := simulator.New(t)
	prod := sim.AddNetwork(simulator.Network{NameLabel: "prod", VLAN: 20, Record: map[string]any{"MTU": 9000}})
	private := sim.AddNetwork(simulator.Network{NameLabel: "private", Internal: true})
	vm := sim.AddVM(simulator.VM{
		Disks: []simulator.Disk{{Contents: []byte(diskContents)}},
		VIFs: []simulator.VIF{
			{Device: "1", Network: private.Object},
			{Device: "0", MAC: "aa:bb:cc:dd:ee:ff", Network: prod.Object, Record: map[string]any{"locking_mode": "locked"}},
		},
	})
	imp := newImporter(t, sim, vm.UUID)

	got, err := runImport(imp)
	require.NoError(t, err)
	require.NoError(t, imp.Close(context.Background()))

	var nics []struct {
		VIF     map[string]any `json:"vif"`
		Network map[string]any `json:"network"`
		PIF     map[string]any `json:"pif"`
	}
	require.NoError(t, json.Unmarshal([]byte(got["/.nics.json"]), &nics))
	require.Len(t, nics, 2)

	// By device, the source VM's MAC, and every field XAPI sent.
	assert.Equal(t, "0", nics[0].VIF["device"])
	assert.Equal(t, "aa:bb:cc:dd:ee:ff", nics[0].VIF["MAC"])
	assert.EqualValues(t, 9000, nics[0].VIF["MTU"])
	assert.Equal(t, "locked", nics[0].VIF["locking_mode"])
	assert.Equal(t, prod.UUID, nics[0].Network["uuid"])
	assert.Equal(t, "prod", nics[0].Network["name_label"])
	assert.Equal(t, prod.PIF.UUID, nics[0].PIF["uuid"])
	assert.EqualValues(t, 20, nics[0].PIF["VLAN"])

	assert.Equal(t, "1", nics[1].VIF["device"])
	assert.Equal(t, private.UUID, nics[1].Network["uuid"])
	assert.Nil(t, nics[1].PIF)
}

func TestImportBacksUpNoNICs(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	imp := newImporter(t, sim, vm.UUID)

	got, err := runImport(imp)
	require.NoError(t, err)
	require.NoError(t, imp.Close(context.Background()))

	assert.JSONEq(t, "[]", got["/.nics.json"])
}

func TestImportFailsWhenNICCannotBeRead(t *testing.T) {
	for _, method := range []string{"VIF.get_record", "network.get_record", "PIF.get_record"} {
		t.Run(method, func(t *testing.T) {
			sim := simulator.New(t)
			vm := sim.AddVM(simulator.VM{Disks: []simulator.Disk{{Contents: []byte(diskContents)}}, VIFs: []simulator.VIF{{}}})
			sim.Fail(method, simulator.Always, "HANDLE_INVALID", "x", "OpaqueRef:gone")
			imp := newImporter(t, sim, vm.UUID)

			got, err := runImport(imp)

			require.ErrorContains(t, err, "HANDLE_INVALID")
			assert.Empty(t, got)
			assert.Empty(t, sim.CallsTo("export_raw_vdi"))
			require.NoError(t, imp.Close(context.Background()))
			assert.Empty(t, sim.SnapshotsOf(vm.Ref))
		})
	}
}
