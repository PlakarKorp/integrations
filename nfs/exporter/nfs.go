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

package exporter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"

	"github.com/PlakarKorp/go-nfs/nfs3"
	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
)

func init() {
	_ = integration.RegisterExporter("nfs", 0, NewExporter)
}

// errUnsupportedType is reported for entries this connector does not
// reconstruct: symlinks, devices, sockets, fifos.
var errUnsupportedType = errors.New("nfs: unsupported file type for export (only regular files and directories are restored)")

// autoDirPerm is the mode of directories created on the way to a restored
// entry. Nothing corrects it afterwards: keep it private.
const autoDirPerm = 0700

type Exporter struct {
	opts *integration.Options

	cfg *plakarnfs.Config
	fs  *nfs3.FS

	rootDir string

	// dirs maps the directories this restore went through to their
	// handles. Entries are reached from a handle one name at a time, so
	// no symlink on the server is followed, whenever it was planted.
	dirs map[string][]byte
}

func NewExporter(ctx context.Context, opts *integration.Options, name string, config map[string]string) (integration.Exporter, error) {
	cfg, err := plakarnfs.ParseConfig(config)
	if err != nil {
		return nil, err
	}

	fsys, err := plakarnfs.Connect(ctx, cfg)
	if err != nil {
		return nil, err
	}

	return newExporter(opts, cfg, fsys), nil
}

func newExporter(opts *integration.Options, cfg *plakarnfs.Config, fsys *nfs3.FS) *Exporter {
	return &Exporter{
		opts:    opts,
		cfg:     cfg,
		fs:      fsys,
		rootDir: cfg.Root,
		dirs:    map[string][]byte{"/": fsys.Root()},
	}
}

func (p *Exporter) Root() string          { return p.rootDir }
func (p *Exporter) Origin() string        { return p.cfg.Origin() }
func (p *Exporter) Type() string          { return "nfs" }
func (p *Exporter) Flags() location.Flags { return 0 }

func (p *Exporter) Ping(ctx context.Context) error {
	_, err := p.fs.Stat(ctx, p.rootDir)
	return err
}

func (p *Exporter) Close(ctx context.Context) error {
	return p.fs.Close(ctx)
}

func (p *Exporter) Export(ctx context.Context, _ map[string]string, records <-chan *integration.Record, results chan<- *integration.Result) (ret error) {
	defer close(results)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case record, ok := <-records:
			if !ok {
				return ret
			}

			if record.Err != nil || record.IsXattr {
				results <- record.Ok()
				continue
			}

			if err := p.exportOne(ctx, record); err != nil {
				results <- record.Error(err)
			} else {
				results <- record.Ok()
			}
		}
	}
}

func (p *Exporter) exportOne(ctx context.Context, record *integration.Record) error {
	pathname := path.Join(p.rootDir, record.Pathname)
	if !p.safe(pathname) {
		return fmt.Errorf("refusing to write outside export: %q", pathname)
	}
	mode := record.FileInfo.Mode()

	switch {
	case mode.IsDir():
		_, err := p.mkdirAll(ctx, pathname, mode.Perm())
		return err
	case mode.IsRegular():
		return p.writeFile(ctx, record, pathname, mode.Perm())
	default:
		return errUnsupportedType
	}
}

// mkdirAll returns the handle of the directory pathname, creating it with
// perm and its missing parents with autoDirPerm.
func (p *Exporter) mkdirAll(ctx context.Context, pathname string, perm fs.FileMode) ([]byte, error) {
	if h, ok := p.dirs[pathname]; ok {
		return h, nil
	}
	parent, err := p.mkdirAll(ctx, path.Dir(pathname), autoDirPerm)
	if err != nil {
		return nil, err
	}

	// Look before creating: a Linux server refuses MKDIR in a parent the
	// caller cannot write to before it notices the name is taken.
	name := path.Base(pathname)
	h, typ, err := p.lookup(ctx, parent, name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		var res *nfs3.CREATE3resok
		if res, err = p.fs.Client.Mkdir(ctx, parent, name, modeAttr(perm)); err == nil {
			h, err = p.created(ctx, res, parent, name)
		}
	case err == nil && typ != nfs3.NF3DIR:
		err = errors.New("not a directory")
	}
	if err != nil {
		return nil, fmt.Errorf("mkdir %q: %w", pathname, err)
	}
	p.dirs[pathname] = h
	return h, nil
}

func (p *Exporter) writeFile(ctx context.Context, record *integration.Record, pathname string, perm fs.FileMode) error {
	if _, ok := p.dirs[pathname]; ok {
		return fmt.Errorf("write %q: is a directory", pathname)
	}
	dir, err := p.mkdirAll(ctx, path.Dir(pathname), autoDirPerm)
	if err != nil {
		return err
	}

	// Writing into what is already there would keep its mode: replace it.
	name := path.Base(pathname)
	_, typ, err := p.lookup(ctx, dir, name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = nil
	case err == nil && typ == nfs3.NF3DIR:
		err = errors.New("is a directory")
	case err == nil:
		err = p.fs.Client.Remove(ctx, dir, name)
	}
	if err != nil {
		return fmt.Errorf("write %q: %w", pathname, err)
	}

	attr := modeAttr(perm)
	res, err := p.fs.Client.Create(ctx, dir, name, nfs3.Createhow3{Mode: nfs3.GUARDED, ObjAttributes: &attr})
	if err != nil {
		return fmt.Errorf("write %q: %w", pathname, err)
	}
	h, err := p.created(ctx, res, dir, name)
	if err != nil {
		return fmt.Errorf("write %q: %w", pathname, err)
	}
	if err := plakarnfs.Copy(&handleWriter{ctx: ctx, fs: p.fs, h: h}, record.Reader); err != nil {
		return fmt.Errorf("write %q: %w", pathname, err)
	}
	return nil
}

// lookup returns the handle and the type of name in the directory dir.
// LOOKUP does not follow symlinks.
func (p *Exporter) lookup(ctx context.Context, dir []byte, name string) ([]byte, nfs3.Ftype3, error) {
	res, err := p.fs.Client.Lookup(ctx, dir, name)
	if err != nil {
		return nil, 0, err
	}
	attr := res.ObjAttributes.Attributes
	if attr == nil {
		if attr, err = p.fs.Client.GetAttr(ctx, res.Object.Data); err != nil {
			return nil, 0, err
		}
	}
	return res.Object.Data, attr.Type, nil
}

// created returns the handle of what res reports created as name in dir,
// looking it up when the server left the handle out.
func (p *Exporter) created(ctx context.Context, res *nfs3.CREATE3resok, dir []byte, name string) ([]byte, error) {
	if res.Obj.Handle != nil {
		return res.Obj.Handle.Data, nil
	}
	h, _, err := p.lookup(ctx, dir, name)
	return h, err
}

func modeAttr(perm fs.FileMode) nfs3.Sattr3 {
	return nfs3.Sattr3{Mode: nfs3.SetMode3{SetIt: true, Mode: nfs3.Mode3(perm.Perm())}}
}

// handleWriter writes a file by its handle, one stable WRITE after another.
type handleWriter struct {
	ctx context.Context
	fs  *nfs3.FS
	h   []byte
	off uint64
}

func (w *handleWriter) Write(p []byte) (int, error) {
	size := int(w.fs.Info().Wtpref)
	if size == 0 {
		size = 32768
	}
	done := 0
	for done < len(p) {
		res, err := w.fs.Client.Write(w.ctx, w.h, w.off, p[done:min(len(p), done+size)], nfs3.FILE_SYNC)
		if err != nil {
			return done, err
		}
		n := min(int(res.Count), len(p)-done)
		if n == 0 {
			return done, io.ErrShortWrite
		}
		done += n
		w.off += uint64(n)
	}
	return done, nil
}

// ensure the path stays inside the mounted export; defensive against records
// carrying ".." segments.
func (p *Exporter) safe(pathname string) bool {
	clean := path.Clean(pathname)
	return clean == p.rootDir || strings.HasPrefix(clean, strings.TrimRight(p.rootDir, "/")+"/")
}
