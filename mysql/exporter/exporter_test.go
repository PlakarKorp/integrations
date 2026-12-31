package exporter

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/mysql/mysqlconn"
	"github.com/stretchr/testify/require"
)

// tripwireReader fails the test if the restore ever reads the record body,
// which would mean a subprocess was started for it.
type tripwireReader struct {
	t *testing.T
}

func (r *tripwireReader) Read([]byte) (int, error) {
	require.Fail(r.t, "record body was read: the restore reached the client subprocess")
	return 0, errors.New("unexpected read")
}

func (r *tripwireReader) Close() error { return nil }

// A record name from the archive becomes the trailing argv element of the
// mysql client, which parses options anywhere in argv. restoreSQL must reject
// such a name before it spawns anything.
func TestRestoreSQLRejectsHostileRecordName(t *testing.T) {
	e := &Exporter{
		conn: mysqlconn.ConnConfig{ClientBin: filepath.Join(t.TempDir(), "no-such-mysql")},
	}

	for _, pathname := range []string{
		"/--host=attacker.example.sql",
		"/-hattacker.example.sql",
		"/--execute=DROP DATABASE prod.sql",
		"/db`; DROP DATABASE prod; --.sql",
	} {
		record := &integration.Record{Pathname: pathname, Reader: &tripwireReader{t: t}}
		err := e.restoreSQL(context.Background(), record)
		require.ErrorContainsf(t, err, "invalid database name", "restoreSQL(%q)", pathname)
	}
}

// The guard must not reject an ordinary dump name: this one gets past
// validation and fails only on the missing client binary.
func TestRestoreSQLAcceptsOrdinaryRecordName(t *testing.T) {
	e := &Exporter{
		conn: mysqlconn.ConnConfig{ClientBin: filepath.Join(t.TempDir(), "no-such-mysql")},
	}

	record := &integration.Record{Pathname: "/my_app.sql", Reader: &tripwireReader{t: t}}
	err := e.restoreSQL(context.Background(), record)
	require.Error(t, err, "want the missing-binary error")
	require.NotContains(t, err.Error(), "invalid database name")
}

func TestNewMariaDBSSLMode(t *testing.T) {
	conn, err := mysqlconn.ParseConnConfig(false, map[string]string{"ssl_mode": "verify_ca", "ssl_cert_data": "cert"})
	require.NoError(t, err)
	t.Cleanup(conn.Cleanup)
	require.FileExists(t, conn.SSLCert)
	_, err = New("mysql+mariadb", conn, nil, "mariadb")
	require.ErrorContains(t, err, "not supported for MariaDB")
	require.NoFileExists(t, conn.SSLCert)

	_, err = New("mysql+mariadb", mysqlconn.ConnConfig{ExpectedFlavor: "mysql"}, nil, "mariadb")
	require.ErrorContains(t, err, "conflicting database flavors")
}

func TestMariaDBExporterInlineCA(t *testing.T) {
	conn, err := mysqlconn.ParseConnConfig(false, map[string]string{"ssl_mode": "verify_identity", "ssl_ca_data": "ca"})
	require.NoError(t, err)
	t.Cleanup(conn.Cleanup)
	require.FileExists(t, conn.SSLCA)

	exp, err := New("mysql+mariadb", conn, nil, "mariadb")
	require.NoError(t, err)
	require.Contains(t, exp.conn.Args(), "--ssl-verify-server-cert")
	require.FileExists(t, conn.SSLCA)
	require.NoError(t, exp.Close(t.Context()))
	require.NoFileExists(t, conn.SSLCA)
}
