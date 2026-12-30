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
	"io"
	"strings"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	plakarsmb "github.com/PlakarKorp/integrations/smb/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func aclRecord(pathname, sd string) *integration.Record {
	return integration.NewXattr(pathname, plakarsmb.SecurityAttr, integration.AttributeExtended,
		func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(sd)), nil })
}

// exportACLs restores recs below /root and returns the errors of the ACL
// records, keyed by pathname.
func exportACLs(t *testing.T, fs *fakeShare, restore bool, recs ...*integration.Record) map[string]error {
	t.Helper()
	p := &Exporter{conn: fs, rootDir: "/root", restoreACLs: restore}
	records := make(chan *integration.Record, len(recs))
	for _, r := range recs {
		records <- r
	}
	close(records)
	results := make(chan *integration.Result, len(recs))
	require.NoError(t, p.Export(t.Context(), nil, records, results))
	require.Len(t, results, len(recs), "every record is acknowledged once")

	errs := map[string]error{}
	for res := range results {
		if res.Record.IsXattr {
			errs[res.Record.Pathname] = res.Err
		}
	}
	return errs
}

func aclShare() *fakeShare {
	fs := newFakeShare(true)
	fs.dir("/root")
	return fs
}

func TestACLsAppliedDeepestFirst(t *testing.T) {
	fs := aclShare()
	errs := exportACLs(t, fs, true,
		dirRecord("/"), dirRecord("/d"), fileRecord("/d/f", "x"),
		aclRecord("/d", "D"), aclRecord("/d/f", "F"))

	for p, err := range errs {
		require.NoError(t, err, p)
	}
	assert.Equal(t, []string{"/root/d/f=F", "/root/d=D"}, fs.acls)
}

func TestACLOfRestoreRootLeftAlone(t *testing.T) {
	fs := aclShare()
	errs := exportACLs(t, fs, true, dirRecord("/"), fileRecord("/f", "x"), aclRecord("/", "R"), aclRecord("/f", "F"))

	require.NoError(t, errs["/"])
	assert.Equal(t, []string{"/root/f=F"}, fs.acls)
}

func TestACLsNotRestoredByDefault(t *testing.T) {
	fs := aclShare()
	errs := exportACLs(t, fs, false, dirRecord("/"), fileRecord("/f", "x"), aclRecord("/f", "F"))

	require.NoError(t, errs["/f"])
	assert.Empty(t, fs.acls)
	assert.Zero(t, (&Exporter{}).Flags())
	assert.Equal(t, location.FLAG_EXPORTXATTR, (&Exporter{restoreACLs: true}).Flags())
}

// Restoring /d with a plakar that does not strip ACL paths: the entries are
// /f and /d/f, for /d/f and /d/d/f in the snapshot, and the ACL of the former
// would land on the latter.
func TestACLsRefusedWhenPathsAreNotStripped(t *testing.T) {
	fs := aclShare()
	errs := exportACLs(t, fs, true,
		dirRecord("/"), fileRecord("/f", "x"), dirRecord("/d"), fileRecord("/d/f", "y"),
		aclRecord("/d", "D"), aclRecord("/d/f", "F"), aclRecord("/d/d", "DD"), aclRecord("/d/d/f", "DF"))

	assert.Len(t, errs, 4)
	for p, err := range errs {
		require.ErrorContains(t, err, "no ACL restored", p)
	}
	assert.Empty(t, fs.acls)
}

func TestACLNotAppliedToEntryThatFailed(t *testing.T) {
	fs := aclShare()
	fs.file("/root/f", "already there")
	errs := exportACLs(t, fs, true, dirRecord("/"), fileRecord("/f", "x"), aclRecord("/f", "F"))

	require.Error(t, errs["/f"])
	assert.Empty(t, fs.acls)
}

func TestACLNotAppliedThroughSymlink(t *testing.T) {
	fs := aclShare()
	link := symlinkRecord("/l", "f")
	errs := exportACLs(t, fs, true, dirRecord("/"), fileRecord("/f", "x"), link, aclRecord("/l", "L"))

	require.Error(t, errs["/l"])
	assert.Empty(t, fs.acls)
}
