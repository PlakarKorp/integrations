package instance_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/instance"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type call struct {
	method string
	params []any // without the session ref
}

// handler answers one XAPI method: a result, or the XAPI error description
// ["CODE", "param", ...] when errDesc is set.
type handler func(params []any) (result any, errDesc []string)

// fakeXAPI accepts root/secret, answers methods from handlers and records
// every call. Methods without a handler return "". GET /export_raw_vdi is
// recorded as "export_raw_vdi" and answered by export.
type fakeXAPI struct {
	*httptest.Server
	mu       sync.Mutex
	calls    []call
	handlers map[string]handler
	export   func(w http.ResponseWriter, vdiUUID string)
}

func newFakeXAPI(t *testing.T) *fakeXAPI {
	t.Helper()
	f := &fakeXAPI{handlers: map[string]handler{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/export_raw_vdi" {
			q := r.URL.Query()
			if q.Get("session_id") != "OpaqueRef:session" || q.Get("format") != "raw" {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			f.record(call{method: "export_raw_vdi", params: []any{q.Get("vdi")}})
			f.mu.Lock()
			export := f.export
			f.mu.Unlock()
			export(w, q.Get("vdi"))
			return
		}
		var req struct {
			Method string `json:"method"`
			Params []any  `json:"params"`
			ID     uint64 `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if req.Method == "session.login_with_password" {
			f.record(call{method: req.Method})
			if req.Params[0] == "root" && req.Params[1] == "secret" {
				resp["result"] = "OpaqueRef:session"
			} else {
				resp["error"] = xapiError("SESSION_AUTHENTICATION_FAILED")
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		params := req.Params[1:]
		f.record(call{method: req.Method, params: params})
		f.mu.Lock()
		h := f.handlers[req.Method]
		f.mu.Unlock()
		resp["result"] = ""
		if h != nil {
			result, errDesc := h(params)
			if errDesc != nil {
				delete(resp, "result")
				resp["error"] = xapiError(errDesc...)
			} else {
				resp["result"] = result
			}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(f.Close)
	return f
}

func xapiError(desc ...string) map[string]any {
	return map[string]any{"code": 1, "message": desc[0], "data": desc}
}

func (f *fakeXAPI) record(c call) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *fakeXAPI) handle(method string, h handler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[method] = h
}

func (f *fakeXAPI) exports(export func(w http.ResponseWriter, vdiUUID string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.export = export
}

func (f *fakeXAPI) returns(method string, result any) {
	f.handle(method, func([]any) (any, []string) { return result, nil })
}

func (f *fakeXAPI) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	methods := make([]string, len(f.calls))
	for i, c := range f.calls {
		methods[i] = c.method
	}
	return methods
}

// paramsOf returns the params of every call to method, in order.
func (f *fakeXAPI) paramsOf(method string) [][]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]any
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c.params)
		}
	}
	return out
}

func (f *fakeXAPI) params(password string) map[string]string {
	return map[string]string{
		"location":      "xcp-ng-instance://" + vmUUID,
		"xapi_url":      f.URL,
		"xapi_username": "root",
		"xapi_password": password,
		"insecure":      "true",
	}
}

// diskContents is what the snapshot's disk holds.
const diskContents = "raw disk contents"

// snapshottableVM sets up a VM whose snapshot has a disk in slot 0, a CD and
// an empty CD drive.
func snapshottableVM(f *fakeXAPI) {
	f.returns("VM.get_by_uuid", "OpaqueRef:vm")
	f.handle("VM.get_record", func(params []any) (any, []string) {
		switch params[0] {
		case "OpaqueRef:vm":
			return map[string]any{"uuid": vmUUID, "allowed_operations": []string{"snapshot"}}, nil
		case "OpaqueRef:snap":
			return map[string]any{
				"uuid":          "snap-uuid",
				"name_label":    "Plakar-Backup-x",
				"is_a_snapshot": true,
				"VBDs":          []string{"OpaqueRef:vbd-disk", "OpaqueRef:vbd-cd", "OpaqueRef:vbd-empty"},
			}, nil
		}
		return nil, []string{"HANDLE_INVALID", "VM", params[0].(string)}
	})
	f.returns("VM.snapshot", "OpaqueRef:snap")
	f.handle("VBD.get_record", func(params []any) (any, []string) {
		switch params[0] {
		case "OpaqueRef:vbd-disk":
			return map[string]any{"type": "Disk", "VDI": "OpaqueRef:vdi-disk", "userdevice": "0"}, nil
		case "OpaqueRef:vbd-cd":
			return map[string]any{"type": "CD", "VDI": "OpaqueRef:vdi-iso", "userdevice": "3"}, nil
		default:
			return map[string]any{"type": "CD", "VDI": "OpaqueRef:NULL", "userdevice": "4"}, nil
		}
	})
	f.handle("VDI.get_record", func(params []any) (any, []string) {
		switch params[0] {
		case "OpaqueRef:vdi-disk":
			return map[string]any{
				"uuid": "vdi-disk-uuid", "virtual_size": len(diskContents),
				"SR": "OpaqueRef:sr", "snapshot_of": "OpaqueRef:vdi-source",
				"sm_config": map[string]string{"vhd-parent": "parent-uuid"},
			}, nil
		case "OpaqueRef:vdi-source":
			return map[string]any{"uuid": "vdi-source-uuid", "name_label": "root"}, nil
		}
		return nil, []string{"HANDLE_INVALID", "VDI", params[0].(string)}
	})
	f.returns("SR.get_record", map[string]any{"uuid": "sr-uuid", "type": "ext"})
	f.exports(func(w http.ResponseWriter, vdiUUID string) {
		if vdiUUID != "vdi-disk-uuid" {
			http.NotFound(w, nil)
			return
		}
		_, _ = io.WriteString(w, diskContents)
	})
}

func newImporter(t *testing.T, f *fakeXAPI) integration.Importer {
	t.Helper()
	imp, err := instance.NewImporter(context.Background(), &integration.Options{}, "xcp-ng-instance", f.params("secret"))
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

func TestNewImporterLogsInAndCloseLogsOut(t *testing.T) {
	ctx := context.Background()
	f := newFakeXAPI(t)

	imp, err := instance.NewImporter(ctx, &integration.Options{}, "xcp-ng-instance", f.params("secret"))
	require.NoError(t, err)
	assert.Equal(t, vmUUID, imp.Origin())
	require.NoError(t, imp.Close(ctx))

	assert.Equal(t, []string{"session.login_with_password", "session.logout"}, f.called())
}

func TestNewImporterRejectsBadCredentials(t *testing.T) {
	f := newFakeXAPI(t)
	_, err := instance.NewImporter(context.Background(), &integration.Options{}, "xcp-ng-instance", f.params("wrong"))
	assert.Error(t, err)
}

func TestImportSnapshotsAndCloseDestroysSnapshot(t *testing.T) {
	f := newFakeXAPI(t)
	snapshottableVM(f)
	imp := newImporter(t, f)

	_, _ = runImport(imp)
	require.NoError(t, imp.Close(context.Background()))

	assert.Equal(t, [][]any{{vmUUID}}, f.paramsOf("VM.get_by_uuid"))
	snaps := f.paramsOf("VM.snapshot")
	require.Len(t, snaps, 1)
	assert.Equal(t, "OpaqueRef:vm", snaps[0][0])
	assert.True(t, strings.HasPrefix(snaps[0][1].(string), instance.SnapshotPrefix), snaps[0][1])

	// Only the snapshot's disk goes, never the ISO behind its CD drive.
	assert.Equal(t, [][]any{{"OpaqueRef:vdi-disk"}}, f.paramsOf("VDI.destroy"))
	assert.Equal(t, [][]any{{"OpaqueRef:snap"}}, f.paramsOf("VM.destroy"))
	called := f.called()
	assert.Less(t, slices.Index(called, "VDI.destroy"), slices.Index(called, "VM.destroy"), called)
	assert.Equal(t, "session.logout", called[len(called)-1])
}

func TestImportRefusesVMThatCannotBeSnapshotted(t *testing.T) {
	for name, record := range map[string]map[string]any{
		"template":    {"is_a_template": true, "allowed_operations": []string{"snapshot"}},
		"snapshot":    {"is_a_snapshot": true, "allowed_operations": []string{"snapshot"}},
		"dom0":        {"is_control_domain": true, "allowed_operations": []string{"snapshot"}},
		"not allowed": {"allowed_operations": []string{"clean_shutdown"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeXAPI(t)
			f.returns("VM.get_by_uuid", "OpaqueRef:vm")
			f.returns("VM.get_record", record)
			imp := newImporter(t, f)

			_, err := runImport(imp)
			require.Error(t, err)
			require.NoError(t, imp.Close(context.Background()))

			assert.Empty(t, f.paramsOf("VM.snapshot"))
			assert.Empty(t, f.paramsOf("VM.destroy"))
		})
	}
}

func TestImportFailsOnUnknownVM(t *testing.T) {
	f := newFakeXAPI(t)
	f.handle("VM.get_by_uuid", func([]any) (any, []string) { return nil, []string{"UUID_INVALID", "VM", vmUUID} })
	imp := newImporter(t, f)

	_, err := runImport(imp)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "UUID_INVALID")
	assert.Empty(t, f.paramsOf("VM.snapshot"))
}

func TestCloseRetriesDestroy(t *testing.T) {
	instance.SetRetryDelay(t, 0)
	f := newFakeXAPI(t)
	snapshottableVM(f)
	var mu sync.Mutex
	failures := 2
	f.handle("VDI.destroy", func([]any) (any, []string) {
		mu.Lock()
		defer mu.Unlock()
		if failures > 0 {
			failures--
			return nil, []string{"VDI_IN_USE", "OpaqueRef:vdi-disk", "destroy"}
		}
		return "", nil
	})
	imp := newImporter(t, f)

	_, _ = runImport(imp)
	require.NoError(t, imp.Close(context.Background()))

	assert.Len(t, f.paramsOf("VDI.destroy"), 3)
	assert.Equal(t, [][]any{{"OpaqueRef:snap"}}, f.paramsOf("VM.destroy"))
}

func TestCloseKeepsSnapshotWhenDiskCannotBeDestroyed(t *testing.T) {
	instance.SetRetryDelay(t, 0)
	f := newFakeXAPI(t)
	snapshottableVM(f)
	f.handle("VDI.destroy", func([]any) (any, []string) {
		return nil, []string{"VDI_IN_USE", "OpaqueRef:vdi-disk", "destroy"}
	})
	imp := newImporter(t, f)

	_, _ = runImport(imp)
	// A snapshot we could not remove does not fail the backup.
	require.NoError(t, imp.Close(context.Background()))

	assert.Len(t, f.paramsOf("VDI.destroy"), 3)
	// The VM record stays so the leftover disk can still be found.
	assert.Empty(t, f.paramsOf("VM.destroy"))
	called := f.called()
	assert.Equal(t, "session.logout", called[len(called)-1])
}

func TestCloseIgnoresFailingVMDestroy(t *testing.T) {
	instance.SetRetryDelay(t, 0)
	f := newFakeXAPI(t)
	snapshottableVM(f)
	f.handle("VM.destroy", func([]any) (any, []string) {
		return nil, []string{"OPERATION_NOT_ALLOWED", "busy"}
	})
	imp := newImporter(t, f)

	_, _ = runImport(imp)
	require.NoError(t, imp.Close(context.Background()))

	assert.Equal(t, [][]any{{"OpaqueRef:vdi-disk"}}, f.paramsOf("VDI.destroy"))
	assert.Len(t, f.paramsOf("VM.destroy"), 3)
}

func TestCloseDestroysSnapshotWithCancelledContext(t *testing.T) {
	f := newFakeXAPI(t)
	snapshottableVM(f)
	imp := newImporter(t, f)
	_, _ = runImport(imp)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, imp.Close(ctx))

	assert.Equal(t, [][]any{{"OpaqueRef:snap"}}, f.paramsOf("VM.destroy"))
}

func TestCloseRefusesToDestroyWhatIsNotASnapshot(t *testing.T) {
	f := newFakeXAPI(t)
	snapshottableVM(f)
	// VM.snapshot answers with the VM itself.
	f.returns("VM.snapshot", "OpaqueRef:vm")
	imp := newImporter(t, f)

	_, _ = runImport(imp)
	require.NoError(t, imp.Close(context.Background()))

	assert.Empty(t, f.paramsOf("VM.destroy"))
	assert.Empty(t, f.paramsOf("VDI.destroy"))
}
