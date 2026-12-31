package instance_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/instance"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The disks of the VM hold "new root" and "new data", its backup "old root"
// and "old data".
var backedUp = map[string]string{"0": "old root", "1": "old data"}

// liveVM returns a halted VM with two disks on two SRs, a CD drive and a NIC,
// and a backup of it.
func liveVM(t *testing.T) (*simulator.Simulator, simulator.VMObjects, map[string]string) {
	t.Helper()
	instance.SetRetryDelay(t, 0)
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{
		NameLabel: "web-01",
		Disks: []simulator.Disk{
			{NameLabel: "root", Contents: []byte("new root"), VBDRecord: map[string]any{
				"qos_algorithm_type": "ionice", "qos_algorithm_params": map[string]string{"class": "5"}, "other_config": map[string]string{"owner": "ops"},
			}},
			{NameLabel: "data", Contents: []byte("new data"), SR: sim.AddSR(simulator.SR{NameLabel: "fast"}), VBDRecord: map[string]any{"mode": "RO"}},
		},
		CDs:    []simulator.CD{{}},
		VIFs:   []simulator.VIF{{}},
		Record: map[string]any{"power_state": "Halted"},
	})
	files := backupVM(t, sim, vm)
	files[diskFile], files[dataFile] = backedUp["0"], backedUp["1"]
	return sim, vm, files
}

// contents returns what the disks of the VM hold, by slot.
func contents(sim *simulator.Simulator, vm simulator.VMObjects) map[string]string {
	out := map[string]string{}
	for _, ref := range sim.Record(vm.Ref)["VBDs"].([]any) {
		if vbd := sim.Record(ref.(string)); vbd["type"] == "Disk" {
			out[vbd["userdevice"].(string)] = string(sim.Contents(vbd["VDI"].(string)))
		}
	}
	return out
}

// requireUntouched checks the VM has its own disks, can start, and that
// nothing else is left of the restore.
func requireUntouched(t *testing.T, sim *simulator.Simulator, vm simulator.VMObjects) {
	t.Helper()
	require.Equal(t, map[string]string{"0": "new root", "1": "new data"}, contents(sim, vm))
	for _, d := range vm.Disks {
		require.Len(t, sim.Record(d.VDI.Ref)["VBDs"], 1)
	}
	requireReleased(t, sim, vm)
	require.ElementsMatch(t, vm.VDIRefs(), sim.Refs("VDI"))
}

func requireReleased(t *testing.T, sim *simulator.Simulator, vm simulator.VMObjects) {
	t.Helper()
	record := sim.Record(vm.Ref)
	require.Empty(t, record["blocked_operations"])
	require.NotContains(t, record["other_config"], instance.OldDisksKey)
	require.Empty(t, sim.Refs("task"))
}

func TestInPlace(t *testing.T) {
	sim, vm, files := liveVM(t)
	before := sim.Record(vm.Ref)
	var vbds []map[string]any
	for _, d := range vm.Disks {
		vbds = append(vbds, sim.Record(d.VBD.Ref))
	}

	require.NoError(t, restoreTo(context.Background(), t, sim, vm.UUID, files, nil))

	require.Equal(t, backedUp, contents(sim, vm))
	requireReleased(t, sim, vm)
	after := sim.Record(vm.Ref)
	restored := map[string]map[string]any{}
	for _, ref := range after["VBDs"].([]any) {
		vbd := sim.Record(ref.(string))
		restored[vbd["userdevice"].(string)] = vbd
	}
	require.Contains(t, after["VBDs"], vm.CDs[0].VBD.Ref)
	for i, old := range vbds {
		vbd := restored[old["userdevice"].(string)]
		vdi, oldVDI := sim.Record(vbd["VDI"].(string)), sim.Record(vm.Disks[i].VDI.Ref)
		assert.Equal(t, oldVDI["SR"], vdi["SR"])
		assert.Equal(t, oldVDI["name_label"], vdi["name_label"])
		assert.Empty(t, oldVDI["VBDs"], "the old disk is kept, on no vm")
		for _, field := range []string{"uuid", "VDI"} {
			delete(old, field)
			delete(vbd, field)
		}
		assert.Equal(t, old, vbd)
	}
	delete(before, "VBDs")
	delete(after, "VBDs")
	require.Equal(t, before, after)
}

func TestInPlaceTwice(t *testing.T) {
	sim, vm, files := liveVM(t)

	require.NoError(t, restoreTo(context.Background(), t, sim, vm.UUID, files, nil))
	require.NoError(t, restoreTo(context.Background(), t, sim, vm.UUID, files, nil))

	require.Equal(t, backedUp, contents(sim, vm))
}

func TestInPlaceDeletesTheOldDisks(t *testing.T) {
	sim, vm, files := liveVM(t)

	require.NoError(t, restoreTo(context.Background(), t, sim, vm.UUID, files, map[string]string{"delete_orphan_disks": "true"}))

	require.Equal(t, backedUp, contents(sim, vm))
	for _, d := range vm.Disks {
		require.False(t, sim.Exists(d.VDI.Ref))
	}
}

// XAPI would take the disk off the other VM without an error.
func TestInPlaceKeepsAnOldDiskThatIsInUseAgain(t *testing.T) {
	sim, vm, files := liveVM(t)
	other := sim.AddVM(simulator.VM{Disks: []simulator.Disk{{}}, Record: map[string]any{"power_state": "Halted"}}).Disks[0].VBD.Ref
	sim.Intercept("VM.remove_from_other_config", func(params []any, next simulator.Handler) (any, error) {
		sim.Update(other, map[string]any{"VDI": vm.Disks[0].VDI.Ref})
		sim.Update(vm.Disks[0].VDI.Ref, map[string]any{"VBDs": []string{other}})
		return next(params)
	})

	err := restoreTo(context.Background(), t, sim, vm.UUID, files, map[string]string{"delete_orphan_disks": "true"})

	require.ErrorContains(t, err, "the vm is restored, but")
	require.ErrorContains(t, err, vm.Disks[0].VDI.UUID)
	require.Equal(t, backedUp, contents(sim, vm))
	require.True(t, sim.Exists(vm.Disks[0].VDI.Ref))
	require.True(t, sim.Exists(other))
	require.False(t, sim.Exists(vm.Disks[1].VDI.Ref))
}

func TestInPlaceLeavesABlockOfTheUser(t *testing.T) {
	sim, vm, files := liveVM(t)
	sim.Update(vm.Ref, map[string]any{"blocked_operations": map[string]string{"start": "ask ops"}})

	require.NoError(t, restoreTo(context.Background(), t, sim, vm.UUID, files, nil))

	require.Equal(t, map[string]any{"start": "ask ops"}, sim.Record(vm.Ref)["blocked_operations"])
}

// Whatever stands in the way is reported before a disk is written, all at
// once.
func TestInPlaceChecksFirst(t *testing.T) {
	set := func(fields map[string]any) func(*simulator.Simulator, simulator.VMObjects, map[string]string) {
		return func(sim *simulator.Simulator, vm simulator.VMObjects, _ map[string]string) {
			sim.Update(vm.Ref, fields)
		}
	}
	for name, tc := range map[string]struct {
		setup   func(*simulator.Simulator, simulator.VMObjects, map[string]string)
		wantErr []string
	}{
		"backup of another vm": {func(_ *simulator.Simulator, vm simulator.VMObjects, files map[string]string) {
			files["/.vm-config.json"] = strings.ReplaceAll(files["/.vm-config.json"], vm.UUID, vmUUID)
		}, []string{"the backup is of vm " + vmUUID}},
		"running":  {set(map[string]any{"power_state": "Running"}), []string{"the vm is running"}},
		"template": {set(map[string]any{"is_a_template": true}), []string{"template"}},
		"cut off before": {
			set(map[string]any{"other_config": map[string]string{instance.OldDisksKey: "0=some-uuid"}}),
			[]string{"was cut off", "0=some-uuid"},
		},
		"no disk list": {func(_ *simulator.Simulator, _ simulator.VMObjects, files map[string]string) {
			delete(files, "/.disks.json")
		}, []string{"/.disks.json", "restore it to a new vm"}},
		"other slots, and running": {func(sim *simulator.Simulator, vm simulator.VMObjects, files map[string]string) {
			files["/.disks.json"] = `["0","7"]`
			sim.Update(vm.Ref, map[string]any{"power_state": "Paused"})
		}, []string{"disk 7 is in the backup, but not on the vm", "disk 1 is on the vm, but not in the backup", "paused"}},
		"shared disk": {func(sim *simulator.Simulator, vm simulator.VMObjects, _ map[string]string) {
			vbd := sim.Record(vm.Disks[1].VDI.Ref)["VBDs"].([]any)[0]
			sim.Update(vm.Disks[1].VDI.Ref, map[string]any{"VBDs": []any{vbd, "OpaqueRef:other"}})
		}, []string{"disk 1", "attached to another vm"}},
		"no vm config": {func(_ *simulator.Simulator, _ simulator.VMObjects, files map[string]string) {
			delete(files, "/.vm-config.json")
		}, []string{"/.vm-config.json"}},
	} {
		t.Run(name, func(t *testing.T) {
			sim, vm, files := liveVM(t)
			tc.setup(sim, vm, files)
			before, vdis := sim.Record(vm.Ref), sim.Refs("VDI")

			err := restoreTo(context.Background(), t, sim, vm.UUID, files, nil)

			for _, want := range tc.wantErr {
				require.ErrorContains(t, err, want)
			}
			require.Empty(t, sim.CallsTo("VDI.create"))
			require.Equal(t, before, sim.Record(vm.Ref))
			require.Equal(t, vdis, sim.Refs("VDI"))
		})
	}
}

func TestInPlaceFailsBeforeTheSwap(t *testing.T) {
	for name, tc := range map[string]struct {
		setup   func(*simulator.Simulator, simulator.VMObjects, map[string]string)
		wantErr string
	}{
		"disk cut short": {func(_ *simulator.Simulator, _ simulator.VMObjects, files map[string]string) {
			files[dataFile] = "old"
		}, dataFile},
		"disk missing": {func(_ *simulator.Simulator, _ simulator.VMObjects, files map[string]string) {
			maps.DeleteFunc(files, func(name, _ string) bool { return strings.HasPrefix(name, "/block-storage/disk-1/") })
		}, "disks 1 of the vm are not in the backup"},
		"started meanwhile": {func(sim *simulator.Simulator, vm simulator.VMObjects, _ map[string]string) {
			duringUpload(sim, func() { sim.Update(vm.Ref, map[string]any{"power_state": "Running"}) })
		}, "the vm is running"},
		"another restore meanwhile": {func(sim *simulator.Simulator, _ simulator.VMObjects, _ map[string]string) {
			sim.Fail("VM.add_to_other_config", 1, "MAP_DUPLICATE_KEY")
		}, "another restore"},
	} {
		t.Run(name, func(t *testing.T) {
			sim, vm, files := liveVM(t)
			tc.setup(sim, vm, files)

			err := restoreTo(context.Background(), t, sim, vm.UUID, files, nil)

			require.ErrorContains(t, err, tc.wantErr)
			require.Empty(t, sim.CallsTo("VBD.destroy"))
			requireUntouched(t, sim, vm)
		})
	}
}

// duringUpload calls fn once, while the first disk is uploaded.
func duringUpload(sim *simulator.Simulator, fn func()) {
	var once sync.Once
	sim.InterceptHTTP("import_raw_vdi", func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		once.Do(fn)
		next.ServeHTTP(w, r)
	})
}

func TestInPlaceNoticesOtherDisks(t *testing.T) {
	sim, vm, files := liveVM(t)
	duringUpload(sim, func() {
		record := sim.Record(vm.Ref)
		sim.Update(vm.Ref, map[string]any{"VBDs": record["VBDs"].([]any)[1:]})
	})

	err := restoreTo(context.Background(), t, sim, vm.UUID, files, nil)

	require.ErrorContains(t, err, "changed during the restore")
	require.Empty(t, sim.CallsTo("VBD.destroy"))
	requireReleased(t, sim, vm)
	require.ElementsMatch(t, vm.VDIRefs(), sim.Refs("VDI"))
}

// swapCalls are the calls a restore makes from the start of the swap on.
var swapCalls = []string{
	"VM.get_record", "VBD.get_record", "VDI.get_record", "VDI.get_VBDs", "VBD.destroy", "VBD.create", "VDI.destroy",
	"VM.add_to_other_config", "VM.remove_from_other_config", "VM.add_to_blocked_operations", "VM.remove_from_blocked_operations",
	"VM.clean_shutdown", "VM.start", "task.get_record",
}

// Whichever call fails, and whether or not it did its work, the VM has all of
// its old disks or all of the new ones, and runs again unless it is restored.
func TestInPlaceNeverMixesDisks(t *testing.T) {
	for _, state := range []string{"halted", "running"} {
		for _, done := range []bool{false, true} {
			failed := true
			for n := 0; failed; n++ {
				t.Run(fmt.Sprintf("%s, call %d, done %t", state, n, done), func(t *testing.T) {
					sim, vm, files := liveVM(t)
					if state == "running" {
						boot(sim, vm)
					}
					var mu sync.Mutex
					swapping, seen := false, 0
					var method string
					for _, name := range swapCalls {
						sim.Intercept(name, func(params []any, next simulator.Handler) (any, error) {
							mu.Lock()
							swapping = swapping || name == "VM.add_to_other_config"
							fail := swapping && seen == n
							if swapping {
								seen++
							}
							if fail {
								method = name
							}
							mu.Unlock()
							if !fail {
								return next(params)
							}
							if done {
								_, _ = next(params)
							}
							return nil, errors.New("boom")
						})
					}

					err := restoreTo(context.Background(), t, sim, vm.UUID, files, map[string]string{"shutdown_vm": "true"})

					failed = method != ""
					if err != nil {
						require.ErrorContains(t, err, "boom", method)
						requireUntouched(t, sim, vm)
						require.Equal(t, state, strings.ToLower(sim.Record(vm.Ref)["power_state"].(string)), method)
						return
					}
					require.Equal(t, backedUp, contents(sim, vm), method)
					require.Equal(t, "Halted", sim.Record(vm.Ref)["power_state"], method)
					requireReleased(t, sim, vm)
				})
			}
		}
	}
}

func TestInPlaceThatCannotRollBack(t *testing.T) {
	sim, vm, files := liveVM(t)
	created := 0
	sim.Intercept("VBD.create", func(params []any, next simulator.Handler) (any, error) {
		if created++; created > 1 {
			// From the second disk on.
			assert.Contains(t, sim.Record(vm.Ref)["blocked_operations"], "start")
			return nil, simulator.Error{"SR_BACKEND_FAILURE", "boom"}
		}
		return next(params)
	})

	err := restoreTo(context.Background(), t, sim, vm.UUID, files, nil)

	old := fmt.Sprintf("0=%s,1=%s", vm.Disks[0].VDI.UUID, vm.Disks[1].VDI.UUID)
	require.ErrorContains(t, err, "put the old disks back by hand")
	require.ErrorContains(t, err, old)
	record := sim.Record(vm.Ref)
	require.Equal(t, old, record["other_config"].(map[string]any)[instance.OldDisksKey])
	require.Contains(t, record["blocked_operations"], "start")
	require.Contains(t, record["blocked_operations"], "start_on")
	require.Len(t, sim.Refs("VDI"), 5, "the old disks, the new ones and the iso")
}

func TestInPlaceCancelled(t *testing.T) {
	t.Run("during the transfer", func(t *testing.T) {
		sim, vm, files := liveVM(t)
		ctx, cancel := context.WithCancel(context.Background())
		duringUpload(sim, cancel)

		require.ErrorIs(t, restoreTo(ctx, t, sim, vm.UUID, files, nil), context.Canceled)

		requireUntouched(t, sim, vm)
	})
	t.Run("during the swap", func(t *testing.T) {
		sim, vm, files := liveVM(t)
		ctx, cancel := context.WithCancel(context.Background())
		sim.Intercept("VBD.destroy", func(params []any, next simulator.Handler) (any, error) {
			cancel()
			return next(params)
		})

		require.NoError(t, restoreTo(ctx, t, sim, vm.UUID, files, nil))

		require.Equal(t, backedUp, contents(sim, vm))
		requireReleased(t, sim, vm)
	})
}
