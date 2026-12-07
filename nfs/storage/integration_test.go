/*
 * Copyright (c) 2025 Gilles Chehade <gilles@poolp.org>
 *
 * Permission to use, copy, modify, and distribute this software for any
 * purpose with or without fee is hereby granted, provided that the above
 * copyright notice and this permission notice appear in all copies.
 *
 * THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
 * WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
 * MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
 * ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
 * WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
 * ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
 * OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
 */

package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
	tc "github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// nfsServerPorts are the fixed ports the ganesha container serves on
// (rpcbind, nfsd, mountd). NFSv3 clients learn these from the portmapper as
// the container sees them, so the host-side publish must use the identical
// port numbers or the handshake breaks: there's no way to tell the client
// "mountd is really on a different port than the one the server just told
// you".
var nfsServerPorts = []string{"111", "2049", "32767"}

// ganeshaConfig exports /export over NFSv3/TCP only, with mountd pinned to
// 32767 so it can be published (see nfsServerPorts).
const ganeshaConfig = `
NFS_Core_Param {
	Protocols = 3;
	MNT_Port = 32767;
}

EXPORT {
	Export_Id = 1;
	Path = /export;
	Pseudo = /export;
	Access_Type = RW;
	Squash = No_Root_Squash;
	Protocols = 3;
	Transports = TCP;
	SecType = sys;
	FSAL {
		Name = VFS;
	}
}
`

// startNFSServer starts an nfs-ganesha container exporting an empty
// directory, with its RPC ports published on the same numbers on the host
// (see nfsServerPorts), and returns a connector config pointing at it.
//
// Ganesha serves NFS from userspace: unlike the kernel server it needs
// neither privileged mode nor the host's nfs/nfsd modules, which CI runners
// do not load.
func startNFSServer(t *testing.T) map[string]string {
	t.Helper()
	tc.SkipIfProviderIsNotHealthy(t)

	ctx := context.Background()

	exposed := make([]string, 0, len(nfsServerPorts))
	bindings := nat.PortMap{}
	for _, p := range nfsServerPorts {
		port := nat.Port(p + "/tcp")
		exposed = append(exposed, string(port))
		bindings[port] = []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: p}}
	}

	req := tc.ContainerRequest{
		Image:        "apnar/nfs-ganesha@sha256:8185271b36729777e91317c12cf12abed7d9535b6d6725590a09afe2ea10e1ef",
		ExposedPorts: exposed,
		Env: map[string]string{
			// Use our config instead of the one start.sh would write.
			"GANESHA_BOOTSTRAP_CONFIG": "no",
		},
		Files: []tc.ContainerFile{{
			Reader:            strings.NewReader(ganeshaConfig),
			ContainerFilePath: "/etc/ganesha/ganesha.conf",
			FileMode:          0o644,
		}},
		HostConfigModifier: func(hc *container.HostConfig) {
			// The VFS backend resolves file handles with
			// open_by_handle_at(2), which requires CAP_DAC_READ_SEARCH.
			hc.CapAdd = []string{"DAC_READ_SEARCH"}
			hc.PortBindings = bindings
			// The container's overlay filesystem cannot hand out file
			// handles; a tmpfs can.
			hc.Tmpfs = map[string]string{"/export": ""}
		},
		WaitingFor: wait.ForAll(
			wait.ForLog("NFS SERVER INITIALIZED"),
			wait.ForListeningPort("111/tcp"),
			wait.ForListeningPort("2049/tcp"),
		).WithDeadline(60 * time.Second),
	}

	c, err := tc.GenericContainer(ctx, tc.GenericContainerRequest{ContainerRequest: req, Started: true})
	if c != nil {
		t.Cleanup(func() { _ = c.Terminate(ctx) })
	}
	if err != nil {
		// NFSv3 needs its ancillary RPC ports (mountd, statd) published on
		// the exact same number the portmapper advertises them under, so
		// unlike most testcontainers setups these can't be randomized. On
		// Docker Desktop for Mac, 111/2049 are sometimes already bound by
		// Docker's own NFS-based volume sharing; skip rather than fail in
		// that case.
		if strings.Contains(err.Error(), "address already in use") {
			t.Skipf("nfs-server container port already in use on this host (Docker Desktop's own NFS volume sharing is a common culprit): %v", err)
		}
		t.Fatalf("start nfs-server container: %v%s", err, containerOutput(ctx, c))
	}

	return map[string]string{
		"location": "nfs://127.0.0.1/export",
	}
}

// containerOutput returns what the container printed, formatted for appending
// to a startup failure: testcontainers reports only the exit code, while the
// entrypoint says why it gave up.
func containerOutput(ctx context.Context, c tc.Container) string {
	if c == nil {
		return ""
	}
	rd, err := c.Logs(ctx)
	if err != nil {
		return ""
	}
	defer func() { _ = rd.Close() }()
	var out bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &out, rd); err != nil || out.Len() == 0 {
		return ""
	}
	return "\ncontainer output:\n" + out.String()
}

// newTestStore opens a Store against a freshly started NFS server, retrying
// briefly: the RPC ports can be listening slightly before rpcbind has
// registered mountd/nfsd with it.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	cfg := startNFSServer(t)

	var (
		st  integration.Store
		err error
	)
	for range 10 {
		st, err = NewStore(context.Background(), "nfs", cfg)
		if err == nil {
			if err = st.Ping(context.Background()); err == nil {
				break
			}
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		t.Fatalf("connect to nfs-server: %v", err)
	}

	return st.(*Store)
}

func listMACs(s *Store, ctx context.Context, res integration.StorageResource) ([]integration.MAC, error) {
	var macs []integration.MAC
	for entry, err := range s.List(ctx, res, 0) {
		if err != nil {
			return nil, err
		}
		macs = append(macs, entry.MAC)
	}
	return macs, nil
}

func randomMAC(t *testing.T) integration.MAC {
	t.Helper()
	var mac integration.MAC
	if _, err := rand.Read(mac[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return mac
}

func TestStoreCreateAndOpen(t *testing.T) {
	s := newTestStore(t)
	defer func() { _ = s.Close(context.Background()) }()

	config := []byte("hello configuration")
	if err := s.Create(context.Background(), config); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := s.Open(context.Background())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(got, config) {
		t.Errorf("Open() = %q, want %q", got, config)
	}
}

func TestStorePackfileRoundTrip(t *testing.T) {
	s := newTestStore(t)
	defer func() { _ = s.Close(context.Background()) }()

	if err := s.Create(context.Background(), []byte("config")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	mac := randomMAC(t)
	content := bytes.Repeat([]byte("packfile-bytes-"), 1024) // exercise more than one NFS READ round-trip

	n, err := s.Put(context.Background(), integration.StorageResourcePackfile, 0, mac, bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if n != int64(len(content)) {
		t.Errorf("Put returned %d bytes, want %d", n, len(content))
	}

	macs, err := listMACs(s, context.Background(), integration.StorageResourcePackfile)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(macs) != 1 || macs[0] != mac {
		t.Errorf("List = %v, want [%v]", macs, mac)
	}

	rd, err := s.Get(context.Background(), integration.StorageResourcePackfile, 0, mac, nil)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, err := io.ReadAll(rd)
	_ = rd.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("Get() = %d bytes, want %d bytes matching what was Put", len(got), len(content))
	}

	// Partial read, exercising OpenReaderRange.
	rg := &integration.Range{Offset: 10, Length: 20}
	rdRange, err := s.Get(context.Background(), integration.StorageResourcePackfile, 0, mac, rg)
	if err != nil {
		t.Fatalf("Get (range): %v", err)
	}
	gotRange, err := io.ReadAll(rdRange)
	_ = rdRange.Close()
	if err != nil {
		t.Fatalf("read range: %v", err)
	}
	if want := content[10:30]; !bytes.Equal(gotRange, want) {
		t.Errorf("ranged Get() = %q, want %q", gotRange, want)
	}

	if err := s.Delete(context.Background(), integration.StorageResourcePackfile, 0, mac); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Get(context.Background(), integration.StorageResourcePackfile, 0, mac, nil); err == nil {
		t.Errorf("Get() after Delete: expected an error, got nil")
	}
}

func TestStoreStateRoundTrip(t *testing.T) {
	s := newTestStore(t)
	defer func() { _ = s.Close(context.Background()) }()

	if err := s.Create(context.Background(), []byte("config")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	mac := randomMAC(t)
	content := []byte("state-blob")

	if _, err := s.Put(context.Background(), integration.StorageResourceState, 0, mac, bytes.NewReader(content)); err != nil {
		t.Fatalf("Put: %v", err)
	}

	rd, err := s.Get(context.Background(), integration.StorageResourceState, 0, mac, nil)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, err := io.ReadAll(rd)
	_ = rd.Close()
	if err != nil || !bytes.Equal(got, content) {
		t.Errorf("Get() = %q, %v, want %q, nil", got, err, content)
	}

	if err := s.Delete(context.Background(), integration.StorageResourceState, 0, mac); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

func TestStoreLockRoundTrip(t *testing.T) {
	s := newTestStore(t)
	defer func() { _ = s.Close(context.Background()) }()

	if err := s.Create(context.Background(), []byte("config")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	mac := randomMAC(t)
	content := []byte("lock-holder-id")

	if _, err := s.Put(context.Background(), integration.StorageResourceLock, 0, mac, bytes.NewReader(content)); err != nil {
		t.Fatalf("Put: %v", err)
	}

	macs, err := listMACs(s, context.Background(), integration.StorageResourceLock)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(macs) != 1 || macs[0] != mac {
		t.Errorf("List = %v, want [%v]", macs, mac)
	}

	if err := s.Delete(context.Background(), integration.StorageResourceLock, 0, mac); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	macs, err = listMACs(s, context.Background(), integration.StorageResourceLock)
	if err != nil {
		t.Fatalf("List after Delete: %v", err)
	}
	if len(macs) != 0 {
		t.Errorf("List after Delete = %v, want empty", macs)
	}
}

func TestStoreGetMissingPackfileReturnsErrNotExist(t *testing.T) {
	s := newTestStore(t)
	defer func() { _ = s.Close(context.Background()) }()

	if err := s.Create(context.Background(), []byte("config")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	_, err := s.Get(context.Background(), integration.StorageResourcePackfile, 0, randomMAC(t), nil)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Get() on a missing packfile = %v, want fs.ErrNotExist", err)
	}
}

// TestStoreNestedOperations keeps a reader open while the same goroutine reads
// another object and writes a third. A connection lock held for the lifetime
// of a reader would never let this return.
func TestStoreNestedOperations(t *testing.T) {
	s := newTestStore(t)
	defer func() { _ = s.Close(context.Background()) }()
	ctx := context.Background()
	if err := s.Create(ctx, []byte("config")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	a, b, c := randomMAC(t), randomMAC(t), randomMAC(t)
	for mac, data := range map[integration.MAC]string{a: "aaaa", b: "bbbb"} {
		if _, err := s.Put(ctx, integration.StorageResourcePackfile, 0, mac, strings.NewReader(data)); err != nil {
			t.Fatalf("Put: %v", err)
		}
	}

	done := make(chan error, 1)
	go func() {
		ra, err := s.Get(ctx, integration.StorageResourcePackfile, 0, a, nil)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = ra.Close() }()
		rb, err := s.Get(ctx, integration.StorageResourcePackfile, 0, b, nil)
		if err != nil {
			done <- err
			return
		}
		gotB, err := io.ReadAll(rb)
		_ = rb.Close()
		if err != nil {
			done <- err
			return
		}
		if _, err := s.Put(ctx, integration.StorageResourcePackfile, 0, c, strings.NewReader("cccc")); err != nil {
			done <- err
			return
		}
		gotA, err := io.ReadAll(ra)
		if err != nil {
			done <- err
			return
		}
		if string(gotA) != "aaaa" || string(gotB) != "bbbb" {
			done <- fmt.Errorf("read %q and %q", gotA, gotB)
			return
		}
		done <- nil
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("nested operations did not complete: connection deadlock")
	}
}

// TestStoreConcurrentPutGet runs puts and gets from several goroutines, as
// the repository does, and checks every object round-trips intact.
func TestStoreConcurrentPutGet(t *testing.T) {
	s := newTestStore(t)
	defer func() { _ = s.Close(context.Background()) }()
	ctx := context.Background()
	if err := s.Create(ctx, []byte("config")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	const workers, perWorker = 8, 4
	data := make([]byte, 1<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range perWorker {
				var mac integration.MAC
				_, _ = rand.Read(mac[:])
				if _, err := s.Put(ctx, integration.StorageResourcePackfile, 0, mac, bytes.NewReader(data)); err != nil {
					errs <- err
					return
				}
				rd, err := s.Get(ctx, integration.StorageResourcePackfile, 0, mac, nil)
				if err != nil {
					errs <- err
					return
				}
				got, err := io.ReadAll(rd)
				_ = rd.Close()
				if err != nil {
					errs <- err
					return
				}
				if !bytes.Equal(got, data) {
					errs <- fmt.Errorf("packfile %x: content mismatch", mac[:4])
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	macs, err := listMACs(s, ctx, integration.StorageResourcePackfile)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(macs) != workers*perWorker {
		t.Errorf("List returned %d packfiles, want %d", len(macs), workers*perWorker)
	}
}

// TestStoreListStopsEarly breaks out of a listing spanning several buckets: an
// iterator that kept yielding would make the range loop panic.
func TestStoreListStopsEarly(t *testing.T) {
	s := newTestStore(t)
	defer func() { _ = s.Close(context.Background()) }()
	ctx := context.Background()
	if err := s.Create(ctx, []byte("config")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	for i := range 3 {
		var mac integration.MAC
		mac[0] = byte(i)
		if _, err := s.Put(ctx, integration.StorageResourcePackfile, 0, mac, strings.NewReader("data")); err != nil {
			t.Fatalf("Put: %v", err)
		}
	}

	seen := 0
	for _, err := range s.List(ctx, integration.StorageResourcePackfile, 0) {
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		seen++
		break
	}
	if seen != 1 {
		t.Errorf("saw %d entries before breaking, want 1", seen)
	}
}
