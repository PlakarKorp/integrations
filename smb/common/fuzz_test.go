package common

import (
	"net/url"
	"path"
	"strings"
	"testing"
)

// FuzzParseConfig checks that whatever the configuration, a Config that comes
// out is well-formed and the password never leaks into what we print.
func FuzzParseConfig(f *testing.F) {
	f.Add("smb://nas/data", "", "", "", "", "")
	f.Add("smb://alice:s3cretpassw0rd@nas:1445/data/sub/dir", "", "", "", "", "")
	f.Add("smb://nas", "data", "/x", "bob", "s3cretpassw0rd", "CORP")
	f.Add("smb://[::1]:445/share/../etc", "", "..", "", "", "")
	f.Add("http://nas/data", "", "", "", "", "")
	f.Add("smb://", "", "", "", "", "")
	f.Fuzz(func(t *testing.T, location, share, root, user, pass, domain string) {
		cfg, err := ParseConfig(map[string]string{
			"location": location, "share": share, "root": root,
			"username": user, "password": pass, "domain": domain,
		})
		if err != nil {
			// A password that also occurs elsewhere in the location may
			// legitimately be echoed by the URL parser.
			if len(pass) >= 8 && !strings.Contains(location, pass) && strings.Contains(err.Error(), pass) {
				t.Fatalf("password leaked into error: %v", err)
			}
			if u, uerr := url.Parse(location); uerr == nil && u.User != nil {
				if p, ok := u.User.Password(); ok && len(p) >= 8 && strings.Count(location, p) == 1 && strings.Contains(err.Error(), p) {
					t.Fatalf("URL password leaked into error: %v", err)
				}
			}
			return
		}
		if cfg.Host == "" || cfg.Port == "" || cfg.Share == "" || cfg.User == "" {
			t.Fatalf("empty field in %+v", cfg)
		}
		if strings.Contains(cfg.Share, "/") {
			t.Fatalf("share contains a separator: %q", cfg.Share)
		}
		if cfg.Root != path.Clean(cfg.Root) || !strings.HasPrefix(cfg.Root, "/") {
			t.Fatalf("root is not a clean absolute path: %q", cfg.Root)
		}
		if len(cfg.Password) >= 8 && strings.Contains(cfg.Origin(), cfg.Password) {
			t.Fatalf("password leaked into origin: %q", cfg.Origin())
		}
	})
}

// FuzzSharePath checks the walk-path to share-path mapping never hands go-smb
// a leading separator and is stable under its own output.
func FuzzSharePath(f *testing.F) {
	for _, s := range []string{"", "/", ".", "/a", "/a/b", "a/b", "//a", "/a//b/", `a\b`, "/../x", "/a/../.."} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		s := SharePath(p)
		if s == "" || strings.HasPrefix(s, "/") {
			t.Fatalf("SharePath(%q) = %q", p, s)
		}
		if again := SharePath(s); again != s {
			t.Fatalf("SharePath not idempotent: %q -> %q -> %q", p, s, again)
		}
		// Callers refuse backslashes before a path reaches winPath: the
		// exporter rejects such records and the store names its own files.
		if strings.Contains(p, `\`) {
			return
		}
		w := winPath(p)
		if strings.Contains(w, "/") || strings.HasPrefix(w, `\`) {
			t.Fatalf("winPath(%q) = %q", p, w)
		}
	})
}
