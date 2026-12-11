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
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"iter"
	"path"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
)

func init() {
	_ = integration.RegisterStore("nfs", 0, NewStore)
}

// poolSize is how many mounts of the export a store keeps open. Each one
// carries a single RPC at a time, so this bounds how many storage operations
// run in parallel.
const poolSize = 8

type Store struct {
	cfg  *plakarnfs.Config
	conn *plakarnfs.Pool

	packfiles Buckets
	states    Buckets
}

func NewStore(ctx context.Context, proto string, storeConfig map[string]string) (integration.Store, error) {
	cfg, err := plakarnfs.ParseConfig(storeConfig)
	if err != nil {
		return nil, err
	}

	conn, err := plakarnfs.NewPool(cfg, poolSize)
	if err != nil {
		return nil, err
	}

	return &Store{cfg: cfg, conn: conn}, nil
}

func (s *Store) Origin() string        { return s.cfg.Origin() }
func (s *Store) Root() string          { return s.cfg.Root }
func (s *Store) Type() string          { return "nfs" }
func (s *Store) Flags() location.Flags { return 0 }

func (s *Store) Mode(context.Context) (integration.Mode, error) {
	return integration.ModeRead | integration.ModeWrite, nil
}

// Size is unknown: computing it would mean walking every bucket directory
// over the network, which the interface already warns is costly even for a
// local filesystem.
func (s *Store) Size(context.Context) (int64, error) {
	return -1, nil
}

// Path joins args onto the store's configured root.
func (s *Store) Path(args ...string) string {
	return path.Join(append([]string{s.cfg.Root}, args...)...)
}

func (s *Store) Create(ctx context.Context, config []byte) error {
	if err := s.ensureEmptyDir(s.Path()); err != nil {
		return err
	}

	s.packfiles = NewBuckets(s.conn, s.Path("packfiles"))
	if err := s.packfiles.Create(); err != nil {
		return err
	}

	s.states = NewBuckets(s.conn, s.Path("states"))
	if err := s.states.Create(); err != nil {
		return err
	}

	if err := s.conn.Mkdir(s.Path("locks"), 0o700); err != nil {
		return err
	}

	_, err := writeFileAtomic(s.conn, s.Path("CONFIG"), s.Path(), 0o600, bytes.NewReader(config))
	return err
}

// ensureEmptyDir creates p if missing, or confirms it's an empty directory.
func (s *Store) ensureEmptyDir(p string) error {
	attr, _, err := s.conn.Lookup(p)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return mkdirAll(s.conn, p, 0o700)
	}
	if attr != nil && !plakarnfs.IsDir(attr) {
		return errors.New("storage root is not a directory")
	}

	entries, err := s.conn.ReadDirPlus(p)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.FileName == "." || entry.FileName == ".." {
			continue
		}
		return errors.New("storage root is not empty")
	}
	return nil
}

func (s *Store) Open(ctx context.Context) ([]byte, error) {
	s.packfiles = NewBuckets(s.conn, s.Path("packfiles"))
	s.states = NewBuckets(s.conn, s.Path("states"))

	rd, err := s.conn.OpenReader(s.Path("CONFIG"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rd.Close() }()

	return io.ReadAll(rd)
}

func (s *Store) Ping(ctx context.Context) error {
	_, _, err := s.conn.Lookup(s.Path())
	return err
}

func (s *Store) Close(ctx context.Context) error {
	return s.conn.Close()
}

func (s *Store) List(ctx context.Context, res integration.StorageResource, _ integration.StorageFlag) iter.Seq2[*integration.StorageResourceEntry, error] {
	switch res {
	case integration.StorageResourcePackfile:
		return s.packfiles.List()
	case integration.StorageResourceState:
		return s.states.List()
	case integration.StorageResourceLock:
		return func(yield func(*integration.StorageResourceEntry, error) bool) {
			listDir(s.conn, s.Path("locks"), yield)
		}
	default:
		return func(yield func(*integration.StorageResourceEntry, error) bool) {
			yield(nil, errors.ErrUnsupported)
		}
	}
}

func (s *Store) Put(ctx context.Context, res integration.StorageResource, _ integration.StorageFlag, mac integration.MAC, rd io.Reader) (int64, error) {
	switch res {
	case integration.StorageResourcePackfile:
		return s.packfiles.Put(mac, rd)
	case integration.StorageResourceState:
		return s.states.Put(mac, rd)
	case integration.StorageResourceLock:
		return s.putLock(ctx, mac, rd)
	default:
		return -1, errors.ErrUnsupported
	}
}

func (s *Store) Get(ctx context.Context, res integration.StorageResource, _ integration.StorageFlag, mac integration.MAC, rg *integration.Range) (io.ReadCloser, error) {
	switch res {
	case integration.StorageResourcePackfile:
		if rg == nil {
			return s.packfiles.Get(mac)
		}
		return s.packfiles.GetRange(mac, rg)
	case integration.StorageResourceState:
		if rg != nil {
			return nil, errors.ErrUnsupported
		}
		return s.states.Get(mac)
	case integration.StorageResourceLock:
		if rg != nil {
			return nil, errors.ErrUnsupported
		}
		return s.getLock(ctx, mac)
	default:
		return nil, errors.ErrUnsupported
	}
}

func (s *Store) Delete(ctx context.Context, res integration.StorageResource, _ integration.StorageFlag, mac integration.MAC) error {
	switch res {
	case integration.StorageResourcePackfile:
		return s.packfiles.Remove(mac)
	case integration.StorageResourceState:
		return s.states.Remove(mac)
	case integration.StorageResourceLock:
		return s.deleteLock(ctx, mac)
	default:
		return errors.ErrUnsupported
	}
}

func (s *Store) putLock(ctx context.Context, lockID integration.MAC, rd io.Reader) (int64, error) {
	locksDir := s.Path("locks")
	return writeFileAtomic(s.conn, path.Join(locksDir, hex.EncodeToString(lockID[:])), locksDir, 0o600, rd)
}

func (s *Store) getLock(ctx context.Context, lockID integration.MAC) (io.ReadCloser, error) {
	return s.conn.OpenReader(path.Join(s.Path("locks"), hex.EncodeToString(lockID[:])))
}

func (s *Store) deleteLock(ctx context.Context, lockID integration.MAC) error {
	return s.conn.Remove(path.Join(s.Path("locks"), hex.EncodeToString(lockID[:])))
}
