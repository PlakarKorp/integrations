package importer

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlakarKorp/go-nfs/nfs3"
	"github.com/PlakarKorp/go-nfs/vfs"
	"github.com/PlakarKorp/go-nfs/vfs/memfs"
	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/exclude"
	"github.com/PlakarKorp/integrations/nfs/internal/nfstest"
)

// walked imports /data and returns its records in order, failing the test
// if the walk does not come to an end.
func walked(t testing.TB, fsys *nfs3.FS) []*integration.Record {
	t.Helper()
	imp := &Importer{fs: fsys, rootDir: "/data", excludes: exclude.NewRuleSet()}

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
	mem := memfs.New(0, 0)
	srv := &swappingFS{FS: mem}
	fsys := nfstest.MountFS(t, srv)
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
}

// What was listed is replaced, by rename, before it is read or walked: the
// backup takes what is there now.
func TestImportTakesEntriesReplacedAfterListing(t *testing.T) {
	mem := memfs.New(0, 0)
	srv := &swappingFS{FS: mem}
	fsys := nfstest.MountFS(t, srv)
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
}
