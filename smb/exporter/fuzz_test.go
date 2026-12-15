package exporter

import (
	"os"
	"strings"
	"testing"
)

// FuzzExportContainment restores an arbitrary record below a root that
// already holds escape routes (a symlink out of the root, a dangling one),
// on both server behaviours, and checks that nothing lands outside the root
// and nothing outside it changes.
func FuzzExportContainment(f *testing.F) {
	f.Add("/a.txt", "", byte(1), false)
	f.Add("/sub/dir", "", byte(0), true)
	f.Add("/link", "../outside/secret", byte(2), true)
	f.Add("/esc/pwned", "", byte(1), false)
	f.Add("/../outside/pwned", "", byte(1), true)
	f.Add("/dangling/x", "", byte(1), true)
	f.Add(`/a\..\..\outside`, "", byte(1), false)
	f.Add("/", "", byte(0), false)
	f.Add("/link", "/outside", byte(2), false)
	f.Fuzz(func(t *testing.T, pathname, target string, kind byte, reparse bool) {
		fs := newFakeShare(reparse)
		fs.dir("/outside")
		fs.file("/outside/secret", "original")
		fs.dir("/restore")
		fs.symlink("/restore/esc", "../outside")
		fs.symlink("/restore/dangling", "../nowhere/x")
		before := make(map[string]struct{}, len(fs.entries))
		for p := range fs.entries {
			before[p] = struct{}{}
		}

		var rec = dirRecord(pathname)
		switch kind % 3 {
		case 1:
			rec = fileRecord(pathname, "payload")
		case 2:
			rec = symlinkRecord(pathname, target)
		}
		export(t, fs, "/restore", dirRecord("/"), rec)

		for p := range fs.entries {
			if _, ok := before[p]; ok {
				continue
			}
			if p != "/restore" && !strings.HasPrefix(p, "/restore/") {
				t.Fatalf("record %q (kind %d, target %q, reparse %v) created %q outside the root", pathname, kind%3, target, reparse, p)
			}
		}
		if got := fs.content("/outside/secret"); got != "original" {
			t.Fatalf("record %q rewrote /outside/secret: %q", pathname, got)
		}
		if e := fs.entries["/outside"]; e == nil || e.mode&os.ModeDir == 0 {
			t.Fatalf("record %q replaced /outside", pathname)
		}
	})
}
