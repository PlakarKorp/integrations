package instance_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/PlakarKorp/integrations/xcp-ng/instance"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/require"
)

// boot makes the VM run.
func boot(sim *simulator.Simulator, vm simulator.VMObjects) {
	record := sim.Record(vm.Ref)
	for _, field := range []string{"VBDs", "VIFs"} {
		for _, ref := range record[field].([]any) {
			sim.Update(ref.(string), map[string]any{"currently_attached": true})
		}
	}
	sim.Update(vm.Ref, map[string]any{"power_state": "Running"})
}

// runningVM is liveVM, with the VM running.
func runningVM(t *testing.T) (*simulator.Simulator, simulator.VMObjects, map[string]string) {
	t.Helper()
	sim, vm, files := liveVM(t)
	boot(sim, vm)
	return sim, vm, files
}

// deaf makes the guest ignore shutdowns until the test is over.
func deaf(t *testing.T, sim *simulator.Simulator) {
	t.Helper()
	instance.SetShutdownTimeout(t, 50*time.Millisecond)
	over := make(chan struct{})
	t.Cleanup(func() { close(over) })
	sim.Intercept("VM.clean_shutdown", func([]any, simulator.Handler) (any, error) {
		<-over
		return nil, simulator.Error{"TASK_CANCELLED"}
	})
}

func powerState(sim *simulator.Simulator, vm simulator.VMObjects) any {
	return sim.Record(vm.Ref)["power_state"]
}

func TestInPlaceShutsDownOnceTheDisksAreWritten(t *testing.T) {
	sim, vm, files := runningVM(t)
	uploads := 0
	sim.InterceptHTTP("import_raw_vdi", func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		uploads++
		require.Equal(t, "Running", powerState(sim, vm))
		next.ServeHTTP(w, r)
	})
	sim.Intercept("VM.clean_shutdown", func(params []any, next simulator.Handler) (any, error) {
		blocked := sim.Record(vm.Ref)["blocked_operations"]
		if uploads != 2 || len(blocked.(map[string]any)) != 2 {
			t.Errorf("shutdown after %d uploads, with %v blocked", uploads, blocked)
		}
		return next(params)
	})

	require.NoError(t, restoreTo(context.Background(), t, sim, vm.UUID, files, map[string]string{"shutdown_vm": "true"}))

	require.Equal(t, backedUp, contents(sim, vm))
	require.Equal(t, "Halted", powerState(sim, vm))
	require.Empty(t, sim.CallsTo("VM.hard_shutdown"))
	requireReleased(t, sim, vm)
	for _, ref := range sim.Record(vm.Ref)["VBDs"].([]any) {
		require.Equal(t, false, sim.Record(ref.(string))["currently_attached"])
	}
}

func TestInPlaceStartsTheVM(t *testing.T) {
	for name, edit := range map[string]map[string]string{
		"halted":  {"start_vm": "true"},
		"running": {"start_vm": "true", "shutdown_vm": "true", "delete_orphan_disks": "true"},
	} {
		t.Run(name, func(t *testing.T) {
			sim, vm, files := liveVM(t)
			if name == "running" {
				boot(sim, vm)
			}

			require.NoError(t, restoreTo(context.Background(), t, sim, vm.UUID, files, edit))

			require.Equal(t, backedUp, contents(sim, vm))
			require.Equal(t, "Running", powerState(sim, vm))
			requireReleased(t, sim, vm)
		})
	}
}

func TestInPlaceRefusesPowerProblemsFirst(t *testing.T) {
	blocked := map[string]any{"blocked_operations": map[string]string{"start": "ask ops"}}
	for name, tc := range map[string]struct {
		update  map[string]any
		edit    map[string]string
		wantErr string
	}{
		"not allowed to shut down":  {nil, nil, "the vm is running, shut it down first, or set shutdown_vm=true"},
		"paused":                    {map[string]any{"power_state": "Paused"}, map[string]string{"shutdown_vm": "true"}, "the vm is paused"},
		"could not start again":     {blocked, map[string]string{"shutdown_vm": "true"}, "ask ops"},
		"could not start, start_vm": {map[string]any{"power_state": "Halted", "blocked_operations": blocked["blocked_operations"]}, map[string]string{"start_vm": "true"}, "ask ops"},
	} {
		t.Run(name, func(t *testing.T) {
			sim, vm, files := runningVM(t)
			sim.Update(vm.Ref, tc.update)
			before := sim.Record(vm.Ref)

			err := restoreTo(context.Background(), t, sim, vm.UUID, files, tc.edit)

			require.ErrorContains(t, err, tc.wantErr)
			require.Empty(t, sim.CallsTo("VDI.create"))
			require.Equal(t, before, sim.Record(vm.Ref))
		})
	}
}

func TestInPlaceWhenTheGuestDoesNotShutDown(t *testing.T) {
	for name, tc := range map[string]struct {
		setup   func(*testing.T, *simulator.Simulator)
		wantErr string
	}{
		"cannot be asked": {func(_ *testing.T, sim *simulator.Simulator) {
			sim.Fail("VM.clean_shutdown", simulator.Always, "VM_LACKS_FEATURE", "vm")
		}, "VM_LACKS_FEATURE"},
		"takes too long": {deaf, "not halted after 50ms"},
	} {
		t.Run(name, func(t *testing.T) {
			sim, vm, files := runningVM(t)
			tc.setup(t, sim)

			err := restoreTo(context.Background(), t, sim, vm.UUID, files, map[string]string{"shutdown_vm": "true"})

			require.ErrorContains(t, err, tc.wantErr)
			require.Empty(t, sim.CallsTo("VM.hard_shutdown"))
			require.Equal(t, "Running", powerState(sim, vm))
			requireUntouched(t, sim, vm)
		})
		t.Run(name+", forced", func(t *testing.T) {
			sim, vm, files := runningVM(t)
			tc.setup(t, sim)

			require.NoError(t, restoreTo(context.Background(), t, sim, vm.UUID, files, map[string]string{"shutdown_vm": "true", "force_shutdown": "true"}))

			require.Equal(t, backedUp, contents(sim, vm))
			require.Equal(t, "Halted", powerState(sim, vm))
			requireReleased(t, sim, vm)
		})
	}
	t.Run("not even when forced", func(t *testing.T) {
		sim, vm, files := runningVM(t)
		sim.Fail("VM.clean_shutdown", simulator.Always, "VM_LACKS_FEATURE", "vm")
		sim.Fail("VM.hard_shutdown", simulator.Always, "INTERNAL_ERROR", "stuck")

		err := restoreTo(context.Background(), t, sim, vm.UUID, files, map[string]string{"shutdown_vm": "true", "force_shutdown": "true"})

		require.ErrorContains(t, err, "stuck")
		require.Equal(t, "Running", powerState(sim, vm))
		requireUntouched(t, sim, vm)
	})
}

func TestInPlaceGoesByThePowerStateNotTheCall(t *testing.T) {
	sim, vm, files := runningVM(t)
	sim.Intercept("VM.clean_shutdown", func(params []any, next simulator.Handler) (any, error) {
		_, _ = next(params)
		return nil, simulator.Error{"INTERNAL_ERROR", "boom"}
	})

	require.NoError(t, restoreTo(context.Background(), t, sim, vm.UUID, files, map[string]string{"shutdown_vm": "true"}))

	require.Equal(t, backedUp, contents(sim, vm))
	require.Equal(t, "Halted", powerState(sim, vm))
}

// The guest is on its way down: giving up would leave the VM halted.
func TestInPlaceGoesOnWaitingAfterAFailedPoll(t *testing.T) {
	sim, vm, files := runningVM(t)
	polled := make(chan struct{})
	sim.Intercept("VM.clean_shutdown", func(params []any, next simulator.Handler) (any, error) {
		<-polled
		time.Sleep(50 * time.Millisecond)
		return next(params)
	})
	var once sync.Once
	sim.Intercept("task.get_record", func(params []any, next simulator.Handler) (any, error) {
		failed := false
		// The tasks of the uploads come first.
		if len(sim.CallsTo("VM.clean_shutdown")) > 0 {
			once.Do(func() { failed = true; close(polled) })
		}
		if failed {
			return nil, simulator.Error{"INTERNAL_ERROR", "boom"}
		}
		return next(params)
	})

	require.NoError(t, restoreTo(context.Background(), t, sim, vm.UUID, files, map[string]string{"shutdown_vm": "true"}))

	require.Equal(t, backedUp, contents(sim, vm))
	require.Equal(t, "Halted", powerState(sim, vm))
}

// A guest that was asked to shut down does, even if XAPI gave up on the task.
func TestInPlaceCancelledDuringTheShutdown(t *testing.T) {
	sim, vm, files := runningVM(t)
	ctx, cancel := context.WithCancel(context.Background())
	halted := make(chan struct{})
	sim.Intercept("VM.clean_shutdown", func(params []any, next simulator.Handler) (any, error) {
		defer close(halted)
		cancel()
		time.Sleep(100 * time.Millisecond)
		return next(params)
	})

	err := restoreTo(ctx, t, sim, vm.UUID, files, map[string]string{"shutdown_vm": "true", "force_shutdown": "true"})

	require.ErrorIs(t, err, context.Canceled)
	<-halted
	require.Empty(t, sim.CallsTo("VM.hard_shutdown"))
	require.Equal(t, "Running", powerState(sim, vm))
	requireUntouched(t, sim, vm)
}

func TestInPlaceKeepsTheOldDisksIfTheVMDoesNotStart(t *testing.T) {
	sim, vm, files := runningVM(t)
	sim.Fail("VM.start", simulator.Always, "HOST_NOT_ENOUGH_FREE_MEMORY")

	err := restoreTo(context.Background(), t, sim, vm.UUID, files, map[string]string{"shutdown_vm": "true", "start_vm": "true", "delete_orphan_disks": "true"})

	require.ErrorContains(t, err, "the vm is restored, but not started")
	require.ErrorContains(t, err, vm.Disks[0].VDI.UUID)
	require.Equal(t, backedUp, contents(sim, vm))
	requireReleased(t, sim, vm)
	for _, d := range vm.Disks {
		require.True(t, sim.Exists(d.VDI.Ref))
	}
}
