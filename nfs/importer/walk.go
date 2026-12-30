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

package importer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
)

// opener opens the content of an entry.
type opener func() (plakarnfs.File, error)

// walk traverses the export starting at the walk root, emitting one record per
// entry. Listings return names and attributes together, so no extra round-trip
// per entry is needed.
//
// Below the root, everything is reached by its name in the handle of the
// directory it was listed in: whatever is swapped for a symlink since then is
// not followed out of the root.
func (imp *Importer) walk(ctx context.Context, records chan<- *integration.Record) error {
	root, err := imp.fs.Lstat(ctx, imp.rootDir)
	if err != nil {
		records <- integration.NewError(imp.rootDir, err)
		return nil
	}

	imp.emit(ctx, records, imp.rootDir, root, func() (plakarnfs.File, error) {
		return imp.openRoot(ctx, root.Handle)
	})

	if root.IsDir() {
		imp.walkDir(ctx, records, imp.rootDir, root.Handle)
	}
	return nil
}

// openRoot opens the root. It has no listed parent: it must still be what was
// looked up as h, not what a symlink that took its place points to.
func (imp *Importer) openRoot(ctx context.Context, h []byte) (plakarnfs.File, error) {
	f, err := imp.fs.Open(ctx, imp.rootDir)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(f.Handle(), h) {
		_ = f.Close()
		return nil, fmt.Errorf("%s: replaced since it was listed", imp.rootDir)
	}
	return f, nil
}

// walkDir walks the directory dir, whose handle is h.
func (imp *Importer) walkDir(ctx context.Context, records chan<- *integration.Record, dir string, h []byte) {
	if ctx.Err() != nil {
		return
	}

	entries, err := imp.fs.ReadDirAt(ctx, h)
	if err != nil {
		records <- integration.NewError(dir, err)
		return
	}

	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}

		// A name is one path component: anything else would take the
		// walk wherever the server chooses, the same directory included.
		name := entry.Name()
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			records <- integration.NewError(dir, fmt.Errorf("server sent an invalid entry name: %q", name))
			continue
		}
		full := path.Join(dir, name)

		fi, err := entry.Info(ctx)
		if err != nil {
			records <- integration.NewError(full, err)
			continue
		}

		if imp.excludes.IsExcluded(full, fi.IsDir()) {
			continue
		}

		imp.emit(ctx, records, full, fi, func() (plakarnfs.File, error) {
			return imp.fs.OpenAt(ctx, h, name, os.O_RDONLY, 0)
		})

		if fi.IsDir() {
			// Look the name up again: another directory may have
			// replaced the listed one.
			sub, err := imp.fs.LookupAt(ctx, h, name)
			if err == nil && !sub.IsDir() {
				err = errors.New("no longer a directory")
			}
			if err != nil {
				records <- integration.NewError(full, err)
				continue
			}
			imp.walkDir(ctx, records, full, sub.Handle)
		}
	}
}

// emit converts an NFS entry into an integration.Record and pushes it onto the
// channel, resolving symlink targets as needed. Pulling the bytes of the record
// opens the file.
func (imp *Importer) emit(ctx context.Context, records chan<- *integration.Record, full string, fi *plakarnfs.Info, open opener) {
	var target string
	if fi.Mode()&fs.ModeSymlink != 0 {
		t, err := imp.fs.ReadlinkAt(ctx, fi.Handle)
		if err != nil {
			records <- integration.NewError(full, err)
			return
		}
		target = t
	}

	records <- integration.NewRecord(full, target, fi.FileInfo, []string{}, func() (io.ReadCloser, error) {
		return open()
	})
}
