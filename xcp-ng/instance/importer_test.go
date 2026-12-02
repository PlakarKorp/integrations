package instance_test

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/xcp-ng/instance"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func params(sim *simulator.Simulator, vmUUID, password string) map[string]string {
	return map[string]string{
		"location":      "xcp-ng-instance://" + vmUUID,
		"xapi_url":      sim.URL,
		"xapi_username": simulator.User,
		"xapi_password": password,
		"insecure":      "true",
	}
}

// diskContents is what the VM's disk holds.
const diskContents = "raw disk contents"

// snapshottableVM adds a running VM with a disk in slot 0, an ISO in a CD
// drive and an empty CD drive.
func snapshottableVM(sim *simulator.Simulator) simulator.VMObjects {
	return sim.AddVM(simulator.VM{
		Disks: []simulator.Disk{{
			NameLabel: "root",
			Contents:  []byte(diskContents),
			Record:    map[string]any{"sm_config": map[string]string{"vhd-parent": "parent-uuid"}},
		}},
		CDs: []simulator.CD{{}, {Empty: true}},
	})
}

func newImporter(t *testing.T, sim *simulator.Simulator, vmUUID string) integration.Importer {
	t.Helper()
	imp, err := instance.NewImporter(context.Background(), &integration.Options{}, "xcp-ng-instance", params(sim, vmUUID, simulator.Password))
	require.NoError(t, err)
	return imp
}

// runImport runs Import and reads every record to the end, as kloset does.
// It returns the contents of the records by path.
func runImport(imp integration.Importer) (map[string]string, error) {
	return runImportWith(imp, func(r *integration.Record) (string, error) {
		data, err := io.ReadAll(r.Reader)
		return string(data), err
	})
}

// runImportWith runs Import and hands every record to consume, then closes
// it. Errors from consume are not returned: kloset records them against the
// file and goes on.
func runImportWith(imp integration.Importer, consume func(*integration.Record) (string, error)) (map[string]string, error) {
	records := make(chan *integration.Record)
	got := map[string]string{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for r := range records {
			if data, err := consume(r); err == nil {
				got[r.Pathname] = data
			}
			_ = r.Close()
		}
	}()
	_, err := imp.Import(context.Background(), records, nil)
	<-done
	return got, err
}

// called returns the methods called, in order.
func called(sim *simulator.Simulator) []string {
	var methods []string
	for _, c := range sim.Calls() {
		methods = append(methods, c.Method)
	}
	return methods
}

// snapshotOf returns the one snapshot of the VM.
func snapshotOf(t *testing.T, sim *simulator.Simulator, vm simulator.VMObjects) string {
	t.Helper()
	snaps := sim.SnapshotsOf(vm.Ref)
	require.Len(t, snaps, 1)
	return snaps[0]
}

func TestNewImporterLogsInAndCloseLogsOut(t *testing.T) {
	ctx := context.Background()
	sim := simulator.New(t)

	imp, err := instance.NewImporter(ctx, &integration.Options{}, "xcp-ng-instance", params(sim, vmUUID, simulator.Password))
	require.NoError(t, err)
	assert.Equal(t, vmUUID, imp.Origin())
	assert.Equal(t, 1, sim.Sessions())
	require.NoError(t, imp.Close(ctx))

	assert.Equal(t, []string{"session.login_with_password", "session.logout"}, called(sim))
	assert.Zero(t, sim.Sessions())
}

func TestNewImporterRejectsBadCredentials(t *testing.T) {
	sim := simulator.New(t)
	_, err := instance.NewImporter(context.Background(), &integration.Options{}, "xcp-ng-instance", params(sim, vmUUID, "wrong"))
	assert.Error(t, err)
}

func TestPing(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)

	for name, tc := range map[string]struct {
		uuid    string
		wantErr bool
	}{
		"known vm":   {uuid: vm.UUID},
		"unknown vm": {uuid: vmUUID, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			imp := newImporter(t, sim, tc.uuid)
			t.Cleanup(func() { _ = imp.Close(context.Background()) })

			err := imp.Ping(context.Background())
			if tc.wantErr {
				require.ErrorContains(t, err, "UUID_INVALID")
			} else {
				require.NoError(t, err)
			}
			assert.Empty(t, sim.CallsTo("VM.snapshot"))
		})
	}
}

func TestImportSnapshotsAndCloseDestroysSnapshot(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	imp := newImporter(t, sim, vm.UUID)

	_, err := runImport(imp)
	require.NoError(t, err)
	snap := snapshotOf(t, sim, vm)
	assert.True(t, strings.HasPrefix(sim.Record(snap)["name_label"].(string), instance.SnapshotPrefix), sim.Record(snap)["name_label"])

	require.NoError(t, imp.Close(context.Background()))

	assert.False(t, sim.Exists(snap))
	assert.Empty(t, sim.SnapshotsOf(vm.Ref))
	// Only the snapshot's disk goes, never the VM's own disk or the ISO
	// behind its CD drive.
	assert.ElementsMatch(t, vm.VDIRefs(), sim.Refs("VDI"))
	calls := called(sim)
	assert.Less(t, slices.Index(calls, "VDI.destroy"), slices.Index(calls, "VM.destroy"), calls)
	assert.Equal(t, "session.logout", calls[len(calls)-1])
}

func TestImportRefusesVMThatCannotBeSnapshotted(t *testing.T) {
	for name, record := range map[string]map[string]any{
		"template":    {"is_a_template": true},
		"snapshot":    {"is_a_snapshot": true},
		"dom0":        {"is_control_domain": true},
		"not allowed": {"allowed_operations": []string{"clean_shutdown"}},
	} {
		t.Run(name, func(t *testing.T) {
			sim := simulator.New(t)
			vm := sim.AddVM(simulator.VM{Record: record})
			imp := newImporter(t, sim, vm.UUID)

			_, err := runImport(imp)
			require.Error(t, err)
			require.NoError(t, imp.Close(context.Background()))

			assert.Empty(t, sim.CallsTo("VM.snapshot"))
			assert.Equal(t, []string{vm.Ref}, sim.Refs("VM"))
		})
	}
}

func TestImportFailsOnUnknownVM(t *testing.T) {
	sim := simulator.New(t)
	imp := newImporter(t, sim, vmUUID)

	_, err := runImport(imp)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "UUID_INVALID")
	require.NoError(t, imp.Close(context.Background()))
	assert.Empty(t, sim.CallsTo("VM.snapshot"))
}

func TestCloseRetriesDestroy(t *testing.T) {
	instance.SetRetryDelay(t, 0)
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	sim.Fail("VDI.destroy", 2, "VDI_IN_USE", "OpaqueRef:vdi", "destroy")
	imp := newImporter(t, sim, vm.UUID)

	_, _ = runImport(imp)
	require.NoError(t, imp.Close(context.Background()))

	assert.Len(t, sim.CallsTo("VDI.destroy"), 3)
	assert.Empty(t, sim.SnapshotsOf(vm.Ref))
	assert.ElementsMatch(t, vm.VDIRefs(), sim.Refs("VDI"))
}

func TestCloseKeepsSnapshotWhenDiskCannotBeDestroyed(t *testing.T) {
	instance.SetRetryDelay(t, 0)
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	sim.Fail("VDI.destroy", simulator.Always, "VDI_IN_USE", "OpaqueRef:vdi", "destroy")
	imp := newImporter(t, sim, vm.UUID)

	_, _ = runImport(imp)
	// A snapshot we could not remove does not fail the backup.
	require.NoError(t, imp.Close(context.Background()))

	assert.Len(t, sim.CallsTo("VDI.destroy"), 3)
	// The VM record stays so the leftover disk can still be found.
	assert.Empty(t, sim.CallsTo("VM.destroy"))
	assert.Len(t, sim.SnapshotsOf(vm.Ref), 1)
	assert.Len(t, sim.SnapshotsOf(vm.Disks[0].VDI.Ref), 1)
	calls := called(sim)
	assert.Equal(t, "session.logout", calls[len(calls)-1])
}

func TestCloseIgnoresFailingVMDestroy(t *testing.T) {
	instance.SetRetryDelay(t, 0)
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	sim.Fail("VM.destroy", simulator.Always, "OPERATION_NOT_ALLOWED", "busy")
	imp := newImporter(t, sim, vm.UUID)

	_, _ = runImport(imp)
	require.NoError(t, imp.Close(context.Background()))

	assert.Len(t, sim.CallsTo("VDI.destroy"), 1)
	assert.Len(t, sim.CallsTo("VM.destroy"), 3)
	assert.Empty(t, sim.SnapshotsOf(vm.Disks[0].VDI.Ref))
	assert.Len(t, sim.SnapshotsOf(vm.Ref), 1)
}

func TestCloseDestroysSnapshotWithCancelledContext(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	imp := newImporter(t, sim, vm.UUID)
	_, _ = runImport(imp)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, imp.Close(ctx))

	assert.Empty(t, sim.SnapshotsOf(vm.Ref))
}

func TestCloseRefusesToDestroyWhatIsNotASnapshot(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	// VM.snapshot answers with the VM itself.
	sim.Intercept("VM.snapshot", func([]any, simulator.Handler) (any, error) { return vm.Ref, nil })
	imp := newImporter(t, sim, vm.UUID)

	_, _ = runImport(imp)
	require.NoError(t, imp.Close(context.Background()))

	assert.Empty(t, sim.CallsTo("VM.destroy"))
	assert.Empty(t, sim.CallsTo("VDI.destroy"))
	assert.True(t, sim.Exists(vm.Ref))
}
