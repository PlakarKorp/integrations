package simulator_test

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// call sends one JSON-RPC request and returns its result, or the XAPI
// error description, ["CODE", "param", ...].
func call(t *testing.T, sim *simulator.Simulator, method string, params ...any) (json.RawMessage, []string) {
	t.Helper()
	if params == nil {
		params = []any{}
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	require.NoError(t, err)
	resp, err := http.Post(sim.URL+"/jsonrpc", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var res struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string   `json:"message"`
			Data    []string `json:"data"`
		} `json:"error"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&res))
	if res.Error != nil {
		return nil, append([]string{res.Error.Message}, res.Error.Data...)
	}
	return res.Result, nil
}

// result calls method and decodes its result into a value of type T.
func result[T any](t *testing.T, sim *simulator.Simulator, method string, params ...any) T {
	t.Helper()
	raw, failure := call(t, sim, method, params...)
	require.Nil(t, failure, "%s failed", method)
	var out T
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// login opens a session, closed when the test ends.
func login(t *testing.T, sim *simulator.Simulator) string {
	t.Helper()
	session := result[string](t, sim, "session.login_with_password", simulator.User, simulator.Password, "1.0", "test")
	t.Cleanup(func() { call(t, sim, "session.logout", session) })
	return session
}

func record(t *testing.T, sim *simulator.Simulator, session, class, ref string) map[string]any {
	t.Helper()
	return result[map[string]any](t, sim, class+".get_record", session, ref)
}

func TestSessions(t *testing.T) {
	sim := simulator.New(t)

	_, failure := call(t, sim, "session.login_with_password", simulator.User, "wrong")
	assert.Equal(t, "SESSION_AUTHENTICATION_FAILED", failure[0])
	assert.Zero(t, sim.Sessions())

	session := result[string](t, sim, "session.login_with_password", simulator.User, simulator.Password)
	assert.Equal(t, 1, sim.Sessions())
	_, failure = call(t, sim, "session.logout", session)
	require.Nil(t, failure)
	assert.Zero(t, sim.Sessions())

	_, failure = call(t, sim, "VM.get_all", session)
	assert.Equal(t, []string{"SESSION_INVALID", session}, failure)
}

func TestErrors(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Disks: []simulator.Disk{{}}})
	session := login(t, sim)

	for name, tc := range map[string]struct {
		method string
		params []any
		want   []string
	}{
		"unknown method":   {"VM.frobnicate", []any{session}, []string{"MESSAGE_METHOD_UNKNOWN", "VM.frobnicate"}},
		"unknown field":    {"VM.get_frobs", []any{session, vm.Ref}, []string{"MESSAGE_METHOD_UNKNOWN", "VM.get_frobs"}},
		"param count":      {"VM.get_record", []any{session}, []string{"MESSAGE_PARAMETER_COUNT_MISMATCH", "VM.get_record", "1", "0"}},
		"ref of a VDI":     {"VM.get_record", []any{session, vm.Disks[0].VDI.Ref}, []string{"HANDLE_INVALID", "VM", vm.Disks[0].VDI.Ref}},
		"unknown uuid":     {"VM.get_by_uuid", []any{session, "nope"}, []string{"UUID_INVALID", "VM", "nope"}},
		"uuid of a VDI":    {"VM.get_by_uuid", []any{session, vm.Disks[0].VDI.UUID}, []string{"UUID_INVALID", "VM", vm.Disks[0].VDI.UUID}},
		"invalid session":  {"VM.get_record", []any{"OpaqueRef:nope", vm.Ref}, []string{"SESSION_INVALID", "OpaqueRef:nope"}},
		"wrong param type": {"VM.get_record", []any{session, 42}, []string{"INTERNAL_ERROR", `Failure("Expected string, got 'I(42)'")`}},
	} {
		t.Run(name, func(t *testing.T) {
			_, failure := call(t, sim, tc.method, tc.params...)
			assert.Equal(t, tc.want, failure)
		})
	}
}

func TestAccessors(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{
		NameLabel: "web-01",
		Record:    map[string]any{"VCPUs_max": 4, "tags": []string{"prod"}},
	})
	session := login(t, sim)

	assert.Equal(t, vm.Ref, result[string](t, sim, "VM.get_by_uuid", session, vm.UUID))
	assert.Equal(t, []string{vm.Ref}, result[[]string](t, sim, "VM.get_all", session))
	assert.Equal(t, "web-01", result[string](t, sim, "VM.get_name_label", session, vm.Ref))

	rec := record(t, sim, session, "VM", vm.Ref)
	assert.Equal(t, vm.UUID, rec["uuid"])
	assert.EqualValues(t, 4, rec["VCPUs_max"])
	assert.Equal(t, []any{"prod"}, rec["tags"])
	// Defaults fill what the test left out.
	assert.Equal(t, "Running", rec["power_state"])
	assert.Equal(t, false, rec["is_a_template"])
	assert.Contains(t, rec, "NVRAM")

	all := result[map[string]map[string]any](t, sim, "VM.get_all_records", session)
	assert.Equal(t, map[string]map[string]any{vm.Ref: rec}, all)
	assert.Equal(t, rec, sim.Record(vm.Ref))
}

// pool is a running VM with a disk, an ISO in a CD drive and an empty CD
// drive.
func pool(t *testing.T) (*simulator.Simulator, simulator.VMObjects) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{
		Disks: []simulator.Disk{{NameLabel: "root", Contents: []byte("disk")}},
		CDs:   []simulator.CD{{}, {Empty: true}},
	})
	return sim, vm
}

func TestVMSnapshot(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)

	snapRef := result[string](t, sim, "VM.snapshot", session, vm.Ref, "backup")

	assert.Equal(t, []string{snapRef}, sim.SnapshotsOf(vm.Ref))
	snap := record(t, sim, session, "VM", snapRef)
	assert.Equal(t, "backup", snap["name_label"])
	assert.Equal(t, true, snap["is_a_snapshot"])
	assert.Equal(t, vm.Ref, snap["snapshot_of"])
	assert.Equal(t, "Halted", snap["power_state"])
	assert.NotEqual(t, vm.UUID, snap["uuid"])

	vbds := snap["VBDs"].([]any)
	require.Len(t, vbds, 3)
	byDevice := map[string]map[string]any{}
	for _, ref := range vbds {
		vbd := record(t, sim, session, "VBD", ref.(string))
		assert.Equal(t, snapRef, vbd["VM"])
		assert.Equal(t, false, vbd["currently_attached"])
		byDevice[vbd["userdevice"].(string)] = vbd
	}

	// The disk is copied, linked to its source.
	diskRef := byDevice["0"]["VDI"].(string)
	assert.NotEqual(t, vm.Disks[0].VDI.Ref, diskRef)
	disk := record(t, sim, session, "VDI", diskRef)
	assert.Equal(t, true, disk["is_a_snapshot"])
	assert.Equal(t, vm.Disks[0].VDI.Ref, disk["snapshot_of"])
	assert.Equal(t, "root", disk["name_label"])
	assert.Equal(t, []string{diskRef}, sim.SnapshotsOf(vm.Disks[0].VDI.Ref))
	assert.Contains(t, sim.Record(sim.LocalSR.Ref)["VDIs"], diskRef)

	// The ISO is shared, the empty drive stays empty.
	assert.Equal(t, vm.CDs[0].VDI.Ref, byDevice["1"]["VDI"])
	assert.Equal(t, simulator.NullRef, byDevice["2"]["VDI"])
}

func TestVMSnapshotNotAllowed(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Record: map[string]any{"allowed_operations": []string{"clean_shutdown"}}})
	session := login(t, sim)

	_, failure := call(t, sim, "VM.snapshot", session, vm.Ref, "backup")
	assert.Equal(t, "OPERATION_NOT_ALLOWED", failure[0])
	assert.Empty(t, sim.SnapshotsOf(vm.Ref))
}

func TestVMDestroyLeavesDisks(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)
	snapRef := result[string](t, sim, "VM.snapshot", session, vm.Ref, "backup")
	snapVDI := sim.SnapshotsOf(vm.Disks[0].VDI.Ref)[0]

	_, failure := call(t, sim, "VM.destroy", session, snapRef)
	require.Nil(t, failure)

	assert.False(t, sim.Exists(snapRef))
	assert.Empty(t, sim.SnapshotsOf(vm.Ref))
	assert.True(t, sim.Exists(snapVDI))
	assert.Empty(t, sim.Record(snapVDI)["VBDs"])
	assert.Len(t, sim.Refs("VBD"), 3, "the VM's own drives")
}

func TestVMDestroyRefusesRunningVM(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)

	_, failure := call(t, sim, "VM.destroy", session, vm.Ref)
	assert.Equal(t, []string{"VM_BAD_POWER_STATE", vm.Ref, "halted", "running"}, failure)
	assert.True(t, sim.Exists(vm.Ref))
}

func TestAddHostAndSR(t *testing.T) {
	sim := simulator.New(t)
	other := sim.AddHost(simulator.Host{})
	sr := sim.AddSR(simulator.SR{Hosts: []simulator.Object{other}})
	session := login(t, sim)

	pools := result[[]string](t, sim, "pool.get_all", session)
	require.Len(t, pools, 1)
	assert.Equal(t, sim.Master.Ref, record(t, sim, session, "pool", pools[0])["master"])
	assert.Equal(t, "localhost", record(t, sim, session, "host", other.Ref)["address"])
	for srRef, host := range map[string]string{sim.LocalSR.Ref: sim.Master.Ref, sr.Ref: other.Ref} {
		pbds := result[[]string](t, sim, "SR.get_PBDs", session, srRef)
		require.Len(t, pbds, 1)
		pbd := record(t, sim, session, "PBD", pbds[0])
		assert.Equal(t, host, pbd["host"])
		assert.Equal(t, srRef, pbd["SR"])
		assert.Equal(t, true, pbd["currently_attached"])
	}
}

func TestAddNetwork(t *testing.T) {
	sim := simulator.New(t)
	vlan := sim.AddNetwork(simulator.Network{NameLabel: "prod", VLAN: 20, Record: map[string]any{"MTU": 9000}})
	internal := sim.AddNetwork(simulator.Network{NameLabel: "private", Internal: true})
	session := login(t, sim)

	pif := record(t, sim, session, "PIF", vlan.PIF.Ref)
	assert.EqualValues(t, 20, pif["VLAN"])
	assert.Equal(t, false, pif["physical"])
	assert.Equal(t, vlan.Ref, pif["network"])
	assert.Equal(t, []any{vlan.PIF.Ref}, record(t, sim, session, "network", vlan.Ref)["PIFs"])
	assert.EqualValues(t, 9000, record(t, sim, session, "network", vlan.Ref)["MTU"])

	assert.Empty(t, internal.PIF)
	assert.Empty(t, record(t, sim, session, "network", internal.Ref)["PIFs"])

	// The default network is untagged.
	pifs := record(t, sim, session, "network", sim.Network.Ref)["PIFs"].([]any)
	require.Len(t, pifs, 1)
	assert.EqualValues(t, -1, record(t, sim, session, "PIF", pifs[0].(string))["VLAN"])
}

func TestAddVMWithVIFs(t *testing.T) {
	sim := simulator.New(t)
	jumbo := sim.AddNetwork(simulator.Network{Record: map[string]any{"MTU": 9000}})
	vm := sim.AddVM(simulator.VM{VIFs: []simulator.VIF{{}, {Device: "3", MAC: "aa:bb:cc:dd:ee:ff", Network: jumbo.Object}}})
	session := login(t, sim)

	assert.Equal(t, []any{vm.VIFs[0].Ref, vm.VIFs[1].Ref}, record(t, sim, session, "VM", vm.Ref)["VIFs"])

	first := record(t, sim, session, "VIF", vm.VIFs[0].Ref)
	assert.Equal(t, "0", first["device"])
	assert.Regexp(t, `^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`, first["MAC"])
	assert.Equal(t, true, first["MAC_autogenerated"])
	assert.Equal(t, sim.Network.Ref, first["network"])
	assert.Equal(t, true, first["currently_attached"])

	second := record(t, sim, session, "VIF", vm.VIFs[1].Ref)
	assert.Equal(t, "3", second["device"])
	assert.Equal(t, "aa:bb:cc:dd:ee:ff", second["MAC"])
	assert.Equal(t, false, second["MAC_autogenerated"])
	assert.EqualValues(t, 9000, second["MTU"])
	assert.Equal(t, []any{vm.VIFs[1].Ref}, record(t, sim, session, "network", jumbo.Ref)["VIFs"])
}

func TestVMSnapshotCopiesVIFs(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{VIFs: []simulator.VIF{{MAC: "aa:bb:cc:dd:ee:ff"}}})
	session := login(t, sim)

	snapRef := result[string](t, sim, "VM.snapshot", session, vm.Ref, "backup")

	vifs := record(t, sim, session, "VM", snapRef)["VIFs"].([]any)
	require.Len(t, vifs, 1)
	assert.NotEqual(t, vm.VIFs[0].Ref, vifs[0])
	vif := record(t, sim, session, "VIF", vifs[0].(string))
	assert.Equal(t, snapRef, vif["VM"])
	assert.Equal(t, "0", vif["device"])
	assert.Equal(t, "aa:bb:cc:dd:ee:ff", vif["MAC"])
	assert.Equal(t, sim.Network.Ref, vif["network"])
	assert.Equal(t, false, vif["currently_attached"])
	assert.ElementsMatch(t, []any{vm.VIFs[0].Ref, vifs[0]}, record(t, sim, session, "network", sim.Network.Ref)["VIFs"])
}

func TestVMDestroyRemovesVIFs(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{VIFs: []simulator.VIF{{}}})
	session := login(t, sim)
	snapRef := result[string](t, sim, "VM.snapshot", session, vm.Ref, "backup")
	snapVIF := sim.Record(snapRef)["VIFs"].([]any)[0].(string)

	_, failure := call(t, sim, "VM.destroy", session, snapRef)
	require.Nil(t, failure)

	assert.False(t, sim.Exists(snapVIF))
	assert.Equal(t, []string{vm.VIFs[0].Ref}, sim.Refs("VIF"))
	assert.Equal(t, []any{vm.VIFs[0].Ref}, sim.Record(sim.Network.Ref)["VIFs"])
}

func TestVDIDestroy(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)
	snapRef := result[string](t, sim, "VM.snapshot", session, vm.Ref, "backup")
	snapVDI := sim.SnapshotsOf(vm.Disks[0].VDI.Ref)[0]

	_, failure := call(t, sim, "VDI.destroy", session, snapVDI)
	require.Nil(t, failure)

	assert.False(t, sim.Exists(snapVDI))
	assert.Empty(t, sim.SnapshotsOf(vm.Disks[0].VDI.Ref))
	assert.NotContains(t, sim.Record(sim.LocalSR.Ref)["VDIs"], snapVDI)
	assert.Len(t, sim.Record(snapRef)["VBDs"], 2, "the CD drives")
}

func TestVDIDestroyRefusesAttachedDisk(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)

	_, failure := call(t, sim, "VDI.destroy", session, vm.Disks[0].VDI.Ref)
	assert.Equal(t, []string{"VDI_IN_USE", vm.Disks[0].VDI.Ref, "destroy"}, failure)
	assert.True(t, sim.Exists(vm.Disks[0].VDI.Ref))
}

func export(t *testing.T, sim *simulator.Simulator, session, vdi, format string) (int, string) {
	t.Helper()
	q := url.Values{"session_id": {session}, "vdi": {vdi}, "format": {format}}
	resp, err := http.Get(sim.URL + "/export_raw_vdi?" + q.Encode())
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func TestExportRawVDI(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Disks: []simulator.Disk{{Contents: []byte("disk"), Size: 8}}})
	session := login(t, sim)
	disk := vm.Disks[0].VDI

	for name, tc := range map[string]struct {
		session, vdi, format string
		status               int
		body                 string
	}{
		"by uuid":        {session, disk.UUID, "raw", http.StatusOK, "disk\x00\x00\x00\x00"},
		"by ref":         {session, disk.Ref, "raw", http.StatusOK, "disk\x00\x00\x00\x00"},
		"bad session":    {"OpaqueRef:nope", disk.UUID, "raw", http.StatusUnauthorized, ""},
		"unknown vdi":    {session, "nope", "raw", http.StatusInternalServerError, ""},
		"unknown format": {session, disk.UUID, "vmdk", http.StatusNotFound, ""},
	} {
		t.Run(name, func(t *testing.T) {
			status, body := export(t, sim, tc.session, tc.vdi, tc.format)
			assert.Equal(t, tc.status, status)
			if tc.status == http.StatusOK {
				assert.Equal(t, tc.body, body)
			}
		})
	}
	assert.Contains(t, sim.CallsTo("export_raw_vdi"), []any{disk.UUID})
}

func TestVDICreate(t *testing.T) {
	sim := simulator.New(t)
	session := login(t, sim)

	ref := result[string](t, sim, "VDI.create", session, map[string]any{"name_label": "root", "SR": sim.LocalSR.Ref, "virtual_size": 8})

	vdi := record(t, sim, session, "VDI", ref)
	assert.Equal(t, "root", vdi["name_label"])
	assert.EqualValues(t, 8, vdi["virtual_size"])
	assert.Equal(t, vdi["uuid"], vdi["location"])
	assert.Equal(t, []any{ref}, sim.Record(sim.LocalSR.Ref)["VDIs"])

	_, failure := call(t, sim, "VDI.create", session, map[string]any{"SR": "OpaqueRef:nope"})
	assert.Equal(t, []string{"HANDLE_INVALID", "SR", "OpaqueRef:nope"}, failure)
}

func TestImportRawVDI(t *testing.T) {
	sim := simulator.New(t)
	session := login(t, sim)

	// What XCP-ng 8.3 answered to the same requests.
	for name, tc := range map[string]struct {
		session, vdi string // the disk's when empty
		body         io.Reader
		length       int64 // -1 for a chunked body
		status       int
		task         string
		errorInfo    []any
		contents     string
	}{
		"full":              {body: strings.NewReader("disk"), length: 4, status: http.StatusOK, task: "success", errorInfo: []any{}, contents: "disk"},
		"smaller than disk": {body: strings.NewReader("di"), length: 2, status: http.StatusOK, task: "success", errorInfo: []any{}, contents: "di"},
		"larger than disk":  {body: strings.NewReader("disk+"), length: 5, status: http.StatusOK, task: "failure", errorInfo: []any{"VDI_IO_ERROR", "Device I/O errors"}},
		"chunked":           {body: strings.NewReader("disk"), length: -1, status: http.StatusNotFound, task: "failure", errorInfo: []any{"INTERNAL_ERROR", "Cannot handle encoding: chunked"}},
		"unknown vdi":       {vdi: "nope", body: strings.NewReader("disk"), length: 4, status: http.StatusInternalServerError, task: "failure", errorInfo: []any{"RBAC_PERMISSION_DENIED", "http/put_import_raw_vdi", "HANDLE_INVALID VDI nope"}},
		"bad session":       {session: "OpaqueRef:nope", body: strings.NewReader("disk"), length: 4, status: http.StatusUnauthorized, task: "pending", errorInfo: []any{}},
	} {
		t.Run(name, func(t *testing.T) {
			ref := result[string](t, sim, "VDI.create", session, map[string]any{"SR": sim.LocalSR.Ref, "virtual_size": 4})
			task := result[string](t, sim, "task.create", session, "import", "")
			q := url.Values{"session_id": {cmp.Or(tc.session, session)}, "vdi": {cmp.Or(tc.vdi, ref)}, "format": {"raw"}, "task_id": {task}}
			req, err := http.NewRequest(http.MethodPut, sim.URL+"/import_raw_vdi?"+q.Encode(), tc.body)
			require.NoError(t, err)
			req.ContentLength = tc.length
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_, err = io.Copy(io.Discard, resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			assert.Equal(t, tc.status, resp.StatusCode)
			assert.Equal(t, tc.task, sim.Record(task)["status"])
			assert.Equal(t, tc.errorInfo, sim.Record(task)["error_info"])
			assert.Equal(t, tc.contents, string(sim.Contents(ref)))
			result[string](t, sim, "task.destroy", session, task)
			// XAPI ignores the call for a pending task.
			require.Equal(t, tc.task == "pending", sim.Exists(task))
		})
	}
}

func TestVMShutdown(t *testing.T) {
	for _, method := range []string{"VM.clean_shutdown", "VM.hard_shutdown"} {
		sim := simulator.New(t)
		session := login(t, sim)
		vm := sim.AddVM(simulator.VM{Disks: []simulator.Disk{{}}, Record: map[string]any{"power_state": "Halted"}})

		_, failure := call(t, sim, method, session, vm.Ref)
		assert.Equal(t, []string{"VM_BAD_POWER_STATE", vm.Ref, "running", "halted"}, failure)

		result[string](t, sim, "VM.start", session, vm.Ref, false, false)
		require.Equal(t, true, sim.Record(vm.Disks[0].VBD.Ref)["currently_attached"])
		_, operation, _ := strings.Cut(method, ".")
		result[string](t, sim, "VM.add_to_blocked_operations", session, vm.Ref, operation, "busy")
		_, failure = call(t, sim, method, session, vm.Ref)
		assert.Equal(t, []string{"OPERATION_BLOCKED", vm.Ref, "busy"}, failure)

		result[string](t, sim, "VM.remove_from_blocked_operations", session, vm.Ref, operation)
		result[string](t, sim, method, session, vm.Ref)
		assert.Equal(t, "Halted", sim.Record(vm.Ref)["power_state"])
		assert.Equal(t, false, sim.Record(vm.Disks[0].VBD.Ref)["currently_attached"])
	}
}

func TestAsync(t *testing.T) {
	sim := simulator.New(t)
	session := login(t, sim)
	vm := sim.AddVM(simulator.VM{Record: map[string]any{"power_state": "Halted"}})
	status := func(task string) any { return sim.Record(task)["status"] }
	finished := func(task string) func() bool { return func() bool { return status(task) != "pending" } }

	task := result[string](t, sim, "Async.VM.start", session, vm.Ref, false, false)
	require.Eventually(t, finished(task), time.Second, time.Millisecond)
	assert.Equal(t, "success", status(task))
	assert.Equal(t, "Running", sim.Record(vm.Ref)["power_state"])

	task = result[string](t, sim, "Async.VM.start", session, vm.Ref, false, false)
	require.Eventually(t, finished(task), time.Second, time.Millisecond)
	assert.Equal(t, "failure", status(task))
	assert.Equal(t, []any{"VM_BAD_POWER_STATE", vm.Ref, "halted", "running"}, sim.Record(task)["error_info"])

	held, done := make(chan struct{}), make(chan struct{})
	sim.Intercept("VM.clean_shutdown", func(params []any, next simulator.Handler) (any, error) {
		defer close(done)
		<-held
		return next(params)
	})
	task = result[string](t, sim, "Async.VM.clean_shutdown", session, vm.Ref)
	assert.Equal(t, "pending", status(task))
	result[string](t, sim, "task.cancel", session, task)
	assert.Equal(t, "cancelled", status(task))
	close(held)
	<-done
	assert.Equal(t, "cancelled", status(task))

	_, failure := call(t, sim, "Async.VM.start", "OpaqueRef:nope", vm.Ref, false, false)
	assert.Equal(t, []string{"SESSION_INVALID", "OpaqueRef:nope"}, failure)
}

func TestImportRawVDIInChunks(t *testing.T) {
	sim := simulator.New(t)
	session := login(t, sim)
	chunk := func(offset uint64, data string) string {
		header := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint64(nil, offset), uint32(len(data)))
		return string(header) + data
	}
	a, b, end := strings.Repeat("a", 512), strings.Repeat("b", 512), chunk(0, "")
	hole := strings.Repeat("\x00", 512)

	// What XCP-ng 8.3 answered to the same requests.
	for name, tc := range map[string]struct {
		body     string
		contents string // empty if the import fails
		used     int
	}{
		"hole":              {body: chunk(0, a) + chunk(1024, b) + end, contents: a + hole + b, used: 1024},
		"out of order":      {body: chunk(512, b) + chunk(0, a) + end, contents: a + b, used: 1024},
		"after the end":     {body: chunk(0, a) + end + "more", contents: a, used: 512},
		"no end":            {body: chunk(0, a)},
		"cut in a chunk":    {body: chunk(0, a)[:100]},
		"cut in a header":   {body: chunk(0, a) + end[:6]},
		"past the disk":     {body: chunk(1536, a) + end},
		"across the end":    {body: chunk(1024, a+b) + end},
		"unaligned offset":  {body: chunk(100, a) + end},
		"unaligned length":  {body: chunk(0, a[:100]) + end},
		"nothing but zeros": {body: end},
	} {
		t.Run(name, func(t *testing.T) {
			ref := result[string](t, sim, "VDI.create", session, map[string]any{"SR": sim.LocalSR.Ref, "virtual_size": 1536})
			task := result[string](t, sim, "task.create", session, "import", "")
			u, err := url.Parse(sim.URL)
			require.NoError(t, err)
			conn, err := net.Dial("tcp", u.Host)
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			q := url.Values{"session_id": {session}, "vdi": {ref}, "format": {"raw"}, "chunked": {"true"}, "task_id": {task}}

			_, err = fmt.Fprintf(conn, "PUT /import_raw_vdi?%s HTTP/1.1\r\nHost: %s\r\n\r\n%s", q.Encode(), u.Host, tc.body)
			require.NoError(t, err)
			require.NoError(t, conn.(*net.TCPConn).CloseWrite())
			answer, _ := io.ReadAll(conn) // may be reset, with some of the body unread

			require.Contains(t, string(answer), "200 OK")
			if tc.contents == "" && name != "nothing but zeros" {
				assert.Equal(t, []any{"VDI_IO_ERROR", "Device I/O errors"}, sim.Record(task)["error_info"])
				return
			}
			assert.Equal(t, "success", sim.Record(task)["status"])
			assert.Equal(t, tc.contents, string(sim.Contents(ref)))
			assert.EqualValues(t, tc.used, sim.Record(ref)["physical_utilisation"])
		})
	}
}

func TestImportRawVDIAnswersBeforeTheBody(t *testing.T) {
	sim := simulator.New(t)
	session := login(t, sim)
	ref := result[string](t, sim, "VDI.create", session, map[string]any{"SR": sim.LocalSR.Ref, "virtual_size": 4})
	task := result[string](t, sim, "task.create", session, "import", "")
	body, disk := io.Pipe()
	q := url.Values{"session_id": {session}, "vdi": {ref}, "task_id": {task}}
	req, err := http.NewRequest(http.MethodPut, sim.URL+"/import_raw_vdi?"+q.Encode(), body)
	require.NoError(t, err)
	req.ContentLength = 4

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "pending", sim.Record(task)["status"])

	_, err = io.WriteString(disk, "disk")
	require.NoError(t, err)
	require.NoError(t, disk.Close())
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "success", sim.Record(task)["status"])
}

func TestImportRawVDIRedirectsToAHostWithTheSR(t *testing.T) {
	sim := simulator.New(t)
	session := login(t, sim)
	sr := sim.AddSR(simulator.SR{Hosts: []simulator.Object{sim.AddHost(simulator.Host{})}})
	ref := result[string](t, sim, "VDI.create", session, map[string]any{"SR": sr.Ref, "virtual_size": 4})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	target := sim.URL + "/import_raw_vdi?" + url.Values{"session_id": {session}, "vdi": {ref}}.Encode()

	for _, want := range []int{http.StatusFound, http.StatusOK} {
		req, err := http.NewRequest(http.MethodPut, target, strings.NewReader("disk"))
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, want, resp.StatusCode)
		if want == http.StatusFound {
			target = resp.Header.Get("Location")
		}
	}

	assert.Equal(t, "disk", string(sim.Contents(ref)))
}

// exportMetadata returns the status and, on 200, the ova.xml of the XVA.
func exportMetadata(t *testing.T, sim *simulator.Simulator, q url.Values) (int, string) {
	t.Helper()
	resp, err := http.Get(sim.URL + "/export_metadata?" + q.Encode())
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, ""
	}
	tr := tar.NewReader(resp.Body)
	hdr, err := tr.Next()
	require.NoError(t, err)
	require.Equal(t, "ova.xml", hdr.Name)
	ova, err := io.ReadAll(tr)
	require.NoError(t, err)
	_, err = tr.Next()
	require.ErrorIs(t, err, io.EOF, "ova.xml is the only entry")
	return resp.StatusCode, string(ova)
}

func TestExportMetadata(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)
	snap := result[string](t, sim, "VM.snapshot", session, vm.Ref, "snap")
	snapUUID := sim.Record(snap)["uuid"].(string)

	t.Run("without snapshots", func(t *testing.T) {
		status, ova := exportMetadata(t, sim, url.Values{"session_id": {session}, "uuid": {vm.UUID}, "export_snapshots": {"false"}})
		require.Equal(t, http.StatusOK, status)
		assert.Contains(t, ova, "<value>"+vm.UUID+"</value>")
		assert.Contains(t, ova, "<value>"+vm.Disks[0].VDI.UUID+"</value>")
		assert.Contains(t, ova, "<value>"+sim.LocalSR.UUID+"</value>")
		assert.NotContains(t, ova, snapUUID)
	})
	t.Run("with snapshots", func(t *testing.T) {
		status, ova := exportMetadata(t, sim, url.Values{"session_id": {session}, "uuid": {vm.UUID}})
		require.Equal(t, http.StatusOK, status)
		assert.Contains(t, ova, "<value>"+snapUUID+"</value>")
	})
	t.Run("bad session", func(t *testing.T) {
		status, _ := exportMetadata(t, sim, url.Values{"session_id": {"OpaqueRef:nope"}, "uuid": {vm.UUID}})
		assert.Equal(t, http.StatusUnauthorized, status)
	})
	t.Run("unknown vm", func(t *testing.T) {
		status, _ := exportMetadata(t, sim, url.Values{"session_id": {session}, "uuid": {"nope"}})
		assert.Equal(t, http.StatusInternalServerError, status)
	})
	assert.Contains(t, sim.CallsTo("export_metadata"), []any{vm.UUID})
}

func TestFail(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{})
	session := login(t, sim)
	sim.Fail("VM.get_record", 2, "BUSY", "x")

	for range 2 {
		_, failure := call(t, sim, "VM.get_record", session, vm.Ref)
		assert.Equal(t, []string{"BUSY", "x"}, failure)
	}
	_, failure := call(t, sim, "VM.get_record", session, vm.Ref)
	assert.Nil(t, failure)
	assert.Len(t, sim.CallsTo("VM.get_record"), 3)
}

func TestFailAlways(t *testing.T) {
	sim := simulator.New(t)
	session := login(t, sim)
	sim.Fail("VM.get_all", simulator.Always, "BUSY")

	for range 3 {
		_, failure := call(t, sim, "VM.get_all", session)
		assert.Equal(t, []string{"BUSY"}, failure)
	}
}

func TestIntercept(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)

	var snapshots []string
	sim.Intercept("VM.snapshot", func(params []any, next simulator.Handler) (any, error) {
		assert.Equal(t, []any{vm.Ref, "backup"}, params, "params leave the session out")
		ref, err := next(params)
		snapshots = append(snapshots, ref.(string))
		// The simulator is not locked: interceptors may change the pool.
		sim.Update(ref.(string), map[string]any{"name_label": "renamed"})
		return ref, err
	})

	ref := result[string](t, sim, "VM.snapshot", session, vm.Ref, "backup")
	assert.Equal(t, []string{ref}, snapshots)
	assert.Equal(t, "renamed", sim.Record(ref)["name_label"])
}

func TestInterceptUnimplementedMethod(t *testing.T) {
	sim := simulator.New(t)
	session := login(t, sim)
	sim.Intercept("pool.get_all", func(params []any, next simulator.Handler) (any, error) {
		return []string{"OpaqueRef:pool"}, nil
	})

	assert.Equal(t, []string{"OpaqueRef:pool"}, result[[]string](t, sim, "pool.get_all", session))
}

func TestInterceptHTTP(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)
	sim.InterceptHTTP("export_raw_vdi", func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		if r.URL.Query().Get("vdi") == vm.Disks[0].VDI.UUID {
			http.Error(w, "VDI_IN_USE", http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, r)
	})

	status, _ := export(t, sim, session, vm.Disks[0].VDI.UUID, "raw")
	assert.Equal(t, http.StatusInternalServerError, status)
	status, _ = export(t, sim, session, vm.CDs[0].VDI.UUID, "raw")
	assert.Equal(t, http.StatusOK, status)
}

// tb records what the simulator reports at cleanup.
type tb struct {
	testing.TB
	cleanups []func()
	errors   []string
}

func (t *tb) Cleanup(f func()) { t.cleanups = append(t.cleanups, f) }
func (t *tb) Errorf(format string, args ...any) {
	t.errors = append(t.errors, fmt.Sprintf(format, args...))
}
func (t *tb) Helper() {}

func (t *tb) end() {
	for i := len(t.cleanups) - 1; i >= 0; i-- {
		t.cleanups[i]()
	}
}

func TestLeakedSessionFailsTest(t *testing.T) {
	for name, logout := range map[string]bool{"leaked": false, "closed": true} {
		t.Run(name, func(t *testing.T) {
			fake := &tb{TB: t}
			sim := simulator.New(fake)
			session := result[string](t, sim, "session.login_with_password", simulator.User, simulator.Password)
			if logout {
				call(t, sim, "session.logout", session)
			}
			fake.end()
			assert.Equal(t, !logout, len(fake.errors) > 0, fake.errors)
		})
	}
}

// The xapi client and the simulator agree on the wire format.
func TestXAPIClient(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Record: map[string]any{"VCPUs_max": 4}})
	ctx := context.Background()

	c, err := xapi.New(xapi.Config{URL: sim.URL, User: simulator.User, Password: simulator.Password, AllowHTTP: true})
	require.NoError(t, err)
	require.NoError(t, c.Login(ctx))

	var rec struct {
		UUID      string     `json:"uuid"`
		VCPUsMax  xapi.Int64 `json:"VCPUs_max"`
		Snapshots []string   `json:"snapshots"`
	}
	require.NoError(t, c.Call(ctx, "VM.get_record", &rec, vm.Ref))
	assert.Equal(t, vm.UUID, rec.UUID)
	assert.EqualValues(t, 4, rec.VCPUsMax)

	err = c.Call(ctx, "VM.get_record", &rec, "OpaqueRef:nope")
	assert.True(t, xapi.IsCode(err, xapi.CodeHandleInvalid), err)

	require.NoError(t, c.Logout(ctx))
	assert.Zero(t, sim.Sessions())
}

func TestVBDDestroy(t *testing.T) {
	sim := simulator.New(t)
	disks := []simulator.Disk{{Contents: []byte("root")}}
	vm := sim.AddVM(simulator.VM{Disks: disks, Record: map[string]any{"power_state": "Halted"}})
	running := sim.AddVM(simulator.VM{Disks: disks})
	session := login(t, sim)

	result[string](t, sim, "VBD.destroy", session, vm.Disks[0].VBD.Ref)

	assert.False(t, sim.Exists(vm.Disks[0].VBD.Ref))
	assert.Empty(t, sim.Record(vm.Ref)["VBDs"])
	assert.Empty(t, sim.Record(vm.Disks[0].VDI.Ref)["VBDs"])
	assert.Equal(t, "root", string(sim.Contents(vm.Disks[0].VDI.Ref)))

	_, desc := call(t, sim, "VBD.destroy", session, running.Disks[0].VBD.Ref)
	assert.Equal(t, "OPERATION_NOT_ALLOWED", desc[0])
	assert.True(t, sim.Exists(running.Disks[0].VBD.Ref))
}

func TestMapFields(t *testing.T) {
	sim, vm := pool(t)
	session := login(t, sim)

	result[string](t, sim, "VM.add_to_other_config", session, vm.Ref, "key", "value")
	assert.Equal(t, "value", sim.Record(vm.Ref)["other_config"].(map[string]any)["key"])

	_, desc := call(t, sim, "VM.add_to_other_config", session, vm.Ref, "key", "other")
	assert.Equal(t, []string{"MAP_DUPLICATE_KEY", "VM", "other_config", vm.Ref, "key"}, desc)

	for range 2 { // no error when it is gone already
		result[string](t, sim, "VM.remove_from_other_config", session, vm.Ref, "key")
	}
	assert.NotContains(t, sim.Record(vm.Ref)["other_config"], "key")

	_, desc = call(t, sim, "VM.add_to_name_label", session, vm.Ref, "key", "value")
	assert.Equal(t, []string{"MESSAGE_METHOD_UNKNOWN", "VM.add_to_name_label"}, desc)
}

func TestVMStartBlocked(t *testing.T) {
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Record: map[string]any{"power_state": "Halted"}})
	session := login(t, sim)
	result[string](t, sim, "VM.add_to_blocked_operations", session, vm.Ref, "start", "busy")

	_, desc := call(t, sim, "VM.start", session, vm.Ref, false, true)
	assert.Equal(t, []string{"OPERATION_BLOCKED", vm.Ref, "busy"}, desc)

	result[string](t, sim, "VM.remove_from_blocked_operations", session, vm.Ref, "start")
	result[string](t, sim, "VM.start", session, vm.Ref, false, false)
}
