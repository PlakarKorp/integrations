package webdav

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/emersion/go-webdav"
	"github.com/stretchr/testify/require"
)

// apacheLike wraps a webdav handler with the one habit of Apache mod_dav
// that broke this connector: a PROPFIND or MKCOL on an existing collection
// named without a trailing slash is answered with a 301 to the slashed form.
func apacheLike(fsys webdav.FileSystem) http.Handler {
	h := &webdav.Handler{FileSystem: fsys}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == "PROPFIND" || r.Method == "MKCOL") && !strings.HasSuffix(r.URL.Path, "/") {
			if fi, err := fsys.Stat(r.Context(), r.URL.Path); err == nil && fi.IsDir {
				http.Redirect(w, r, r.URL.Path+"/", http.StatusMovedPermanently)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

func hostOf(srv *httptest.Server) string {
	return strings.TrimPrefix(srv.URL, "http://")
}

// collect runs Import and returns the records by pathname, the error
// records apart since a pathname may well get both.
func collect(t *testing.T, w *WebDAV) (map[string]*integration.Record, map[string]error, error) {
	t.Helper()

	records := make(chan *integration.Record)
	seen := make(map[string]*integration.Record)
	failed := make(map[string]error)
	done := make(chan struct{})

	go func() {
		for record := range records {
			if record.Err != nil {
				failed[record.Pathname] = record.Err
				continue
			}
			seen[record.Pathname] = record
		}
		close(done)
	}()

	_, err := w.Import(t.Context(), records, nil)
	<-done
	return seen, failed, err
}

func TestPingApache(t *testing.T) {
	srv := httptest.NewServer(apacheLike(&testFS{backing: testdata, prefix: "testdata"}))
	defer srv.Close()

	w, err := newwebdav(t.Context(), nil, "dav", "true", hostOf(srv)+"/epsilon")
	require.NoError(t, err)
	require.NoError(t, w.Ping(t.Context()), "a collection named without a trailing slash")
	require.Equal(t, "/epsilon", w.Root())

	w, err = newwebdav(t.Context(), nil, "dav", "true", hostOf(srv)+"/alpha")
	require.NoError(t, err)
	require.NoError(t, w.Ping(t.Context()), "a single file")

	w, err = newwebdav(t.Context(), nil, "dav", "true", hostOf(srv)+"/nonexistent")
	require.NoError(t, err)
	require.Error(t, w.Ping(t.Context()))
}

func TestImportApache(t *testing.T) {
	srv := httptest.NewServer(apacheLike(&testFS{backing: testdata, prefix: "testdata"}))
	defer srv.Close()

	w, err := newwebdav(t.Context(), nil, "dav", "true", hostOf(srv))
	require.NoError(t, err)

	seen, failed, err := collect(t, w)
	require.NoError(t, err)
	require.Empty(t, failed)

	for _, item := range contents {
		record, ok := seen[item.name]
		require.True(t, ok, "%q not returned by the importer", item.name)
		require.Equal(t, item.dir, record.FileInfo.IsDir(), item.name)
		if item.dir {
			require.Equal(t, fs.FileMode(0755), record.FileInfo.Mode().Perm(), "%s: a restored directory must stay traversable", item.name)
			continue
		}
		buf, err := io.ReadAll(record.Reader)
		require.NoError(t, err)
		_ = record.Close()
		require.Equal(t, item.content, string(buf))
		delete(seen, item.name)
	}
}

// TestExportIntoExistingCollection restores into a destination whose root,
// and one of whose directories, already exist: Apache answers the MKCOL
// with a 405, which must not fail the restore.
func TestExportIntoExistingCollection(t *testing.T) {
	testfs := &testFS{overlay: map[string]item{
		"/":        dir("/"),
		"/epsilon": dir("/epsilon"),
	}}
	srv := httptest.NewServer(apacheLike(testfs))
	defer srv.Close()

	w, err := newwebdav(t.Context(), nil, "dav", "true", hostOf(srv))
	require.NoError(t, err)

	records := make(chan *integration.Record)
	results := make(chan *integration.Result)
	done := make(chan struct{})
	failed := make(map[string]error)

	go func() {
		defer close(records)
		for _, item := range contents {
			rec := &integration.Record{
				Pathname: item.name,
				FileInfo: integration.FileInfo{Lname: path.Base(item.name), LmodTime: time.Now()},
			}
			if item.dir {
				rec.FileInfo.Lmode = fs.ModeDir | 0755
			} else {
				rec.Reader = io.NopCloser(strings.NewReader(item.content))
				rec.FileInfo.Lsize = int64(len(item.content))
			}
			records <- rec
		}
	}()
	go func() {
		for result := range results {
			if result.Err != nil {
				failed[result.Record.Pathname] = result.Err
			}
		}
		close(done)
	}()

	require.NoError(t, w.Export(t.Context(), nil, records, results))
	<-done
	require.Empty(t, failed)

	for _, item := range contents {
		got, ok := testfs.overlay[item.name]
		require.True(t, ok, "%q missing on the remote", item.name)
		require.Equal(t, item.dir, got.dir, item.name)
		if !item.dir {
			require.Equal(t, item.content, got.content, item.name)
		}
	}
}

// TestExportFileOverCollection: a record that is a directory in the snapshot
// but a plain file on the destination is an error, not a silent skip.
func TestExportDirOverFile(t *testing.T) {
	testfs := &testFS{overlay: map[string]item{
		"/":      dir("/"),
		"/gamma": file("/gamma"),
	}}
	srv := httptest.NewServer(apacheLike(testfs))
	defer srv.Close()

	w, err := newwebdav(t.Context(), nil, "dav", "true", hostOf(srv))
	require.NoError(t, err)

	records := make(chan *integration.Record, 1)
	records <- &integration.Record{
		Pathname: "/gamma",
		FileInfo: integration.FileInfo{Lname: "gamma", Lmode: fs.ModeDir | 0755, LmodTime: time.Now()},
	}
	close(records)

	results := make(chan *integration.Result, 1)
	require.NoError(t, w.Export(t.Context(), nil, records, results))
	res := <-results
	require.Error(t, res.Err)
	require.Contains(t, res.Err.Error(), "not a collection")
}

// TestNoRedirect: net/http turns a redirected PUT into a GET of the target
// and reports its 200 as success; a restore that got redirected would then
// "succeed" without writing a byte.  The connector must surface the 3xx.
func TestNoRedirect(t *testing.T) {
	var puts, gets int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			puts++
			http.Redirect(w, r, "/elsewhere"+r.URL.Path, http.StatusMovedPermanently)
		case http.MethodGet:
			gets++
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusMultiStatus)
		}
	}))
	defer srv.Close()

	w, err := newwebdav(t.Context(), nil, "dav", "true", hostOf(srv))
	require.NoError(t, err)

	records := make(chan *integration.Record, 1)
	records <- &integration.Record{
		Pathname: "/alpha",
		Reader:   io.NopCloser(strings.NewReader("alpha\n")),
		FileInfo: integration.FileInfo{Lname: "alpha", Lmode: 0644, Lsize: 6, LmodTime: time.Now()},
	}
	close(records)

	results := make(chan *integration.Result, 1)
	require.NoError(t, w.Export(t.Context(), nil, records, results))
	res := <-results
	require.Error(t, res.Err, "a redirected PUT must not be reported as written")
	require.Equal(t, 1, puts)
	require.Equal(t, 0, gets, "the redirect must not be followed")
}

// TestNoCredentialDowngrade: a davs:// server redirecting to http:// on the
// same host would, with redirects followed, be sent the Authorization header
// in the clear.  Nothing must be sent to the redirect target at all.
func TestNoCredentialDowngrade(t *testing.T) {
	var hits int
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
	}))
	defer plain.Close()

	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusMovedPermanently)
	}))
	defer tls.Close()

	// the test TLS server's certificate is not trusted by the default
	// transport, so hand it one that trusts it, with our redirect policy.
	client := tls.Client()
	client.CheckRedirect = noRedirect

	params := map[string]string{
		"location": "davs://" + strings.TrimPrefix(tls.URL, "https://"),
		"username": "user",
		"password": "secret",
	}
	w, err := New(t.Context(), &integration.Options{MaxConcurrency: 1}, "davs", params, client)
	require.NoError(t, err)

	require.Error(t, w.Ping(t.Context()))
	require.Equal(t, 0, hits, "nothing may be sent to the http:// target")
}

// multistatus hand-writes a PROPFIND answer so that the server can lie.
func multistatus(members ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:">`)
	for _, m := range members {
		kind := `<D:resourcetype><D:collection/></D:resourcetype>`
		if !strings.HasSuffix(m, "/") {
			kind = `<D:resourcetype/><D:getcontentlength>1</D:getcontentlength>`
		}
		fmt.Fprintf(&b, `<D:response><D:href>%s</D:href><D:propstat><D:prop>%s<D:getlastmodified>Mon, 01 Jan 2024 00:00:00 GMT</D:getlastmodified></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`, m, kind)
	}
	b.WriteString(`</D:multistatus>`)
	return b.String()
}

// TestWalkRefusesEscapingMembers: a server that lists its parent, a sibling
// or an unrelated path as a member of a collection used to have those walked
// in place (and, for the parent, forever).
func TestWalkRefusesEscapingMembers(t *testing.T) {
	var propfinds int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		propfinds++
		var members []string
		switch strings.TrimSuffix(r.URL.Path, "/") {
		case "/root":
			members = []string{"/root/", "/root/a/", "/root/x"}
		case "/root/a":
			members = []string{"/root/a/", "/root/", "/root/x", "/etc/passwd", "/root/a/ok"}
		default:
			members = []string{r.URL.Path}
		}
		if r.Header.Get("Depth") == "0" {
			members = members[:1]
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, multistatus(members...))
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	w, err := New(ctx, &integration.Options{MaxConcurrency: 1}, "dav",
		map[string]string{"location": "dav://" + hostOf(srv) + "/root", "insecure": "true"}, nil)
	require.NoError(t, err)

	seen, failed, err := collect(t, w)
	require.NoError(t, err)
	require.Less(t, propfinds, 10, "the walk must terminate")

	for _, p := range []string{"/root", "/root/a", "/root/x", "/root/a/ok"} {
		_, ok := seen[p]
		require.True(t, ok, "%s missing", p)
	}
	require.Len(t, seen, 4, "nothing but the real members may be recorded")

	// /root and /root/x are legitimate members of /root and, wrongly,
	// listed under /root/a too; /etc/passwd is only ever listed there.
	for _, p := range []string{"/root", "/root/x", "/etc/passwd"} {
		require.Error(t, failed[p], "%s listed as a member of /root/a must be reported", p)
	}
	require.Len(t, failed, 3)
}

// TestWalkDirectMembersOnce: a server that lists a deeper descendant as a
// member, or a member twice, used to have the first recorded without its
// parents and the second recorded twice.
func TestWalkDirectMembersOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var members []string
		switch strings.TrimSuffix(r.URL.Path, "/") {
		case "/root":
			members = []string{"/root/", "/root/a/", "/root/a/ok", "/root/ghost/file", "/root/x", "/root/x"}
		case "/root/a":
			members = []string{"/root/a/", "/root/a/ok"}
		default:
			members = []string{r.URL.Path}
		}
		if r.Header.Get("Depth") == "0" {
			members = members[:1]
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, multistatus(members...))
	}))
	defer srv.Close()

	w, err := newwebdav(t.Context(), nil, "dav", "true", hostOf(srv)+"/root")
	require.NoError(t, err)

	records := make(chan *integration.Record)
	var recorded []string
	failed := make(map[string]error)
	done := make(chan struct{})
	go func() {
		for record := range records {
			if record.Err != nil {
				failed[record.Pathname] = record.Err
				continue
			}
			recorded = append(recorded, record.Pathname)
		}
		close(done)
	}()

	_, err = w.Import(t.Context(), records, nil)
	<-done
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"/root", "/root/a", "/root/a/ok", "/root/x"}, recorded)

	require.Error(t, failed["/root/ghost/file"], "a descendant listed above its parent must be reported")
	require.Error(t, failed["/root/a/ok"], "even one its own parent lists too")
	require.Len(t, failed, 2)
}
