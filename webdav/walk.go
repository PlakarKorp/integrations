package webdav

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"

	"github.com/emersion/go-webdav"
)

type walkDirFunc func(path string, finfo *webdav.FileInfo, err error) error

// errNotMember marks an entry the server listed under a collection it does
// not belong to.  It is reported against the bogus pathname, which may well
// be the root's, so Import must not take it for a failure of the root.
var errNotMember = errors.New("not a member of the collection it was listed in")

// childOf reports whether p is directly below dir.
func childOf(dir, p string) bool {
	return p != dir && path.Dir(p) == dir
}

func (w *WebDAV) walkdir(ctx context.Context, finfo *webdav.FileInfo, fn walkDirFunc) error {
	if err := fn(finfo.Path, finfo, nil); err != nil {
		return err
	}

	if !finfo.IsDir {
		return nil
	}

	dirents, err := w.client.ReadDir(ctx, collection(finfo.Path), false)
	if err != nil {
		return fn(finfo.Path, nil, err)
	}

	seen := make(map[string]struct{}, len(dirents))
	for i := range dirents {
		// readdir seems to return the directory itself, too
		dirents[i].Path = path.Clean(dirents[i].Path)
		if dirents[i].Path == finfo.Path {
			continue
		}

		// Only ever step down one level: the hrefs come from the
		// server, and one that points at a parent, a sibling or
		// anywhere else would otherwise be recorded under this
		// collection and, if it is a parent, walked again without end.
		// One further down would be recorded without its parents, and
		// a second time when they are walked.
		if !childOf(finfo.Path, dirents[i].Path) {
			err := fmt.Errorf("server listed %q under %q: %w", dirents[i].Path, finfo.Path, errNotMember)
			if err := fn(dirents[i].Path, nil, err); err != nil {
				return err
			}
			continue
		}

		// a member listed twice is recorded once
		if _, dup := seen[dirents[i].Path]; dup {
			continue
		}
		seen[dirents[i].Path] = struct{}{}

		if err := w.walkdir(ctx, &dirents[i], fn); err != nil {
			if errors.Is(err, fs.SkipDir) {
				continue
			}
			return err
		}
	}

	return nil
}

func (w *WebDAV) walk(ctx context.Context, fn walkDirFunc) error {
	root := w.Root()

	sb, err := w.stat(ctx, w.location.Path)
	if err != nil {
		return fn(root, nil, err)
	}

	sb.Path = root

	if err = w.walkdir(ctx, sb, fn); err != nil {
		if errors.Is(err, fs.SkipDir) || errors.Is(err, fs.SkipAll) {
			err = nil
		}
	}

	return err
}
