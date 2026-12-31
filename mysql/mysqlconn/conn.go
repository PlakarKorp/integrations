package mysqlconn

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"cloud.google.com/go/cloudsqlconn"
	"cloud.google.com/go/cloudsqlconn/mysql/mysql"
)

// ConnConfig holds the parsed connection parameters for a MySQL-compatible server.
// All CLI tools and the SQL driver share this struct.
type ConnConfig struct {
	Host     string
	Port     string
	Username string
	Password string
	// SSLMode controls the client TLS policy.
	// MariaDB supports disabled, preferred and verify_identity with a CA.
	SSLMode string
	SSLCert string
	SSLKey  string
	SSLCA   string
	// BinDir overrides the directory used to locate client binaries.
	// When empty, binaries are resolved via $PATH.
	BinDir string
	// ClientBin is the MySQL-compatible client binary name (e.g. "mysql" or "mariadb").
	// When empty, defaults to "mysql".
	ClientBin string
	// DumpBin is the dump binary name (e.g. "mysqldump" or "mariadb-dump").
	// When empty, defaults to "mysqldump".
	DumpBin string
	// ExpectedFlavor is the server type this connector is configured for
	// ("mysql" or "mariadb"). When set, Ping rejects a server of the wrong type.
	ExpectedFlavor string

	SqlCloud bool
	// When using SqlCloud this is the real host (the instance connection name)
	// that was given, host will always be 127.0.0.1
	TrueHost string

	tmpFiles []string // temp files written for inline SSL content; removed by Cleanup
}

// Cleanup removes any temporary files that were created for inline SSL content.
// It should be called when the connector is closed.
func (cc *ConnConfig) Cleanup() {
	for _, f := range cc.tmpFiles {
		_ = os.Remove(f)
	}
	cc.tmpFiles = nil
}

// sslFileParam describes one SSL file parameter and its inline-content variant.
type sslFileParam struct {
	pathKey string  // config key for the file path, e.g. "ssl_cert"
	dataKey string  // config key for inline content, e.g. "ssl_cert_data"
	field   *string // pointer to the ConnConfig field to set
}

// writeTempFile writes content to a temporary PEM file and returns its path.
func writeTempFile(label, content string) (string, error) {
	f, err := os.CreateTemp("", "plakar-mysql-"+label+"-*")
	if err != nil {
		return "", fmt.Errorf("%s_data: create temp file: %w", label, err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(content); err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("%s_data: write temp file: %w", label, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("%s_data: close temp file: %w", label, err)
	}
	return f.Name(), nil
}

func (cc *ConnConfig) clientBin() string {
	if cc.ClientBin != "" {
		return cc.ClientBin
	}
	return "mysql"
}

// ParseConnConfig builds a ConnConfig from the connector configuration map.
// Standalone keys (host, port, …) always take precedence over the location URI.
func ParseConnConfig(proxy bool, config map[string]string) (ConnConfig, error) {
	cc := ConnConfig{
		Host: "127.0.0.1",
		Port: "3306",
	}

	if location, ok := config["location"]; ok && location != "" {
		if err := parseURI(location, &cc); err != nil {
			return cc, fmt.Errorf("parsing location URI: %w", err)
		}
	}

	if v := config["host"]; v != "" {
		cc.Host = v
	}
	if v := config["port"]; v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			return cc, fmt.Errorf("invalid port %q: must be an integer between 1 and 65535", v)
		}
		cc.Port = v
	}
	if v := config["username"]; v != "" {
		cc.Username = v
	}
	if v := config["password"]; v != "" {
		cc.Password = v
	}
	cc.SSLMode = config["ssl_mode"]
	if err := cc.ValidateSSLMode(); err != nil {
		return cc, err
	}
	for _, p := range []sslFileParam{
		{"ssl_cert", "ssl_cert_data", &cc.SSLCert},
		{"ssl_key", "ssl_key_data", &cc.SSLKey},
		{"ssl_ca", "ssl_ca_data", &cc.SSLCA},
	} {
		path, hasPath := config[p.pathKey]
		data, hasData := config[p.dataKey]
		if hasPath && path != "" && hasData && data != "" {
			cc.Cleanup()
			return cc, fmt.Errorf("%q and %q are mutually exclusive", p.pathKey, p.dataKey)
		}
		if hasPath && path != "" {
			*p.field = path
		} else if hasData && data != "" {
			tmp, err := writeTempFile(p.pathKey, data)
			if err != nil {
				cc.Cleanup()
				return cc, err
			}
			*p.field = tmp
			cc.tmpFiles = append(cc.tmpFiles, tmp)
		}
	}
	// Both mysql_bin_dir and mariadb_bin_dir map to BinDir; only one is present per plugin.
	if v := config["mysql_bin_dir"]; v != "" {
		cc.BinDir = v
	}
	if v := config["mariadb_bin_dir"]; v != "" {
		cc.BinDir = v
	}

	// We are in a Google Cloud environment, attempt to use gcloud-sql-proxy
	if proxy {
		port, err := setupCloudSqlProxy(cc)
		if err != nil {
			return cc, err
		}

		// Override connection params to go through the proxy now that it is
		// running
		cc.Port = strconv.Itoa(port)
		cc.TrueHost = cc.Host
		cc.Host = "127.0.0.1"
		cc.SqlCloud = true
	}

	return cc, nil
}

func setupCloudSqlProxy(cc ConnConfig) (int, error) {
	cleanup, err := mysql.RegisterDriver("cloudsql-mysql")
	if err != nil {
		return 0, err
	}

	d, err := cloudsqlconn.NewDialer(context.Background())
	if err != nil {
		return 0, err
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}

	port := l.Addr().(*net.TCPAddr).Port

	go func() {
		defer func() { _ = cleanup() }()
		defer func() { _ = d.Close() }()
		for {
			c, err := l.Accept()
			if err != nil {
				return // listener closed just end the background worker.
			}

			go func() {
				defer func() { _ = c.Close() }()
				s, err := d.Dial(context.Background(), cc.Host)
				if err != nil {
					log.Printf("failed to dial to %s: %s", cc.Host, err)
					return
				}

				defer func() { _ = s.Close() }()

				wg := sync.WaitGroup{}
				// Either side closing ends both copies with an error; that is the normal end.
				wg.Go(func() { _, _ = io.Copy(s, c) })
				wg.Go(func() { _, _ = io.Copy(c, s) })

				wg.Wait()
			}()
		}
	}()

	return port, nil
}

func parseURI(uri string, cc *ConnConfig) error {
	idx := strings.Index(uri, "://")
	if idx < 0 || !strings.HasPrefix(uri, "mysql") {
		return fmt.Errorf("unsupported URI scheme in %q: expected mysql:// or mysql+mariadb://", uri)
	}
	// Normalise to mysql:// so url.Parse handles it correctly.
	u, err := url.Parse("mysql" + uri[idx:])
	if err != nil {
		return fmt.Errorf("invalid URI %q: %w", uri, err)
	}
	if h := u.Hostname(); h != "" {
		cc.Host = h
	}
	if p := u.Port(); p != "" {
		cc.Port = p
	}
	if u.User != nil {
		if name := u.User.Username(); name != "" {
			cc.Username = name
		}
		if pass, ok := u.User.Password(); ok && pass != "" {
			cc.Password = pass
		}
	}
	return nil
}

// DatabaseFromConfig returns the database name: explicit "database" key takes
// precedence over the path component of the location URI.
func DatabaseFromConfig(config map[string]string) string {
	if db := config["database"]; db != "" {
		return db
	}
	if location := config["location"]; location != "" {
		u, err := url.Parse(location)
		if err != nil {
			return ""
		}
		if p := strings.TrimPrefix(u.Path, "/"); p != "" {
			return p
		}
	}
	return ""
}

// ValidateSSLMode checks the generic mode and any restrictions for ExpectedFlavor.
func (cc *ConnConfig) ValidateSSLMode() error {
	maria := cc.ExpectedFlavor == "mariadb"
	switch strings.ToLower(cc.SSLMode) {
	case "", "disabled", "preferred":
	case "verify_identity":
		if maria && cc.SSLCA == "" {
			return fmt.Errorf("ssl_mode %q for MariaDB requires ssl_ca or ssl_ca_data", cc.SSLMode)
		}
	case "required":
		if maria {
			return fmt.Errorf("ssl_mode %q is not supported for MariaDB: use verify_identity with ssl_ca or ssl_ca_data to require TLS", cc.SSLMode)
		}
	case "verify_ca":
		if maria {
			return fmt.Errorf("ssl_mode %q is not supported for MariaDB: clients also verify the server hostname; use verify_identity with ssl_ca or ssl_ca_data", cc.SSLMode)
		}
	default:
		if maria {
			return fmt.Errorf("invalid ssl_mode %q for MariaDB: must be one of disabled, preferred, verify_identity", cc.SSLMode)
		}
		return fmt.Errorf("invalid ssl_mode %q: must be one of disabled, preferred, required, verify_ca, verify_identity", cc.SSLMode)
	}
	return nil
}

// Args returns the connection flags common to all CLI tools (host, port, user, SSL).
// The password is excluded; use PasswordFileArg instead.
func (cc *ConnConfig) Args() []string {
	args := []string{"-h", cc.Host, "-P", cc.Port}
	if cc.Username != "" {
		args = append(args, "-u", cc.Username)
	}
	if cc.ExpectedFlavor != "mariadb" && cc.SSLMode != "" {
		args = append(args, "--ssl-mode="+cc.SSLMode)
	}
	if cc.SSLCert != "" {
		args = append(args, "--ssl-cert="+cc.SSLCert)
	}
	if cc.SSLKey != "" {
		args = append(args, "--ssl-key="+cc.SSLKey)
	}
	if cc.SSLCA != "" {
		args = append(args, "--ssl-ca="+cc.SSLCA)
	}
	if cc.ExpectedFlavor == "mariadb" {
		// Certificate options implicitly enable SSL, so the mode must come last.
		switch strings.ToLower(cc.SSLMode) {
		case "disabled":
			args = append(args, "--skip-ssl")
		case "preferred":
			args = append(args, "--ssl", "--skip-ssl-verify-server-cert")
		case "verify_identity":
			args = append(args, "--ssl", "--ssl-verify-server-cert")
		}
	}
	return args
}

func (cc *ConnConfig) Env() []string {
	return os.Environ()
}

// PasswordFileArg writes the password to a temporary MySQL option file and
// returns the --defaults-extra-file=<path> argument and a cleanup function
// that removes the file. When no password is set both are no-ops.
//
// --defaults-extra-file MUST be the first argument on the command line.
// The caller must invoke cleanup (typically via defer) once the command exits.
func (cc *ConnConfig) PasswordFileArg() (arg string, cleanup func(), err error) {
	if cc.Password == "" {
		return "", func() {}, nil
	}
	f, err := os.CreateTemp("", "plakar-mysqlpwd-*.cnf")
	if err != nil {
		return "", func() {}, fmt.Errorf("creating password file: %w", err)
	}
	name := f.Name()
	cleanup = func() { _ = os.Remove(name) }
	if _, err := fmt.Fprintf(f, "[client]\npassword=%s\n", cc.Password); err != nil {
		_ = f.Close()
		cleanup()
		return "", func() {}, fmt.Errorf("writing password file: %w", err)
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return "--defaults-extra-file=" + name, cleanup, nil
}

// BinPath resolves a binary name against BinDir, or returns it as-is for $PATH lookup.
func (cc *ConnConfig) BinPath(binary string) string {
	if cc.BinDir != "" {
		return filepath.Join(cc.BinDir, binary)
	}
	return binary
}

// DSN returns a go-sql-driver/mysql DSN. An empty database connects without
// selecting one, which is useful for server-wide queries.
func (cc *ConnConfig) DSN(database string) string {
	// Format: user:pass@tcp(host:port)/database?params
	var dsn strings.Builder
	if cc.Username != "" {
		dsn.WriteString(cc.Username)
		if cc.Password != "" {
			dsn.WriteByte(':')
			dsn.WriteString(cc.Password)
		}
		dsn.WriteByte('@')
	}
	dsn.WriteString("tcp(")
	dsn.WriteString(cc.Host)
	dsn.WriteByte(':')
	dsn.WriteString(cc.Port)
	dsn.WriteString(")/")
	dsn.WriteString(database)
	dsn.WriteString("?parseTime=true&multiStatements=true")
	if cc.SSLMode != "" {
		// go-sql-driver uses a "tls" parameter with different value names than the CLI.
		tls := sslModeToTLS(cc.SSLMode)
		if tls != "" {
			dsn.WriteString("&tls=")
			dsn.WriteString(tls)
		}
	}
	return dsn.String()
}

func (cc *ConnConfig) DSNForCloudSQL(database string) string {
	// Format: user:pass@cloudsql-mysql(host:port)/database?params
	var dsn strings.Builder
	if cc.Username != "" {
		dsn.WriteString(cc.Username)
		if cc.Password != "" {
			dsn.WriteByte(':')
			dsn.WriteString(cc.Password)
		}
		dsn.WriteByte('@')
	}
	dsn.WriteString("cloudsql-mysql(")
	dsn.WriteString(cc.TrueHost)
	dsn.WriteString(")/")
	dsn.WriteString(database)
	dsn.WriteString("?parseTime=true&multiStatements=true")
	if cc.SSLMode != "" {
		// go-sql-driver uses a "tls" parameter with different value names than the CLI.
		tls := sslModeToTLS(cc.SSLMode)
		if tls != "" {
			dsn.WriteString("&tls=")
			dsn.WriteString(tls)
		}
	}
	return dsn.String()
}

func sslModeToTLS(mode string) string {
	switch strings.ToLower(mode) {
	case "disabled":
		return "false"
	case "preferred":
		return "preferred"
	case "required":
		return "skip-verify"
	case "verify_ca", "verify_identity":
		return "true"
	default:
		return ""
	}
}

// CheckFlavor verifies that the connected server matches the expected flavor
// ("mysql" or "mariadb"). MariaDB always includes "-MariaDB" in its VERSION()
// string; MySQL never does. Returns a clear, actionable error on mismatch so
// the user knows which protocol to use instead of getting a cryptic dump error.
func (cc *ConnConfig) CheckFlavor(ctx context.Context, expectedFlavor string) error {
	if cc.ExpectedFlavor == "" && expectedFlavor != "" {
		conn := *cc
		conn.ExpectedFlavor = expectedFlavor
		cc = &conn
	} else if expectedFlavor != "" && cc.ExpectedFlavor != expectedFlavor {
		return fmt.Errorf("conflicting database flavors %q and %q", cc.ExpectedFlavor, expectedFlavor)
	}
	if err := cc.ValidateSSLMode(); err != nil {
		return err
	}
	pwArg, cleanup, err := cc.PasswordFileArg()
	if err != nil {
		return err
	}
	defer cleanup()
	args := cc.ArgsWithPassword(pwArg, "--batch", "--silent", "--skip-column-names", "-e", "SELECT VERSION()")
	cmd := exec.CommandContext(ctx, cc.BinPath(cc.clientBin()), args...)
	cmd.Env = cc.Env()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("querying server version: %w: %s", err, TruncateOutput(out))
	}
	version := strings.TrimSpace(string(out))
	isMariaDB := strings.Contains(version, "MariaDB")
	switch cc.ExpectedFlavor {
	case "mariadb":
		if !isMariaDB {
			return fmt.Errorf("server version %q is MySQL, not MariaDB: use mysql:// instead of mysql+mariadb://", version)
		}
	default: // "mysql"
		if isMariaDB {
			return fmt.Errorf("server version %q is MariaDB, not MySQL: use mysql+mariadb:// instead of mysql://", version)
		}
	}
	return nil
}

// Ping checks connectivity and, when ExpectedFlavor is set, rejects a server of the wrong type.
func (cc *ConnConfig) Ping(ctx context.Context) error {
	if err := cc.ValidateSSLMode(); err != nil {
		return err
	}
	pwArg, cleanup, err := cc.PasswordFileArg()
	if err != nil {
		return err
	}
	defer cleanup()
	args := cc.ArgsWithPassword(pwArg, "--connect-timeout=10", "--batch", "--silent", "-e", "SELECT 1")
	cmd := exec.CommandContext(ctx, cc.BinPath(cc.clientBin()), args...)
	cmd.Env = cc.Env()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ping failed: %w: %s", err, TruncateOutput(out))
	}
	if cc.ExpectedFlavor != "" {
		return cc.CheckFlavor(ctx, cc.ExpectedFlavor)
	}
	return nil
}

// ArgsWithPassword prepends the --defaults-extra-file arg (if any) before the
// connection args. --defaults-extra-file must be the first CLI argument.
func (cc *ConnConfig) ArgsWithPassword(pwArg string, extra ...string) []string {
	var args []string
	if pwArg != "" {
		args = append(args, pwArg)
	}
	args = append(args, cc.Args()...)
	return append(args, extra...)
}

// TruncateOutput caps subprocess output embedded in error messages. gRPC
// rejects messages that exceed its maximum frame size, so we keep only the
// first and last 1000 bytes, which contain the most useful diagnostic context.
func TruncateOutput(out []byte) string {
	const window = 1000
	s := strings.TrimSpace(string(out))
	if len(s) <= window*2 {
		return s
	}
	return s[:window] + "\n[output truncated]\n" + s[len(s)-window:]
}
