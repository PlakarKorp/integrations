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
	"maps"
	"testing"

	"github.com/PlakarKorp/integrations/smb/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// kerberos connects to the domain controller with auth=kerberos and params.
func kerberos(t *testing.T, params map[string]string) (*common.Conn, error) {
	t.Helper()
	dc := activeDirectory(t)
	config := map[string]string{
		"location":  "smb://" + dc.addr + "/" + share,
		"auth":      "kerberos",
		"krb5_conf": dc.krb5conf,
		"spn":       adSPN,
	}
	maps.Copy(config, params)
	cfg, err := common.ParseConfig(config)
	require.NoError(t, err)
	return common.Connect(t.Context(), cfg)
}

func requireListable(t *testing.T, conn *common.Conn, err error) {
	t.Helper()
	require.NoError(t, err)
	_, err = conn.ReadDir(t.Context(), "/")
	require.NoError(t, err)
	require.NoError(t, conn.Close(t.Context()))
}

func TestKerberosPassword(t *testing.T) {
	conn, err := kerberos(t, map[string]string{"username": adUser, "password": adPassword})
	requireListable(t, conn, err)
}

func TestKerberosExplicitRealm(t *testing.T) {
	conn, err := kerberos(t, map[string]string{"username": adUser, "password": adPassword, "domain": adRealm})
	requireListable(t, conn, err)
}

func TestKerberosKeytab(t *testing.T) {
	keytab := activeDirectory(t).fetch(t, "/plakar.keytab")
	conn, err := kerberos(t, map[string]string{"username": adUser, "keytab": keytab})
	requireListable(t, conn, err)
}

func TestKerberosCCache(t *testing.T) {
	dc := activeDirectory(t)
	dc.sh(t, "echo '"+adPassword+"' | kinit -c FILE:/tmp/plakar.cc "+adUser)
	ccache := dc.fetch(t, "/tmp/plakar.cc")

	t.Run("parameter", func(t *testing.T) {
		conn, err := kerberos(t, map[string]string{"ccache": ccache})
		requireListable(t, conn, err)
	})
	t.Run("environment", func(t *testing.T) {
		t.Setenv("KRB5CCNAME", "FILE:"+ccache)
		conn, err := kerberos(t, nil)
		requireListable(t, conn, err)
	})
	t.Run("other user", func(t *testing.T) {
		_, err := kerberos(t, map[string]string{"ccache": ccache, "username": "alice"})
		require.ErrorContains(t, err, "alice")
	})
}

func TestKerberosWrongPassword(t *testing.T) {
	_, err := kerberos(t, map[string]string{"username": adUser, "password": "not-the-password"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "not-the-password")
}

func TestKerberosWithoutCredential(t *testing.T) {
	t.Setenv("KRB5CCNAME", "")
	_, err := kerberos(t, nil)
	require.ErrorContains(t, err, "no credential")
}
