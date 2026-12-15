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
	"fmt"
	"io"
	"path"

	plakarsmb "github.com/PlakarKorp/integrations/smb/common"
	"github.com/PlakarKorp/kloset/connectors/storage"
	"github.com/PlakarKorp/kloset/objects"
)

// Buckets stores content-addressed blobs (packfiles or states) under 256
// subdirectories keyed by the first byte of the MAC, matching the layout used
// by the fs, sftp and nfs storage backends.
type Buckets struct {
	conn *plakarsmb.Conn
	path string
}

func NewBuckets(conn *plakarsmb.Conn, path string) Buckets {
	return Buckets{conn: conn, path: path}
}

func (b *Buckets) Create(ctx context.Context) error {
	for i := range 256 {
		if err := b.conn.MkdirAll(ctx, path.Join(b.path, fmt.Sprintf("%02x", i)), 0o700); err != nil {
			return fmt.Errorf("mkdir bucket %02x: %w", i, err)
		}
	}
	return nil
}

func (b *Buckets) objectPath(mac objects.MAC) string {
	return path.Join(b.path, fmt.Sprintf("%02x", mac[0]), fmt.Sprintf("%064x", mac))
}

func (b *Buckets) List(ctx context.Context) ([]objects.MAC, error) {
	ret := make([]objects.MAC, 0)
	for i := range 256 {
		entries, err := b.conn.ReadDir(ctx, path.Join(b.path, fmt.Sprintf("%02x", i)))
		if err != nil {
			return nil, err
		}
		ret = append(ret, macsFromEntries(entries)...)
	}
	return ret, nil
}

func (b *Buckets) Get(ctx context.Context, mac objects.MAC) (io.ReadCloser, error) {
	return b.conn.Open(ctx, b.objectPath(mac))
}

func (b *Buckets) GetRange(ctx context.Context, mac objects.MAC, rg *storage.Range) (io.ReadCloser, error) {
	fp, err := b.conn.Open(ctx, b.objectPath(mac))
	if err != nil {
		return nil, err
	}
	return &rangeReader{
		Reader: io.NewSectionReader(fp, int64(rg.Offset), int64(rg.Length)),
		Closer: fp,
	}, nil
}

func (b *Buckets) Remove(ctx context.Context, mac objects.MAC) error {
	return b.conn.Remove(ctx, b.objectPath(mac))
}

func (b *Buckets) Put(ctx context.Context, mac objects.MAC, rd io.Reader) (int64, error) {
	return writeFileAtomic(ctx, b.conn, b.objectPath(mac), rd, keepExisting)
}

type rangeReader struct {
	io.Reader
	io.Closer
}
