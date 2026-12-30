package importer

import (
	"context"
	"io"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlakarKorp/go-nfs/vfs"
	"github.com/PlakarKorp/go-nfs/vfs/memfs"
	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/exclude"
	"github.com/PlakarKorp/integrations/nfs/internal/nfstest"
)

// renamingFS is a server that lies about the names in its directories:
// the i-th entry of every listing is given names[i].
type renamingFS struct {
	vfs.FS

	mu    sync.Mutex
	names []string
}

func (r *renamingFS) rename(names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = names
}

func (r *renamingFS) ReadDir(ctx context.Context, dir vfs.Handle, cookie uint64, verf [8]byte, count int) ([]vfs.DirEntry, [8]byte, bool, error) {
	entries, verf, eof, err := r.FS.ReadDir(ctx, dir, cookie, verf, count)
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range entries {
		if i < len(r.names) {
			entries[i].Name = r.names[i]
		}
	}
	return entries, verf, eof, err
}

// hostile serves /data holding a directory, a file and a symlink, in that
// order, under names of the server's choosing.
func hostile(t testing.TB, v nfstest.Version) (*renamingFS, *nfstest.Export) {
	t.Helper()
	srv := &renamingFS{FS: memfs.New(0, 0)}
	fsys := nfstest.MountFS(t, v, srv)
	ctx := context.Background()
	for _, err := range []error{
		fsys.MkdirAll(ctx, "data/a-dir/below", 0o755),
		fsys.WriteFile(ctx, "data/b-file", []byte("content"), 0o644),
		fsys.Symlink(ctx, "b-file", "data/c-link"),
		fsys.WriteFile(ctx, "outside", []byte("outside the root"), 0o644),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return srv, fsys
}

// walked imports /data and returns its records in order, failing the test
// if the walk does not come to an end.
func walked(t testing.TB, fsys *nfstest.Export) []*integration.Record {
	t.Helper()
	imp := &Importer{fs: fsys.Conn, rootDir: "/data", excludes: exclude.NewRuleSet()}

	// The records read their content under ctx.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	records := make(chan *integration.Record)
	go func() { _, _ = imp.Import(ctx, records, nil) }()

	var out []*integration.Record
	for r := range records {
		out = append(out, r)
		if len(out) > 1000 {
			cancel()
			t.Fatalf("the walk does not end: %d records, the last one %q", len(out), r.Pathname)
		}
	}
	if ctx.Err() != nil {
		t.Fatal("the walk did not end in time")
	}
	return out
}

// checkRecords checks what no server may make an import emit: a record
// outside the root or an unclean pathname.
func checkRecords(t testing.TB, recs []*integration.Record) {
	t.Helper()
	for _, r := range recs {
		p := r.Pathname
		if p != "/data" && !strings.HasPrefix(p, "/data/") {
			t.Errorf("record %q is outside the root", p)
		}
		if p != path.Clean(p) || strings.ContainsRune(p, 0) {
			t.Errorf("record %q is not a clean pathname", p)
		}
	}
}

func TestImportReportsNamesThatAreNotOneComponent(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		for _, name := range []string{"x/..", "../outside", "..//", "a-dir/below", "/", "/etc", "nul\x00byte", "x/../../outside"} {
			t.Run(name, func(t *testing.T) {
				srv, fsys := hostile(t, v)
				srv.rename(name)

				recs := walked(t, fsys)
				checkRecords(t, recs)

				var reported bool
				for _, r := range recs {
					reported = reported || r.Err != nil
				}
				if !reported {
					t.Errorf("the entry named %q was not reported as an error", name)
				}
				// The entries with honest names are still imported.
				var names []string
				for _, r := range recs {
					if r.Err == nil {
						names = append(names, r.Pathname)
					}
				}
				if got, want := strings.Join(names, " "), "/data /data/b-file /data/c-link"; got != want {
					t.Errorf("imported %q, want %q", got, want)
				}
			})
		}
	})
}

// swappingFS is a server on which someone else swaps entries as soon as the
// first directory listing is complete.
type swappingFS struct {
	vfs.FS

	once sync.Once
	swap func()
}

func (s *swappingFS) ReadDir(ctx context.Context, dir vfs.Handle, cookie uint64, verf [8]byte, count int) ([]vfs.DirEntry, [8]byte, bool, error) {
	entries, verf, eof, err := s.FS.ReadDir(ctx, dir, cookie, verf, count)
	if eof {
		s.once.Do(s.swap)
	}
	return entries, verf, eof, err
}

// What was listed is swapped for symlinks leading out of the root before it
// is walked or read: the backup must not take what the symlinks point to.
func TestImportIgnoresSymlinksSwappedInAfterListing(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		mem := memfs.New(0, 0)
		srv := &swappingFS{FS: mem}
		fsys := nfstest.MountFS(t, v, srv)
		ctx := context.Background()
		for _, err := range []error{
			fsys.MkdirAll(ctx, "data/dir", 0o755),
			fsys.WriteFile(ctx, "data/file", []byte("content"), 0o644),
			fsys.MkdirAll(ctx, "private", 0o700),
			fsys.WriteFile(ctx, "private/key", []byte("secret"), 0o600),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		srv.swap = func() {
			data, _, err := mem.Lookup(ctx, mem.Root(), "data")
			if err != nil {
				t.Error(err)
				return
			}
			err = mem.Rename(ctx, data, "dir", data, "dir.moved")
			if err == nil {
				_, _, err = mem.Symlink(ctx, data, "dir", "/private", &vfs.SetAttr{})
			}
			if err == nil {
				err = mem.Rename(ctx, data, "file", data, "file.moved")
			}
			if err == nil {
				_, _, err = mem.Symlink(ctx, data, "file", "/private/key", &vfs.SetAttr{})
			}
			if err != nil {
				t.Error(err)
			}
		}

		var refused bool
		for _, r := range walked(t, fsys) {
			switch {
			case strings.HasPrefix(r.Pathname, "/data/dir/"):
				t.Errorf("%s was walked through a symlink", r.Pathname)
			case r.Pathname == "/data/dir" && r.Err != nil:
				refused = true
			case r.Pathname == "/data/file":
				if data, err := io.ReadAll(r.Reader); err == nil {
					t.Errorf("/data/file read %q through a symlink", data)
				}
			}
		}
		if !refused {
			t.Error("/data/dir: no error reported for the swapped directory")
		}
	})
}

// What was listed is replaced, by rename, before it is read or walked: the
// backup takes what is there now.
func TestImportTakesEntriesReplacedAfterListing(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		mem := memfs.New(0, 0)
		srv := &swappingFS{FS: mem}
		fsys := nfstest.MountFS(t, v, srv)
		ctx := context.Background()
		for _, err := range []error{
			fsys.MkdirAll(ctx, "data/dir", 0o755),
			fsys.WriteFile(ctx, "data/file", []byte("old"), 0o644),
			fsys.MkdirAll(ctx, "new-dir", 0o755),
			fsys.WriteFile(ctx, "new-dir/below", []byte("below"), 0o644),
			fsys.WriteFile(ctx, "new-file", []byte("new"), 0o644),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		srv.swap = func() {
			root := mem.Root()
			data, _, err := mem.Lookup(ctx, root, "data")
			if err == nil {
				err = mem.Rename(ctx, root, "new-file", data, "file")
			}
			if err == nil {
				err = mem.Rename(ctx, root, "new-dir", data, "dir")
			}
			if err != nil {
				t.Error(err)
			}
		}

		var below bool
		for _, r := range walked(t, fsys) {
			switch {
			case r.Err != nil:
				t.Errorf("%s: %v", r.Pathname, r.Err)
			case r.Pathname == "/data/dir/below":
				below = true
			case r.Pathname == "/data/file":
				if data, err := io.ReadAll(r.Reader); err != nil || string(data) != "new" {
					t.Errorf("/data/file read %q, %v; want %q", data, err, "new")
				}
			}
		}
		if !below {
			t.Error("/data/dir/below: the directory that replaced /data/dir was not walked")
		}
	})
}

// FuzzImportHostileNames walks an export whose server names its entries as
// it pleases.
func FuzzImportHostileNames(f *testing.F) {
	f.Add("x/..", "b-file", "c-link")
	f.Add("../outside", "..", ".")
	f.Add("a-dir", "a-dir", "a-dir")
	f.Add("", "/", "//")
	f.Add("a-dir/below", "nul\x00byte", "x/../../outside")
	f.Add("a-dir/", "./b-file", "c-link/.")

	// One server for the whole run: the listing is all that changes.
	srv3, fsys3 := hostile(f, "3")
	srv4, fsys4 := hostile(f, "4.2")
	f.Fuzz(func(t *testing.T, dir, file, link string) {
		srv3.rename(dir, file, link)
		checkRecords(t, walked(t, fsys3))
		srv4.rename(dir, file, link)
		checkRecords(t, walked(t, fsys4))
	})
}
