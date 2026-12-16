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
	plakarsmb "github.com/PlakarKorp/integrations/smb/common"
)

func init() {
	_ = integration.RegisterStore("smb", 0, NewStore)
}

type Store struct {
	cfg  *plakarsmb.Config
	conn *plakarsmb.Conn

	packfiles Buckets
	states    Buckets
}

func NewStore(ctx context.Context, proto string, storeConfig map[string]string) (integration.Store, error) {
	cfg, err := plakarsmb.ParseConfig(storeConfig)
	if err != nil {
		return nil, err
	}

	conn, err := plakarsmb.Connect(ctx, cfg)
	if err != nil {
		return nil, err
	}

	return &Store{cfg: cfg, conn: conn}, nil
}

func (s *Store) Origin() string        { return s.cfg.Origin() }
func (s *Store) Root() string          { return s.cfg.Root }
func (s *Store) Type() string          { return "smb" }
func (s *Store) Flags() location.Flags { return 0 }

func (s *Store) Mode(context.Context) (integration.Mode, error) {
	return integration.ModeRead | integration.ModeWrite, nil
}

// Size is unknown: computing it would mean walking every bucket directory
// over the network.
func (s *Store) Size(context.Context) (int64, error) {
	return -1, nil
}

// Path joins args onto the store's configured root within the share.
func (s *Store) Path(args ...string) string {
	return path.Join(append([]string{s.cfg.Root}, args...)...)
}

func (s *Store) Create(ctx context.Context, config []byte) error {
	if err := s.ensureEmptyDir(ctx, s.Path()); err != nil {
		return err
	}

	s.packfiles = NewBuckets(s.conn, s.Path("packfiles"))
	if err := s.packfiles.Create(ctx); err != nil {
		return err
	}

	s.states = NewBuckets(s.conn, s.Path("states"))
	if err := s.states.Create(ctx); err != nil {
		return err
	}

	if err := s.conn.MkdirAll(ctx, s.Path("locks"), 0o700); err != nil {
		return err
	}

	_, err := writeFileAtomic(ctx, s.conn, s.Path("CONFIG"), bytes.NewReader(config), failIfExists)
	return err
}

// ensureEmptyDir creates p if missing, or confirms it is an empty directory.
func (s *Store) ensureEmptyDir(ctx context.Context, p string) error {
	fi, err := s.conn.Lstat(ctx, p)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return s.conn.MkdirAll(ctx, p, 0o700)
	}
	if !fi.IsDir() {
		return errors.New("storage root is not a directory")
	}

	entries, err := s.conn.ReadDir(ctx, p)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return errors.New("storage root is not empty")
	}
	return nil
}

func (s *Store) Open(ctx context.Context) ([]byte, error) {
	s.packfiles = NewBuckets(s.conn, s.Path("packfiles"))
	s.states = NewBuckets(s.conn, s.Path("states"))

	rd, err := s.conn.Open(ctx, s.Path("CONFIG"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rd.Close() }()

	return io.ReadAll(rd)
}

func (s *Store) Ping(ctx context.Context) error {
	_, err := s.conn.Lstat(ctx, s.Path())
	return err
}

func (s *Store) Close(ctx context.Context) error {
	return s.conn.Close(ctx)
}

func (s *Store) List(ctx context.Context, res integration.StorageResource, _ integration.StorageFlag) iter.Seq2[*integration.StorageResourceEntry, error] {
	switch res {
	case integration.StorageResourcePackfile:
		return s.packfiles.List(ctx)
	case integration.StorageResourceState:
		return s.states.List(ctx)
	case integration.StorageResourceLock:
		return func(yield func(*integration.StorageResourceEntry, error) bool) {
			listDir(ctx, s.conn, s.Path("locks"), yield)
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
		return s.packfiles.Put(ctx, mac, rd)
	case integration.StorageResourceState:
		return s.states.Put(ctx, mac, rd)
	case integration.StorageResourceLock:
		return writeFileAtomic(ctx, s.conn, s.lockPath(mac), rd, replaceExisting)
	default:
		return -1, errors.ErrUnsupported
	}
}

func (s *Store) Get(ctx context.Context, res integration.StorageResource, _ integration.StorageFlag, mac integration.MAC, rg *integration.Range) (io.ReadCloser, error) {
	switch res {
	case integration.StorageResourcePackfile:
		if rg == nil {
			return s.packfiles.Get(ctx, mac)
		}
		return s.packfiles.GetRange(ctx, mac, rg)
	case integration.StorageResourceState:
		if rg != nil {
			return nil, errors.ErrUnsupported
		}
		return s.states.Get(ctx, mac)
	case integration.StorageResourceLock:
		if rg != nil {
			return nil, errors.ErrUnsupported
		}
		return s.conn.Open(ctx, s.lockPath(mac))
	default:
		return nil, errors.ErrUnsupported
	}
}

func (s *Store) Delete(ctx context.Context, res integration.StorageResource, _ integration.StorageFlag, mac integration.MAC) error {
	switch res {
	case integration.StorageResourcePackfile:
		return s.packfiles.Remove(ctx, mac)
	case integration.StorageResourceState:
		return s.states.Remove(ctx, mac)
	case integration.StorageResourceLock:
		return s.conn.Remove(ctx, s.lockPath(mac))
	default:
		return errors.ErrUnsupported
	}
}

func (s *Store) lockPath(mac integration.MAC) string {
	return path.Join(s.Path("locks"), hex.EncodeToString(mac[:]))
}
