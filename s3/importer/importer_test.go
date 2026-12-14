package importer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/stretchr/testify/require"
)

func TestNewS3ImporterVirtualHostRoot(t *testing.T) {
	tests := []struct {
		name     string
		location string
		root     string
		wantRoot string
		wantErr  bool
	}{
		{name: "no root", location: "s3://bucket.s3.eu-west-3.amazonaws.com", wantRoot: "/"},
		{name: "default root", location: "s3://bucket.s3.eu-west-3.amazonaws.com", root: "/", wantRoot: "/"},
		{name: "root is the prefix", location: "s3://bucket.s3.eu-west-3.amazonaws.com", root: "/plakar/demo/", wantRoot: "/plakar/demo"},
		{name: "bare bucket host with root", location: "s3://bucket", root: "/my/subdir", wantRoot: "/my/subdir"},
		{name: "location path only", location: "s3://bucket.s3.eu-west-3.amazonaws.com/data", wantRoot: "/data"},
		{name: "location path and same root", location: "s3://bucket.s3.eu-west-3.amazonaws.com/data", root: "/data/", wantRoot: "/data"},
		{name: "location path and default root", location: "s3://bucket.s3.eu-west-3.amazonaws.com/data", root: "/", wantRoot: "/data"},
		{name: "location path and other root", location: "s3://bucket.s3.eu-west-3.amazonaws.com/data", root: "/other", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]string{
				"location":          tt.location,
				"access_key":        "access",
				"secret_access_key": "secret",
				"virtual_host":      "true",
				"endpoint":          "s3.eu-west-3.amazonaws.com",
			}
			if tt.root != "" {
				config["root"] = tt.root
			}

			imp, err := NewS3Importer(context.Background(), &integration.Options{}, "s3", config)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			require.Equal(t, tt.wantRoot, imp.Root())
			require.Equal(t, "s3.eu-west-3.amazonaws.com/bucket", imp.Origin())
		})
	}
}

func TestNewS3ImporterPathStyleRoot(t *testing.T) {
	const endpoint = "s3.eu-west-3.amazonaws.com"

	tests := []struct {
		name     string
		location string
		root     string
		wantRoot string
		wantErr  bool
	}{
		{name: "no root", location: "s3://" + endpoint + "/bucket/data", wantRoot: "/data"},
		{name: "root is the prefix", location: "s3://" + endpoint + "/bucket", root: "/plakar/demo", wantRoot: "/plakar/demo"},
		{name: "root includes the bucket", location: "s3://" + endpoint, root: "/bucket/data", wantRoot: "/data"},
		{name: "bucket in location host", location: "s3://bucket/plakar", root: "/plakar", wantRoot: "/plakar"},
		{name: "root that starts with the bucket", location: "s3://bucket/bucket/plakar", root: "/bucket/plakar", wantRoot: "/plakar"},
		{name: "location path and other root", location: "s3://" + endpoint + "/bucket/data", root: "/other", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]string{
				"location":          tt.location,
				"access_key":        "access",
				"secret_access_key": "secret",
				"virtual_host":      "false",
				"endpoint":          endpoint,
			}
			if tt.root != "" {
				config["root"] = tt.root
			}

			imp, err := NewS3Importer(context.Background(), &integration.Options{}, "s3", config)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			require.Equal(t, tt.wantRoot, imp.Root())
			require.Equal(t, endpoint+"/bucket", imp.Origin())
		})
	}
}

func TestNewS3ImporterPathStyleRootIncludesBucketWithoutEndpoint(t *testing.T) {
	imp, err := NewS3Importer(context.Background(), &integration.Options{}, "s3", map[string]string{
		"location":          "s3://s3.eu-west-3.amazonaws.com",
		"access_key":        "access",
		"secret_access_key": "secret",
		"virtual_host":      "false",
		"root":              "/bucket/my/subdir",
	})
	require.NoError(t, err)

	require.Equal(t, "/my/subdir", imp.Root())
	require.Equal(t, "s3.eu-west-3.amazonaws.com/bucket", imp.Origin())
}

// listingServer answers bucket location and ListObjectsV2 requests with keys.
func listingServer(t *testing.T, keys []string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if _, ok := r.URL.Query()["location"]; ok {
			_, _ = fmt.Fprint(w, `<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">us-east-1</LocationConstraint>`)
			return
		}
		_, _ = fmt.Fprint(w, `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>bucket</Name><IsTruncated>false</IsTruncated>`)
		prefix := r.URL.Query().Get("prefix")
		for _, k := range keys {
			if !strings.HasPrefix(k, prefix) {
				continue
			}
			_, _ = fmt.Fprintf(w, `<Contents><Key>%s</Key><Size>1</Size><LastModified>2026-01-01T00:00:00.000Z</LastModified></Contents>`, k)
		}
		_, _ = fmt.Fprint(w, `</ListBucketResult>`)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return u.Host
}

func TestImportExcludes(t *testing.T) {
	keys := []string{
		"keep.txt",
		"debug.log",
		"cache/a",
		"cache/sub/b",
		"data/cache/c",
		"data/keep",
		"tmp/x",
		"tmp/important",
		"logs/x.log",
		"logs/important.log",
	}
	var all []string
	for _, k := range keys {
		all = append(all, "/"+k)
	}

	tests := []struct {
		name     string
		keys     []string // defaults to keys
		root     string   // location path under the bucket
		excludes []string
		want     []string
	}{
		{name: "no excludes", want: all},
		{
			name:     "file glob",
			excludes: []string{"*.log"},
			want:     []string{"/keep.txt", "/cache/a", "/cache/sub/b", "/data/cache/c", "/data/keep", "/tmp/x", "/tmp/important"},
		},
		{
			name:     "directory at any depth",
			excludes: []string{"cache/"},
			want:     []string{"/keep.txt", "/debug.log", "/data/keep", "/tmp/x", "/tmp/important", "/logs/x.log", "/logs/important.log"},
		},
		{
			name:     "anchored directory",
			excludes: []string{"/cache"},
			want:     []string{"/keep.txt", "/debug.log", "/data/cache/c", "/data/keep", "/tmp/x", "/tmp/important", "/logs/x.log", "/logs/important.log"},
		},
		{
			name:     "negation re-includes a file",
			excludes: []string{"*.log", "!important.log"},
			want:     []string{"/keep.txt", "/cache/a", "/cache/sub/b", "/data/cache/c", "/data/keep", "/tmp/x", "/tmp/important", "/logs/important.log"},
		},
		{
			name:     "negation cannot re-include under an excluded directory",
			excludes: []string{"tmp/", "!tmp/important"},
			want:     []string{"/keep.txt", "/debug.log", "/cache/a", "/cache/sub/b", "/data/cache/c", "/data/keep", "/logs/x.log", "/logs/important.log"},
		},
		{
			name:     "directory deep in the key",
			keys:     []string{"a/b/cache/c/d", "a/b/keep"},
			excludes: []string{"cache/"},
			want:     []string{"/a/b/keep"},
		},
		{
			name:     "wildcard leaves the directory open to negation",
			keys:     []string{"logs/x", "logs/keep/y"},
			excludes: []string{"logs/*", "!logs/keep/"},
			want:     []string{"/logs/keep/y"},
		},
		{
			name:     "excluded directory stays closed to negation",
			keys:     []string{"logs/x", "logs/keep/y"},
			excludes: []string{"logs/", "!logs/keep/"},
		},
		{
			name:     "name without slash matches a file and a directory",
			keys:     []string{"cache", "build/cache/z", "cache2/x"},
			excludes: []string{"cache"},
			want:     []string{"/cache2/x"},
		},
		{
			name:     "name with slash matches only a directory",
			keys:     []string{"cache", "build/cache/z", "cache2/x"},
			excludes: []string{"cache/"},
			want:     []string{"/cache", "/cache2/x"},
		},
		{
			name:     "anchored pattern matches the bucket key, not the root",
			keys:     []string{"data/tmp/x", "data/keep"},
			root:     "/data",
			excludes: []string{"/tmp"},
			want:     []string{"/data/tmp/x", "/data/keep"},
		},
		{
			name:     "anchored pattern with the root prefix",
			keys:     []string{"data/tmp/x", "data/keep"},
			root:     "/data",
			excludes: []string{"/data/tmp"},
			want:     []string{"/data/keep"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.keys == nil {
				tt.keys = keys
			}
			imp, err := NewS3Importer(context.Background(), &integration.Options{Excludes: tt.excludes}, "s3", map[string]string{
				"location":          "s3://" + listingServer(t, tt.keys) + "/bucket" + tt.root,
				"access_key":        "access",
				"secret_access_key": "secret",
				"use_tls":           "false",
			})
			require.NoError(t, err)

			records := make(chan *integration.Record)
			done := make(chan error, 1)
			go func() {
				_, err := imp.Import(context.Background(), records, nil)
				done <- err
			}()

			var got []string
			for r := range records {
				got = append(got, r.Pathname)
			}
			require.NoError(t, <-done)
			require.Equal(t, tt.want, got)
		})
	}
}
