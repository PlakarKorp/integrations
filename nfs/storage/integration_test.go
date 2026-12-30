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
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/nfs/exporter"
	"github.com/PlakarKorp/integrations/nfs/importer"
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

// nfsServer is the container the tests share: starting one takes longer than
// most tests, and two cannot hold the fixed ports.
type nfsServer struct {
	err              error
	keytab, krb5Conf string
}

var startOnce = sync.OnceValue(startNFSServer)

// TestMain removes what the tests shared.
func TestMain(m *testing.M) {
	code := m.Run()
	for _, f := range serverCleanups {
		f()
	}
	os.Exit(code)
}

var serverCleanups []func()

// startNFSServer starts the container of testdata/server, with its RPC ports
// published on the same numbers on the host (see nfsServerPorts).
//
// Ganesha serves NFS from userspace: unlike the kernel server it needs
// neither privileged mode nor the host's nfs/nfsd modules, which CI runners
// do not load.
func startNFSServer() *nfsServer {
	ctx := context.Background()

	exposed := []string{"88/tcp"}
	bindings := nat.PortMap{"88/tcp": {{HostIP: "127.0.0.1"}}}
	for _, p := range nfsServerPorts {
		port := nat.Port(p + "/tcp")
		exposed = append(exposed, string(port))
		bindings[port] = []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: p}}
	}

	c, err := tc.GenericContainer(ctx, tc.GenericContainerRequest{Started: true, ContainerRequest: tc.ContainerRequest{
		FromDockerfile: tc.FromDockerfile{Context: "testdata/server"},
		ExposedPorts:   exposed,
		HostConfigModifier: func(hc *container.HostConfig) {
			// The VFS backend resolves file handles with
			// open_by_handle_at(2), which requires CAP_DAC_READ_SEARCH.
			hc.CapAdd = []string{"DAC_READ_SEARCH"}
			hc.PortBindings = bindings
		},
		WaitingFor: wait.ForAll(
			wait.ForLog("NFS SERVER INITIALIZED"),
			wait.ForListeningPort("88/tcp"),
			wait.ForListeningPort("111/tcp"),
			wait.ForListeningPort("2049/tcp"),
		).WithDeadline(60 * time.Second),
	}})
	if c != nil {
		serverCleanups = append(serverCleanups, func() { _ = c.Terminate(ctx, tc.RemoveVolumes()) })
	}
	if err != nil {
		return &nfsServer{err: fmt.Errorf("start nfs-server container: %w%s", err, containerOutput(ctx, c))}
	}

	srv := &nfsServer{}
	srv.err = srv.setupKerberos(ctx, c)
	return srv
}

// setupKerberos writes what alice needs to log in from the host.
func (srv *nfsServer) setupKerberos(ctx context.Context, c tc.Container) error {
	dir, err := os.MkdirTemp("", "nfs-krb5-")
	if err != nil {
		return err
	}
	serverCleanups = append(serverCleanups, func() { _ = os.RemoveAll(dir) })

	port, err := c.MappedPort(ctx, "88/tcp")
	if err != nil {
		return err
	}
	srv.krb5Conf = filepath.Join(dir, "krb5.conf")
	conf := fmt.Sprintf(`[libdefaults]
	default_realm = NFS.TEST
	dns_lookup_kdc = false
	udp_preference_limit = 1
[realms]
	NFS.TEST = {
		kdc = 127.0.0.1:%s
	}
`, port.Port())
	if err := os.WriteFile(srv.krb5Conf, []byte(conf), 0o600); err != nil {
		return err
	}

	rd, err := c.CopyFileFromContainer(ctx, "/alice.keytab")
	if err != nil {
		return err
	}
	defer func() { _ = rd.Close() }()
	key, err := io.ReadAll(rd)
	if err != nil {
		return err
	}
	srv.keytab = filepath.Join(dir, "alice.keytab")
	return os.WriteFile(srv.keytab, key, 0o600)
}

// eachMount runs test for each version of the protocol and security flavor,
// with the configuration of a connector using a directory of its own.
func eachMount(t *testing.T, test func(t *testing.T, cfg map[string]string)) {
	tc.SkipIfProviderIsNotHealthy(t)
	srv := startOnce()
	if srv.err != nil {
		// NFSv3 needs its ancillary RPC ports (mountd, statd) published on
		// the exact same number the portmapper advertises them under, so
		// unlike most testcontainers setups these can't be randomized. On
		// Docker Desktop for Mac, 111/2049 are sometimes already bound by
		// Docker's own NFS-based volume sharing; skip rather than fail in
		// that case.
		if strings.Contains(srv.err.Error(), "address already in use") {
			t.Skipf("nfs-server container port already in use on this host (Docker Desktop's own NFS volume sharing is a common culprit): %v", srv.err)
		}
		t.Fatal(srv.err)
	}

	for _, version := range []string{"3", "4.0", "4.1", "4.2"} {
		for _, sec := range []string{"sys", "krb5", "krb5i", "krb5p"} {
			t.Run("v"+version+"/"+sec, func(t *testing.T) {
				t.Parallel()
				cfg := map[string]string{
					"location": "nfs://127.0.0.1/srv/" + sec,
					"root":     "/alice/" + strings.ReplaceAll(t.Name(), "/", "-"),
					"version":  version,
					"sec":      sec,
				}
				if sec == "sys" {
					cfg["uid"] = "1001"
				} else {
					cfg["principal"] = "alice"
					cfg["keytab"] = srv.keytab
					cfg["krb5_conf"] = srv.krb5Conf
					cfg["service_principal"] = "nfs/server.nfs.test"
				}
				test(t, cfg)
			})
		}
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

// newTestStore opens a Store that is closed with the test.
func newTestStore(t *testing.T, cfg map[string]string) *Store {
	t.Helper()
	st, err := NewStore(context.Background(), "nfs", cfg)
	if err != nil {
		t.Fatalf("connect to nfs-server: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(context.Background()); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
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
	eachMount(t, func(t *testing.T, cfg map[string]string) {
		s := newTestStore(t, cfg)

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
	})
}

func TestStorePackfileRoundTrip(t *testing.T) {
	eachMount(t, func(t *testing.T, cfg map[string]string) {
		s := newTestStore(t, cfg)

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

		// Partial read.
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
	})
}

func TestStoreStateRoundTrip(t *testing.T) {
	eachMount(t, func(t *testing.T, cfg map[string]string) {
		s := newTestStore(t, cfg)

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
	})
}

func TestStoreLockRoundTrip(t *testing.T) {
	eachMount(t, func(t *testing.T, cfg map[string]string) {
		s := newTestStore(t, cfg)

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
	})
}

func TestStoreGetMissingPackfileReturnsErrNotExist(t *testing.T) {
	eachMount(t, func(t *testing.T, cfg map[string]string) {
		s := newTestStore(t, cfg)

		if err := s.Create(context.Background(), []byte("config")); err != nil {
			t.Fatalf("Create: %v", err)
		}

		_, err := s.Get(context.Background(), integration.StorageResourcePackfile, 0, randomMAC(t), nil)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Get() on a missing packfile = %v, want fs.ErrNotExist", err)
		}
	})
}

// TestStoreNestedOperations keeps a reader open while the same goroutine reads
// another object and writes a third. A client serving one caller at a time
// for as long as a reader is open would never let this return.
func TestStoreNestedOperations(t *testing.T) {
	eachMount(t, func(t *testing.T, cfg map[string]string) {
		s := newTestStore(t, cfg)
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
	})
}

// TestStoreConcurrentPutGet runs puts and gets from several goroutines, as
// the repository does, and checks every object round-trips intact.
func TestStoreConcurrentPutGet(t *testing.T) {
	eachMount(t, func(t *testing.T, cfg map[string]string) {
		s := newTestStore(t, cfg)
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
	})
}

// TestStoreListStopsEarly breaks out of a listing spanning several buckets: an
// iterator that kept yielding would make the range loop panic.
func TestStoreListStopsEarly(t *testing.T) {
	eachMount(t, func(t *testing.T, cfg map[string]string) {
		s := newTestStore(t, cfg)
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
	})
}

// TestTreeRoundTrip restores a tree and backs it up again.
func TestTreeRoundTrip(t *testing.T) {
	big := make([]byte, 3<<20+17)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"/a.txt":   []byte("alpha"),
		"/empty":   {},
		"/sub/big": big,
		// deeper than a server takes operations in one NFSv4 COMPOUND
		"/deep" + strings.Repeat("/d", 60) + "/é": []byte("deep"),
	}

	eachMount(t, func(t *testing.T, cfg map[string]string) {
		ctx := context.Background()
		exp, err := exporter.NewExporter(ctx, &integration.Options{}, "nfs", cfg)
		if err != nil {
			t.Fatal(err)
		}
		records := make(chan *integration.Record, len(files))
		results := make(chan *integration.Result, len(files))
		for name, data := range files {
			fi := integration.NewFileInfo(path.Base(name), int64(len(data)), 0o640, time.Now(), 0, 0, 0, 0, 1)
			records <- integration.NewRecord(name, "", fi, nil, func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(data)), nil
			})
		}
		close(records)
		if err := exp.Export(ctx, nil, records, results); err != nil {
			t.Fatal(err)
		}
		for res := range results {
			if res.Err != nil {
				t.Errorf("restore %s: %v", res.Record.Pathname, res.Err)
			}
		}
		if err := exp.Close(ctx); err != nil {
			t.Error(err)
		}

		imp, err := importer.NewImporter(ctx, &integration.Options{}, "nfs", cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = imp.Close(ctx) }()
		records = make(chan *integration.Record)
		go func() { _, _ = imp.Import(ctx, records, nil) }()
		seen := 0
		for r := range records {
			if r.Err != nil {
				t.Errorf("backup %s: %v", r.Pathname, r.Err)
				continue
			}
			// Ganesha names the owners over NFSv4.
			if r.FileInfo.Uid() != 1001 && !strings.HasPrefix(r.FileInfo.Username(), "alice@") {
				t.Errorf("%s belongs to %d %q", r.Pathname, r.FileInfo.Uid(), r.FileInfo.Username())
			}
			if !r.FileInfo.Mode().IsRegular() {
				continue
			}
			seen++
			got, err := io.ReadAll(r.Reader)
			_ = r.Close()
			want, ok := files[strings.TrimPrefix(r.Pathname, cfg["root"])]
			if err != nil || !ok || !bytes.Equal(got, want) {
				t.Errorf("backup %s: %d bytes, %v; want %d", r.Pathname, len(got), err, len(want))
			}
			if age := time.Since(r.FileInfo.ModTime()).Abs(); r.FileInfo.Mode() != 0o640 || age > time.Hour {
				t.Errorf("backup %s: mode %v, modified %v", r.Pathname, r.FileInfo.Mode(), r.FileInfo.ModTime())
			}
		}
		if seen != len(files) {
			t.Errorf("backed up %d files, want %d", seen, len(files))
		}
	})
}

// A Kerberos export must be reached with Kerberos, not on the word of
// AUTH_SYS: this is what tells the tests above that they use it.
func TestKerberosExportRefusesSys(t *testing.T) {
	eachMount(t, func(t *testing.T, cfg map[string]string) {
		if cfg["sec"] == "sys" {
			t.Skip("not a Kerberos export")
		}
		s, err := NewStore(context.Background(), "nfs", map[string]string{
			"location": cfg["location"], "root": cfg["root"], "version": cfg["version"], "uid": "1001",
		})
		if err != nil {
			return
		}
		defer func() { _ = s.Close(context.Background()) }()
		if err := s.Create(context.Background(), []byte("config")); err == nil {
			t.Error("AUTH_SYS was accepted")
		}
	})
}
