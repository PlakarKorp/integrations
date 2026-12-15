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

package exporter

import (
	"os"
	"testing"

	"github.com/PlakarKorp/kloset/connectors"
	"github.com/PlakarKorp/kloset/objects"
)

func TestSafe(t *testing.T) {
	tests := []struct {
		name     string
		rootDir  string
		pathname string
		want     bool
	}{
		// --- rootDir "/" (share root): every absolute path is contained ---
		{"root-slash exact match", "/", "/", true},
		{"root-slash top-level child", "/", "/toto", true},
		{"root-slash nested child", "/", "/toto/titi.txt", true},

		// --- normal, non-root path ---
		{"exact match", "/repo", "/repo", true},
		{"top-level child", "/repo", "/repo/toto", true},
		{"nested child", "/repo", "/repo/toto/titi.txt", true},
		{"child with duplicated slash separator", "/repo", "/repo//toto", true},

		// --- sibling / prefix confusion (the classic path-traversal-style bug) ---
		{"sibling with same string prefix, longer", "/repo", "/repox", false},
		{"sibling with same string prefix, longer dir", "/repo", "/repoo/toto", false},
		{"sibling with same string prefix, shorter", "/repo", "/rep", false},
		{"unrelated absolute path", "/repo", "/other", false},
		{"parent of root", "/repo", "/", false},
		{"grandparent of root", "/repo/sub", "/repo", false},

		// --- unclean pathname, e.g. from a hostile "../" record still under
		// the joined-and-cleaned prefix ---
		{"pathname with dot-dot resolving back inside root", "/repo", "/repo/a/../b", true},
		{"pathname with dot-dot resolving outside root", "/repo", "/repo/../outside", false},

		// --- deeply nested paths ---
		{"deeply nested child", "/a/b/c", "/a/b/c/d/e/f/g.txt", true},
		{"deeply nested unrelated sibling", "/a/b/c", "/a/b/cc/d/e/f/g.txt", false},

		// --- unclean rootDir: safe() must clean rootDir too, not just pathname ---
		{"root with dot segment", "/repo/./sub", "/repo/sub", true},
		{"root with double slashes", "/repo//sub", "/repo/sub/x", true},
		{"root with dot-dot collapsing to parent", "/repo/sub/..", "/repo/x", true},
		{"root trailing slash, exact match", "/repo/", "/repo", true},
		{"root trailing slash, child", "/repo/", "/repo/toto", true},
		{"root trailing slash, sibling rejected", "/repo/", "/repox", false},

		// --- empty/malformed rootDir must never authorize escape ---
		{"empty root, absolute pathname", "", "/foo", false},
		{"empty root and empty pathname", "", "", true},
		{"relative root, absolute pathname", "repo", "/repo", false},
		{"absolute root, relative pathname", "/repo", "repo", false},
		{"dot root, absolute pathname", ".", "/foo", false},

		// --- case sensitivity: comparison is literal, not case-insensitive ---
		{"case mismatch rejected", "/Repo", "/repo/x", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Exporter{rootDir: tt.rootDir}
			if got := p.safe(tt.pathname); got != tt.want {
				t.Errorf("safe(%q) with rootDir %q = %v; want %v", tt.pathname, tt.rootDir, got, tt.want)
			}
		})
	}
}

func TestExportOne_RejectsPathEscapingRoot(t *testing.T) {
	p := &Exporter{rootDir: "/repo"}

	err := p.exportOne(t.Context(), &connectors.Record{Pathname: "/../../outside.txt"}, map[string]struct{}{})
	if err == nil {
		t.Fatal("expected exportOne to reject a pathname escaping the restore root")
	}
}

// SMB treats '\' as a path separator, so a record carrying "..\" escapes the
// root on the server even though path.Clean sees one opaque component.
func TestExportOne_RejectsBackslashEscape(t *testing.T) {
	p := &Exporter{rootDir: "/repo"}

	tests := []struct {
		name   string
		record *connectors.Record
	}{
		{
			"backslash dot-dot in pathname",
			&connectors.Record{
				Pathname: `/..\outside\marker`,
				FileInfo: objects.FileInfo{Lmode: 0o644},
			},
		},
		{
			"backslash dot-dot in symlink target",
			&connectors.Record{
				Pathname: "/link",
				Target:   `..\outside`,
				FileInfo: objects.FileInfo{Lmode: os.ModeSymlink | 0o777},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := p.exportOne(t.Context(), tt.record, map[string]struct{}{}); err == nil {
				t.Fatal("expected exportOne to reject a backslash path escape")
			}
		})
	}
}

// Only a directory record may resolve to the restore root; a file or symlink
// there would occupy the root and redirect every later record.
func TestExportOne_RejectsNonDirectoryAtRoot(t *testing.T) {
	p := &Exporter{rootDir: "/repo"}

	tests := []struct {
		name   string
		record *connectors.Record
	}{
		{
			"file at root",
			&connectors.Record{
				Pathname: "/",
				FileInfo: objects.FileInfo{Lmode: 0o644},
			},
		},
		{
			"symlink at root",
			&connectors.Record{
				Pathname: "/",
				Target:   "/elsewhere",
				FileInfo: objects.FileInfo{Lmode: os.ModeSymlink | 0o777},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := p.exportOne(t.Context(), tt.record, map[string]struct{}{}); err == nil {
				t.Fatal("expected exportOne to reject a non-directory record at the restore root")
			}
		})
	}
}

func TestSafeTarget(t *testing.T) {
	p := &Exporter{rootDir: "/repo"}

	tests := []struct {
		name     string
		target   string
		linkpath string
		ok       bool
	}{
		{"sibling", "b.txt", "/repo/sub/a", true},
		{"up, still inside the root", "../x", "/repo/sub/a", true},
		{"up to the root", "..", "/repo/sub/a", true},
		{"up past the root", "../../x", "/repo/sub/a", false},
		{"up from a root-level link", "../x", "/repo/a", false},
		{"absolute, even inside the root", "/repo/x", "/repo/a", false},
		{"drive letter", "C:/x", "/repo/a", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := p.safeTarget(tt.target, tt.linkpath)
			if (err == nil) != tt.ok {
				t.Errorf("safeTarget(%q, %q) = %v; want ok=%v", tt.target, tt.linkpath, err, tt.ok)
			}
		})
	}
}
