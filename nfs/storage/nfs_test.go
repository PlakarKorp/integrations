package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/PlakarKorp/go-nfs/vfs"
	"github.com/PlakarKorp/go-nfs/vfs/memfs"
	"github.com/PlakarKorp/integration-sdk"
	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
	"github.com/PlakarKorp/integrations/nfs/internal/nfstest"
)

func store(fsys *nfstest.Export, root string) *Store {
	return &Store{cfg: &plakarnfs.Config{Host: "127.0.0.1", Export: "/export", Root: root}, fs: fsys.Conn}
}

// A Linux server refuses MKDIR in a directory the caller cannot write to,
// even for a name that is there: only what is missing may be created.
func TestCreateBelowReadOnlyDirectory(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		for _, root := range []string{"/home/repo", "/home/new/repo"} {
			t.Run(root, func(t *testing.T) {
				srv := &nfstest.ReadOnlyRoot{FS: memfs.New(0, 0)}
				fsys := nfstest.MountFS(t, v, srv)
				ctx := context.Background()
				if err := fsys.MkdirAll(ctx, "home/repo", 0o700); err != nil {
					t.Fatal(err)
				}
				srv.Lock()

				s := store(fsys, root)
				if err := s.Create(ctx, []byte("config")); err != nil {
					t.Fatalf("Create: %v", err)
				}
				if got, err := s.Open(ctx); err != nil || string(got) != "config" {
					t.Errorf("Open = %q, %v; want %q", got, err, "config")
				}
			})
		}
	})
}

// cancelling is a payload whose writer gives up half way.
type cancelling struct {
	cancel context.CancelFunc
	sent   bool
}

func (c *cancelling) Read(p []byte) (int, error) {
	if c.sent {
		c.cancel()
		return 0, context.Canceled
	}
	c.sent = true
	return copy(p, "half a packfile"), nil
}

func TestPutCancelledLeavesNothingBehind(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		s := store(fsys, "/repo")
		if err := s.Create(context.Background(), []byte("config")); err != nil {
			t.Fatalf("Create: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var mac integration.MAC
		_, err := s.Put(ctx, integration.StorageResourcePackfile, 0, mac, &cancelling{cancel: cancel})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Put = %v, want %v", err, context.Canceled)
		}

		entries, err := fsys.ReadDir(context.Background(), "repo/packfiles")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				t.Errorf("%s was left behind", e.Name())
			}
		}
	})
}

func TestPutGet(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		ctx := context.Background()
		s := store(fsys, "/repo")
		if err := s.Create(ctx, []byte("config")); err != nil {
			t.Fatalf("Create: %v", err)
		}

		mac := integration.MAC{0xab, 1}
		data := bytes.Repeat([]byte("packfile"), 1000)
		if n, err := s.Put(ctx, integration.StorageResourcePackfile, 0, mac, bytes.NewReader(data)); err != nil || n != int64(len(data)) {
			t.Fatalf("Put = %d, %v; want %d", n, err, len(data))
		}

		rd, err := s.Get(ctx, integration.StorageResourcePackfile, 0, mac, &integration.Range{Offset: 8, Length: 16})
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		got, err := io.ReadAll(rd)
		_ = rd.Close()
		if err != nil || string(got) != "packfilepackfile" {
			t.Errorf("range read %q, %v; want %q", got, err, "packfilepackfile")
		}
	})
}

// deaf is a server that stops answering REMOVE.
type deaf struct {
	vfs.FS
	release chan struct{}
}

func (d *deaf) Remove(ctx context.Context, dir vfs.Handle, name string) error {
	<-d.release
	return d.FS.Remove(ctx, dir, name)
}

func TestPutCancelledReturnsWhenServerStopsAnswering(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		old := cleanupTimeout
		cleanupTimeout = 100 * time.Millisecond
		t.Cleanup(func() { cleanupTimeout = old })

		srv := &deaf{FS: memfs.New(0, 0), release: make(chan struct{})}
		fsys := nfstest.MountFS(t, v, srv)
		t.Cleanup(func() { close(srv.release) })
		s := store(fsys, "/repo")
		if err := s.Create(context.Background(), []byte("config")); err != nil {
			t.Fatalf("Create: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			var mac integration.MAC
			_, err := s.Put(ctx, integration.StorageResourcePackfile, 0, mac, &cancelling{cancel: cancel})
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Put = %v, want %v", err, context.Canceled)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Put did not return")
		}
	})
}
