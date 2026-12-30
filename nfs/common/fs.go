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

package common

import (
	"context"
	"io"
	"io/fs"

	"github.com/PlakarKorp/go-nfs/nfs3"
	"github.com/PlakarKorp/go-nfs/nfs4"
	"github.com/PlakarKorp/integration-sdk"
)

// FS is a mounted export, whatever the version of the protocol.
//
// The calls on a path resolve it from the root of the export and follow the
// symlinks they meet. Those on a name in a directory handle follow none.
type FS interface {
	Close(ctx context.Context) error

	Stat(ctx context.Context, name string) (*Info, error)
	Lstat(ctx context.Context, name string) (*Info, error)
	Open(ctx context.Context, name string) (File, error)
	OpenFile(ctx context.Context, name string, flag int, perm fs.FileMode) (File, error)
	ReadFile(ctx context.Context, name string) ([]byte, error)
	ReadDir(ctx context.Context, name string) ([]DirEntry, error)
	Mkdir(ctx context.Context, name string, perm fs.FileMode) error
	Remove(ctx context.Context, name string) error
	Rename(ctx context.Context, oldname, newname string) error

	// Root returns the handle of the root of the export.
	Root() []byte
	LookupAt(ctx context.Context, dir []byte, name string) (*Info, error)
	OpenAt(ctx context.Context, dir []byte, name string, flag int, perm fs.FileMode) (File, error)
	MkdirAt(ctx context.Context, dir []byte, name string, perm fs.FileMode) ([]byte, error)
	RemoveAt(ctx context.Context, dir []byte, name string) error
	ReadDirAt(ctx context.Context, dir []byte) ([]DirEntry, error)
	// ReadlinkAt returns the target of the symlink link.
	ReadlinkAt(ctx context.Context, link []byte) (string, error)
}

// File is an open file.
type File interface {
	io.Reader
	io.ReaderAt
	io.Writer
	io.Closer
	Handle() []byte
}

// DirEntry is an entry of a directory.
type DirEntry interface {
	Name() string
	IsDir() bool
	// Info returns the attributes of the entry, looking it up when the
	// listing had none.
	Info(ctx context.Context) (*Info, error)
}

// Info is the attributes of a file and its handle.
type Info struct {
	integration.FileInfo
	Handle []byte
}

// NFS3 returns the FS of an NFSv3 mount.
func NFS3(fsys *nfs3.FS) FS { return v3{fsys} }

// NFS4 returns the FS of an NFSv4 mount.
func NFS4(fsys *nfs4.FS) FS { return v4{fsys} }

type v3 struct{ *nfs3.FS }

type entry3 struct{ *nfs3.DirEntry }

func (e entry3) Info(ctx context.Context) (*Info, error) { return info3(e.Stat(ctx)) }

// info3 maps the attributes of an NFSv3 file: dev is the export-wide device
// id (fsid); ino, uid, gid and nlink come straight off the wire so Plakar can
// dedup, attribute ownership and detect hardlinks.
func info3(fi *nfs3.FileInfo, err error) (*Info, error) {
	if err != nil {
		return nil, err
	}
	attr := &fi.Attr
	return &Info{Handle: fi.Handle, FileInfo: integration.NewFileInfo(
		fi.Name(),
		fi.Size(),
		fi.Mode(),
		fi.ModTime(),
		uint64(attr.Fsid),
		uint64(attr.Fileid),
		uint64(attr.Uid),
		uint64(attr.Gid),
		uint16(attr.Nlink),
	)}, nil
}

func entries3(entries []*nfs3.DirEntry, err error) ([]DirEntry, error) {
	out := make([]DirEntry, len(entries))
	for i, e := range entries {
		out[i] = entry3{e}
	}
	return out, err
}

func (f v3) Stat(ctx context.Context, name string) (*Info, error) {
	return info3(f.FS.Stat(ctx, name))
}

func (f v3) Lstat(ctx context.Context, name string) (*Info, error) {
	return info3(f.FS.Lstat(ctx, name))
}

func (f v3) Open(ctx context.Context, name string) (File, error) {
	return file(f.FS.Open(ctx, name))
}

func (f v3) OpenFile(ctx context.Context, name string, flag int, perm fs.FileMode) (File, error) {
	return file(f.FS.OpenFile(ctx, name, flag, perm))
}

func (f v3) ReadDir(ctx context.Context, name string) ([]DirEntry, error) {
	return entries3(f.FS.ReadDir(ctx, name))
}

func (f v3) LookupAt(ctx context.Context, dir []byte, name string) (*Info, error) {
	return info3(f.FS.LookupAt(ctx, dir, name))
}

func (f v3) OpenAt(ctx context.Context, dir []byte, name string, flag int, perm fs.FileMode) (File, error) {
	return file(f.FS.OpenAt(ctx, dir, name, flag, perm))
}

func (f v3) RemoveAt(ctx context.Context, dir []byte, name string) error {
	return f.Client.Remove(ctx, dir, name)
}

func (f v3) ReadDirAt(ctx context.Context, dir []byte) ([]DirEntry, error) {
	return entries3(f.FS.ReadDirAt(ctx, dir))
}

func (f v3) ReadlinkAt(ctx context.Context, link []byte) (string, error) {
	return f.Client.Readlink(ctx, link)
}

type v4 struct{ *nfs4.FS }

type entry4 struct{ *nfs4.DirEntry }

func (e entry4) Info(context.Context) (*Info, error) {
	return info4(e.Name(), &e.Attr, e.Handle), nil
}

// nobody is the id of the owners a server only names.
const nobody = 65534

// info4 maps the attributes of an NFSv4 file. The server sends owners as
// strings: ids, or names such as alice@example.com, always so with Kerberos.
func info4(name string, attr *nfs4.Attr, handle []byte) *Info {
	uid, username := owner4(attr.UID, attr.Owner)
	gid, groupname := owner4(attr.GID, attr.Group)
	fi := integration.NewFileInfo(
		name,
		int64(attr.Size),
		attr.FileMode(),
		attr.Mtime,
		uint64(attr.Fsid.Major)^uint64(attr.Fsid.Minor)<<32,
		attr.Fileid,
		uid,
		gid,
		uint16(attr.Nlink),
	)
	fi.Lusername, fi.Lgroupname = username, groupname
	return &Info{FileInfo: fi, Handle: handle}
}

func owner4(id int, owner string) (uint64, string) {
	if id >= 0 {
		return uint64(id), ""
	}
	return nobody, owner
}

func stat4(fi *nfs4.FileInfo, err error) (*Info, error) {
	if err != nil {
		return nil, err
	}
	return info4(fi.Name(), &fi.Attr, fi.Handle), nil
}

func entries4(entries []*nfs4.DirEntry, err error) ([]DirEntry, error) {
	out := make([]DirEntry, len(entries))
	for i, e := range entries {
		out[i] = entry4{e}
	}
	return out, err
}

func (f v4) Stat(ctx context.Context, name string) (*Info, error) {
	return stat4(f.FS.Stat(ctx, name))
}

func (f v4) Lstat(ctx context.Context, name string) (*Info, error) {
	return stat4(f.FS.Lstat(ctx, name))
}

func (f v4) Open(ctx context.Context, name string) (File, error) {
	return file(f.FS.Open(ctx, name))
}

func (f v4) OpenFile(ctx context.Context, name string, flag int, perm fs.FileMode) (File, error) {
	return file(f.FS.OpenFile(ctx, name, flag, perm))
}

func (f v4) ReadDir(ctx context.Context, name string) ([]DirEntry, error) {
	return entries4(f.FS.ReadDir(ctx, name))
}

func (f v4) LookupAt(ctx context.Context, dir []byte, name string) (*Info, error) {
	return stat4(f.FS.LookupAt(ctx, dir, name))
}

func (f v4) OpenAt(ctx context.Context, dir []byte, name string, flag int, perm fs.FileMode) (File, error) {
	return file(f.FS.OpenAt(ctx, dir, name, flag, perm))
}

func (f v4) RemoveAt(ctx context.Context, dir []byte, name string) error {
	_, err := f.Client.Compound(ctx, []nfs4.NfsArgop4{
		{Argop: nfs4.OP_PUTFH, Opputfh: &nfs4.PUTFH4args{Object: dir}},
		{Argop: nfs4.OP_REMOVE, Opremove: &nfs4.REMOVE4args{Target: nfs4.Component4(name)}},
	})
	return err
}

func (f v4) ReadDirAt(ctx context.Context, dir []byte) ([]DirEntry, error) {
	return entries4(f.FS.ReadDirAt(ctx, dir))
}

func (f v4) ReadlinkAt(ctx context.Context, link []byte) (string, error) {
	res, err := f.Client.Compound(ctx, []nfs4.NfsArgop4{
		{Argop: nfs4.OP_PUTFH, Opputfh: &nfs4.PUTFH4args{Object: link}},
		{Argop: nfs4.OP_READLINK},
	})
	if err != nil {
		return "", err
	}
	return string(res.Resarray[1].Opreadlink.Resok4.Link), nil
}

// file returns f as a File, a nil one on error.
func file[F File](f F, err error) (File, error) {
	if err != nil {
		return nil, err
	}
	return f, nil
}
