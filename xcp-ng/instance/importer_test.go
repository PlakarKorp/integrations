package instance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/instance"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeXAPI accepts root/secret and records the methods it was called with.
type fakeXAPI struct {
	*httptest.Server
	mu      sync.Mutex
	methods []string
}

func newFakeXAPI(t *testing.T) *fakeXAPI {
	t.Helper()
	f := &fakeXAPI{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
			Params []any  `json:"params"`
			ID     uint64 `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.methods = append(f.methods, req.Method)
		f.mu.Unlock()

		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		switch {
		case req.Method == "session.login_with_password" && req.Params[0] == "root" && req.Params[1] == "secret":
			resp["result"] = "OpaqueRef:session"
		case req.Method == "session.login_with_password":
			resp["error"] = map[string]any{"code": 1, "message": "SESSION_AUTHENTICATION_FAILED", "data": []string{"SESSION_AUTHENTICATION_FAILED"}}
		default:
			resp["result"] = ""
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeXAPI) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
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
