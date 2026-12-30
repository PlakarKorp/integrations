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

// Package common holds the NFS plumbing shared by the connectors: parsing the
// nfs:// location, mounting an export and mapping NFS attributes.
//
// The connectors speak NFSv3 directly over ONC-RPC (no kernel mount, no root
// privileges) using github.com/PlakarKorp/go-nfs.
package common

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/PlakarKorp/go-nfs/nfs3"
	"github.com/PlakarKorp/go-nfs/rpc"
	"github.com/PlakarKorp/integration-sdk"
)

// writeChunk is how much of a stream is written at once.
const writeChunk = 1 << 20

// Copy writes r to w in writeChunk pieces, whatever the sizes r is read in:
// each write is at least one WRITE call, and the SDK hands a payload over a
// few hundred KiB at a time.
func Copy(w io.Writer, r io.Reader) error {
	bw := bufio.NewWriterSize(w, writeChunk)
	if _, err := io.Copy(bw, r); err != nil {
		return err
	}
	return bw.Flush()
}

// WriteFile creates name with perm, truncating it if it is there, and
// streams r into it.
func WriteFile(ctx context.Context, fsys *nfs3.FS, name string, perm fs.FileMode, r io.Reader) error {
	f, err := fsys.OpenFile(ctx, name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if err := Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// FileInfo maps the attributes of an NFS file into an integration.FileInfo.
//
// dev is the export-wide device id (fsid); ino, uid, gid and nlink come
// straight off the wire so Plakar can dedup, attribute ownership and detect
// hardlinks.
func FileInfo(fi *nfs3.FileInfo) integration.FileInfo {
	attr := &fi.Attr
	return integration.NewFileInfo(
		fi.Name(),
		fi.Size(),
		fi.Mode(),
		fi.ModTime(),
		uint64(attr.Fsid),
		uint64(attr.Fileid),
		uint64(attr.Uid),
		uint64(attr.Gid),
		uint16(attr.Nlink),
	)
}

// Config is the parsed, normalized form of a connector configuration map.
type Config struct {
	// Host is the NFS server hostname or IP. The MOUNT and NFS services
	// are located through the server's portmapper on port 111; neither the
	// portmapper nor the service ports can be overridden.
	Host string
	// Export is the server-side export to mount, e.g. "/exports/data".
	Export string
	// Root is the path to walk, relative to the export ("/" for the whole
	// export).
	Root string
	// UID/GID are the AUTH_UNIX credentials presented to the server. NFS
	// authorization is done by the server against these numeric ids.
	UID uint32
	GID uint32
	// Sec is the security flavor: "sys" for the UID and GID above, or
	// "krb5", "krb5i" and "krb5p" for the Kerberos identity below.
	Sec string
	// Principal is who to log in as, with its key from the file Keytab.
	Principal string
	Keytab    string
	// Krb5Conf is the path of the Kerberos configuration.
	Krb5Conf string
	// ServicePrincipal is the server's, nfs/<host> by default.
	ServicePrincipal string
}

// ParseConfig turns a connector config map into a Config.
//
// The location is an nfs:// URL of the form:
//
//	nfs://<host>/<export>[/<subpath>]
//
// Everything in the URL path is treated as the export to mount; a "root"
// parameter (or a deeper subpath) narrows the walk within that export. This
// matches mount.nfs semantics, where the server hands out a filehandle for a
// path it explicitly exports.
//
// The export to mount can also be given out-of-band through the "export"
// parameter, which takes precedence over the URL path. This lets a UI expose
// the mountpoint as its own field instead of burying it in the location URL;
// when it is set the location may be a bare nfs://<host>.
//
// A port in the location or a "port" parameter is rejected: the connectors
// always go through the portmapper on port 111 and dial the ports it returns,
// so a user-supplied port would be silently ignored.
func ParseConfig(config map[string]string) (*Config, error) {
	target := config["location"]
	if target == "" {
		return nil, errors.New("missing location")
	}

	parsed, err := url.Parse(target)
	if err != nil {
		return nil, fmt.Errorf("invalid location %q: %w", target, err)
	}
	if parsed.Scheme != "nfs" {
		return nil, fmt.Errorf("location scheme must be nfs://, got %q", parsed.Scheme)
	}

	host := parsed.Hostname()
	if host == "" {
		return nil, fmt.Errorf("missing host in location %q", target)
	}

	if parsed.Port() != "" || config["port"] != "" {
		return nil, errors.New("port is not supported: the NFS and MOUNT services are located through the server's portmapper on port 111")
	}

	// The export field, when set, takes precedence over the URL path.
	export := cleanAbs(parsed.Path)
	if e := config["export"]; e != "" {
		export = cleanAbs(e)
	}
	if export == "/" || export == "" {
		return nil, errors.New("missing export path: set it in the location (nfs://host/export) or the export parameter")
	}

	root := "/"
	if r := config["root"]; r != "" {
		root = cleanAbs(r)
	}

	cfg := &Config{
		Host:   host,
		Export: export,
		Root:   root,
	}

	cfg.UID, err = parseID(config["uid"], 0)
	if err != nil {
		return nil, fmt.Errorf("invalid uid: %w", err)
	}
	cfg.GID, err = parseID(config["gid"], 0)
	if err != nil {
		return nil, fmt.Errorf("invalid gid: %w", err)
	}
	if err := parseSecurity(cfg, config); err != nil {
		return nil, err
	}

	return cfg, nil
}

// Origin returns the host identifier for a Config, used as the snapshot
// origin.
func (c *Config) Origin() string {
	return c.Host
}

// reconnect is how many times a call is sent again after the server closes
// the connection.
const reconnect = 3

// readSize is the largest READ sent: one page below the 1 MiB most servers
// offer. Linux 6.6 closes the connection on a READ that spans 257 pages and
// whose length is not a multiple of 4.
const readSize = 1<<20 - 4096

// Connect mounts the export. The caller owns the returned file system and
// must Close it.
func Connect(ctx context.Context, cfg *Config) (*nfs3.FS, error) {
	hostname, _ := os.Hostname()
	sys := &rpc.AuthSys{MachineName: hostname, UID: cfg.UID, GID: cfg.GID}
	auth := rpc.ClientAuth(sys)
	if cfg.Sec != "sys" {
		var err error
		if auth, err = cfg.krb5Auth(nfs3.NFS_PROGRAM, nfs3.NFS_V3); err != nil {
			return nil, fmt.Errorf("nfs %s: %w", cfg.Host, err)
		}
	}
	fsys, err := nfs3.Mount(ctx, cfg.Host, cfg.Export, &nfs3.Options{
		Auth: auth,
		// MOUNT takes no Kerberos: a mount daemon refuses it.
		MountAuth: sys,
		// Servers exporting with "secure" only accept a reserved source
		// port, which takes root to bind.
		ReservedPort: os.Geteuid() == 0,
		Reconnect:    reconnect,
		ReadSize:     readSize,
	})
	if err != nil {
		return nil, fmt.Errorf("nfs %s: %w", cfg.Host, err)
	}
	return fsys, nil
}

// cleanAbs normalizes p to a cleaned absolute path ("/" for empty input). All
// paths handed to the NFS target are server-side absolute paths within the
// mounted export.
func cleanAbs(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}

func parseID(s string, def uint32) (uint32, error) {
	if s == "" {
		return def, nil
	}
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, err
	}
	return uint32(v), nil
}
