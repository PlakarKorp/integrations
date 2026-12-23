// Package walimporter backs up the directory where PostgreSQL's
// archive_command stores WAL segments.
package walimporter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
)

const protocol = "postgres+wal"

func init() {
	_ = integration.RegisterImporter(protocol, location.FLAG_LOCALFS, NewWALImporter)
}

// lastWALKey is the metadata key holding the newest WAL segment a snapshot
// covers.  A run landing onto that snapshot sweeps every segment named at or
// after it.
const lastWALKey = "last_wal"

// Names written by archive_command, optionally compressed by it.  A segment
// name sorts in WAL order across timelines: the timeline is its prefix.
const compressed = `(\.(gz|bz2|xz|lz4|zst))?$`

var (
	segmentRe = regexp.MustCompile(`^[0-9A-F]{24}$`)
	walFileRe = regexp.MustCompile(`^([0-9A-F]{24})(\.partial)?` + compressed)
	// Timeline histories and backup labels are tiny and needed to follow a
	// timeline switch, and their names do not compare with segments.
	walAuxRe = regexp.MustCompile(`^([0-9A-F]{8}\.history|[0-9A-F]{24}\.[0-9A-F]{8}\.backup)` + compressed)
)

// WALImporter snapshots the WAL archive under /wal/.
type WALImporter struct {
	dir      string
	hostname string
	// lastWAL is the previous snapshot's last_wal, empty to take the whole
	// archive.
	lastWAL string
	// cleanup deletes the segments before lastWAL: being passed lastWAL
	// proves the snapshot holding them was committed.
	cleanup bool
}

// NewWALImporter returns an importer for postgres+wal:///path/to/archive.
func NewWALImporter(ctx context.Context, opts *integration.Options, name string, config map[string]string) (integration.Importer, error) {
	dir := strings.TrimPrefix(config["location"], name+"://")
	if dir == "" {
		return nil, errors.New("postgres+wal: missing WAL archive path")
	}
	if err := checkDir(dir); err != nil {
		return nil, err
	}

	imp := &WALImporter{dir: dir}
	if v := config["cleanup"]; v != "" {
		var err error
		if imp.cleanup, err = strconv.ParseBool(v); err != nil {
			return nil, fmt.Errorf("postgres+wal: cleanup: %w", err)
		}
	}
	if opts != nil {
		imp.hostname = opts.Hostname
		last, err := prevLastWAL(opts.Context)
		if err != nil {
			return nil, err
		}
		imp.lastWAL = last
	}
	return imp, nil
}

// prevLastWAL returns the last_wal of the snapshot this run lands onto, or ""
// when there is none.
func prevLastWAL(prev map[string]string) (string, error) {
	if len(prev) == 0 {
		return "", nil
	}
	last, ok := prev[lastWALKey]
	if !ok {
		return "", fmt.Errorf("previous snapshot: missing %q", lastWALKey)
	}
	if !segmentRe.MatchString(last) {
		return "", fmt.Errorf("previous snapshot: %s %q is not a WAL segment name", lastWALKey, last)
	}
	return last, nil
}

func checkDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("postgres+wal: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("postgres+wal: %s is not a directory", dir)
	}
	return nil
}

// selectWAL lists the archived files of dir to include from last on, the
// segments before last, and the highest segment included.  An empty last
// selects every archived file.
func selectWAL(dir, last string) (names, old []string, end string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, "", fmt.Errorf("postgres+wal: %w", err)
	}
	end = last
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		if m := walFileRe.FindStringSubmatch(name); m != nil {
			// Inclusive: the segment holding last may have been captured
			// before it was complete.
			if m[1] < last {
				old = append(old, name)
				continue
			}
			end = max(end, m[1])
		} else if !walAuxRe.MatchString(name) {
			continue
		}
		names = append(names, name)
	}
	return names, old, end, nil
}

func (p *WALImporter) Import(ctx context.Context, records chan<- *integration.Record, results <-chan *integration.Result) (map[string]string, error) {
	defer close(records)

	names, old, end, err := selectWAL(p.dir, p.lastWAL)
	if err != nil {
		return nil, err
	}

	if p.cleanup {
		for _, name := range old {
			if err := os.Remove(filepath.Join(p.dir, name)); err != nil {
				log.Printf("postgres+wal: warning: cleanup: %v", err)
			}
		}
	}

	for _, name := range names {
		fpath := filepath.Join(p.dir, name)
		info, err := os.Lstat(fpath)
		if err != nil {
			return nil, fmt.Errorf("postgres+wal: %w", err)
		}
		rec := integration.NewRecord(path.Join("/wal", name), "", integration.FileInfoFromStat(info), nil,
			func() (io.ReadCloser, error) { return os.Open(fpath) })
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case records <- rec:
		}
	}

	if end == "" {
		return nil, nil
	}
	return map[string]string{lastWALKey: end}, nil
}

func (p *WALImporter) Ping(ctx context.Context) error  { return checkDir(p.dir) }
func (p *WALImporter) Close(ctx context.Context) error { return nil }
func (p *WALImporter) Root() string                    { return "/" }
func (p *WALImporter) Origin() string                  { return p.hostname }
func (p *WALImporter) Type() string                    { return protocol }

// Flags is FLAG_LOCALFS so that plakar resolves a relative archive path
// against its working directory.
func (p *WALImporter) Flags() location.Flags { return location.FLAG_LOCALFS }
