package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PlakarKorp/integration-sdk"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func newTestStore(t *testing.T, handler http.HandlerFunc) *Store {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	client, err := minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4("test", "test", ""),
		Secure:       false,
		Region:       "us-east-1",
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &Store{minioClient: client, bucket: "bucket"}
}

const listPage = `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
	<Name>bucket</Name>
	<Prefix>packfiles/</Prefix>
	<IsTruncated>%TRUNCATED%</IsTruncated>
	<NextContinuationToken>%TOKEN%</NextContinuationToken>
	<Contents>
		<Key>packfiles/ab/%MAC%</Key>
		<LastModified>2026-09-07T00:00:00.000Z</LastModified>
		<ETag>&quot;etag&quot;</ETag>
		<Size>1</Size>
	</Contents>
	<Contents>
		<Key>packfiles/ab/not-a-mac</Key>
		<LastModified>2026-09-07T00:00:00.000Z</LastModified>
		<ETag>&quot;etag&quot;</ETag>
		<Size>1</Size>
	</Contents>
</ListBucketResult>`

const listError = `<?xml version="1.0" encoding="UTF-8"?>
<Error>
	<Code>AccessDenied</Code>
	<Message>Access Denied.</Message>
	<BucketName>bucket</BucketName>
	<Resource>/bucket/</Resource>
	<RequestId>req</RequestId>
	<HostId>host</HostId>
</Error>`

func page(macHex string, token string) string {
	body := strings.ReplaceAll(listPage, "%MAC%", macHex)
	if token == "" {
		body = strings.ReplaceAll(body, "%TRUNCATED%", "false")
		return strings.ReplaceAll(body, "%TOKEN%", "")
	}
	body = strings.ReplaceAll(body, "%TRUNCATED%", "true")
	return strings.ReplaceAll(body, "%TOKEN%", token)
}

// collect drains a List iterator, stopping at the first error.
func collect(seq iter.Seq2[*integration.StorageResourceEntry, error]) ([]integration.MAC, error) {
	var macs []integration.MAC
	for e, err := range seq {
		if err != nil {
			return macs, err
		}
		macs = append(macs, e.MAC)
	}
	return macs, nil
}

func TestList(t *testing.T) {
	s := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if _, err := w.Write([]byte(page(strings.Repeat("ab", 32), ""))); err != nil {
			t.Fatal(err)
		}
	})

	macs, err := collect(s.List(context.Background(), integration.StorageResourcePackfile, 0))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var want integration.MAC
	for i := range want {
		want[i] = 0xab
	}
	if len(macs) != 1 || macs[0] != want {
		t.Fatalf("got %v, want [%v]", macs, want)
	}
}

func TestListErrorMidListing(t *testing.T) {
	s := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("continuation-token") != "" {
			w.WriteHeader(http.StatusForbidden)
			if _, err := w.Write([]byte(listError)); err != nil {
				t.Fatal(err)
			}
			return
		}
		if _, err := w.Write([]byte(page(strings.Repeat("ab", 32), "next"))); err != nil {
			t.Fatal(err)
		}
	})

	// List streams, so the first page reaches the caller before the second
	// fails; what matters is that the error is not swallowed.
	macs, err := collect(s.List(context.Background(), integration.StorageResourcePackfile, 0))
	if err == nil {
		t.Fatalf("List returned nil error with partial results %v", macs)
	}
	if minio.ToErrorResponse(err).Code != "AccessDenied" {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(macs) != 1 {
		t.Fatalf("got %d entries before the error, want the first page's 1", len(macs))
	}
}

// List yields entries as pages arrive: a caller that stops after the first
// entry must not cost a request per remaining page.
func TestListStopsAtFirstPage(t *testing.T) {
	var requests atomic.Int32
	s := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		token := ""
		if n < 3 {
			token = fmt.Sprintf("page%d", n)
		}
		w.Header().Set("Content-Type", "application/xml")
		if _, err := w.Write([]byte(page(strings.Repeat("ab", 32), token))); err != nil {
			t.Error(err)
		}
	})

	for _, err := range s.List(context.Background(), integration.StorageResourcePackfile, 0) {
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		break
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("listed %d pages, want 1", got)
	}
}

// Concurrent Gets must reuse connections once the first batch has dialed,
// rather than dropping all but a few and redialing on the next batch.
func TestGetReusesConnections(t *testing.T) {
	const inflight = 64
	const rounds = 10

	var mu sync.Mutex
	var arrived int
	barrier := make(chan struct{})

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// hold every request until the whole batch is in flight, so they
		// overlap and each needs its own connection.
		mu.Lock()
		arrived++
		b := barrier
		if arrived == inflight {
			close(b)
		}
		mu.Unlock()
		<-b
		w.Header().Set("Last-Modified", "Mon, 07 Sep 2026 00:00:00 GMT")
		w.Header().Set("ETag", `"etag"`)
		w.Header().Set("Content-Range", "bytes 0-3/4")
		w.WriteHeader(http.StatusPartialContent)
		if _, err := w.Write([]byte("data")); err != nil {
			t.Fatal(err)
		}
	}))
	var dials atomic.Int64
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			dials.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewStore(context.Background(), "s3", map[string]string{
		"location":          "s3://" + u.Host + "/bucket",
		"access_key":        "test",
		"secret_access_key": "test",
		"use_tls":           "false",
		"region":            "us-east-1",
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	for range rounds {
		mu.Lock()
		arrived = 0
		barrier = make(chan struct{})
		mu.Unlock()

		var wg sync.WaitGroup
		for range inflight {
			wg.Go(func() {
				rd, err := st.Get(context.Background(), integration.StorageResourcePackfile, 0, integration.MAC{}, &integration.Range{Offset: 0, Length: 4})
				if err != nil {
					t.Errorf("Get: %v", err)
					return
				}
				defer func() { _ = rd.Close() }()
				if _, err := io.ReadAll(rd); err != nil {
					t.Errorf("read: %v", err)
				}
			})
		}
		wg.Wait()
	}

	if n := dials.Load(); n > inflight {
		t.Fatalf("%d connections dialed for %d concurrent requests over %d rounds, want at most %d", n, inflight, rounds, inflight)
	}
}

func TestGetRetriesStalledRequest(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			// never answer: hold until the client gives up on us.
			<-r.Context().Done()
			return
		}
		w.Header().Set("Last-Modified", "Mon, 07 Sep 2026 00:00:00 GMT")
		w.Header().Set("ETag", `"etag"`)
		w.Header().Set("Content-Range", "bytes 0-3/4")
		w.WriteHeader(http.StatusPartialContent)
		if _, err := w.Write([]byte("data")); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewStore(context.Background(), "s3", map[string]string{
		"location":                "s3://" + u.Host + "/bucket",
		"access_key":              "test",
		"secret_access_key":       "test",
		"use_tls":                 "false",
		"region":                  "us-east-1",
		"response_header_timeout": "100ms",
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	rd, err := st.Get(context.Background(), integration.StorageResourcePackfile, 0, integration.MAC{}, &integration.Range{Offset: 0, Length: 4})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = rd.Close() }()

	data, err := io.ReadAll(rd)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "data" {
		t.Errorf("read %q, want %q", data, "data")
	}
	if n := requests.Load(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

// A server slower than response_header_timeout costs a retry, one that answers
// within it does not.
func TestGetFromSlowServer(t *testing.T) {
	const delay = 300 * time.Millisecond

	tests := []struct {
		name         string
		timeout      string
		wantRequests int64
	}{
		{name: "timeout shorter than the answer", timeout: "100ms", wantRequests: 2},
		{name: "timeout longer than the answer", timeout: "1m", wantRequests: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 {
					select {
					case <-time.After(delay):
					case <-r.Context().Done():
						return
					}
				}
				w.Header().Set("Last-Modified", "Mon, 07 Sep 2026 00:00:00 GMT")
				w.Header().Set("ETag", `"etag"`)
				w.Header().Set("Content-Range", "bytes 0-3/4")
				w.WriteHeader(http.StatusPartialContent)
				if _, err := w.Write([]byte("data")); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(srv.Close)

			u, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			st, err := NewStore(context.Background(), "s3", map[string]string{
				"location":                "s3://" + u.Host + "/bucket",
				"access_key":              "test",
				"secret_access_key":       "test",
				"use_tls":                 "false",
				"region":                  "us-east-1",
				"response_header_timeout": tt.timeout,
			})
			if err != nil {
				t.Fatalf("NewStore: %v", err)
			}

			rd, err := st.Get(context.Background(), integration.StorageResourcePackfile, 0, integration.MAC{}, &integration.Range{Offset: 0, Length: 4})
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			defer func() { _ = rd.Close() }()

			data, err := io.ReadAll(rd)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if string(data) != "data" {
				t.Errorf("read %q, want %q", data, "data")
			}
			if n := requests.Load(); n != tt.wantRequests {
				t.Errorf("%d requests, want %d", n, tt.wantRequests)
			}
		})
	}
}

func TestParseResponseHeaderTimeout(t *testing.T) {
	tests := []struct {
		name   string
		config map[string]string
		want   time.Duration
	}{
		{name: "unset", config: map[string]string{}, want: 5 * time.Second},
		{name: "empty", config: map[string]string{"response_header_timeout": ""}, want: 5 * time.Second},
		{name: "seconds", config: map[string]string{"response_header_timeout": "60s"}, want: time.Minute},
		{name: "minutes and seconds", config: map[string]string{"response_header_timeout": "1m30s"}, want: 90 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseResponseHeaderTimeout(tt.config)
			if err != nil {
				t.Fatalf("parseResponseHeaderTimeout: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNewStoreRejectsInvalidResponseHeaderTimeout(t *testing.T) {
	for _, value := range []string{"soon", "60", "0", "0s", "-5s"} {
		t.Run(value, func(t *testing.T) {
			_, err := NewStore(context.Background(), "s3", map[string]string{
				"location":                "s3://localhost/bucket",
				"response_header_timeout": value,
			})
			if err == nil {
				t.Fatal("NewStore: want an error, got none")
			}
			if !strings.Contains(err.Error(), "invalid response_header_timeout") {
				t.Fatalf("NewStore: unexpected error: %v", err)
			}
		})
	}
}

func TestOpenRejectsOversizedConfig(t *testing.T) {
	data := bytes.Repeat([]byte("a"), maxConfigSize+1)
	s := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/bucket/":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/bucket/CONFIG":
			if _, err := w.Write(data); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})

	if _, err := s.Open(context.Background()); err == nil {
		t.Fatal("want error for a CONFIG object over the size limit")
	}
}

const objectLockEnabledXML = `<?xml version="1.0" encoding="UTF-8"?>
<ObjectLockConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
	<ObjectLockEnabled>Enabled</ObjectLockEnabled>
</ObjectLockConfiguration>`

const objectLockNotFoundXML = `<?xml version="1.0" encoding="UTF-8"?>
<Error>
	<Code>ObjectLockConfigurationNotFoundError</Code>
	<Message>Object Lock configuration does not exist for this bucket</Message>
	<BucketName>bucket</BucketName>
	<Resource>/bucket</Resource>
	<RequestId>req</RequestId>
	<HostId>host</HostId>
</Error>`

const configVersionsEmptyXML = `<?xml version="1.0" encoding="UTF-8"?>
<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
	<Name>bucket</Name>
	<Prefix>CONFIG</Prefix>
	<MaxKeys>1</MaxKeys>
	<IsTruncated>false</IsTruncated>
</ListVersionsResult>`

const configVersionsDeleteMarkerXML = `<?xml version="1.0" encoding="UTF-8"?>
<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
	<Name>bucket</Name>
	<Prefix>CONFIG</Prefix>
	<MaxKeys>1</MaxKeys>
	<IsTruncated>false</IsTruncated>
	<DeleteMarker>
		<Key>CONFIG</Key>
		<VersionId>v1</VersionId>
		<IsLatest>true</IsLatest>
		<LastModified>2026-09-07T00:00:00.000Z</LastModified>
	</DeleteMarker>
</ListVersionsResult>`

// handleBucketExistsAndMissingConfig answers the two calls every Create
// makes before the object-lock check: bucket exists, CONFIG does not.
func handleBucketExistsAndMissingConfig(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case r.Method == http.MethodHead && r.URL.Path == "/bucket/":
		w.WriteHeader(http.StatusOK)
		return true
	case r.Method == http.MethodHead:
		w.WriteHeader(http.StatusNotFound)
		return true
	}
	return false
}

func TestCreateObjectLockHistoryCheck(t *testing.T) {
	tests := []struct {
		name        string
		lockEnabled bool
		versionsXML string
		wantErr     string
	}{
		{name: "lock not configured skips the version check", lockEnabled: false},
		{name: "lock enabled, no CONFIG history allows creation", lockEnabled: true, versionsXML: configVersionsEmptyXML},
		{name: "lock enabled, CONFIG delete marker refuses creation", lockEnabled: true, versionsXML: configVersionsDeleteMarkerXML, wantErr: "object lock is enabled and still holds CONFIG's version history"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var listCalled bool
			s := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
				if handleBucketExistsAndMissingConfig(w, r) {
					return
				}
				w.Header().Set("Content-Type", "application/xml")
				switch {
				case r.URL.Query().Has("object-lock") && tt.lockEnabled:
					if _, err := w.Write([]byte(objectLockEnabledXML)); err != nil {
						t.Fatal(err)
					}
				case r.URL.Query().Has("object-lock"):
					w.WriteHeader(http.StatusNotFound)
					if _, err := w.Write([]byte(objectLockNotFoundXML)); err != nil {
						t.Fatal(err)
					}
				case r.URL.Query().Has("versions"):
					listCalled = true
					if _, err := w.Write([]byte(tt.versionsXML)); err != nil {
						t.Fatal(err)
					}
				case r.Method == http.MethodPut:
					w.WriteHeader(http.StatusOK)
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
				}
			})

			err := s.Create(context.Background(), []byte("config"))
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Create() error = %v, want nil", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("Create() error = %v, want %q", err, tt.wantErr)
			}
			if !tt.lockEnabled && listCalled {
				t.Fatalf("Create() listed CONFIG versions despite object lock not being configured")
			}
		})
	}
}

func TestCreateObjectLockUnsupported(t *testing.T) {
	s := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if handleBucketExistsAndMissingConfig(w, r) {
			return
		}
		switch {
		case r.URL.Query().Has("object-lock"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotImplemented)
			if _, err := w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<Error>
	<Code>NotImplemented</Code>
	<Message>Unimplemented action: GetObjectLockConfiguration</Message>
</Error>`)); err != nil {
				t.Fatal(err)
			}
		case r.Method == http.MethodPut:
			w.WriteHeader(http.StatusOK)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
		}
	})

	if err := s.Create(context.Background(), []byte("config")); err != nil {
		t.Fatalf("Create() error = %v, want nil", err)
	}
}

func TestNewStoreVirtualHostPrefix(t *testing.T) {
	tests := []struct {
		name       string
		location   string
		root       string
		wantPrefix string
		wantErr    bool
	}{
		{name: "no root", location: "s3://bucket.s3.fr-par.scw.cloud", wantPrefix: "/"},
		{name: "default root", location: "s3://bucket.s3.fr-par.scw.cloud", root: "/", wantPrefix: "/"},
		{name: "root is the prefix", location: "s3://bucket.s3.fr-par.scw.cloud", root: "/data/plakar", wantPrefix: "/data/plakar/"},
		{name: "bare bucket host with root", location: "s3://bucket", root: "/data", wantPrefix: "/data/"},
		{name: "root that repeats the bucket is kept", location: "s3://bucket.s3.fr-par.scw.cloud", root: "/bucket/data", wantPrefix: "/bucket/data/"},
		{name: "location path only", location: "s3://bucket.s3.fr-par.scw.cloud/data", wantPrefix: "/data/"},
		{name: "location path and same root", location: "s3://bucket.s3.fr-par.scw.cloud/data", root: "/data/", wantPrefix: "/data/"},
		{name: "location path and other root", location: "s3://bucket.s3.fr-par.scw.cloud/data", root: "/other", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]string{
				"location":          tt.location,
				"access_key":        "access",
				"secret_access_key": "secret",
				"virtual_host":      "true",
				"endpoint":          "https://s3.fr-par.scw.cloud",
			}
			if tt.root != "" {
				config["root"] = tt.root
			}

			st, err := NewStore(context.Background(), "s3", config)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got prefix %q", st.(*Store).prefixDir)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewStore: %v", err)
			}

			s := st.(*Store)
			if s.bucket != "bucket" {
				t.Errorf("bucket = %q, want %q", s.bucket, "bucket")
			}
			if s.host != "s3.fr-par.scw.cloud" {
				t.Errorf("host = %q, want %q", s.host, "s3.fr-par.scw.cloud")
			}
			if s.prefixDir != tt.wantPrefix {
				t.Errorf("prefixDir = %q, want %q", s.prefixDir, tt.wantPrefix)
			}
		})
	}
}

// newCreateServer answers the requests of a Create on bucket "bucket".
func newCreateServer(t *testing.T) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handleBucketExistsAndMissingConfig(w, r) {
			return
		}
		switch {
		case r.URL.Query().Has("object-lock"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			if _, err := w.Write([]byte(objectLockNotFoundXML)); err != nil {
				t.Error(err)
			}
		case r.Method == http.MethodPut && r.URL.Path == "/bucket/CONFIG":
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func newPortTestStore(location, port, virtualHost, endpoint string) (integration.Store, error) {
	config := map[string]string{
		"location":          location,
		"access_key":        "test",
		"secret_access_key": "test",
		"use_tls":           "false",
		"region":            "us-east-1",
		"virtual_host":      virtualHost,
	}
	if port != "" {
		config["port"] = port
	}
	if endpoint != "" {
		config["endpoint"] = endpoint
	}
	return NewStore(context.Background(), "s3", config)
}

// The port field is the port of the host dialed, never part of the bucket.
func TestCreateWithPortField(t *testing.T) {
	u := newCreateServer(t)

	tests := []struct {
		name        string
		location    string
		virtualHost string
		endpoint    string
	}{
		{name: "virtual host", location: "s3://bucket", virtualHost: "true", endpoint: u.Hostname()},
		{name: "path style, bucket host", location: "s3://bucket", virtualHost: "false", endpoint: u.Hostname()},
		{name: "path style, no endpoint", location: "s3://" + u.Hostname() + "/bucket", virtualHost: "false"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st, err := newPortTestStore(tt.location, u.Port(), tt.virtualHost, tt.endpoint)
			if err != nil {
				t.Fatalf("NewStore: %v", err)
			}
			if err := st.Create(context.Background(), []byte("config")); err != nil {
				t.Fatalf("Create: %v", err)
			}
		})
	}
}

// A location may only repeat the endpoint's port.
func TestCreateWithLocationPort(t *testing.T) {
	u := newCreateServer(t)

	tests := []struct {
		name        string
		location    string
		virtualHost string
		endpoint    string
		wantErr     bool
	}{
		{name: "virtual host, bucket host and port", location: "s3://bucket:" + u.Port(), virtualHost: "true", endpoint: u.Hostname(), wantErr: true},
		{name: "path style, bucket host and port", location: "s3://bucket:" + u.Port(), virtualHost: "false", endpoint: u.Hostname(), wantErr: true},
		{name: "path style, endpoint host and its port", location: "s3://" + u.Host + "/bucket", virtualHost: "false", endpoint: u.Host},
		{name: "path style, no endpoint", location: "s3://" + u.Host + "/bucket", virtualHost: "false"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st, err := newPortTestStore(tt.location, "", tt.virtualHost, tt.endpoint)
			if tt.wantErr {
				if err == nil {
					t.Fatal("NewStore: want an error, got none")
				}
				return
			}
			if err != nil {
				t.Fatalf("NewStore: %v", err)
			}
			if err := st.Create(context.Background(), []byte("config")); err != nil {
				t.Fatalf("Create: %v", err)
			}
		})
	}
}

func TestNewStorePathStyleRootIncludesBucket(t *testing.T) {
	st, err := NewStore(context.Background(), "s3", map[string]string{
		"location":          "s3://s3.fr-par.scw.cloud",
		"access_key":        "access",
		"secret_access_key": "secret",
		"root":              "/bucket/data",
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	s := st.(*Store)
	if s.bucket != "bucket" || s.prefixDir != "/data/" {
		t.Errorf("bucket, prefixDir = %q, %q, want %q, %q", s.bucket, s.prefixDir, "bucket", "/data/")
	}
}

// The control plane puts the bucket in the location host and repeats root in
// the location path, as s3://<bucket><root>.
func TestNewStorePathStyleControlPlaneLocation(t *testing.T) {
	tests := []struct {
		name       string
		location   string
		root       string
		wantBucket string
		wantPrefix string
	}{
		{name: "root is the prefix", location: "s3://fca-backup-fr/plakar-repro-restore", root: "/plakar-repro-restore", wantBucket: "fca-backup-fr", wantPrefix: "/plakar-repro-restore/"},
		{name: "root that starts with the bucket", location: "s3://backups-poc/backups-poc/plakar", root: "/backups-poc/plakar", wantBucket: "backups-poc", wantPrefix: "/plakar/"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st, err := NewStore(context.Background(), "s3", map[string]string{
				"location":          tt.location,
				"access_key":        "access",
				"secret_access_key": "secret",
				"endpoint":          "s3.fr-par.scw.cloud",
				"virtual_host":      "false",
				"root":              tt.root,
			})
			if err != nil {
				t.Fatalf("NewStore: %v", err)
			}

			s := st.(*Store)
			if s.bucket != tt.wantBucket || s.prefixDir != tt.wantPrefix {
				t.Errorf("bucket, prefixDir = %q, %q, want %q, %q", s.bucket, s.prefixDir, tt.wantBucket, tt.wantPrefix)
			}
		})
	}
}

func TestDeleteUnsupportedResource(t *testing.T) {
	var requests atomic.Int32
	s := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	})

	err := s.Delete(context.Background(), integration.StorageResourceECCPackfile, 0, integration.MAC{})
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("got %v, want %v", err, errors.ErrUnsupported)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("sent %d requests, want none", n)
	}
}
