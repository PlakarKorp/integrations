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
	"encoding/hex"
	"fmt"
	"io"
	"iter"
	"path"

	"github.com/PlakarKorp/integration-sdk"
	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
)

// Buckets stores content-addressed blobs (packfiles or states) under 256
// subdirectories keyed by the first byte of the MAC, matching the layout used
// by the fs and sftp storage backends.
type Buckets struct {
	fs   plakarnfs.FS
	path string
}

func NewBuckets(fsys plakarnfs.FS, path string) Buckets {
	return Buckets{fs: fsys, path: path}
}

func (b *Buckets) Create(ctx context.Context) error {
	if err := mkdirAll(ctx, b.fs, b.path, 0o700); err != nil {
		return err
	}
	for i := range 256 {
		if err := b.fs.Mkdir(ctx, path.Join(b.path, fmt.Sprintf("%02x", i)), 0o700); err != nil {
			return fmt.Errorf("mkdir bucket %02x: %w", i, err)
		}
	}
	return nil
}

func (b *Buckets) bucketPath(mac integration.MAC) string {
	return path.Join(b.path, fmt.Sprintf("%02x", mac[0]), fmt.Sprintf("%064x", mac))
}

func (b *Buckets) List(ctx context.Context) iter.Seq2[*integration.StorageResourceEntry, error] {
	return func(yield func(*integration.StorageResourceEntry, error) bool) {
		for i := range 256 {
			if !listDir(ctx, b.fs, path.Join(b.path, fmt.Sprintf("%02x", i)), yield) {
				return
			}
		}
	}
}

// listDir yields an entry for each MAC-named file in dir, and reports whether
// the caller should go on.
func listDir(ctx context.Context, fsys plakarnfs.FS, dir string, yield func(*integration.StorageResourceEntry, error) bool) bool {
	entries, err := fsys.ReadDir(ctx, dir)
	if err != nil {
		yield(nil, err)
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		t, err := hex.DecodeString(entry.Name())
		if err != nil || len(t) != 32 {
			continue
		}
		if !yield(&integration.StorageResourceEntry{MAC: integration.MAC(t)}, nil) {
			return false
		}
	}
	return true
}

func (b *Buckets) Get(ctx context.Context, mac integration.MAC) (io.ReadCloser, error) {
	return b.fs.Open(ctx, b.bucketPath(mac))
}

// GetRange reads at most rg.Length bytes from rg.Offset.
func (b *Buckets) GetRange(ctx context.Context, mac integration.MAC, rg *integration.Range) (io.ReadCloser, error) {
	f, err := b.fs.Open(ctx, b.bucketPath(mac))
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.NewSectionReader(f, int64(rg.Offset), int64(rg.Length)), f}, nil
}

func (b *Buckets) Remove(ctx context.Context, mac integration.MAC) error {
	return b.fs.Remove(ctx, b.bucketPath(mac))
}

func (b *Buckets) Put(ctx context.Context, mac integration.MAC, rd io.Reader) (int64, error) {
	return writeFileAtomic(ctx, b.fs, b.bucketPath(mac), b.path, 0o600, rd)
}
