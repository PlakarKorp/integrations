package exporter

import (
	"context"
	"crypto/rand"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/PlakarKorp/go-nfs/vfs"
	"github.com/PlakarKorp/go-nfs/vfs/memfs"
	"github.com/PlakarKorp/integration-sdk"
	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
	"github.com/PlakarKorp/integrations/nfs/internal/nfstest"
)

func record(pathname, target string, mode os.FileMode, content string) *integration.Record {
	fi := integration.NewFileInfo(pathname, int64(len(content)), mode, time.Unix(1_700_000_000, 0), 0, 0, 0, 0, 1)
	return integration.NewRecord(pathname, target, fi, nil, func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(content)), nil
	})
}

func dirRecord(pathname string) *integration.Record {
	return record(pathname, "", os.ModeDir|0o755, "")
}

func fileRecord(pathname, content string) *integration.Record {
	return record(pathname, "", 0o640, content)
}

// export restores recs below root and returns the result of each by pathname.
func export(t testing.TB, fsys *nfstest.Export, root string, recs ...*integration.Record) map[string]error {
	t.Helper()
	exp := newExporter(nil, &plakarnfs.Config{Host: "127.0.0.1", Export: "/export", Root: root}, fsys.Conn)

	records := make(chan *integration.Record, len(recs))
	results := make(chan *integration.Result, len(recs))
	for _, r := range recs {
		records <- r
	}
	close(records)
	if err := exp.Export(context.Background(), nil, records, results); err != nil {
		t.Fatalf("Export: %v", err)
	}

	errs := make(map[string]error, len(recs))
	for res := range results {
		errs[res.Record.Pathname] = res.Err
	}
	return errs
}

func content(t testing.TB, fsys *nfstest.Export, name string) string {
	t.Helper()
	data, err := fsys.ReadFile(context.Background(), name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

func TestExportWritesTree(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		ctx := context.Background()

		// The root itself is missing: it is created on the way.
		errs := export(t, fsys, "/restore/new",
			dirRecord("/"),
			dirRecord("/sub"),
			fileRecord("/a.txt", "alpha"),
			fileRecord("/sub/b.txt", "bravo"),
			// no directory record for the parents: they are created on the way
			fileRecord("/deep/er/c.txt", "charlie"),
			// a directory record arriving after its subtree
			dirRecord("/deep"),
		)
		for name, err := range errs {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}

		for name, want := range map[string]string{
			"/restore/new/a.txt":         "alpha",
			"/restore/new/sub/b.txt":     "bravo",
			"/restore/new/deep/er/c.txt": "charlie",
		} {
			if got := content(t, fsys, name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}

		for name, want := range map[string]fs.FileMode{
			// what leads to the root is not described by any record
			"/restore":             fs.ModeDir | autoDirPerm,
			"/restore/new":         fs.ModeDir | 0o755,
			"/restore/new/a.txt":   0o640,
			"/restore/new/sub":     fs.ModeDir | 0o755,
			"/restore/new/deep/er": fs.ModeDir | autoDirPerm,
		} {
			fi, err := fsys.Lstat(ctx, name)
			if err != nil {
				t.Fatalf("Lstat(%s): %v", name, err)
			}
			if fi.Mode() != want {
				t.Errorf("%s mode = %v, want %v", name, fi.Mode(), want)
			}
		}
	})
}

// shortWrites is a server that takes less than it is sent.
type shortWrites struct{ vfs.FS }

func (s shortWrites) Write(ctx context.Context, h vfs.Handle, p []byte, off uint64, how vfs.Stability) (int, vfs.Stability, error) {
	return s.FS.Write(ctx, h, p[:min(len(p), 100_000)], off, how)
}

// A file takes several WRITE calls, each for what the previous ones left.
func TestExportWritesLargeFile(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.MountFS(t, v, shortWrites{memfs.New(0, 0)})
		data := make([]byte, 3<<20+17)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}

		errs := export(t, fsys, "/restore", fileRecord("/big", string(data)))
		if err := errs["/big"]; err != nil {
			t.Fatal(err)
		}
		if got := content(t, fsys, "/restore/big"); got != string(data) {
			t.Errorf("read back %d bytes that differ from the %d written", len(got), len(data))
		}
	})
}

func TestExportReplacesExistingFile(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		ctx := context.Background()
		if err := fsys.WriteFile(ctx, "a.txt", []byte("a much longer previous content"), 0o600); err != nil {
			t.Fatal(err)
		}

		errs := export(t, fsys, "/", fileRecord("/a.txt", "new"))
		if err := errs["/a.txt"]; err != nil {
			t.Fatalf("/a.txt: %v", err)
		}
		if got := content(t, fsys, "/a.txt"); got != "new" {
			t.Errorf("/a.txt = %q, want %q", got, "new")
		}
		if fi, err := fsys.Lstat(ctx, "a.txt"); err != nil || fi.Mode() != 0o640 {
			t.Errorf("/a.txt mode = %v, %v; want 0640", fi.Mode(), err)
		}
	})
}

func TestExportKeepsDirectoryInTheWayOfAFile(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		ctx := context.Background()
		if err := fsys.Mkdir(ctx, "a", 0o755); err != nil {
			t.Fatal(err)
		}

		errs := export(t, fsys, "/", fileRecord("/a", "new"))
		if errs["/a"] == nil {
			t.Error("a file was restored over a directory")
		}
		if fi, err := fsys.Lstat(ctx, "a"); err != nil || !fi.IsDir() {
			t.Errorf("/a is no longer a directory: %v, %v", fi, err)
		}
	})
}

func TestExportReportsUnsupportedTypes(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		errs := export(t, fsys, "/",
			record("/link", "target", os.ModeSymlink|0o777, ""),
			record("/fifo", "", os.ModeNamedPipe|0o600, ""),
		)
		for _, name := range []string{"/link", "/fifo"} {
			if errs[name] == nil {
				t.Errorf("%s: restored without an error", name)
			}
			if _, err := fsys.Lstat(context.Background(), name); err == nil {
				t.Errorf("%s was created", name)
			}
		}
	})
}

// The export holds backup-restore/keys -> ../.ssh, the restore root is
// /backup-restore and the snapshot carries /keys/authorized_keys. The client
// resolves the link, so the write would land in <export>/.ssh.
func TestExportRefusesWriteBelowPreExistingSymlink(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		ctx := context.Background()
		for _, err := range []error{
			fsys.MkdirAll(ctx, ".ssh", 0o700),
			fsys.WriteFile(ctx, ".ssh/authorized_keys", []byte("original"), 0o600),
			fsys.MkdirAll(ctx, "backup-restore/real", 0o700),
			fsys.Symlink(ctx, "../.ssh", "backup-restore/keys"),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}

		errs := export(t, fsys, "/backup-restore",
			dirRecord("/"),
			dirRecord("/keys"),
			fileRecord("/keys/authorized_keys", "attacker"),
			fileRecord("/keys/new/id", "attacker"),
			fileRecord("/real/kept", "ours"),
		)
		if err := errs["/"]; err != nil {
			t.Errorf("/: %v", err)
		}
		for _, name := range []string{"/keys", "/keys/authorized_keys", "/keys/new/id"} {
			if errs[name] == nil {
				t.Errorf("%s was restored through a pre-existing symlink", name)
			}
		}
		if got := content(t, fsys, "/.ssh/authorized_keys"); got != "original" {
			t.Errorf("the write escaped the restore root: authorized_keys = %q", got)
		}
		if _, err := fsys.Lstat(ctx, ".ssh/new"); err == nil {
			t.Error("a directory was created outside the restore root")
		}

		// A real directory already in the destination is written below.
		if err := errs["/real/kept"]; err != nil {
			t.Errorf("/real/kept: %v", err)
		}
		if got := content(t, fsys, "/backup-restore/real/kept"); got != "ours" {
			t.Errorf("/real/kept = %q, want %q", got, "ours")
		}
	})
}

// A symlink where a file is restored is replaced, never written through,
// whether its target exists or not.
func TestExportReplacesSymlinkInTheWayOfAFile(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		ctx := context.Background()
		for _, err := range []error{
			fsys.MkdirAll(ctx, ".ssh", 0o700),
			fsys.WriteFile(ctx, ".ssh/authorized_keys", []byte("original"), 0o600),
			fsys.MkdirAll(ctx, "backup-restore", 0o700),
			fsys.Symlink(ctx, "../.ssh/authorized_keys", "backup-restore/authorized_keys"),
			fsys.Symlink(ctx, "../.ssh/missing", "backup-restore/dangling"),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}

		errs := export(t, fsys, "/backup-restore",
			fileRecord("/authorized_keys", "restored"),
			fileRecord("/dangling", "restored"),
		)
		for _, name := range []string{"/authorized_keys", "/dangling"} {
			if err := errs[name]; err != nil {
				t.Errorf("%s: %v", name, err)
			}
			fi, err := fsys.Lstat(ctx, "backup-restore"+name)
			if err != nil || !fi.Mode().IsRegular() {
				t.Errorf("%s is not a regular file: %v, %v", name, fi, err)
			}
		}
		if got := content(t, fsys, "/.ssh/authorized_keys"); got != "original" {
			t.Errorf("the write followed the symlink: authorized_keys = %q", got)
		}
		if _, err := fsys.Lstat(ctx, ".ssh/missing"); err == nil {
			t.Error("the dangling symlink's target was created")
		}
	})
}

func TestExportRefusesPathEscapingRoot(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		ctx := context.Background()
		if err := fsys.MkdirAll(ctx, "restore", 0o700); err != nil {
			t.Fatal(err)
		}

		errs := export(t, fsys, "/restore", fileRecord("/../pwned", "attacker"), dirRecord("/../dir"))
		for name, err := range errs {
			if err == nil {
				t.Errorf("%s was restored outside the root", name)
			}
		}
		for _, name := range []string{"pwned", "dir"} {
			if _, err := fsys.Lstat(ctx, name); err == nil {
				t.Errorf("/%s was created outside the root", name)
			}
		}
	})
}

// A Linux server refuses MKDIR in a directory the caller cannot write to,
// even for a name that is there: only what is missing may be created.
func TestExportBelowReadOnlyDirectory(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		srv := &nfstest.ReadOnlyRoot{FS: memfs.New(0, 0)}
		fsys := nfstest.MountFS(t, v, srv)
		if err := fsys.MkdirAll(context.Background(), "home/restore", 0o755); err != nil {
			t.Fatal(err)
		}
		srv.Lock()

		errs := export(t, fsys, "/home/restore", dirRecord("/"), fileRecord("/sub/a.txt", "alpha"))
		for name, err := range errs {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if got := content(t, fsys, "/home/restore/sub/a.txt"); got != "alpha" {
			t.Errorf("a.txt = %q, want %q", got, "alpha")
		}
	})
}

// A directory the restore went through is swapped for a symlink while the
// restore runs: what follows must not land where the symlink points.
func TestExportIgnoresSymlinkSwappedInMidRun(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		ctx := context.Background()
		if err := fsys.MkdirAll(ctx, "outside", 0o755); err != nil {
			t.Fatal(err)
		}

		exp := newExporter(nil, &plakarnfs.Config{Host: "127.0.0.1", Export: "/export", Root: "/restore"}, fsys.Conn)
		records := make(chan *integration.Record)
		results := make(chan *integration.Result)
		done := make(chan error, 1)
		go func() { done <- exp.Export(ctx, nil, records, results) }()

		records <- dirRecord("/sub")
		if res := <-results; res.Err != nil {
			t.Fatalf("/sub: %v", res.Err)
		}
		if err := fsys.Rename(ctx, "restore/sub", "restore/moved"); err != nil {
			t.Fatal(err)
		}
		if err := fsys.Symlink(ctx, "/outside", "restore/sub"); err != nil {
			t.Fatal(err)
		}
		records <- fileRecord("/sub/a.txt", "alpha")
		<-results
		close(records)
		if err := <-done; err != nil {
			t.Fatalf("Export: %v", err)
		}

		entries, err := fsys.ReadDir(ctx, "outside")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			t.Errorf("%s was written outside the restore root", e.Name())
		}
	})
}
