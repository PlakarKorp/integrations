package webdav

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/emersion/go-webdav"
)

type walkDirFunc func(path string, finfo *webdav.FileInfo, err error) error

// errNotMember marks an entry the server listed under a collection it does
// not belong to.  It is reported against the bogus pathname, which may well
// be the root's, so Import must not take it for a failure of the root.
var errNotMember = errors.New("not a member of the collection it was listed in")

// childOf reports whether p is strictly below dir.
func childOf(dir, p string) bool {
	return strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/") && p != dir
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

	for i := range dirents {
		// readdir seems to return the directory itself, too
		dirents[i].Path = path.Clean(dirents[i].Path)
		if dirents[i].Path == finfo.Path {
			continue
		}

		// Only ever descend: the hrefs come from the server, and one
		// that points at a parent, a sibling or anywhere else would
		// otherwise be recorded under this collection and, if it is a
		// parent, walked again without end.
		if !childOf(finfo.Path, dirents[i].Path) {
			err := fmt.Errorf("server listed %q under %q: %w", dirents[i].Path, finfo.Path, errNotMember)
			if err := fn(dirents[i].Path, nil, err); err != nil {
				return err
			}
			continue
		}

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
