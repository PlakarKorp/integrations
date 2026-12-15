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
	"io"
	"io/fs"
	"os"
	"path"

	"github.com/PlakarKorp/integration-sdk"
	plakarsmb "github.com/PlakarKorp/integrations/smb/common"
)

// onExists tells writeFileAtomic what to do when finalPath already exists.
type onExists int

const (
	failIfExists    onExists = iota // CONFIG: another client created a repository here
	keepExisting                    // packfiles, states: content-addressed, same bytes
	replaceExisting                 // locks: refreshed under the same name by their owner
)

// writeFileAtomic writes r to a temporary file next to finalPath, flushes it,
// then renames it into place, so a reader never observes a partially written
// file.
func writeFileAtomic(ctx context.Context, conn *plakarsmb.Conn, finalPath string, r io.Reader, exists onExists) (int64, error) {
	tmp, err := tempName(path.Dir(finalPath))
	if err != nil {
		return 0, err
	}

	fp, err := conn.Create(ctx, tmp)
	if err != nil {
		return 0, err
	}

	n, err := io.Copy(fp, r)
	if err == nil {
		err = fp.Sync()
	}
	if err != nil {
		_ = fp.Close()
		_ = conn.Remove(ctx, tmp)
		return 0, err
	}
	if err := fp.Close(); err != nil {
		_ = conn.Remove(ctx, tmp)
		return 0, err
	}

	if exists == replaceExisting {
		// Samba refuses to replace a file another client holds open,
		// so a refresh can fail while a reader has the lock open; the
		// refresher retries, and the lock stays whole throughout.
		err = conn.Replace(ctx, tmp, finalPath)
	} else {
		err = conn.Rename(ctx, tmp, finalPath)
		if exists == keepExisting && errors.Is(err, fs.ErrExist) {
			_ = conn.Remove(ctx, tmp)
			return n, nil
		}
	}
	if err != nil {
		_ = conn.Remove(ctx, tmp)
		return 0, err
	}

	return n, nil
}

func tempName(dir string) (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return path.Join(dir, ".tmp-"+hex.EncodeToString(buf[:])), nil
}

// entriesFrom keeps the regular files whose name is a hex-encoded MAC,
// skipping directories and leftover temporary files.
func entriesFrom(entries []os.FileInfo) []*integration.StorageResourceEntry {
	ret := make([]*integration.StorageResourceEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		t, err := hex.DecodeString(entry.Name())
		if err != nil || len(t) != len(integration.MAC{}) {
			continue
		}
		ret = append(ret, &integration.StorageResourceEntry{
			MAC:   integration.MAC(t),
			Size:  entry.Size(),
			MTime: entry.ModTime(),
		})
	}
	return ret
}

// listDir yields the objects in dir and reports whether to go on.
func listDir(ctx context.Context, conn *plakarsmb.Conn, dir string, yield func(*integration.StorageResourceEntry, error) bool) bool {
	entries, err := conn.ReadDir(ctx, dir)
	if err != nil {
		yield(nil, err)
		return false
	}
	for _, e := range entriesFrom(entries) {
		if !yield(e, nil) {
			return false
		}
	}
	return true
}
