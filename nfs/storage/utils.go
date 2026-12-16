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
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"time"

	"github.com/PlakarKorp/go-nfs/nfs3"
	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
)

// cleanupTimeout bounds the removal of a temp file after a failed write.
var cleanupTimeout = 10 * time.Second

// openReader opens the file at p for streaming reads.
func openReader(ctx context.Context, fsys *nfs3.FS, p string) (io.ReadCloser, error) {
	f, err := fsys.Open(ctx, p)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// writeFileAtomic writes r to a temp file under tmpDir, then renames it to
// finalPath, so a reader never observes a partially written file. NFSv3
// RENAME is atomic (RFC 1813 §3.3.14) regardless of which directories the
// temp and final names live in, as long as they're on the same export.
func writeFileAtomic(ctx context.Context, fsys *nfs3.FS, finalPath, tmpDir string, perm fs.FileMode, r io.Reader) (int64, error) {
	tmp, err := tempName(tmpDir)
	if err != nil {
		return 0, err
	}

	// A cancelled write still has its temp file to remove, without
	// waiting forever on a server that no longer answers.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	cr := &countingReader{r: r}
	if err := plakarnfs.WriteFile(ctx, fsys, tmp, perm, cr); err != nil {
		_ = fsys.Remove(cleanup, tmp)
		return 0, err
	}

	if err := fsys.Rename(ctx, tmp, finalPath); err != nil {
		_ = fsys.Remove(cleanup, tmp)
		return 0, err
	}

	return cr.n, nil
}

func tempName(dir string) (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return path.Join(dir, ".tmp-"+hex.EncodeToString(buf[:])), nil
}

// countingReader tracks how many bytes have been read through it, so Put can
// report the number of bytes written without a second pass.
type countingReader struct {
	r io.Reader
	n int64
}

func (cr *countingReader) Read(p []byte) (int, error) {
	n, err := cr.r.Read(p)
	cr.n += int64(n)
	return n, err
}

// mkdirAll creates pathname and its missing parents. It looks before it
// creates: a Linux server refuses MKDIR in a parent the caller cannot write
// to before it notices the directory is already there.
func mkdirAll(ctx context.Context, fsys *nfs3.FS, pathname string, perm fs.FileMode) error {
	fi, err := fsys.Stat(ctx, pathname)
	switch {
	case err == nil && fi.IsDir():
		return nil
	case err == nil:
		return fmt.Errorf("mkdir %q: not a directory", pathname)
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := mkdirAll(ctx, fsys, path.Dir(pathname), perm); err != nil {
		return err
	}
	return fsys.Mkdir(ctx, pathname, perm)
}
