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
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	plakarsmb "github.com/PlakarKorp/integrations/smb/common"
)

var errACLMismatch = errors.New("no ACL restored: the ACLs of the snapshot do not match the restored entries, " +
	"as when plakar is too old to restore the ACLs of a subdirectory")

// acls collects the ACLs of a restore. They are applied once all the data is
// written, deepest entries first, so that none gets in the way of the restore.
// Paths are those on the share.
type acls struct {
	restored map[string]bool // entries received, true for those written
	pending  []pendingACL
}

type pendingACL struct {
	record   *integration.Record
	pathname string
	sd       []byte
}

func newACLs() *acls {
	return &acls{restored: make(map[string]bool)}
}

// entry notes the outcome of an entry. A symlink never counts as written: the
// server may follow it, and the ACL would land on its target.
func (a *acls) entry(record *integration.Record, pathname string, err error) {
	a.restored[pathname] = err == nil && record.FileInfo.Mode()&os.ModeSymlink == 0
}

func (a *acls) add(record *integration.Record, pathname string) error {
	// One byte over the limit is enough for the descriptor to be refused.
	sd, err := io.ReadAll(io.LimitReader(record.Reader, plakarsmb.MaxSecurityDescriptor+1))
	if err != nil {
		return fmt.Errorf("read ACL of %q: %w", record.Pathname, err)
	}
	a.pending = append(a.pending, pendingACL{record: record, pathname: pathname, sd: sd})
	return nil
}

// matches reports whether every ACL belongs to an entry of the restore. Older
// plakar versions do not strip the restored directory from ACL paths the way
// they do for entries. An ACL could then land on an unrelated entry, but some
// path always ends up without one: the deepest is longer than any entry's.
func (a *acls) matches() bool {
	for _, p := range a.pending {
		if _, ok := a.restored[p.pathname]; !ok {
			return false
		}
	}
	return true
}

func (p *Exporter) applyACLs(ctx context.Context, a *acls, results chan<- *integration.Result) {
	matches := a.matches()
	slices.SortStableFunc(a.pending, func(x, y pendingACL) int {
		return cmp.Compare(strings.Count(y.pathname, "/"), strings.Count(x.pathname, "/"))
	})
	for _, acl := range a.pending {
		err := errACLMismatch
		if matches {
			err = p.applyACL(ctx, a, acl)
		}
		if err != nil {
			results <- acl.record.Error(err)
		} else {
			results <- acl.record.Ok()
		}
	}
}

func (p *Exporter) applyACL(ctx context.Context, a *acls, acl pendingACL) error {
	if acl.pathname == path.Clean(p.rootDir) {
		// The restore root is the user's: its ACL is left alone.
		return nil
	}
	if !a.restored[acl.pathname] {
		return fmt.Errorf("ACL of %q not restored: it is a symlink or was not restored itself", acl.pathname)
	}
	if err := p.conn.SetSecurityDescriptor(ctx, acl.pathname, acl.sd); err != nil {
		return fmt.Errorf("ACL of %q: %w", acl.pathname, err)
	}
	return nil
}
