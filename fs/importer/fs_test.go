/*
 * Copyright (c) 2026 Gilles Chehade <gilles@poolp.org>
 *
 * Permission to use, copy, modify, and distribute this software for any
 * purpose with or without fee is hereby granted, provided that the above
 * copyright notice and this permission notice appear in all copies.
 */

package importer

import (
	"context"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/PlakarKorp/integration-sdk"
)

// drainImporter runs imp.Import to completion and returns the set of pathnames
// (excluding errored records) that the importer surfaced as records.
func drainImporter(t *testing.T, imp *FSImporter) map[string]struct{} {
	t.Helper()

	out := map[string]struct{}{}
	for _, rec := range drainRecords(t, imp) {
		out[rec.Pathname] = struct{}{}
	}
	return out
}

// drainRecords runs imp.Import to completion and returns every record that
// is not an error.
func drainRecords(t *testing.T, imp *FSImporter) []*integration.Record {
	t.Helper()

	records := make(chan *integration.Record, 64)

	importDone := make(chan error, 1)
	go func() {
		_, err := imp.Import(context.Background(), records, nil)
		importDone <- err
	}()

	var out []*integration.Record
	for rec := range records {
		if rec.Err == nil {
			out = append(out, rec)
		}
	}

	if err := <-importDone; err != nil {
		t.Fatalf("Import returned error: %v", err)
	}
	return out
}

// newImporter builds an FSImporter for a temp root with the supplied -ignore
// patterns.
func newImporter(t *testing.T, root string, excludes []string) *FSImporter {
	t.Helper()
	opts := &integration.Options{
		Hostname:       "test",
		MaxConcurrency: 2,
		Excludes:       excludes,
	}
	imp, err := NewFSImporter(context.Background(), opts, "fs", map[string]string{
		"location": "fs://" + root,
	})
	if err != nil {
		t.Fatalf("NewFSImporter: %v", err)
	}
	return imp.(*FSImporter)
}

// TestImporter_IgnoreNegation_PlakarKorpPlakar2120 is the regression test for
// https://github.com/PlakarKorp/plakar/issues/2120
//
// Patterns:
//
//	-ignore '**/frontend/*'
//	-ignore '!**/frontend/index.html'
//
// Expected: every file inside frontend/ is excluded *except* index.html.
// Before the fix, a non-directory matching the first rule returned
// filepath.SkipDir, which silently dropped every sibling that walkDir hadn't
// yet visited — including index.html when its name sorted after some other
// excluded sibling.
func TestImporter_IgnoreNegation_PlakarKorpPlakar2120(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	frontend := filepath.Join(root, "ui", "v2", "frontend")
	if err := os.MkdirAll(frontend, 0755); err != nil {
		t.Fatal(err)
	}
	// File names chosen so that "index.html" sorts after several sibling
	// files. This guarantees that, with the old buggy SkipDir behavior, the
	// walker would skip index.html. With the fix it must be kept.
	files := []string{
		"app.js",
		"bundle.css",
		"data.json",
		"helper.go",
		"index.html",
		"sub.html",
		"vendor.min.js",
	}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(frontend, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// A file outside frontend/ to make sure the walk continues.
	if err := os.WriteFile(filepath.Join(root, "ui", "README.md"), []byte("hi"), 0644); err != nil {
		t.Fatal(err)
	}

	imp := newImporter(t, root, []string{
		"**/frontend/*",
		"!**/frontend/index.html",
	})

	got := drainImporter(t, imp)

	// index.html must be in the output (re-included by the negation rule).
	indexPath := path.Join(toslash(frontend), "index.html")
	if _, ok := got[indexPath]; !ok {
		var paths []string
		for p := range got {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		t.Fatalf("expected %s to be present (re-included by negation rule); got:\n  %s",
			indexPath, strings.Join(paths, "\n  "))
	}

	// All other files in frontend/ must NOT be in the output.
	for _, name := range files {
		if name == "index.html" {
			continue
		}
		p := filepath.Join(frontend, name)
		if _, ok := got[p]; ok {
			t.Errorf("expected %s to be excluded by '**/frontend/*'; but it was included", p)
		}
	}

	// Sanity: README.md outside frontend/ should be included.
	readme := path.Join(toslash(root), "ui", "README.md")
	if _, ok := got[readme]; !ok {
		t.Errorf("expected %s (outside frontend/) to be included", readme)
	}
}

// TestImporter_ExcludedFileDoesNotSkipSiblings asserts the narrower property
// directly: a non-directory matching an ignore rule must not cause walkDir to
// drop later siblings in the same directory.
func TestImporter_ExcludedFileDoesNotSkipSiblings(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// "a.log" sorts before "b.txt", "c.txt", etc.
	for _, name := range []string{"a.log", "b.txt", "c.txt", "d.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	imp := newImporter(t, root, []string{"*.log"})
	got := drainImporter(t, imp)

	for _, name := range []string{"b.txt", "c.txt", "d.txt"} {
		p := path.Join(toslash(root), name)
		if _, ok := got[p]; !ok {
			t.Errorf("sibling %s of an excluded file was incorrectly dropped", p)
		}
	}
	if _, ok := got[filepath.Join(root, "a.log")]; ok {
		t.Errorf("a.log should have been excluded")
	}
}

// TestImporter_ExcludedDirectoryPrunesSubtree asserts the optimization we want
// to keep: when an ignore rule matches a directory, we don't descend into it.
func TestImporter_ExcludedDirectoryPrunesSubtree(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	nm := filepath.Join(root, "node_modules", "react", "src")
	if err := os.MkdirAll(nm, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nm, "index.js"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}

	imp := newImporter(t, root, []string{"node_modules/"})
	got := drainImporter(t, imp)

	if _, ok := got[path.Join(toslash(nm), "index.js")]; ok {
		t.Errorf("descended into node_modules/ even though it is excluded")
	}
	if _, ok := got[path.Join(toslash(root), "main.go")]; !ok {
		t.Errorf("main.go (outside node_modules/) should be included")
	}
}

func TestToSlash(t *testing.T) {
	// backslash is only a separator on windows
	if runtime.GOOS != "windows" {
		t.Skip()
	}

	suite := []struct {
		t string
		e string
	}{
		{"C:\\test", "/C/test"},
		{"C:\\", "/C"},
		{"\\\\host\\share", "/host/share"},
		{"\\\\host\\share\\file.mp3", "/host/share/file.mp3"},
	}

	for _, test := range suite {
		if r := toslash(test.t); r != test.e {
			t.Errorf("toslash(%s) yield %s; expected %s",
				test.t, r, test.e)
		}
	}
}

// TestImporter_RootSymlinkRecordsTarget is the regression test for
// https://github.com/PlakarKorp/plakar/issues/1294: a root that is a symlink
// is walked through its target, and the link record must carry that target
// so the snapshot can be rooted there and the link restored.
func TestImporter_RootSymlinkRecordsTarget(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(target, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "sub", "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "elsewhere"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "elsewhere", "lnk")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	imp := newImporter(t, link, nil)

	records := make(chan *integration.Record, 64)
	results := make(chan *integration.Result, 64)
	go func() {
		for range results {
		}
	}()
	go func() {
		if _, err := imp.Import(context.Background(), records, results); err != nil {
			t.Errorf("Import returned error: %v", err)
		}
	}()

	targets := map[string]string{}
	seen := map[string]bool{}
	for rec := range records {
		if rec.Err != nil {
			continue
		}
		seen[rec.Pathname] = true
		if rec.Target != "" {
			targets[rec.Pathname] = rec.Target
		}
		results <- rec.Ok()
	}
	close(results)

	if got := targets[toslash(link)]; got != target {
		t.Fatalf("root symlink target: got %q, want %q", got, target)
	}
	for _, p := range []string{target, filepath.Join(target, "sub", "f.txt"), filepath.Dir(link)} {
		if !seen[toslash(p)] {
			t.Errorf("missing record for %q", p)
		}
	}
}

func TestImporter_VolumeRootName(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("volume roots only exist on windows")
	}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file.mp3"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	var drive string
	for c := 'Z'; c >= 'D'; c-- {
		if _, err := os.Lstat(string(c) + `:\`); err != nil {
			drive = string(c) + ":"
			break
		}
	}
	if drive == "" {
		t.Skip("no free drive letter")
	}
	if out, err := exec.Command("subst", drive, root).CombinedOutput(); err != nil {
		t.Skipf("subst %s %s: %v: %s", drive, root, err, out)
	}
	t.Cleanup(func() { _ = exec.Command("subst", drive, "/D").Run() })

	rootpath := toslash(drive + `\`)
	want := path.Base(rootpath)

	seen := 0
	for _, rec := range drainRecords(t, newImporter(t, drive+`\`, nil)) {
		if rec.Pathname != rootpath {
			continue
		}
		seen++
		if rec.FileInfo.Lname != want {
			t.Errorf("record %q named %q; expected %q", rec.Pathname, rec.FileInfo.Lname, want)
		}
	}
	if seen == 0 {
		t.Errorf("no record for %q", rootpath)
	}
}

// The tests below pin how the importer handles symlinks in the path it is
// given: it backs up the real tree, records every link it went through at the
// link's own real location, and never records an entry below a symlink.

// realTempDir returns a temporary directory with no symlink in its path, so
// expected paths can be built from it directly.
func realTempDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks needs privileges on windows")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func mkfile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mklink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func recordsByPath(recs []*integration.Record) map[string]*integration.Record {
	out := map[string]*integration.Record{}
	for _, rec := range recs {
		out[rec.Pathname] = rec
	}
	return out
}

// assertNoSymlinkAbove fails for any record whose parent directory is not its
// own real path: such an entry sits below a symlink in the snapshot.
func assertNoSymlinkAbove(t *testing.T, recs []*integration.Record) {
	t.Helper()
	for _, rec := range recs {
		dir := path.Dir(rec.Pathname)
		resolved, err := filepath.EvalSymlinks(filepath.FromSlash(dir))
		if err != nil {
			t.Errorf("record %q: resolving its parent: %v", rec.Pathname, err)
			continue
		}
		if toslash(resolved) != dir {
			t.Errorf("record %q is below a symlink (%q resolves to %q)", rec.Pathname, dir, resolved)
		}
	}
}

func assertLink(t *testing.T, got map[string]*integration.Record, link, target string) {
	t.Helper()
	rec, ok := got[toslash(link)]
	if !ok {
		t.Errorf("missing record for symlink %q", link)
		return
	}
	if rec.FileInfo.Lmode&os.ModeSymlink == 0 {
		t.Errorf("record %q is not a symlink (mode %s)", link, rec.FileInfo.Lmode)
	}
	if rec.Target != target {
		t.Errorf("symlink %q target: got %q, want %q", link, rec.Target, target)
	}
}

func assertRecorded(t *testing.T, got map[string]*integration.Record, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, ok := got[toslash(p)]; !ok {
			t.Errorf("missing record for %q", p)
		}
	}
}

func assertRoot(t *testing.T, imp *FSImporter, want string) {
	t.Helper()
	if got := imp.Root(); got != toslash(want) {
		t.Errorf("Root(): got %q, want %q", got, toslash(want))
	}
}

func TestImporter_SymlinkAboveRoot(t *testing.T) {
	base := realTempDir(t)
	realDir := filepath.Join(base, "real")
	mkfile(t, filepath.Join(realDir, "data", "f.txt"))
	link := filepath.Join(base, "link")
	mklink(t, realDir, link)

	imp := newImporter(t, filepath.Join(link, "data"), nil)
	assertRoot(t, imp, filepath.Join(realDir, "data"))

	recs := drainRecords(t, imp)
	got := recordsByPath(recs)

	assertLink(t, got, link, realDir)
	assertRecorded(t, got, "/", base, realDir, filepath.Join(realDir, "data"), filepath.Join(realDir, "data", "f.txt"))
	assertNoSymlinkAbove(t, recs)
}

func TestImporter_ChainOfLinks(t *testing.T) {
	// l1 -> l2 (absolute), l2 -> alias/sub (relative), and alias -> real
	// (relative) is itself a link inside l2's target.
	base := realTempDir(t)
	realDir := filepath.Join(base, "real")
	mkfile(t, filepath.Join(realDir, "sub", "inner", "f.txt"))
	mklink(t, "real", filepath.Join(base, "alias"))
	mklink(t, "alias/sub", filepath.Join(base, "l2"))
	mklink(t, filepath.Join(base, "l2"), filepath.Join(base, "l1"))

	want := filepath.Join(realDir, "sub", "inner")
	imp := newImporter(t, filepath.Join(base, "l1", "inner"), nil)
	assertRoot(t, imp, want)

	recs := drainRecords(t, imp)
	got := recordsByPath(recs)

	assertLink(t, got, filepath.Join(base, "l1"), filepath.Join(base, "l2"))
	assertLink(t, got, filepath.Join(base, "l2"), "alias/sub")
	assertLink(t, got, filepath.Join(base, "alias"), "real")
	assertRecorded(t, got, want, filepath.Join(want, "f.txt"))
	assertNoSymlinkAbove(t, recs)
}

func TestImporter_RelativeLinkWithDotDot(t *testing.T) {
	base := realTempDir(t)
	realDir := filepath.Join(base, "real")
	mkfile(t, filepath.Join(realDir, "data", "f.txt"))
	link := filepath.Join(base, "a", "b", "link")
	mklink(t, "../../real", link)

	imp := newImporter(t, filepath.Join(link, "data"), nil)
	assertRoot(t, imp, filepath.Join(realDir, "data"))

	recs := drainRecords(t, imp)
	got := recordsByPath(recs)

	assertLink(t, got, link, "../../real")
	assertRecorded(t, got, filepath.Join(realDir, "data", "f.txt"))
	assertNoSymlinkAbove(t, recs)
}

func TestImporter_SingleFileRoot(t *testing.T) {
	base := realTempDir(t)
	realDir := filepath.Join(base, "real")
	file := filepath.Join(realDir, "f.txt")
	mkfile(t, file)
	mkfile(t, filepath.Join(realDir, "sibling.txt"))
	link := filepath.Join(base, "link")
	mklink(t, realDir, link)

	imp := newImporter(t, filepath.Join(link, "f.txt"), nil)
	assertRoot(t, imp, file)

	recs := drainRecords(t, imp)
	got := recordsByPath(recs)

	assertLink(t, got, link, realDir)
	rec, ok := got[toslash(file)]
	if !ok {
		t.Fatalf("missing record for %q", file)
	}
	if !rec.FileInfo.Lmode.IsRegular() {
		t.Errorf("record %q is not a regular file (mode %s)", file, rec.FileInfo.Lmode)
	}
	if _, ok := got[toslash(filepath.Join(realDir, "sibling.txt"))]; ok {
		t.Errorf("backing up %q also backed up its sibling", file)
	}
	assertNoSymlinkAbove(t, recs)
}

func TestImporter_SymlinkLoop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		links func(base string) [][2]string // {target, link}
	}{
		{"two links", func(base string) [][2]string {
			return [][2]string{
				{filepath.Join(base, "b"), filepath.Join(base, "a")},
				{filepath.Join(base, "a"), filepath.Join(base, "b")},
			}
		}},
		{"link into itself", func(base string) [][2]string {
			return [][2]string{
				{filepath.Join(base, "a", "b"), filepath.Join(base, "a")},
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := realTempDir(t)
			for _, l := range tc.links(base) {
				mklink(t, l[0], l[1])
			}

			done := make(chan error, 1)
			go func() {
				_, err := NewFSImporter(context.Background(), &integration.Options{
					Hostname:       "test",
					MaxConcurrency: 2,
				}, "fs", map[string]string{
					"location": "fs://" + filepath.Join(base, "a", "x"),
				})
				done <- err
			}()

			select {
			case err := <-done:
				if err == nil {
					t.Errorf("NewFSImporter accepted a root behind a symlink loop")
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("NewFSImporter did not return on a symlink loop")
			}
		})
	}
}

func TestImporter_DontTraverseFS(t *testing.T) {
	for _, tc := range []struct {
		name    string
		through bool
	}{
		{"plain root", false},
		{"root behind a symlink", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := realTempDir(t)
			realDir := filepath.Join(base, "real")
			file := filepath.Join(realDir, "sub", "f.txt")
			mkfile(t, file)

			root := realDir
			if tc.through {
				root = filepath.Join(base, "link")
				mklink(t, realDir, root)
			}

			imp, err := NewFSImporter(context.Background(), &integration.Options{
				Hostname:       "test",
				MaxConcurrency: 2,
			}, "fs", map[string]string{
				"location":         "fs://" + root,
				"dont_traverse_fs": "true",
			})
			if err != nil {
				t.Fatalf("NewFSImporter: %v", err)
			}

			got := recordsByPath(drainRecords(t, imp.(*FSImporter)))
			assertRecorded(t, got, realDir, filepath.Join(realDir, "sub"), file)
		})
	}
}
