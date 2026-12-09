/*
 * Copyright (c) 2023 Gilles Chehade <gilles@poolp.org>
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

package importer

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/exclude"
	"github.com/PlakarKorp/integration-sdk/location"
)

type FSImporter struct {
	opts    *integration.Options
	rootDir string

	excludes *exclude.RuleSet

	uidToName map[uint64]string
	gidToName map[uint64]string
	mu        sync.RWMutex

	noxattr   bool
	nocrossfs bool
	devno     uint64
	records   []*integration.Record
}

type file struct {
	path string
	info fs.FileInfo
}

func init() {
	_ = integration.RegisterImporter("fs", location.FLAG_LOCALFS, NewFSImporter)
}

func NewFSImporter(appCtx context.Context, opts *integration.Options, name string, config map[string]string) (integration.Importer, error) {
	location := config["location"]
	rootDir := strings.TrimPrefix(location, name+"://")

	if !filepath.IsAbs(rootDir) {
		return nil, fmt.Errorf("not an absolute path %s", location)
	}

	rootDir = filepath.Clean(rootDir)

	nocrossfs, _ := strconv.ParseBool(config["dont_traverse_fs"])
	resolved, err := resolveRoot(rootDir)
	if err != nil {
		return nil, err
	}

	excludes := exclude.NewRuleSet()
	if err := excludes.AddRulesFromArray(opts.Excludes); err != nil {
		return nil, fmt.Errorf("failed to setup exclude rules: %w", err)
	}

	return &FSImporter{
		opts:      opts,
		rootDir:   resolved.path,
		excludes:  excludes,
		uidToName: make(map[uint64]string),
		gidToName: make(map[uint64]string),
		noxattr:   opts.NoXattr,
		nocrossfs: nocrossfs,
		devno:     resolved.devno,
		records:   resolved.records,
	}, nil
}

func (p *FSImporter) Origin() string {
	return p.opts.Hostname
}

func (p *FSImporter) Type() string {
	return "fs"
}

func (p *FSImporter) Flags() location.Flags {
	return location.FLAG_LOCALFS
}

func (p *FSImporter) Import(ctx context.Context, records chan<- *integration.Record, _ <-chan *integration.Result) (map[string]string, error) {
	defer close(records)
	return nil, p.walkDir_walker(ctx, records, p.opts.MaxConcurrency)
}

func (f *FSImporter) walkDir_walker(ctx context.Context, records chan<- *integration.Record, numWorkers int) error {
	for _, record := range f.records {
		records <- record
	}

	jobs := make(chan file, numWorkers*4) // Buffered channel to feed paths to workers
	var wg sync.WaitGroup
	for range numWorkers {
		wg.Add(1)
		go f.walkDir_worker(jobs, records, &wg)
	}

	err := filepath.WalkDir(f.rootDir, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return err
		}

		if err != nil {
			records <- integration.NewError(toslash(path), err)
			return nil
		}

		if path != "/" {
			if f.excludes.IsExcluded(toslash(path), d.IsDir()) {
				// SkipDir on a non-directory also skips later siblings,
				// which would silently drop files re-included by a
				// later negation rule. See PlakarKorp/plakar#2120.
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}

		info, err := d.Info()
		if err != nil {
			records <- integration.NewError(toslash(path), err)
			return nil
		}

		if d.IsDir() && f.nocrossfs {
			same := isSameFs(f.devno, info)
			if !same {
				return filepath.SkipDir
			}
		}

		jobs <- file{path: path, info: info}
		return nil
	})

	close(jobs)
	wg.Wait()
	return err
}

func (p *FSImporter) lookupIDs(uid, gid uint64) (uname, gname string) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	if name, ok := p.uidToName[uid]; !ok {
		if u, err := user.LookupId(strconv.FormatUint(uid, 10)); err == nil {
			uname = u.Username

			p.mu.RUnlock()
			p.mu.Lock()
			p.uidToName[uid] = uname
			p.mu.Unlock()
			p.mu.RLock()
		}
	} else {
		uname = name
	}

	if name, ok := p.gidToName[gid]; !ok {
		if g, err := user.LookupGroupId(strconv.FormatUint(gid, 10)); err == nil {
			gname = g.Name

			p.mu.RUnlock()
			p.mu.Lock()
			p.gidToName[gid] = gname
			p.mu.Unlock()
			p.mu.RLock()
		}
	} else {
		gname = name
	}

	return
}

type resolvedRoot struct {
	path    string
	records []*integration.Record
	devno   uint64
}

// resolveRoot resolves any symlink in the path, starting from the root (/).
// Each symlink and folder traversed is recorded.
// eg : /tmp/backup/data where backup -> /Users/foo/bar would give /Users/foo/bar/data
func resolveRoot(absolutepath string) (resolvedRoot, error) {
	splitPath := func(path string) []string {
		return strings.Split(path, string(filepath.Separator))
	}

	splitRoot := func(path string) (string, []string) {
		volume := filepath.VolumeName(path)
		separator := string(filepath.Separator)
		return volume + separator, strings.Split(path[len(volume):], separator)
	}

	var dev uint64
	records := make([]*integration.Record, 0)
	resolved, toInspect := splitRoot(absolutepath)
	allowedlinkjumps := 40

	for len(toInspect) > 0 {
		if allowedlinkjumps <= 0 {
			return resolvedRoot{}, fmt.Errorf("%s: too many levels of symbolic links", absolutepath)
		}
		inspecting := toInspect[0]
		toInspect = toInspect[1:]
		pathtoinspect := filepath.Join(resolved, inspecting)

		osfileinfo, err := os.Lstat(pathtoinspect)
		if err != nil {
			return resolvedRoot{}, err
		}
		// FileInfoFromStat should be out of integration and put in fs
		fsfileinfo := integration.FileInfoFromStat(osfileinfo)

		if osfileinfo.Mode()&os.ModeSymlink != 0 {
			realpath, err := os.Readlink(pathtoinspect)
			if err != nil {
				return resolvedRoot{}, err
			}

			records = append(records, integration.NewRecord(toslash(pathtoinspect), realpath, fsfileinfo, nil, nil))

			if filepath.IsAbs(realpath) {
				var parts []string
				resolved, parts = splitRoot(realpath)
				toInspect = append(parts, toInspect...)
			} else {
				toInspect = append(splitPath(realpath), toInspect...)
			}
			allowedlinkjumps -= 1
		} else if osfileinfo.IsDir() {
			// this prevents on windows Lname from
			// being / or \ for C:.
			if filepath.Dir(pathtoinspect) == pathtoinspect {
				fsfileinfo.Lname = path.Base(toslash(pathtoinspect))
			}
			if len(toInspect) == 0 {
				dev = dirDevice(osfileinfo)
			}
			records = append(records, integration.NewRecord(toslash(pathtoinspect), "", fsfileinfo, nil, nil))
			resolved = pathtoinspect
		} else {
			if len(toInspect) > 0 {
				return resolvedRoot{}, fmt.Errorf("%w: %s", os.ErrNotExist, filepath.Join(resolved, inspecting, filepath.Join(toInspect...)))
			}
			resolved = pathtoinspect
		}
	}
	return resolvedRoot{path: resolved, records: records, devno: dev}, nil
}

func (p *FSImporter) Ping(ctx context.Context) error {
	return nil
}

func (p *FSImporter) Close(ctx context.Context) error {
	return nil
}

func (p *FSImporter) Root() string {
	return toslash(p.rootDir)
}

// convert paths to the internal format.  For unix nothing changes,
// for windows we apply some edits:
// C:\User\Omar\Plakar -> C/User/Omar/Plakar -> /C/User/Omar/Plakar
func toslash(p string) string {
	if vol := filepath.VolumeName(p); strings.HasSuffix(vol, ":") {
		p = vol[:len(vol)-1] + p[len(vol):]
	}
	p = filepath.ToSlash(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}
