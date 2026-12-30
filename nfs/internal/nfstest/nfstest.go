/*
 * Copyright (c) 2026 Gilles Chehade <gilles@poolp.org>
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

// Package nfstest serves an in-memory NFS export for the connectors' tests.
package nfstest

import (
	"bytes"
	"context"
	"net"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/PlakarKorp/go-nfs/export"
	"github.com/PlakarKorp/go-nfs/nfs3"
	"github.com/PlakarKorp/go-nfs/nfs4"
	"github.com/PlakarKorp/go-nfs/rpc"
	"github.com/PlakarKorp/go-nfs/server"
	"github.com/PlakarKorp/go-nfs/vfs"
	"github.com/PlakarKorp/go-nfs/vfs/memfs"
	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
)

// Version is a version of the protocol to mount with.
type Version string

// Each runs test for each version of the protocol.
func Each(t *testing.T, test func(t *testing.T, v Version)) {
	for _, v := range []Version{"3", "4.0", "4.1", "4.2"} {
		t.Run("v"+string(v), func(t *testing.T) { test(t, v) })
	}
}

// Export is a mounted export.
type Export struct {
	// FS prepares and checks the export, over NFSv3.
	*nfs3.FS
	// Conn is the mount to test.
	Conn plakarnfs.FS
}

// Mount serves an empty in-memory export and mounts it as root. Both go
// away with the test.
func Mount(t testing.TB, v Version) *Export {
	t.Helper()
	return MountFS(t, v, memfs.New(0, 0))
}

// MountFS is Mount for a file system of the caller's.
func MountFS(t testing.TB, v Version, fsys vfs.FS) *Export {
	t.Helper()

	tab := &export.Table{}
	if err := tab.Add(&export.Export{Path: "/export", FS: fsys, Squash: export.SquashNone}); err != nil {
		t.Fatal(err)
	}
	srv, err := server.Start(server.Config{Exports: tab, Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	// Close may report connections the client closed first.
	t.Cleanup(func() { _ = srv.Close() })

	// The connectors find the server through the port mapper on port
	// 111, which a test cannot bind: mount on the server's port.
	port := srv.Addr().(*net.TCPAddr).Port
	auth := &rpc.AuthSys{MachineName: "nfstest"}
	ctx := context.Background()
	mounted, err := nfs3.Mount(ctx, "127.0.0.1", "/export", &nfs3.Options{
		Auth:      auth,
		NFSPort:   port,
		MountPort: port,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mounted.Close(ctx) })

	minor, v4 := map[Version]uint32{"4.0": nfs4.MinorV40, "4.1": 1, "4.2": 2}[v]
	if !v4 {
		return &Export{FS: mounted, Conn: plakarnfs.NFS3(mounted)}
	}
	conn, err := nfs4.Mount(ctx, "127.0.0.1", "/export", &nfs4.Options{Auth: auth, Port: port, Minor: minor})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	return &Export{FS: mounted, Conn: plakarnfs.NFS4(conn)}
}

// ReadOnlyRoot is a file system whose root directory takes no new directory
// once Lock is called. Like a Linux server, it refuses before looking whether
// the name is taken.
type ReadOnlyRoot struct {
	vfs.FS
	locked atomic.Bool
}

func (r *ReadOnlyRoot) Lock() { r.locked.Store(true) }

func (r *ReadOnlyRoot) Mkdir(ctx context.Context, dir vfs.Handle, name string, s *vfs.SetAttr) (vfs.Handle, *vfs.Attr, error) {
	if r.locked.Load() && bytes.Equal(dir, r.Root()) {
		return nil, nil, syscall.EACCES
	}
	return r.FS.Mkdir(ctx, dir, name, s)
}
