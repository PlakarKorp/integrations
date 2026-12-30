package common_test

import (
	"net/url"
	"path"
	"strconv"
	"strings"
	"testing"

	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
)

// FuzzParseConfig checks that whatever the configuration, a Config that
// comes out names a host and an export to mount, holds clean absolute paths
// and never carries a port the connectors would not honour.
func FuzzParseConfig(f *testing.F) {
	f.Add("nfs://nas.example.com/exports/data", "", "", "", "", "")
	f.Add("nfs://nas", "/exports/data", "home/alice", "1000", "1000", "")
	f.Add("nfs://10.0.0.5:2049/srv/share", "", "", "", "", "")
	f.Add("nfs://[::1]/export/../etc", "", "..", "", "", "")
	f.Add("nfs://host/export", "../..", "/a/../../b", "-1", "4294967296", "111")
	f.Add("sftp://host/export", "", "", "", "", "")
	f.Add("nfs://", "", "", "", "", "")
	f.Add("nfs://user:secret@host/export?x=y#frag", "", "", "", "", "")
	f.Fuzz(func(t *testing.T, location, export, root, uid, gid, port string) {
		cfg, err := plakarnfs.ParseConfig(map[string]string{
			"location": location, "export": export, "root": root,
			"uid": uid, "gid": gid, "port": port,
		})
		if err != nil {
			return
		}

		if cfg.Host == "" || cfg.Origin() != cfg.Host {
			t.Fatalf("host %q, origin %q", cfg.Host, cfg.Origin())
		}
		if cfg.Export == "/" || !strings.HasPrefix(cfg.Export, "/") || cfg.Export != path.Clean(cfg.Export) {
			t.Fatalf("export is not a clean absolute path below /: %q", cfg.Export)
		}
		if !strings.HasPrefix(cfg.Root, "/") || cfg.Root != path.Clean(cfg.Root) {
			t.Fatalf("root is not a clean absolute path: %q", cfg.Root)
		}
		if u, _ := url.Parse(location); port != "" || u.Port() != "" {
			t.Fatalf("a port was accepted: location %q, port %q", location, port)
		}
		for name, id := range map[string]struct {
			in  string
			out uint32
		}{"uid": {uid, cfg.UID}, "gid": {gid, cfg.GID}} {
			want, _ := strconv.ParseUint(id.in, 10, 32)
			if uint64(id.out) != want {
				t.Fatalf("%s %q parsed as %d", name, id.in, id.out)
			}
		}
	})
}
