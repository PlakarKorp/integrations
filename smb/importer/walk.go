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
	"context"
	"os"
	"path"

	"github.com/PlakarKorp/integration-sdk"
	plakarsmb "github.com/PlakarKorp/integrations/smb/common"
)

// walk traverses the share starting at the walk root, emitting one record per
// entry. Directory listings use Lstat semantics (symlinks are not followed), so
// reparse-point symlinks are captured as links rather than traversed.
func (imp *Importer) walk(ctx context.Context, records chan<- *integration.Record) error {
	info, err := imp.conn.Lstat(ctx, imp.rootDir)
	if err != nil {
		records <- integration.NewError(imp.rootDir, err)
		return nil
	}

	if !imp.noACLs {
		_, err := imp.conn.SecurityDescriptor(ctx, imp.rootDir)
		imp.noACLs = plakarsmb.IsUnsupported(err)
	}

	imp.emit(ctx, records, imp.rootDir, info)
	if info.IsDir() {
		imp.walkDir(ctx, records, imp.rootDir)
	}
	return nil
}

func (imp *Importer) walkDir(ctx context.Context, records chan<- *integration.Record, dir string) {
	if ctx.Err() != nil {
		return
	}

	entries, err := imp.conn.ReadDir(ctx, dir)
	if err != nil {
		records <- integration.NewError(dir, err)
		return
	}

	for _, info := range entries {
		if ctx.Err() != nil {
			return
		}

		name := info.Name()
		if name == "." || name == ".." {
			continue
		}

		full := path.Join(dir, name)
		if imp.excludes.IsExcluded(full, info.IsDir()) {
			continue
		}

		imp.emit(ctx, records, full, info)

		if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			imp.walkDir(ctx, records, full)
		}
	}
}

// emit converts an os.FileInfo into a integration.Record and pushes it onto the
// channel, resolving symlink targets as needed. The ACL follows as an extended
// attribute, except for symlinks.
func (imp *Importer) emit(ctx context.Context, records chan<- *integration.Record, full string, info os.FileInfo) {
	fileinfo := integration.FileInfoFromStat(info)

	var target string
	if info.Mode()&os.ModeSymlink != 0 {
		if t, err := imp.conn.Readlink(ctx, full); err != nil {
			records <- integration.NewError(full, err)
			return
		} else {
			target = t
		}
	}

	attrs := []string{}
	if !imp.noACLs && target == "" {
		attrs = append(attrs, plakarsmb.SecurityAttr)
	}
	records <- integration.NewRecord(full, target, fileinfo, attrs, imp.open(ctx, full))
	for _, attr := range attrs {
		records <- integration.NewXattr(full, attr, integration.AttributeExtended, imp.openACL(ctx, full))
	}
}
