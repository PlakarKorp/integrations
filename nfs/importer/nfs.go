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
	"fmt"
	"io"
	"path"

	"github.com/PlakarKorp/go-nfs/nfs3"
	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/exclude"
	"github.com/PlakarKorp/integration-sdk/location"
	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
)

func init() {
	_ = integration.RegisterImporter("nfs", 0, NewImporter)
}

type Importer struct {
	opts *integration.Options

	cfg *plakarnfs.Config
	fs  *nfs3.FS

	rootDir  string
	excludes *exclude.RuleSet
}

func NewImporter(appCtx context.Context, opts *integration.Options, name string, config map[string]string) (integration.Importer, error) {
	cfg, err := plakarnfs.ParseConfig(config)
	if err != nil {
		return nil, err
	}

	excludes := exclude.NewRuleSet()
	if err := excludes.AddRulesFromArray(opts.Excludes); err != nil {
		return nil, fmt.Errorf("failed to setup exclude rules: %w", err)
	}

	fsys, err := plakarnfs.Connect(appCtx, cfg)
	if err != nil {
		return nil, err
	}

	return &Importer{
		opts:     opts,
		cfg:      cfg,
		fs:       fsys,
		rootDir:  cfg.Root,
		excludes: excludes,
	}, nil
}

func (imp *Importer) Type() string {
	return "nfs"
}

func (imp *Importer) Origin() string {
	return imp.cfg.Origin()
}

func (imp *Importer) Root() string {
	return imp.rootDir
}

func (imp *Importer) Flags() location.Flags {
	return 0
}

func (imp *Importer) Import(ctx context.Context, records chan<- *integration.Record, results <-chan *integration.Result) (map[string]string, error) {
	defer close(records)
	return nil, imp.walk(ctx, records)
}

func (imp *Importer) Ping(ctx context.Context) error {
	_, err := imp.fs.Lstat(ctx, imp.rootDir)
	return err
}

func (imp *Importer) Close(ctx context.Context) error {
	return imp.fs.Close(ctx)
}

// open is the lazy reader handed to Plakar; pulling the bytes of a record opens
// the file.
func (imp *Importer) open(ctx context.Context, p string, dir, h []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) {
		return imp.openIn(ctx, p, dir, h)
	}
}

// openIn opens p, the entry its last component names in the directory handle
// dir. A path is resolved again when it is opened, symlinks included, while
// LOOKUP follows none: where the two disagree, p or a parent of it was swapped
// for a symlink since it was listed, and would take the backup wherever that
// points. The root has no listed parent: it must still be what was looked up
// as h.
func (imp *Importer) openIn(ctx context.Context, p string, dir, h []byte) (*nfs3.File, error) {
	f, err := imp.fs.Open(ctx, p)
	if err != nil {
		return nil, err
	}
	if dir != nil {
		var res *nfs3.LOOKUP3resok
		if res, err = imp.fs.Client.Lookup(ctx, dir, path.Base(p)); err == nil {
			h = res.Object.Data
		}
	}
	if err == nil && !bytes.Equal(f.Handle(), h) {
		err = fmt.Errorf("%s: reached through a symbolic link", p)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
