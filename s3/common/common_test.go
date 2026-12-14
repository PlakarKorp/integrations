package common

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSplitPathStyle(t *testing.T) {
	tests := []struct {
		name         string
		locationPath string
		root         string
		wantBucket   string
		wantPrefix   string
		wantErr      bool
	}{
		{name: "bucket only", locationPath: "/bucket", wantBucket: "bucket"},
		{name: "bucket and prefix", locationPath: "/bucket/data/plakar", wantBucket: "bucket", wantPrefix: "data/plakar"},
		{name: "default root keeps the location", locationPath: "/bucket/data", root: "/", wantBucket: "bucket", wantPrefix: "data"},
		{name: "root is the prefix", locationPath: "/bucket", root: "/data/plakar", wantBucket: "bucket", wantPrefix: "data/plakar"},
		{name: "location and root carry the same prefix", locationPath: "/bucket/data", root: "/data/", wantBucket: "bucket", wantPrefix: "data/"},
		{name: "root that starts with the bucket", locationPath: "/bucket", root: "/bucket/data", wantBucket: "bucket", wantPrefix: "data"},
		{name: "root that repeats the bucket after it", locationPath: "/bucket/bucket/data", root: "/bucket/data", wantBucket: "bucket", wantPrefix: "data"},
		{name: "no bucket in the location", locationPath: "", root: "/bucket/data", wantBucket: "bucket", wantPrefix: "data"},
		{name: "location prefix and other root", locationPath: "/bucket/data", root: "/other", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bucket, prefix, err := SplitPathStyle(tt.locationPath, tt.root)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got bucket %q prefix %q", bucket, prefix)
				}
				return
			}
			if err != nil {
				t.Fatalf("SplitPathStyle: %v", err)
			}
			if bucket != tt.wantBucket || prefix != tt.wantPrefix {
				t.Errorf("bucket, prefix = %q, %q, want %q, %q", bucket, prefix, tt.wantBucket, tt.wantPrefix)
			}
		})
	}
}

func TestSplitVirtualHost(t *testing.T) {
	tests := []struct {
		name         string
		locationHost string
		endpoint     string
		wantBucket   string
		wantHost     string
		wantErr      bool
	}{
		{name: "bucket under the endpoint", locationHost: "mybucket.s3.eu-west-3.amazonaws.com", endpoint: "s3.eu-west-3.amazonaws.com", wantBucket: "mybucket", wantHost: "s3.eu-west-3.amazonaws.com"},
		{name: "bare bucket", locationHost: "mybucket", endpoint: "s3.eu-west-3.amazonaws.com", wantBucket: "mybucket", wantHost: "s3.eu-west-3.amazonaws.com"},
		{name: "endpoint with scheme and trailing slash", locationHost: "mybucket.s3.eu-west-3.amazonaws.com", endpoint: "https://s3.eu-west-3.amazonaws.com/", wantBucket: "mybucket", wantHost: "s3.eu-west-3.amazonaws.com"},
		{name: "fully qualified hostname", locationHost: "mybucket.s3.eu-west-3.amazonaws.com.", endpoint: "s3.eu-west-3.amazonaws.com", wantBucket: "mybucket", wantHost: "s3.eu-west-3.amazonaws.com"},
		{name: "bare bucket with a port", locationHost: "mybucket:443", endpoint: "s3.gra.io.cloud.ovh.net", wantErr: true},
		{name: "bucket under the endpoint with its port", locationHost: "mybucket.minio.local:9000", endpoint: "minio.local:9000", wantBucket: "mybucket", wantHost: "minio.local:9000"},
		{name: "bucket under the endpoint with another port", locationHost: "mybucket.minio.local:443", endpoint: "minio.local:9000", wantErr: true},
		{name: "empty endpoint", locationHost: "mybucket.s3.eu-west-3.amazonaws.com", endpoint: "", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bucket, host, err := SplitVirtualHost(tt.locationHost, tt.endpoint)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantBucket, bucket)
			require.Equal(t, tt.wantHost, host)
		})
	}
}

func TestPathStyleHost(t *testing.T) {
	tests := []struct {
		name         string
		locationHost string
		locationPath string
		endpoint     string
		wantHost     string
		wantPath     string
		wantErr      bool
	}{
		{name: "no endpoint", locationHost: "s3.gra.io.cloud.ovh.net", locationPath: "/mybucket", wantHost: "s3.gra.io.cloud.ovh.net", wantPath: "/mybucket"},
		{name: "endpoint host", locationHost: "s3.gra.io.cloud.ovh.net", locationPath: "/mybucket", endpoint: "s3.gra.io.cloud.ovh.net", wantHost: "s3.gra.io.cloud.ovh.net", wantPath: "/mybucket"},
		{name: "bucket host", locationHost: "mybucket", locationPath: "/data", endpoint: "s3.gra.io.cloud.ovh.net", wantHost: "s3.gra.io.cloud.ovh.net", wantPath: "mybucket/data"},
		{name: "no endpoint, port", locationHost: "minio.local:9000", locationPath: "/mybucket", wantHost: "minio.local:9000", wantPath: "/mybucket"},
		{name: "endpoint host and port", locationHost: "minio.local:9000", locationPath: "/mybucket", endpoint: "minio.local:9000", wantHost: "minio.local:9000", wantPath: "/mybucket"},
		{name: "endpoint host, endpoint with a port", locationHost: "minio.local", locationPath: "/mybucket", endpoint: "minio.local:9000", wantHost: "minio.local:9000", wantPath: "/mybucket"},
		{name: "endpoint host, another port", locationHost: "minio.local:443", locationPath: "/mybucket", endpoint: "minio.local:9000", wantErr: true},
		{name: "bucket host with a port", locationHost: "mybucket:443", locationPath: "/data", endpoint: "s3.gra.io.cloud.ovh.net", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, locationPath, err := PathStyleHost(tt.locationHost, tt.locationPath, tt.endpoint)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantHost, host)
			require.Equal(t, tt.wantPath, locationPath)
		})
	}
}

func TestWithPort(t *testing.T) {
	tests := []struct {
		name string
		host string
		port string
		want string
	}{
		{name: "no port", host: "s3.gra.io.cloud.ovh.net", want: "s3.gra.io.cloud.ovh.net"},
		{name: "port", host: "s3.gra.io.cloud.ovh.net", port: "443", want: "s3.gra.io.cloud.ovh.net:443"},
		{name: "host names its own", host: "minio.local:9000", port: "443", want: "minio.local:9000"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, WithPort(tt.host, tt.port))
		})
	}
}

func TestVirtualHostPrefix(t *testing.T) {
	tests := []struct {
		name         string
		locationPath string
		root         string
		wantPrefix   string
		wantErr      bool
	}{
		{name: "neither", wantPrefix: ""},
		{name: "default root", root: "/", wantPrefix: ""},
		{name: "location path only", locationPath: "/data", wantPrefix: "data"},
		{name: "root only", root: "/my/subdir/", wantPrefix: "my/subdir"},
		{name: "location path and default root", locationPath: "/data", root: "/", wantPrefix: "data"},
		{name: "location path and same root", locationPath: "/data", root: "/data/", wantPrefix: "data"},
		{name: "location path and other root", locationPath: "/data", root: "/other", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prefix, err := VirtualHostPrefix(tt.locationPath, tt.root)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantPrefix, prefix)
		})
	}
}
