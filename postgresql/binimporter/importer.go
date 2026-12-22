package binimporter

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/PlakarKorp/integrations/postgresql/manifest"
	"github.com/PlakarKorp/integrations/postgresql/pgconn"
)

func init() {
	_ = integration.RegisterImporter("postgres+bin", location.FLAG_STREAM|location.FLAG_NEEDACK|location.FLAG_NOCACHE, NewBinImporter)
}

type BinImporter struct {
	conn     pgconn.ConnConfig
	pgBinDir string // directory containing pg_basebackup, psql; empty means use $PATH

	// fastCheckpoint trades an I/O spike on the server for not waiting up to
	// checkpoint_timeout * checkpoint_completion_target before data flows.
	fastCheckpoint bool
}

// bin returns the full path to a PostgreSQL binary.
// When pgBinDir is empty the name is returned as-is so the OS resolves it via $PATH.
func (p *BinImporter) bin(name string) string {
	if p.pgBinDir == "" {
		return name
	}
	return filepath.Join(p.pgBinDir, name)
}

func NewBinImporter(appCtx context.Context, opts *integration.Options, name string, config map[string]string) (integration.Importer, error) {
	conn, dbPath, err := pgconn.ParseConnConfig(config)
	if err != nil {
		return nil, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			conn.Cleanup()
		}
	}()
	if dbPath != "" {
		return nil, fmt.Errorf("postgres+bin: subpath %q is not allowed (pg_basebackup backs up the entire cluster)", dbPath)
	}

	imp := &BinImporter{conn: conn}

	if v, ok := config["pg_bin_dir"]; ok && v != "" {
		imp.pgBinDir = v
	}
	if v, ok := config["fast_checkpoint"]; ok && v != "" {
		imp.fastCheckpoint, err = strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("fast_checkpoint: %w", err)
		}
	}

	cleanup = false
	return imp, nil
}

func (p *BinImporter) emitManifest(ctx context.Context, records chan<- *integration.Record) error {
	return manifest.EmitPhysicalManifest(ctx, manifest.PhysicalConfig{
		PgBaseBackupBin: p.bin("pg_basebackup"),
		Conn:            p.conn,
	}, records)
}

// Import runs pg_basebackup in tar-to-stdout mode and emits one record per
// tar entry.  The results channel is used to pace reading: the loop waits for
// an ack after each record so the caller fully consumes the entry before
// tr.Next() advances the stream.
func (p *BinImporter) Import(ctx context.Context, records chan<- *integration.Record, results <-chan *integration.Result) (map[string]string, error) {
	defer close(records)

	if err := p.emitManifest(ctx, records); err != nil {
		return nil, err
	}

	<-results // wait for the manifest ack

	args := append(p.conn.Args(), "-D", "-", "-F", "tar", "-X", "fetch")
	if p.fastCheckpoint {
		args = append(args, "-c", "fast")
	}

	cmd := exec.CommandContext(ctx, p.bin("pg_basebackup"), args...)
	cmd.Stdin = nil
	cmd.Env = p.conn.Env()

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("pg_basebackup: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("pg_basebackup: %w", err)
	}

	tr := tar.NewReader(stdout)

	for {
		hdr, err := tr.Next()
		if err != nil {
			_ = cmd.Process.Kill()
			waitErr := cmd.Wait()
			if !errors.Is(err, io.EOF) {
				if s := strings.TrimSpace(stderr.String()); s != "" {
					return nil, fmt.Errorf("reading backup stream: %w: %s", err, s)
				}
				return nil, fmt.Errorf("reading backup stream: %w", err)
			}
			if waitErr != nil {
				return nil, fmt.Errorf("pg_basebackup: %w: %s", waitErr, strings.TrimSpace(stderr.String()))
			}
			return nil, nil //nolint:nilnil // no import metadata
		}

		name := path.Join("/data/" + hdr.Name)
		records <- &integration.Record{
			Pathname: name,
			Target:   hdr.Linkname,
			FileInfo: finfo(hdr),
			Reader:   io.NopCloser(tr),
		}

		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, ctx.Err()
		case <-results:
			// wait for the ack before continuing
		}
	}
}

// finfo has been copied from integrations/tar.
func finfo(hdr *tar.Header) integration.FileInfo {
	f := integration.FileInfo{
		Lname:      path.Base(hdr.Name),
		Lsize:      hdr.Size,
		Lmode:      fs.FileMode(hdr.Mode),
		LmodTime:   hdr.ModTime,
		Ldev:       0, // XXX could use hdr.Devminor / hdr.Devmajor
		Luid:       uint64(hdr.Uid),
		Lgid:       uint64(hdr.Gid),
		Lnlink:     1,
		Lusername:  hdr.Uname,
		Lgroupname: hdr.Gname,
	}

	switch hdr.Typeflag {
	case tar.TypeLink:
		f.Lmode |= fs.ModeSymlink
	case tar.TypeChar:
		f.Lmode |= fs.ModeCharDevice
	case tar.TypeBlock:
		f.Lmode |= fs.ModeDevice
	case tar.TypeDir:
		f.Lmode |= fs.ModeDir
	case tar.TypeFifo:
		f.Lmode |= fs.ModeNamedPipe
	default:
		// other are implicitly regular files.
	}

	return f
}

// Ping verifies that the PostgreSQL server is reachable.
func (p *BinImporter) Ping(ctx context.Context) error {
	return p.conn.Ping(ctx, "")
}

func (p *BinImporter) Close(ctx context.Context) error {
	p.conn.Cleanup()
	return nil
}
func (p *BinImporter) Root() string   { return "/" }
func (p *BinImporter) Origin() string { return p.conn.Host }
func (p *BinImporter) Type() string   { return "postgres+bin" }

func (p *BinImporter) Flags() location.Flags {
	// FLAG_STREAM: the tar stream is non-seekable and must be read sequentially.
	// FLAG_NEEDACK: each entry must be fully consumed before tr.Next() can advance;
	//               the ack signals that the caller is done with the current entry.
	// FLAG_NOCACHE: kloset's VFS cache warmer batches records before acking
	//               them, which deadlocks a NEEDACK importer.
	return location.FLAG_STREAM | location.FLAG_NEEDACK | location.FLAG_NOCACHE
}
