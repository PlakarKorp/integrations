package common_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	plakarnfs "github.com/PlakarKorp/integrations/nfs/common"
	"github.com/PlakarKorp/integrations/nfs/internal/nfstest"
)

func TestParseConfig(t *testing.T) {
	tests := []struct {
		name       string
		config     map[string]string
		wantErr    bool
		wantHost   string
		wantExport string
		wantRoot   string
		wantUID    uint32
		wantGID    uint32
		wantOrigin string
	}{
		{
			name:       "basic export",
			config:     map[string]string{"location": "nfs://nas.example.com/exports/data"},
			wantHost:   "nas.example.com",
			wantExport: "/exports/data",
			wantRoot:   "/",
			wantOrigin: "nas.example.com",
		},
		{
			name:       "export with subpath",
			config:     map[string]string{"location": "nfs://10.0.0.5/srv/share/sub/dir"},
			wantHost:   "10.0.0.5",
			wantExport: "/srv/share/sub/dir",
			wantRoot:   "/",
			wantOrigin: "10.0.0.5",
		},
		{
			name: "root narrows walk, uid/gid set",
			config: map[string]string{
				"location": "nfs://host/export",
				"root":     "home/alice",
				"uid":      "1000",
				"gid":      "1000",
			},
			wantHost:   "host",
			wantExport: "/export",
			wantRoot:   "/home/alice",
			wantUID:    1000,
			wantGID:    1000,
			wantOrigin: "host",
		},
		{
			name: "export param supplies mountpoint with bare location",
			config: map[string]string{
				"location": "nfs://nas.example.com",
				"export":   "/exports/data",
			},
			wantHost:   "nas.example.com",
			wantExport: "/exports/data",
			wantRoot:   "/",
			wantOrigin: "nas.example.com",
		},
		{
			name: "export param takes precedence over url path",
			config: map[string]string{
				"location": "nfs://host/ignored/path",
				"export":   "srv/share",
			},
			wantHost:   "host",
			wantExport: "/srv/share",
			wantRoot:   "/",
		},
		{name: "missing location", config: map[string]string{}, wantErr: true},
		{name: "wrong scheme", config: map[string]string{"location": "sftp://host/export"}, wantErr: true},
		{name: "missing export", config: map[string]string{"location": "nfs://host"}, wantErr: true},
		{name: "missing export trailing slash", config: map[string]string{"location": "nfs://host/"}, wantErr: true},
		{name: "bad uid", config: map[string]string{"location": "nfs://host/e", "uid": "abc"}, wantErr: true},
		// The client always reaches the server through the portmapper on
		// 111, so a port cannot be honored and must be refused up front.
		{name: "port in url", config: map[string]string{"location": "nfs://10.0.0.5:2049/srv/share"}, wantErr: true},
		{name: "port param", config: map[string]string{"location": "nfs://host/export", "port": "20490"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := plakarnfs.ParseConfig(tt.config)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantHost != "" && cfg.Host != tt.wantHost {
				t.Errorf("Host = %q, want %q", cfg.Host, tt.wantHost)
			}
			if tt.wantExport != "" && cfg.Export != tt.wantExport {
				t.Errorf("Export = %q, want %q", cfg.Export, tt.wantExport)
			}
			if tt.wantRoot != "" && cfg.Root != tt.wantRoot {
				t.Errorf("Root = %q, want %q", cfg.Root, tt.wantRoot)
			}
			if cfg.UID != tt.wantUID {
				t.Errorf("UID = %d, want %d", cfg.UID, tt.wantUID)
			}
			if cfg.GID != tt.wantGID {
				t.Errorf("GID = %d, want %d", cfg.GID, tt.wantGID)
			}
			if tt.wantOrigin != "" && cfg.Origin() != tt.wantOrigin {
				t.Errorf("Origin() = %q, want %q", cfg.Origin(), tt.wantOrigin)
			}
		})
	}
}

func TestParseConfigVersion(t *testing.T) {
	for in, want := range map[string]string{"": "3", "3": "3", "4": "4", "4.0": "4.0", "4.1": "4.1", "4.2": "4.2"} {
		cfg, err := plakarnfs.ParseConfig(map[string]string{"location": "nfs://host/e", "version": in})
		if err != nil || cfg.Version != want {
			t.Errorf("version %q: %+v, %v; want %q", in, cfg, err, want)
		}
	}
	// An NFSv4 server may export its root.
	for _, location := range []string{"nfs://host", "nfs://host/"} {
		cfg, err := plakarnfs.ParseConfig(map[string]string{"location": location, "version": "4"})
		if err != nil || cfg.Export != "/" {
			t.Errorf("%s: %+v, %v; want export /", location, cfg, err)
		}
	}
	for _, in := range []string{"2", "4.3", "v4", "3.0"} {
		if _, err := plakarnfs.ParseConfig(map[string]string{"location": "nfs://host/e", "version": in}); err == nil {
			t.Errorf("version %q was accepted", in)
		}
	}
}

func TestParseConfigSecurity(t *testing.T) {
	t.Setenv("KRB5_CONFIG", "/env/krb5.conf")
	krb := func(kv ...string) map[string]string {
		m := map[string]string{"location": "nfs://nas.example.com/e", "sec": "krb5i", "principal": "alice@R", "keytab": "/k"}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}

	cfg, err := plakarnfs.ParseConfig(map[string]string{"location": "nfs://nas.example.com/e"})
	if err != nil || cfg.Sec != "sys" {
		t.Errorf("default: %+v, %v; want sec sys", cfg, err)
	}
	cfg, err = plakarnfs.ParseConfig(krb())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sec != "krb5i" || cfg.Principal != "alice@R" || cfg.Keytab != "/k" ||
		cfg.Krb5Conf != "/env/krb5.conf" || cfg.ServicePrincipal != "nfs/nas.example.com" {
		t.Errorf("krb5i: %+v", cfg)
	}
	cfg, err = plakarnfs.ParseConfig(krb("krb5_conf", "/c", "service_principal", "nfs/other"))
	if err != nil || cfg.Krb5Conf != "/c" || cfg.ServicePrincipal != "nfs/other" {
		t.Errorf("overrides: %+v, %v", cfg, err)
	}

	for name, config := range map[string]map[string]string{
		"unknown flavor":       krb("sec", "krb6"),
		"no principal":         krb("principal", ""),
		"no keytab":            krb("keytab", ""),
		"kerberos without sec": krb("sec", ""),
		"kerberos over sys":    krb("sec", "sys"),
	} {
		if cfg, err := plakarnfs.ParseConfig(config); err == nil {
			t.Errorf("%s: accepted as %+v", name, cfg)
		}
	}
}

func TestFileInfo(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		ctx := context.Background()

		if err := fsys.WriteFile(ctx, "file.txt", make([]byte, 4096), 0o640); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := fsys.Chown(ctx, "file.txt", 1000, 2000); err != nil {
			t.Fatalf("Chown: %v", err)
		}
		mtime := time.Unix(1_700_000_000, 0)
		if err := fsys.Chtimes(ctx, "file.txt", time.Time{}, mtime); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}
		if err := fsys.Link(ctx, "file.txt", "link.txt"); err != nil {
			t.Fatalf("Link: %v", err)
		}
		if err := fsys.Mkdir(ctx, "dir", os.ModeSticky|0o777); err != nil {
			t.Fatalf("Mkdir: %v", err)
		}
		if err := fsys.Symlink(ctx, "file.txt", "symlink"); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		stat := func(name string) *plakarnfs.Info {
			t.Helper()
			fi, err := fsys.Conn.Lstat(ctx, name)
			if err != nil {
				t.Fatalf("Lstat(%s): %v", name, err)
			}
			return fi
		}

		nfi, err := fsys.Lstat(ctx, "file.txt")
		if err != nil {
			t.Fatal(err)
		}
		fi := stat("file.txt")
		if fi.Name() != "file.txt" {
			t.Errorf("Name = %q, want file.txt", fi.Name())
		}
		if fi.Size() != 4096 {
			t.Errorf("Size = %d, want 4096", fi.Size())
		}
		if fi.Mode() != 0o640 {
			t.Errorf("Mode = %o, want 640", fi.Mode())
		}
		if fi.Uid() != 1000 || fi.Gid() != 2000 {
			t.Errorf("uid/gid = %d/%d, want 1000/2000", fi.Uid(), fi.Gid())
		}
		if fi.Nlink() != 2 {
			t.Errorf("Nlink = %d, want 2", fi.Nlink())
		}
		if fi.Ino() != uint64(nfi.Attr.Fileid) {
			t.Errorf("ino = %d, want %d", fi.Ino(), nfi.Attr.Fileid)
		}
		if !fi.ModTime().Equal(mtime) {
			t.Errorf("ModTime = %v, want %v", fi.ModTime(), mtime)
		}

		if got, want := stat("dir").Mode(), os.ModeDir|os.ModeSticky|0o777; got != want {
			t.Errorf("dir mode = %v, want %v", got, want)
		}
		if got := stat("symlink").Mode(); got&os.ModeSymlink == 0 {
			t.Errorf("symlink mode = %v, want a symlink", got)
		}
	})
}

func TestWriteFile(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		ctx := context.Background()

		// Larger than one WRITE.
		data := make([]byte, 3<<20+17)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		if err := plakarnfs.WriteFile(ctx, fsys.Conn, "f", 0o600, bytes.NewReader(data)); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		got, err := fsys.ReadFile(ctx, "f")
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("read back %d bytes, %v; want %d bytes", len(got), err, len(data))
		}
		if fi, err := fsys.Stat(ctx, "f"); err != nil || fi.Mode() != 0o600 {
			t.Errorf("mode = %v, %v; want 0600", fi.Mode(), err)
		}

		// A shorter rewrite leaves no tail of the previous content.
		if err := plakarnfs.WriteFile(ctx, fsys.Conn, "f", 0o600, strings.NewReader("short")); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if got, err := fsys.ReadFile(ctx, "f"); err != nil || string(got) != "short" {
			t.Errorf("rewrite read back %q, %v; want %q", got, err, "short")
		}
	})
}

func TestWriteFileReportsReadError(t *testing.T) {
	nfstest.Each(t, func(t *testing.T, v nfstest.Version) {
		fsys := nfstest.Mount(t, v)
		want := errors.New("source broke")
		err := plakarnfs.WriteFile(context.Background(), fsys.Conn, "f", 0o600, iotest.ErrReader(want))
		if !errors.Is(err, want) {
			t.Errorf("WriteFile = %v, want %v", err, want)
		}
	})
}

// sizes records the size of each write it is handed.
type sizes []int

func (s *sizes) Write(p []byte) (int, error) {
	*s = append(*s, len(p))
	return len(p), nil
}

// A payload arrives in reads far smaller than what one WRITE carries.
func TestCopyFillsChunks(t *testing.T) {
	var got sizes
	src := iotest.OneByteReader(bytes.NewReader(make([]byte, 2<<20+5)))
	if err := plakarnfs.Copy(&got, src); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if want := (sizes{1 << 20, 1 << 20, 5}); !slices.Equal(got, want) {
		t.Errorf("writes of %v bytes, want %v", got, want)
	}
}
