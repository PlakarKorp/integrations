package importer

import (
	"context"
	"io"
	"io/fs"
	"sort"
	"testing"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/exclude"
	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
	"github.com/PlakarKorp/integrations/nfs/internal/nfstest"
)

// imported runs an import of root and returns its records by pathname.
func imported(t testing.TB, fsys *nfstest.Export, root string, excludes ...string) map[string]*integration.Record {
	t.Helper()
	rules := exclude.NewRuleSet()
	if err := rules.AddRulesFromArray(excludes); err != nil {
		t.Fatal(err)
	}
	imp := &Importer{
		cfg:      &plakarnfs.Config{Host: "127.0.0.1", Export: "/export", Root: root},
		fs:       fsys.Conn,
		rootDir:  root,
		excludes: rules,
	}

	records := make(chan *integration.Record)
	done := make(chan error, 1)
	go func() {
		_, err := imp.Import(context.Background(), records, nil)
		done <- err
	}()

	out := make(map[string]*integration.Record)
	for r := range records {
		if _, dup := out[r.Pathname]; dup {
			t.Errorf("%s was emitted twice", r.Pathname)
		}
		out[r.Pathname] = r
	}
	if err := <-done; err != nil {
		t.Fatalf("Import: %v", err)
	}
	return out
}

func names(recs map[string]*integration.Record) []string {
	out := make([]string, 0, len(recs))
	for name := range recs {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func sameNames(t *testing.T, recs map[string]*integration.Record, want ...string) {
	t.Helper()
	got := names(recs)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("records = %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("records = %v, want %v", got, want)
		}
	}
}

// tree populates the export with every kind of entry the importer reports.
func tree(t testing.TB, fsys *nfstest.Export) {
	t.Helper()
	ctx := context.Background()
	for _, err := range []error{
		fsys.MkdirAll(ctx, "data/sub/empty", 0o750),
		fsys.WriteFile(ctx, "data/a.txt", []byte("alpha"), 0o640),
		fsys.WriteFile(ctx, "data/sub/b.bin", make([]byte, 3<<20), 0o600),
		fsys.Symlink(ctx, "a.txt", "data/link"),
		fsys.Symlink(ctx, "/nowhere", "data/dangling"),
		fsys.Mknod(ctx, "data/fifo", fs.ModeNamedPipe|0o600, 0, 0),
		fsys.WriteFile(ctx, "other.txt", []byte("outside the root"), 0o644),
		fsys.Chown(ctx, "data/a.txt", 1000, 2000),
		fsys.Chtimes(ctx, "data/a.txt", time.Time{}, time.Unix(1_700_000_000, 0)),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestImportWalksTree(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		tree(t, fsys)

		recs := imported(t, fsys, "/")
		sameNames(t, recs, "/", "/data", "/data/a.txt", "/data/sub", "/data/sub/b.bin", "/data/sub/empty",
			"/data/link", "/data/dangling", "/data/fifo", "/other.txt")
		for name, r := range recs {
			if r.Err != nil {
				t.Errorf("%s: %v", name, r.Err)
			}
		}

		for name, want := range map[string]fs.FileMode{
			"/":               fs.ModeDir,
			"/data/sub":       fs.ModeDir,
			"/data/a.txt":     0,
			"/data/link":      fs.ModeSymlink,
			"/data/dangling":  fs.ModeSymlink,
			"/data/fifo":      fs.ModeNamedPipe,
			"/data/sub/empty": fs.ModeDir,
		} {
			if got := recs[name].FileInfo.Mode().Type(); got != want {
				t.Errorf("%s type = %v, want %v", name, got, want)
			}
		}

		a := recs["/data/a.txt"].FileInfo
		if a.Name() != "a.txt" || a.Size() != 5 || a.Mode().Perm() != 0o640 || a.Uid() != 1000 || a.Gid() != 2000 || a.ModTime().Unix() != 1_700_000_000 {
			t.Errorf("/data/a.txt = %+v", a)
		}
		if got := recs["/data/sub"].FileInfo.Mode().Perm(); got != 0o750 {
			t.Errorf("/data/sub perm = %o, want 750", got)
		}

		if got := recs["/data/link"].Target; got != "a.txt" {
			t.Errorf("/data/link target = %q, want a.txt", got)
		}
		if got := recs["/data/dangling"].Target; got != "/nowhere" {
			t.Errorf("/data/dangling target = %q, want /nowhere", got)
		}

		for name, want := range map[string]int{"/data/a.txt": 5, "/data/sub/b.bin": 3 << 20} {
			data, err := io.ReadAll(recs[name].Reader)
			if err != nil || len(data) != want {
				t.Errorf("%s: read %d bytes, %v; want %d", name, len(data), err, want)
			}
			if err := recs[name].Close(); err != nil {
				t.Errorf("%s: Close: %v", name, err)
			}
		}
	})
}

func TestImportNarrowedToRoot(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		tree(t, fsys)

		recs := imported(t, fsys, "/data/sub")
		sameNames(t, recs, "/data/sub", "/data/sub/b.bin", "/data/sub/empty")
		if got := recs["/data/sub"].FileInfo.Name(); got != "sub" {
			t.Errorf("root record name = %q, want sub", got)
		}
	})
}

func TestImportRootIsAFile(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		tree(t, fsys)

		recs := imported(t, fsys, "/data/a.txt")
		sameNames(t, recs, "/data/a.txt")
		if data, err := io.ReadAll(recs["/data/a.txt"].Reader); err != nil || string(data) != "alpha" {
			t.Errorf("read %q, %v; want alpha", data, err)
		}
	})
}

func TestImportExcludes(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		tree(t, fsys)

		recs := imported(t, fsys, "/data", "sub", "*.txt")
		sameNames(t, recs, "/data", "/data/link", "/data/dangling", "/data/fifo")
	})
}

func TestImportMissingRootIsReported(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)

		recs := imported(t, fsys, "/missing")
		sameNames(t, recs, "/missing")
		if recs["/missing"].Err == nil {
			t.Error("a missing root was imported without an error")
		}
	})
}

func TestImportStopsWhenCancelled(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		tree(t, fsys)
		imp := &Importer{fs: fsys.Conn, rootDir: "/", excludes: exclude.NewRuleSet()}

		ctx, cancel := context.WithCancel(context.Background())
		records := make(chan *integration.Record)
		go func() { _, _ = imp.Import(ctx, records, nil) }()

		<-records // the root
		cancel()
		seen := 0
		for range records {
			seen++
		}
		// One record may already be on its way when the context is cancelled.
		if seen > 1 {
			t.Errorf("%d records after cancellation", seen)
		}
	})
}
