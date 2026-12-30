package exporter

import (
	"context"
	"fmt"
	"os"
	"path"
	"sync/atomic"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/nfs/internal/nfstest"
)

// snapshot describes everything below dir but skip: the type of each entry,
// the content of files and the target of symlinks.
func snapshot(t testing.TB, fsys *nfstest.Export, dir, skip string, into map[string]string) {
	t.Helper()
	ctx := context.Background()
	entries, err := fsys.ReadDir(ctx, dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	for _, e := range entries {
		full := path.Join(dir, e.Name())
		if full == skip {
			continue
		}
		fi, err := e.Stat(ctx)
		if err != nil {
			t.Fatalf("stat %s: %v", full, err)
		}
		switch {
		case fi.IsDir():
			into[full] = "dir"
			snapshot(t, fsys, full, skip, into)
		case fi.Mode()&os.ModeSymlink != 0:
			target, err := fsys.Readlink(ctx, full)
			if err != nil {
				t.Fatalf("readlink %s: %v", full, err)
			}
			into[full] = "link " + target
		default:
			data, err := fsys.ReadFile(ctx, full)
			if err != nil {
				t.Fatalf("read %s: %v", full, err)
			}
			into[full] = fmt.Sprintf("%v %q", fi.Mode(), data)
		}
	}
}

// FuzzExportContainment restores two arbitrary records below a root that
// already holds ways out of it (a symlink to a directory outside, one to a
// file outside, a dangling one) and checks that nothing outside the root is
// created or changed.
func FuzzExportContainment(f *testing.F) {
	f.Add("/a.txt", byte(1), "/sub/dir", byte(0))
	f.Add("/esc/pwned", byte(1), "/esc", byte(0))
	f.Add("/esc/new/deep/pwned", byte(1), "/esc/new", byte(0))
	f.Add("/file-link", byte(1), "/file-link/x", byte(1))
	f.Add("/dangling", byte(1), "/dangling/x", byte(0))
	f.Add("/../outside/pwned", byte(1), "/../../pwned", byte(0))
	f.Add("/real/x", byte(1), "/real/../esc/x", byte(1))
	f.Add("/", byte(1), "/", byte(0))
	f.Add("/link", byte(2), "/fifo", byte(3))
	f.Add("/a\x00b", byte(1), "//", byte(0))
	f.Add("/real", byte(1), "/real/secret", byte(1))

	mounts := []*nfstest.Export{nfstest.Mount(f, "3"), nfstest.Mount(f, "4.2")}
	var run atomic.Uint64
	ctx := context.Background()

	f.Fuzz(func(t *testing.T, path1 string, kind1 byte, path2 string, kind2 byte) {
		for _, fsys := range mounts {
			func() {
				base := fmt.Sprintf("/run-%d", run.Add(1))
				defer func() {
					if err := fsys.RemoveAll(ctx, base); err != nil {
						t.Fatalf("cleanup: %v", err)
					}
				}()
				for _, err := range []error{
					fsys.MkdirAll(ctx, base+"/outside", 0o755),
					fsys.WriteFile(ctx, base+"/outside/secret", []byte("original"), 0o600),
					fsys.MkdirAll(ctx, base+"/restore/real", 0o755),
					fsys.Symlink(ctx, "../outside", base+"/restore/esc"),
					fsys.Symlink(ctx, "../outside/secret", base+"/restore/file-link"),
					fsys.Symlink(ctx, "../nowhere/x", base+"/restore/dangling"),
				} {
					if err != nil {
						t.Fatal(err)
					}
				}
				restore := base + "/restore"
				before := make(map[string]string)
				snapshot(t, fsys, "/", restore, before)

				rec := func(pathname string, kind byte) *integration.Record {
					switch kind % 4 {
					case 0:
						return dirRecord(pathname)
					case 1:
						return fileRecord(pathname, "payload")
					case 2:
						return record(pathname, "../outside/secret", os.ModeSymlink|0o777, "")
					default:
						return record(pathname, "", os.ModeNamedPipe|0o600, "")
					}
				}
				export(t, fsys, restore, dirRecord("/"), rec(path1, kind1), rec(path2, kind2))

				after := make(map[string]string)
				snapshot(t, fsys, "/", restore, after)
				for name, was := range before {
					if is, ok := after[name]; !ok {
						t.Errorf("%s was removed", name)
					} else if is != was {
						t.Errorf("%s changed from %s to %s", name, was, is)
					}
				}
				for name, is := range after {
					if _, ok := before[name]; !ok {
						t.Errorf("%s (%s) was created outside the root", name, is)
					}
				}
				if t.Failed() {
					t.Logf("records: %q (kind %d), %q (kind %d)", path1, kind1%4, path2, kind2%4)
				}
			}()
		}
	})
}
