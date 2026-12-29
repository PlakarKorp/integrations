package transfer_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
	"github.com/stretchr/testify/require"
)

// newDisk returns transfers logged in to sim and an empty disk on sr.
func newDisk(t *testing.T, sim *simulator.Simulator, sr simulator.Object, size int64) (*transfer.HTTP, xenapi.VDIRef) {
	t.Helper()
	ctx := context.Background()
	rpc, err := xapi.New(xapi.Config{URL: sim.URL, User: simulator.User, Password: simulator.Password, AllowHTTP: true})
	require.NoError(t, err)
	require.NoError(t, rpc.Login(ctx))
	t.Cleanup(func() { require.NoError(t, rpc.Logout(ctx)) })
	vdi, err := xenapi.New(rpc).VDI.Create(ctx, xenapi.NewVDI{NameLabel: "root", SR: xenapi.SRRef(sr.Ref), VirtualSize: size})
	require.NoError(t, err)
	return transfer.NewHTTP(rpc), vdi
}

func TestImportRawVDI(t *testing.T) {
	sim := simulator.New(t)
	contents := make([]byte, 5<<20)
	_, _ = rand.Read(contents)
	h, vdi := newDisk(t, sim, sim.LocalSR, int64(len(contents)))

	require.NoError(t, h.ImportRawVDI(context.Background(), vdi, int64(len(contents)), bytes.NewReader(contents)))

	require.True(t, bytes.Equal(contents, sim.Contents(string(vdi))))
	require.Empty(t, sim.Refs("task"))
}

// An SR may round a disk up, so the backup can be smaller than the disk.
func TestImportRawVDIIntoLargerDisk(t *testing.T) {
	sim := simulator.New(t)
	h, vdi := newDisk(t, sim, sim.LocalSR, 8)

	require.NoError(t, h.ImportRawVDI(context.Background(), vdi, 4, strings.NewReader("disk")))

	require.Equal(t, "disk", string(sim.Contents(string(vdi))))
}

func TestImportRawVDIRejectsWrongSize(t *testing.T) {
	for name, tc := range map[string]struct {
		contents string
		size     int64
	}{
		"contents short of size":  {"dis", 4},
		"contents past size":      {"disk+", 4},
		"size larger than disk":   {"disk+", 5},
		"no contents to be found": {"", 0},
	} {
		t.Run(name, func(t *testing.T) {
			sim := simulator.New(t)
			h, vdi := newDisk(t, sim, sim.LocalSR, 4)

			err := h.ImportRawVDI(context.Background(), vdi, tc.size, strings.NewReader(tc.contents))

			require.ErrorIs(t, err, transfer.ErrSizeMismatch)
			require.Empty(t, sim.Refs("task"))
		})
	}
}

func TestImportRawVDIReportsReadError(t *testing.T) {
	sim := simulator.New(t)
	h, vdi := newDisk(t, sim, sim.LocalSR, 8)
	broken := errors.New("store went away")

	err := h.ImportRawVDI(context.Background(), vdi, 8, io.MultiReader(strings.NewReader("disk"), iotest.ErrReader(broken)))

	require.ErrorIs(t, err, broken)
	require.Empty(t, sim.Refs("task"))
}

// The caller destroys the disk next, which XAPI refuses while it is still
// busy with the upload.
// onceReader returns its contents together with err, then EOF.
type onceReader struct {
	contents string
	err      error
}

func (r *onceReader) Read(p []byte) (int, error) {
	if r.contents == "" {
		return 0, io.EOF
	}
	n := copy(p, r.contents)
	r.contents = r.contents[n:]
	return n, r.err
}

func TestImportRawVDIWithAnErrorOnTheLastBytes(t *testing.T) {
	sim := simulator.New(t)
	h, vdi := newDisk(t, sim, sim.LocalSR, 4)
	broken := errors.New("checksum mismatch")

	require.ErrorIs(t, h.ImportRawVDI(context.Background(), vdi, 4, &onceReader{"disk", broken}), broken)
	require.NoError(t, h.ImportRawVDI(context.Background(), vdi, 4, &onceReader{"disk", io.EOF}))
}

func TestImportRawVDIWaitsForACutShortUploadToEnd(t *testing.T) {
	sim := simulator.New(t)
	h, vdi := newDisk(t, sim, sim.LocalSR, 8)
	ended := false
	sim.InterceptHTTP("import_raw_vdi", func(_ http.ResponseWriter, r *http.Request, _ http.Handler) {
		_, _ = io.Copy(io.Discard, r.Body)
		task := r.URL.Query().Get("task_id")
		time.AfterFunc(50*time.Millisecond, func() {
			sim.Update(task, map[string]any{"status": "failure"})
		})
	})
	sim.Intercept("task.destroy", func(params []any, next simulator.Handler) (any, error) {
		ended = sim.Record(params[0].(string))["status"] == "failure"
		return next(params)
	})

	err := h.ImportRawVDI(context.Background(), vdi, 8, strings.NewReader("disk"))

	require.ErrorIs(t, err, transfer.ErrSizeMismatch)
	require.True(t, ended, "the task was destroyed while pending")
	require.Empty(t, sim.Refs("task"))
}

// The write can still fail once the host has answered 200.
func TestImportRawVDIFailsWithItsTask(t *testing.T) {
	sim := simulator.New(t)
	h, vdi := newDisk(t, sim, sim.LocalSR, 4)
	sim.InterceptHTTP("import_raw_vdi", func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		next.ServeHTTP(w, r)
		sim.Update(r.URL.Query().Get("task_id"), map[string]any{
			"status": "failure", "error_info": []string{"VDI_IO_ERROR", "Device I/O errors"},
		})
	})

	err := h.ImportRawVDI(context.Background(), vdi, 4, strings.NewReader("disk"))

	require.True(t, xapi.IsCode(err, "VDI_IO_ERROR"), "got %v", err)
	require.Empty(t, sim.Refs("task"))
}

func TestImportRawVDIWaitsForItsTask(t *testing.T) {
	sim := simulator.New(t)
	h, vdi := newDisk(t, sim, sim.LocalSR, 4)
	sim.InterceptHTTP("import_raw_vdi", func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		next.ServeHTTP(w, r)
		sim.Update(r.URL.Query().Get("task_id"), map[string]any{"status": "pending"})
	})
	polls := 0
	sim.Intercept("task.get_record", func(params []any, next simulator.Handler) (any, error) {
		if polls++; polls == 2 {
			sim.Update(params[0].(string), map[string]any{"status": "success"})
		}
		return next(params)
	})

	require.NoError(t, h.ImportRawVDI(context.Background(), vdi, 4, strings.NewReader("disk")))

	require.Equal(t, 2, polls)
}

func TestImportRawVDIGoesToAHostWithTheSR(t *testing.T) {
	sim := simulator.New(t)
	sr := sim.AddSR(simulator.SR{Hosts: []simulator.Object{sim.AddHost(simulator.Host{})}})
	h, vdi := newDisk(t, sim, sr, 4)

	require.NoError(t, h.ImportRawVDI(context.Background(), vdi, 4, strings.NewReader("disk")))

	require.Equal(t, "disk", string(sim.Contents(string(vdi))))
	require.Len(t, sim.CallsTo("import_raw_vdi"), 1)
}

func TestImportRawVDIFailsWithoutAHost(t *testing.T) {
	sim := simulator.New(t)
	for _, pbd := range sim.Refs("PBD") {
		sim.Update(pbd, map[string]any{"currently_attached": false})
	}
	h, vdi := newDisk(t, sim, sim.LocalSR, 4)

	err := h.ImportRawVDI(context.Background(), vdi, 4, strings.NewReader("disk"))

	require.ErrorContains(t, err, "no host can use the disk's SR")
	require.Empty(t, sim.CallsTo("import_raw_vdi"))
}

// Following it would send a GET without the disk, and may well get a 200.
func TestImportRawVDIDoesNotFollowRedirects(t *testing.T) {
	sim := simulator.New(t)
	h, vdi := newDisk(t, sim, sim.LocalSR, 4)
	sim.InterceptHTTP("import_raw_vdi", func(w http.ResponseWriter, r *http.Request, _ http.Handler) {
		http.Redirect(w, r, sim.URL+"/elsewhere", http.StatusFound)
	})

	err := h.ImportRawVDI(context.Background(), vdi, 4, strings.NewReader("disk"))

	require.ErrorContains(t, err, "HTTP 302")
}

func TestImportRawVDIStopsWithContext(t *testing.T) {
	sim := simulator.New(t)
	h, vdi := newDisk(t, sim, sim.LocalSR, 8)
	ctx, cancel := context.WithCancel(context.Background())
	source, disk := io.Pipe()
	go func() {
		_, _ = io.WriteString(disk, "disk")
		cancel()
		_ = disk.CloseWithError(ctx.Err())
	}()

	err := h.ImportRawVDI(ctx, vdi, 8, source)

	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, sim.Refs("task"))
}

func TestImportRawVDIKeepsSessionOutOfErrors(t *testing.T) {
	sim := simulator.New(t)
	h, vdi := newDisk(t, sim, sim.LocalSR, 4)
	var session string
	sim.InterceptHTTP("import_raw_vdi", func(_ http.ResponseWriter, r *http.Request, _ http.Handler) {
		session = r.URL.Query().Get("session_id")
		sim.Update(r.URL.Query().Get("task_id"), map[string]any{"status": "failure"})
		panic(http.ErrAbortHandler) // drops the connection
	})

	err := h.ImportRawVDI(context.Background(), vdi, 4, strings.NewReader("disk"))

	require.Error(t, err)
	require.NotEmpty(t, session)
	require.NotContains(t, err.Error(), session)
}
