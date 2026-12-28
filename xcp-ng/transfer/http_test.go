package transfer_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
	"github.com/stretchr/testify/require"
)

const session = "OpaqueRef:secret-session"

// endpoint points transfers at a test server, as *xapi.Client does at the
// pool master.
type endpoint struct {
	transfer.Endpoint // for what downloads do not use

	base string
}

func (e endpoint) TransferURL(path string, query url.Values) (*url.URL, error) {
	u, err := url.Parse(e.base + "/" + path)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	q.Set("session_id", session)
	u.RawQuery = q.Encode()
	return u, nil
}

func (endpoint) Transport() http.RoundTripper { return http.DefaultTransport }

func serve(t *testing.T, h http.HandlerFunc) *transfer.HTTP {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return transfer.NewHTTP(endpoint{base: srv.URL})
}

func TestExportRawVDI(t *testing.T) {
	var got *http.Request
	h := serve(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, "disk-bytes")
	})

	rc, err := h.ExportRawVDI(context.Background(), "vdi-uuid", int64(len("disk-bytes")))
	require.NoError(t, err)
	data, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())

	require.Equal(t, "disk-bytes", string(data))
	require.Equal(t, http.MethodGet, got.Method)
	require.Equal(t, "/export_raw_vdi", got.URL.Path)
	require.Equal(t, url.Values{
		"vdi":        {"vdi-uuid"},
		"format":     {"raw"},
		"session_id": {session},
	}, got.URL.Query())
}

func TestExportRawVDIRejectsWrongSize(t *testing.T) {
	for name, size := range map[string]int64{
		"short": 20,
		"long":  5,
	} {
		t.Run(name, func(t *testing.T) {
			h := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "disk-bytes")
			})

			rc, err := h.ExportRawVDI(context.Background(), "vdi-uuid", size)
			require.NoError(t, err)
			defer func() { _ = rc.Close() }()
			_, err = io.ReadAll(rc)

			require.ErrorIs(t, err, transfer.ErrSizeMismatch)
		})
	}
}

func TestExportRawVDIFailsOnHTTPError(t *testing.T) {
	h := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "VDI_IN_USE", http.StatusInternalServerError)
	})

	_, err := h.ExportRawVDI(context.Background(), "vdi-uuid", 10)

	require.ErrorContains(t, err, "HTTP 500")
	require.ErrorContains(t, err, "VDI_IN_USE")
}

func TestExportRawVDIKeepsSessionOutOfErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing listens any more

	_, err := transfer.NewHTTP(endpoint{base: srv.URL}).ExportRawVDI(context.Background(), "vdi-uuid", 10)

	require.Error(t, err)
	require.NotContains(t, err.Error(), session)
}

func TestExportRawVDIStopsWithContext(t *testing.T) {
	h := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())

	rc, err := h.ExportRawVDI(ctx, "vdi-uuid", 1<<20)
	require.NoError(t, err)
	defer func() { _ = rc.Close() }()
	buf := make([]byte, 5)
	_, err = io.ReadFull(rc, buf)
	require.NoError(t, err)
	cancel()
	_, err = io.ReadAll(rc)

	require.ErrorIs(t, err, context.Canceled)
}

func TestExportMetadata(t *testing.T) {
	var got *http.Request
	h := serve(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = io.WriteString(w, "xva")
	})

	rc, err := h.ExportMetadata(context.Background(), "vm-uuid")
	require.NoError(t, err)
	data, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())

	require.Equal(t, "xva", string(data))
	require.Equal(t, http.MethodGet, got.Method)
	require.Equal(t, "/export_metadata", got.URL.Path)
	// Snapshots are left out: our own would be in it.
	require.Equal(t, url.Values{
		"uuid":             {"vm-uuid"},
		"export_snapshots": {"false"},
		"session_id":       {session},
	}, got.URL.Query())
}

func TestExportMetadataFailsOnHTTPError(t *testing.T) {
	h := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "VM_BAD_POWER_STATE", http.StatusInternalServerError)
	})

	_, err := h.ExportMetadata(context.Background(), "vm-uuid")

	require.ErrorContains(t, err, "HTTP 500")
	require.ErrorContains(t, err, "VM_BAD_POWER_STATE")
}

func TestExportMetadataKeepsSessionOutOfErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()

	_, err := transfer.NewHTTP(endpoint{base: srv.URL}).ExportMetadata(context.Background(), "vm-uuid")

	require.Error(t, err)
	require.NotContains(t, err.Error(), session)
}
