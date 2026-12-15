package webdav

import (
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlakarKorp/integration-sdk"
)

// depth is the oracle the fuzzers check the connector against: how many
// levels p is below root, segment by segment, or -1 if it is not below it or
// has a dot or an empty segment left to resolve.  It shares no code with
// contained and childOf.
func depth(root, p string) int {
	if !strings.HasPrefix(p, "/") || strings.Contains(p, "//") {
		return -1
	}
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == '/' })
	}
	rs, ps := split(root), split(p)
	if len(ps) < len(rs) {
		return -1
	}
	for i := range rs {
		if rs[i] != ps[i] {
			return -1
		}
	}
	for _, s := range ps {
		if s == "." || s == ".." {
			return -1
		}
	}
	return len(ps) - len(rs)
}

func FuzzContained(f *testing.F) {
	for _, s := range [][2]string{
		{"/dav/backups", "/a/b"}, {"/dav/backups", "/../../etc/passwd"}, {"/", "/a"},
		{"/dav", "/../dav-evil/x"}, {"/dav", "a/../../dav/x"}, {"/dav/", "//x"}, {"/a", "/.."},
		{"/a", "/%2e%2e/x"}, {"/a", "/b\x00/../.."}, {"/a/b", "/../b/../../a/b/c"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, root, pathname string) {
		root = path.Clean("/" + root) // what Root() hands contained
		got, err := contained(root, pathname)
		if err != nil {
			return
		}
		if depth(root, got) < 0 {
			t.Fatalf("contained(%q, %q) = %q, outside the root", root, pathname, got)
		}
		if got != path.Clean(got) {
			t.Fatalf("contained(%q, %q) = %q, not clean", root, pathname, got)
		}
	})
}

func FuzzChildOf(f *testing.F) {
	for _, s := range [][2]string{
		{"/root", "/root/a"}, {"/root", "/root"}, {"/root", "/rootkit/a"}, {"/", "/a"},
		{"/root", "/"}, {"/root/a", "/root"}, {"/", "/"}, {"/a", "/a/../b"}, {"/root", "/root/a/b"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, dir, p string) {
		// both are path.Clean'ed absolute paths where walkdir calls it
		dir, p = path.Clean("/"+dir), path.Clean("/"+p)
		if got, want := childOf(dir, p), depth(dir, p) == 1; got != want {
			t.Fatalf("childOf(%q, %q) = %v, want %v", dir, p, got, want)
		}
	})
}

// fuzzDAV is a server whose PROPFIND answers are whatever the fuzzer says.
type fuzzDAV struct {
	mu       sync.Mutex
	requests int
	limit    int

	hrefs []string // members answered to every Depth: 1; "{}" is the request path
	raw   []byte   // or, when not nil, the verbatim body
}

func answer(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": {"application/xml"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func xmlText(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (d *fuzzDAV) Do(req *http.Request) (*http.Response, error) {
	d.mu.Lock()
	d.requests++
	n := d.requests
	d.mu.Unlock()

	// an endless tree is a legitimate answer, and so is one whose names
	// double at every level; cut both off so the walk ends
	if req.Method != "PROPFIND" || n > d.limit || len(req.URL.Path) > 4096 {
		return answer(http.StatusNotFound, ""), nil
	}

	self := req.URL.Path
	if req.Header.Get("Depth") == "0" {
		return answer(http.StatusMultiStatus, multistatus(xmlText(collection(self)))), nil
	}
	if d.raw != nil {
		return answer(http.StatusMultiStatus, string(d.raw)), nil
	}

	members := []string{xmlText(collection(self))}
	for _, h := range d.hrefs {
		members = append(members, xmlText(strings.ReplaceAll(h, "{}", strings.TrimSuffix(self, "/"))))
	}
	return answer(http.StatusMultiStatus, multistatus(members...)), nil
}

func fuzzImport(t *testing.T, root string, srv *fuzzDAV) {
	loc := (&url.URL{Scheme: "dav", Host: "dav.test", Path: "/" + root}).String()
	w, err := New(t.Context(), &integration.Options{MaxConcurrency: 1}, "dav",
		map[string]string{"location": loc, "insecure": "true"}, srv)
	if err != nil {
		t.Skip()
	}

	records := make(chan *integration.Record)
	var ok []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		for r := range records {
			if r.Err == nil {
				ok = append(ok, r.Pathname)
			}
		}
	}()

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = w.Import(t.Context(), records, nil)
	}()
	select {
	case <-finished:
	case <-time.After(20 * time.Second):
		t.Fatalf("walk of %q did not terminate (%d requests)", w.Root(), srv.requests)
	}
	<-done

	// the records make a tree: the root first, every other one below it
	// and after its parent, none twice
	seen := map[string]bool{}
	for i, p := range ok {
		if d := depth(w.Root(), p); d < 0 || (d == 0) != (i == 0) {
			t.Fatalf("record %d is %q, root is %q", i, p, w.Root())
		}
		if p != path.Clean(p) {
			t.Fatalf("record %q is not a clean path", p)
		}
		if i != 0 && !seen[path.Dir(p)] {
			t.Fatalf("record %q has no record for its parent %q", p, path.Dir(p))
		}
		if seen[p] {
			t.Fatalf("record %q returned twice", p)
		}
		seen[p] = true
	}
}

// FuzzWalk: the server picks the hrefs it lists as members of every
// collection.  Whatever it says, the walk ends and what it records is a
// tree below the root.
func FuzzWalk(f *testing.F) {
	for _, s := range [][2]string{
		{"root", "{}/a/\n{}/x"},
		{"root", "/root/\n/\n/etc/passwd\n/root/../etc/x\n/rootkit/x"},
		{"root", "{}/%2e%2e/%2e%2e/etc/x\n{}/a%2f..%2f..%2fb\nhttp://evil.test/root/y"},
		{"", "{}/a/\n/a/b/c/d"},
		{"a/b", "//evil.test/a/b/c\n{}/./x\n{}//y/\n{}/z?q#f\n{}/\x00"},
		{"root", "{}/d/\n{}/d/\n{}/d"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, root, hrefs string) {
		fuzzImport(t, root, &fuzzDAV{limit: 64, hrefs: strings.Split(hrefs, "\n")})
	})
}

// FuzzWalkRaw: same, with the whole multistatus body in the fuzzer's hands.
func FuzzWalkRaw(f *testing.F) {
	f.Add("root", []byte(multistatus("/root/", "/root/a/", "/root/x")))
	f.Add("root", []byte(multistatus("/root/", "/", "/etc/passwd")))
	f.Add("root", []byte(`<?xml version="1.0"?><D:multistatus xmlns:D="DAV:"><D:response><D:href>/root/x</D:href></D:response></D:multistatus>`))
	f.Add("root", []byte(`<D:multistatus xmlns:D="DAV:"><D:response><D:href>/root/a</D:href><D:href>/root/b</D:href><D:status>HTTP/1.1 404 Not Found</D:status></D:response>`))
	f.Add("", []byte{})
	f.Fuzz(func(t *testing.T, root string, body []byte) {
		if body == nil {
			body = []byte{}
		}
		fuzzImport(t, root, &fuzzDAV{limit: 64, raw: body})
	})
}

// recorder accepts every MKCOL and PUT and keeps what was asked of it.
type recorder struct {
	mu   sync.Mutex
	reqs []*http.Request
	puts map[string][]byte
}

func (r *recorder) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, req)

	switch req.Method {
	case "PROPFIND":
		return answer(http.StatusNotFound, ""), nil
	case http.MethodPut:
		r.puts[req.URL.Path] = body
	}
	return answer(http.StatusCreated, ""), nil
}

// FuzzExport: whatever pathname a snapshot hands the exporter, every request
// it sends stays below the root, on the wire as well as in the URL struct.
func FuzzExport(f *testing.F) {
	for _, s := range []struct {
		root, pathname string
		dir            bool
	}{
		{"dav/backups", "/a/b", false}, {"dav/backups", "/../../etc/passwd", false},
		{"dav", "/a?x=1#frag", false}, {"dav", "/%2e%2e/%2e%2e/x", true}, {"", "/a", true},
		{"dav", "//evil.test/x", false}, {"dav", "/a/../../dav-evil", true}, {"dav", "/x\r\nHost: evil", false},
		{"dav", "/a;b/c%2Fd/e f", false}, {"dav", "\\..\\..\\x", false}, {"dav", "", true},
	} {
		f.Add(s.root, s.pathname, s.dir)
	}
	f.Fuzz(func(t *testing.T, root, pathname string, dir bool) {
		srv := &recorder{puts: map[string][]byte{}}
		loc := (&url.URL{Scheme: "dav", Host: "dav.test", Path: "/" + root}).String()
		w, err := New(t.Context(), &integration.Options{MaxConcurrency: 1}, "dav",
			map[string]string{"location": loc, "insecure": "true"}, srv)
		if err != nil {
			t.Skip()
		}

		const content = "payload"
		rec := &integration.Record{
			Pathname: pathname,
			FileInfo: integration.FileInfo{Lname: path.Base(pathname), Lmode: 0644, Lsize: int64(len(content))},
		}
		if dir {
			rec.FileInfo.Lmode = fs.ModeDir | 0755
			rec.FileInfo.Lsize = 0
		} else {
			rec.Reader = io.NopCloser(strings.NewReader(content))
		}

		records := make(chan *integration.Record, 1)
		records <- rec
		close(records)
		results := make(chan *integration.Result, 1)

		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		if err := w.Export(ctx, nil, records, results); err != nil {
			t.Fatalf("Export: %v", err)
		}
		res := <-results

		for _, req := range srv.reqs {
			if req.URL.Host != "dav.test" {
				t.Fatalf("%s sent to host %q", req.Method, req.URL.Host)
			}
			wire, err := url.ParseRequestURI(req.URL.RequestURI())
			if err != nil {
				t.Fatalf("%s %q: unparseable request line: %v", req.Method, req.URL.RequestURI(), err)
			}
			if wire.RawQuery != "" || req.URL.Fragment != "" {
				t.Fatalf("%s %q: pathname %q leaked into the query or fragment", req.Method, req.URL.RequestURI(), pathname)
			}
			p := strings.TrimSuffix(wire.Path, "/")
			if p == "" {
				p = "/"
			}
			if depth(w.Root(), p) < 0 {
				t.Fatalf("%s %q for pathname %q is outside the root %q", req.Method, wire.Path, pathname, w.Root())
			}
		}

		if res.Err == nil && !dir {
			if len(srv.puts) != 1 {
				t.Fatalf("%q reported written, %d PUT seen", pathname, len(srv.puts))
			}
			for p, body := range srv.puts {
				if string(body) != content {
					t.Fatalf("PUT %q carried %q", p, body)
				}
			}
		}
	})
}
