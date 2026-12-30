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

package integration

import (
	"io"
	"strings"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/smb/common"
	"github.com/PlakarKorp/integrations/smb/exporter"
	"github.com/PlakarKorp/integrations/smb/importer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func adConfig(dc *domainController, root, user, pass string) map[string]string {
	return map[string]string{"location": "smb://" + dc.addr + "/" + share + root, "username": user, "password": pass}
}

// item is an imported record with its payload read.
type item struct {
	*integration.Record
	data string
}

// importAll walks root and returns its entries before its ACLs, the order
// kloset exports them in, with pathnames relative to root.
func importAll(t *testing.T, dc *domainController, root string, noXattr bool) (entries, acls []item) {
	t.Helper()
	ctx := t.Context()
	imp, err := importer.NewImporter(ctx, &integration.Options{NoXattr: noXattr}, "smb", adConfig(dc, root, adAdmin, adAdminPass))
	require.NoError(t, err)
	defer func() { _ = imp.Close(ctx) }()

	records := make(chan *integration.Record)
	errc := make(chan error, 1)
	go func() {
		_, err := imp.Import(ctx, records, nil)
		errc <- err
	}()
	for r := range records {
		require.NoError(t, r.Err, r.Pathname)
		it := item{Record: r}
		if r.IsXattr || r.FileInfo.Mode().IsRegular() {
			data, err := io.ReadAll(r.Reader)
			require.NoError(t, err, r.Pathname)
			it.data = string(data)
		}
		if r.Pathname = r.Pathname[len(root):]; r.Pathname == "" {
			r.Pathname = "/"
		}
		if r.IsXattr {
			acls = append(acls, it)
		} else {
			entries = append(entries, it)
		}
	}
	require.NoError(t, <-errc)
	return entries, acls
}

// restoreAll exports items below root as user and returns the errors of the
// ACLs, keyed by pathname.
func restoreAll(t *testing.T, dc *domainController, root, user, pass string, items []item) map[string]error {
	t.Helper()
	ctx := t.Context()
	config := adConfig(dc, root, user, pass)
	config["restore_acls"] = "true"
	exp, err := exporter.NewExporter(ctx, &integration.Options{}, "smb", config)
	require.NoError(t, err)
	defer func() { _ = exp.Close(ctx) }()

	records := make(chan *integration.Record, len(items))
	for _, it := range items {
		r := *it.Record
		r.Reader = fileRecord(r.Pathname, it.data).Reader
		records <- &r
	}
	close(records)
	results := make(chan *integration.Result, len(items))
	require.NoError(t, exp.Export(ctx, nil, records, results))

	errs := map[string]error{}
	for res := range results {
		if res.Record.IsXattr {
			errs[res.Record.Pathname] = res.Err
		} else {
			require.NoError(t, res.Err, res.Record.Pathname)
		}
	}
	return errs
}

// sddl returns the descriptor of p as Samba stores it.
func (d *domainController) sddl(t *testing.T, p string) string {
	t.Helper()
	return d.sh(t, "samba-tool ntacl get --as-sddl "+shareDir+p)
}

// aclTree creates dir/src: a protected directory only its owner can enter,
// with a file whose ACL is explicit and one that inherits its own.
func aclTree(t *testing.T, dc *domainController) string {
	t.Helper()
	dir := "/" + t.Name()
	dc.sh(t, "set -e; cd "+shareDir+" && mkdir -p ."+dir+"/src/private ."+dir+"/dst && chmod -R 777 ."+dir+
		" && cd ."+dir+"/src/private && echo -n one > explicit && echo -n two > inherited"+
		" && sid=$(samba-tool user show plakar --attributes=objectSid | sed -n 's/^objectSid: //p')"+
		" && samba-tool ntacl set \"O:${sid}G:DUD:PAI(A;OICI;FA;;;${sid})(A;OICI;FA;;;DA)\" ."+
		" && samba-tool ntacl set \"O:${sid}G:DUD:PAI(A;;FA;;;${sid})(A;;FA;;;DA)(D;;FW;;;BG)\" explicit"+
		" && samba-tool ntacl set \"O:${sid}G:DUD:AI(A;ID;FA;;;${sid})(A;ID;FA;;;DA)\" inherited")
	return dir
}

var aclPaths = []string{"/private", "/private/explicit", "/private/inherited"}

func TestACLRoundTrip(t *testing.T) {
	dc := activeDirectory(t)
	dir := aclTree(t, dc)
	entries, acls := importAll(t, dc, dir+"/src", false)
	require.Len(t, acls, len(entries))

	errs := restoreAll(t, dc, dir+"/dst", adAdmin, adAdminPass, append(entries, acls...))
	for p, err := range errs {
		require.NoError(t, err, p)
	}
	for _, p := range aclPaths {
		assert.Equal(t, dc.sddl(t, dir+"/src"+p), dc.sddl(t, dir+"/dst"+p), p)
	}
	assert.Equal(t, "one", dc.sh(t, "cat "+shareDir+dir+"/dst/private/explicit"))
}

// A plain user cannot give files away: the DACL is restored and the owner is
// reported.
func TestACLRestoreWithoutOwnerPrivilege(t *testing.T) {
	dc := activeDirectory(t)
	dir := aclTree(t, dc)
	dc.sh(t, "cd "+shareDir+dir+"/src/private && samba-tool ntacl set 'O:DAG:DAD:PAI(A;;FA;;;DA)(A;;FR;;;WD)' explicit")
	entries, acls := importAll(t, dc, dir+"/src", false)

	errs := restoreAll(t, dc, dir+"/dst", adUser, adPassword, append(entries, acls...))
	require.ErrorIs(t, errs["/private/explicit"], common.ErrOwnerNotSet)
	require.NoError(t, errs["/private/inherited"])

	_, want, _ := strings.Cut(dc.sddl(t, dir+"/src/private/explicit"), "D:")
	_, got, _ := strings.Cut(dc.sddl(t, dir+"/dst/private/explicit"), "D:")
	assert.Equal(t, want, got)
}

func TestImportNoXattrSkipsACLs(t *testing.T) {
	dc := activeDirectory(t)
	entries, acls := importAll(t, dc, aclTree(t, dc)+"/src", true)
	assert.Empty(t, acls)
	for _, e := range entries {
		assert.Empty(t, e.ExtendedAttributes, e.Pathname)
	}
}
