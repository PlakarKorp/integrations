package mysqlconn

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseConnConfig_SSLDataParams(t *testing.T) {
	t.Run("path only", func(t *testing.T) {
		cc, err := ParseConnConfig(false, map[string]string{"ssl_cert": "/etc/ssl/client.pem"})
		require.NoError(t, err)
		assert.Equal(t, "/etc/ssl/client.pem", cc.SSLCert)
		assert.Empty(t, cc.tmpFiles)
	})

	t.Run("inline data writes a temp file", func(t *testing.T) {
		cc, err := ParseConnConfig(false, map[string]string{"ssl_cert_data": "fake-pem-content"})
		require.NoError(t, err)
		require.Len(t, cc.tmpFiles, 1)

		content, err := os.ReadFile(cc.SSLCert)
		require.NoError(t, err)
		assert.Equal(t, "fake-pem-content", string(content))

		cc.Cleanup()
		_, err = os.Stat(cc.SSLCert)
		assert.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("path and data together are rejected", func(t *testing.T) {
		_, err := ParseConnConfig(false, map[string]string{
			"ssl_key":      "/etc/ssl/client-key.pem",
			"ssl_key_data": "fake-key-content",
		})
		require.ErrorContains(t, err, `"ssl_key" and "ssl_key_data" are mutually exclusive`)
	})

	t.Run("all three file params support inline data", func(t *testing.T) {
		cc, err := ParseConnConfig(false, map[string]string{
			"ssl_cert_data": "cert",
			"ssl_key_data":  "key",
			"ssl_ca_data":   "ca",
		})
		require.NoError(t, err)
		defer cc.Cleanup()

		for _, path := range []string{cc.SSLCert, cc.SSLKey, cc.SSLCA} {
			require.FileExists(t, path)
		}
		assert.Len(t, cc.tmpFiles, 3)
	})
}

func TestMariaDBSSLMode(t *testing.T) {
	for _, tt := range []struct {
		mode  string
		flags []string
	}{
		{"", nil},
		{"Disabled", []string{"--skip-ssl"}},
		{"preferred", []string{"--ssl", "--skip-ssl-verify-server-cert"}},
		{"VERIFY_IDENTITY", []string{"--ssl", "--ssl-verify-server-cert"}},
	} {
		conn := ConnConfig{ExpectedFlavor: "mariadb", SSLMode: tt.mode,
			Host: "db", Port: "3306", Username: "u", SSLCert: "cert", SSLKey: "key", SSLCA: "ca"}
		want := []string{"--defaults-extra-file=p", "-h", "db", "-P", "3306", "-u", "u", "--ssl-cert=cert", "--ssl-key=key", "--ssl-ca=ca"}
		assert.Equal(t, append(want, tt.flags...), conn.ArgsWithPassword("--defaults-extra-file=p"), tt.mode)
	}
}

func TestMySQLSSLMode(t *testing.T) {
	for _, mode := range []string{"", "disabled", "preferred", "REQUIRED", "verify_ca", "verify_identity"} {
		conn, err := ParseConnConfig(false, map[string]string{"ssl_mode": mode})
		require.NoError(t, err)
		conn.ExpectedFlavor = "mysql"
		want := []string{"-h", "127.0.0.1", "-P", "3306"}
		if mode != "" {
			want = append(want, "--ssl-mode="+mode)
		}
		assert.Equal(t, want, conn.Args())
	}

	for _, proxy := range []bool{false, true} {
		_, err := ParseConnConfig(proxy, map[string]string{"ssl_mode": "bogus"})
		require.ErrorContains(t, err, "invalid ssl_mode")
		require.Contains(t, err.Error(), "required, verify_ca")
	}
}

func TestMariaDBRejectsInvalidSSLBeforeConnecting(t *testing.T) {
	for mode, message := range map[string]string{
		"required":        "verify_identity with ssl_ca or ssl_ca_data",
		"VERIFY_CA":       "verify the server hostname",
		"verify_identity": "requires ssl_ca",
		"bogus":           "disabled, preferred, verify_identity",
	} {
		conn := ConnConfig{SSLMode: mode, BinDir: t.TempDir()}
		require.ErrorContains(t, conn.CheckFlavor(t.Context(), "mariadb"), message)
		assert.Empty(t, conn.ExpectedFlavor)
		conn.ExpectedFlavor = "mariadb"
		require.ErrorContains(t, conn.Ping(t.Context()), message)
	}

	conn := ConnConfig{ExpectedFlavor: "mysql", BinDir: t.TempDir()}
	require.ErrorContains(t, conn.CheckFlavor(t.Context(), "mariadb"), "conflicting database flavors")
}
