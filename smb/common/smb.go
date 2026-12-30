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

// Package common holds the SMB-specific plumbing shared by the importer and
// exporter: parsing the smb:// location, dialing the server, authenticating
// with NTLMv2 or Kerberos and mounting a share.
//
// It speaks SMB2/3 directly over TCP using github.com/PlakarKorp/go-smb;
// there is no kernel mount and no dependency on a system smbclient.
package common

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/PlakarKorp/go-smb/client"
	"github.com/PlakarKorp/go-smb/smb2"
	krb5client "github.com/jcmturner/gokrb5/v8/client"
)

const defaultPort = "445"

// File is a file open for writing on the share. Sync flushes it on the
// server, which a rename does not do.
type File interface {
	io.WriteCloser
	Sync() error
}

// Conn bundles an SMB session and a mounted share. Share exposes an os-like
// view of the share; the session is kept so Close can log it off, which also
// closes the TCP connection it owns.
type Conn struct {
	session *client.Session
	krb5    *krb5client.Client // nil with NTLM
	Share   *client.Share
}

// Config is the parsed, normalized form of a connector configuration map.
type Config struct {
	Host         string
	Port         string
	Share        string // SMB share (tree) name, e.g. "data"
	Root         string // path to walk within the share, "/" for the whole share
	User         string
	Password     string
	Domain       string    // NTLM domain or Kerberos realm
	Kerberos     *Kerberos // nil for NTLM
	mountTimeout time.Duration
}

// ParseConfig turns a connector config map into a Config.
//
// The location is an smb:// URL of the form:
//
//	smb://[<user>[:<password>]@]<host>[:<port>]/<share>[/<subpath>]
//
// The first path segment is the SMB share to mount; any deeper subpath (or the
// "root" option) narrows the walk within that share. Credentials may be given
// in the URL userinfo or via the username/password options (but not both).
//
// The share to mount can also be given out-of-band through the "share"
// parameter, which takes precedence over the first path segment. This lets a
// UI expose the share as its own field instead of burying it in the location
// URL; when it is set the location may be a bare smb://<host>[:<port>], and any
// URL subpath still narrows the walk.
func ParseConfig(config map[string]string) (*Config, error) {
	target := config["location"]
	if target == "" {
		return nil, errors.New("missing location")
	}

	parsed, err := url.Parse(target)
	if err != nil {
		if uerr, ok := errors.AsType[*url.Error](err); ok {
			err = uerr.Err
		}
		return nil, fmt.Errorf("invalid location: %w", err)
	}
	if parsed.Scheme != "smb" {
		return nil, fmt.Errorf("location scheme must be smb://, got %q", parsed.Scheme)
	}

	host := parsed.Hostname()
	if host == "" {
		return nil, fmt.Errorf("missing host in location %q", parsed.Redacted())
	}

	port := parsed.Port()
	if port == "" {
		port = config["port"]
	}
	if port == "" {
		port = defaultPort
	}

	share, sub := splitShare(parsed.Path)
	// The share field, when set, takes precedence over the URL's first path
	// segment; any URL subpath still narrows the walk.
	if s := config["share"]; s != "" {
		share = strings.Trim(s, "/")
		if strings.ContainsAny(share, `/\`) {
			return nil, fmt.Errorf("share %q must be a bare share name; put the subdirectory in the location or the root parameter", s)
		}
	}
	if share == "" {
		return nil, errors.New("missing share: set it in the location (smb://host/share) or the share parameter")
	}

	root := sub
	if r := config["root"]; r != "" {
		root = cleanRel(r)
	}
	if root == "" {
		root = "/"
	}

	cfg := &Config{
		Host:         host,
		Port:         port,
		Share:        share,
		Root:         root,
		User:         config["username"],
		Password:     config["password"],
		Domain:       config["domain"],
		mountTimeout: 15 * time.Second,
	}

	// Credentials from the URL userinfo, if present.
	if parsed.User != nil {
		if cfg.User != "" {
			return nil, errors.New("can not use user@host syntax and username parameter")
		}
		cfg.User = parsed.User.Username()
		if pw, ok := parsed.User.Password(); ok {
			if cfg.Password != "" {
				return nil, errors.New("can not use user:password@host syntax and password parameter")
			}
			cfg.Password = pw
		}
	}

	if err := parseAuth(cfg, config); err != nil {
		return nil, err
	}

	return cfg, nil
}

// Origin returns the host[:port]/share identifier for a Config.
func (c *Config) Origin() string {
	hostport := c.Host
	if c.Port != "" && c.Port != defaultPort {
		hostport = net.JoinHostPort(c.Host, c.Port)
	}
	return hostport + "/" + c.Share
}

// Connect dials the server, authenticates and mounts the share. The caller owns
// the returned Conn and must Close it.
func Connect(ctx context.Context, cfg *Config) (_ *Conn, err error) {
	var auth client.Authenticator = &client.NTLM{
		User:     cfg.User,
		Password: cfg.Password,
		Domain:   cfg.Domain,
	}
	var krb5 *krb5client.Client
	if cfg.Kerberos != nil {
		if krb5, err = login(cfg); err != nil {
			return nil, fmt.Errorf("kerberos: %w", err)
		}
		defer func() {
			if err != nil {
				krb5.Destroy()
			}
		}()
		auth = newKerberosAuth(krb5, cfg)
	}

	addr := net.JoinHostPort(cfg.Host, cfg.Port)

	d := net.Dialer{Timeout: cfg.mountTimeout}
	tcpConn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}

	dialer := &client.Dialer{
		Auth:           auth,
		RequireSigning: true,
	}

	setupCtx, cancel := context.WithTimeout(ctx, cfg.mountTimeout)
	defer cancel()

	// The session owns tcpConn from here on, even when the setup fails.
	session, err := dialer.DialConn(setupCtx, tcpConn, cfg.Host)
	if err != nil {
		return nil, fmt.Errorf("smb session setup on %s: %w", addr, err)
	}

	share, err := session.Mount(setupCtx, cfg.Share)
	if err != nil {
		_ = session.Logoff(setupCtx)
		return nil, fmt.Errorf("mount share %q on %s: %w", cfg.Share, addr, err)
	}

	return &Conn{session: session, krb5: krb5, Share: share}, nil
}

// Lstat returns the attributes of p (a canonical "/abs" share path) without
// following a final symlink.
func (c *Conn) Lstat(ctx context.Context, p string) (fs.FileInfo, error) {
	return c.Share.Lstat(ctx, SharePath(p))
}

// ReadDir lists the directory at p. The listing carries each entry's file
// info, so no further round trip is made per entry.
func (c *Conn) ReadDir(ctx context.Context, p string) ([]fs.FileInfo, error) {
	entries, err := c.Share.ReadDir(ctx, SharePath(p))
	if err != nil {
		return nil, err
	}
	infos := make([]fs.FileInfo, 0, len(entries))
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			return nil, err
		}
		infos = append(infos, fi)
	}
	return infos, nil
}

// Readlink returns the target of the symlink at p, with '/' separators
// whatever the server stored, so the target Plakar records is portable to
// other backends.
func (c *Conn) Readlink(ctx context.Context, p string) (string, error) {
	return c.Share.Readlink(ctx, SharePath(p))
}

// Open opens the file at p for reading. The returned handle is safe to read
// concurrently with other operations on the share.
func (c *Conn) Open(ctx context.Context, p string) (*client.File, error) {
	return c.Share.Open(ctx, SharePath(p))
}

// MkdirAll creates the directory at p and any missing parents.
func (c *Conn) MkdirAll(ctx context.Context, p string, perm fs.FileMode) error {
	return c.Share.MkdirAll(ctx, SharePath(p), perm)
}

// Mkdir creates the directory at p. It fails if p already exists, whatever
// it is: the create is exclusive on the server.
func (c *Conn) Mkdir(ctx context.Context, p string, perm fs.FileMode) error {
	return c.Share.Mkdir(ctx, SharePath(p), perm)
}

// Create creates the file at p for writing. It fails if p already exists,
// whatever it is: the create is exclusive on the server, so an existing file
// is never truncated.
func (c *Conn) Create(ctx context.Context, p string) (File, error) {
	return c.Share.OpenFile(ctx, SharePath(p), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
}

// Remove deletes the file or empty directory at p.
func (c *Conn) Remove(ctx context.Context, p string) error {
	return c.Share.Remove(ctx, SharePath(p))
}

// Rename renames oldpath to newpath. Unlike os.Rename it fails with
// fs.ErrExist when newpath already exists: the request goes out without
// ReplaceIfExists, which Share.Rename sets.
func (c *Conn) Rename(ctx context.Context, oldpath, newpath string) error {
	o := &client.OpenOptions{
		DesiredAccess:     smb2.Delete | smb2.FileReadAttributes | smb2.Synchronize,
		CreateDisposition: smb2.FileOpen,
		ShareAccess:       smb2.FileShareRead | smb2.FileShareWrite | smb2.FileShareDelete,
		CreateOptions:     smb2.FileOpenReparsePoint,
	}
	f, err := c.Share.Create(ctx, SharePath(oldpath), o)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: linkErr(err)}
	}
	info := (&smb2.FileRenameInfo{FileName: winPath(newpath)}).Encode()
	err = f.SetInfo(ctx, smb2.InfoFile, smb2.FileRenameInformation, 0, info)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: linkErr(err)}
	}
	return nil
}

// Replace renames oldpath to newpath, replacing newpath if it exists.
func (c *Conn) Replace(ctx context.Context, oldpath, newpath string) error {
	return c.Share.Rename(ctx, SharePath(oldpath), SharePath(newpath))
}

// linkErr maps the statuses a rename fails with onto the fs errors callers
// test for, as the Share methods do for their own requests.
func linkErr(err error) error {
	switch {
	case errors.Is(err, smb2.StatusObjectNameCollision):
		return fmt.Errorf("%w: %w", fs.ErrExist, err)
	case errors.Is(err, smb2.StatusObjectNameNotFound), errors.Is(err, smb2.StatusObjectPathNotFound):
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	return err
}

// Symlink creates a symlink at linkpath pointing at target.
func (c *Conn) Symlink(ctx context.Context, target, linkpath string) error {
	return c.Share.Symlink(ctx, target, SharePath(linkpath))
}

// Chtimes sets the modification time of p.
func (c *Conn) Chtimes(ctx context.Context, p string, mtime time.Time) error {
	return c.Share.Chtimes(ctx, SharePath(p), mtime, mtime)
}

// Close unmounts the share and logs off the session, which closes the TCP
// connection it owns.
func (c *Conn) Close(ctx context.Context) error {
	var first error
	if c.Share != nil {
		if err := c.Share.Umount(ctx); err != nil {
			first = err
		}
	}
	if c.session != nil {
		if err := c.session.Logoff(ctx); err != nil && first == nil {
			first = err
		}
	}
	if c.krb5 != nil {
		c.krb5.Destroy()
	}
	return first
}

// splitShare splits a URL path "/share/sub/dir" into the share name ("share")
// and the cleaned subpath within it ("/sub/dir", or "/" if none).
func splitShare(p string) (share, sub string) {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	if p == "" || p == "." {
		return "", "/"
	}
	parts := strings.SplitN(p, "/", 2)
	share = parts[0]
	if len(parts) == 2 && parts[1] != "" {
		sub = "/" + parts[1]
	} else {
		sub = "/"
	}
	return share, sub
}

// cleanRel normalizes a user-supplied root to a cleaned absolute-looking path
// within the share ("/" for empty input).
func cleanRel(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}
