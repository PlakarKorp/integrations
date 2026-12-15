package webdav

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/emersion/go-webdav"
)

type WebDAV struct {
	client   *webdav.Client
	location *url.URL
}

// CustomUserAgentTransport override HTTP client to change User-Agent
type CustomUserAgentTransport struct {
	Transport http.RoundTripper
}

func (c *CustomUserAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", "PlakarBackup/1.0")
	return c.Transport.RoundTrip(req)
}

func init() {
	_ = integration.RegisterImporter("dav", 0, NewImporter)
	_ = integration.RegisterImporter("davs", 0, NewImporter)

	_ = integration.RegisterExporter("dav", 0, NewExporter)
	_ = integration.RegisterExporter("davs", 0, NewExporter)
}

// noRedirect makes the HTTP client hand 3xx answers back instead of
// following them.  net/http would otherwise forward the Authorization
// header to a same-host http:// target (a TLS downgrade) and turn a PUT
// or MKCOL into a bodyless GET on 301/302/303, so a redirected restore
// would report success without writing anything.  go-webdav turns the
// 3xx into an error, which is what we want.
func noRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func New(ctx context.Context, opts *integration.Options, name string, params map[string]string, baseClient webdav.HTTPClient) (*WebDAV, error) {

	customTransport := &CustomUserAgentTransport{Transport: http.DefaultTransport}

	if baseClient == nil {
		baseClient = &http.Client{
			Transport:     customTransport,
			CheckRedirect: noRedirect,
		}
	}

	httpc := baseClient
	if u, ok := params["username"]; ok {
		httpc = webdav.HTTPClientWithBasicAuth(httpc, u, params["password"])
	}

	loc, err := url.Parse(params["location"])
	if err != nil {
		return nil, fmt.Errorf("failed to parse location: %w", err)
	}

	if loc.Path == "" {
		loc.Path = "/"
	}

	switch name {
	case "dav":
		if insecure, _ := strconv.ParseBool(params["insecure"]); !insecure {
			return nil, errors.New("to use dav:// insecure needs to be set as well, use davs:// for an encrypted tunnel")
		}
		loc.Scheme = "http"

	case "davs":
		if insecure, _ := strconv.ParseBool(params["insecure"]); insecure {
			return nil, errors.New("cannot use davs:// with insecure=true")
		}
		loc.Scheme = "https"

	default:
		return nil, fmt.Errorf("unsupported type %q", name)
	}

	client, err := webdav.NewClient(httpc, loc.String())
	if err != nil {
		return nil, fmt.Errorf("failed to create a webdav client: %w", err)
	}

	return &WebDAV{
		client:   client,
		location: loc,
	}, nil
}

func NewImporter(ctx context.Context, opts *integration.Options, name string, params map[string]string) (integration.Importer, error) {
	return New(ctx, opts, name, params, nil)
}

func NewExporter(ctx context.Context, opts *integration.Options, name string, params map[string]string) (integration.Exporter, error) {
	return New(ctx, opts, name, params, nil)
}

func (w *WebDAV) Type() string          { return "webdav" }
func (w *WebDAV) Origin() string        { return w.location.Host }
func (w *WebDAV) Root() string          { return path.Clean(w.location.Path) }
func (w *WebDAV) Flags() location.Flags { return 0 }

// collection returns p in the form servers expect for a collection, with a
// trailing slash.  Apache mod_dav answers a PROPFIND or MKCOL on a
// collection named without it with a 301 to the slashed form, which we
// refuse to follow (see noRedirect).
func collection(p string) string {
	if strings.HasSuffix(p, "/") {
		return p
	}
	return p + "/"
}

// stat looks p up as given and, should that fail and p not carry a trailing
// slash, once more as a collection.  The location given to the connector may
// be either a collection or a single file, and only the server knows which.
func (w *WebDAV) stat(ctx context.Context, p string) (*webdav.FileInfo, error) {
	fi, err := w.client.Stat(ctx, p)
	if err != nil && !strings.HasSuffix(p, "/") {
		if cfi, cerr := w.client.Stat(ctx, collection(p)); cerr == nil {
			return cfi, nil
		}
	}
	return fi, err
}

func (w *WebDAV) Ping(ctx context.Context) error {
	_, err := w.stat(ctx, w.location.Path)
	return err
}

func (w *WebDAV) Import(ctx context.Context, records chan<- *integration.Record, results <-chan *integration.Result) (map[string]string, error) {
	defer close(records)

	return nil, w.walk(ctx, func(p string, sb *webdav.FileInfo, err error) error {
		if err != nil {
			err = fmt.Errorf("failed to walk %s: %w", p, err)
			if p == w.Root() && !errors.Is(err, errNotMember) {
				return err
			}
			records <- integration.NewError(p, err)
			return nil
		}

		finfo := integration.FileInfo{
			Lname:    path.Base(p),
			Lsize:    sb.Size,
			Lmode:    0644,
			LmodTime: sb.ModTime,
		}

		if sb.IsDir {
			finfo.Lmode = fs.ModeDir | 0755
			finfo.Lsize = 0
		}

		records <- integration.NewRecord(p, "", finfo, nil, func() (io.ReadCloser, error) {
			return w.client.Open(ctx, p)
		})

		return nil
	})
}

// contained joins a record pathname onto root and refuses anything that would
// land outside of it.
//
// path.Join cleans as it goes, so a record pathname of "/../../etc/x" would
// otherwise resolve above the collection we were pointed at and be written
// there.  WebDAV paths are always slash-separated.
func contained(root, pathname string) (string, error) {
	joined := path.Join(root, pathname)
	cleanRoot := path.Clean(root)

	if joined != cleanRoot && !strings.HasPrefix(joined, strings.TrimSuffix(cleanRoot, "/")+"/") {
		return "", fmt.Errorf("path %q escapes the restore root %q", pathname, cleanRoot)
	}
	return joined, nil
}

// mkdir creates dest as a collection, accepting one that already exists:
// restores routinely land in a collection that is already there, starting
// with the restore root itself, and MKCOL on an existing one is a 405.
func (w *WebDAV) mkdir(ctx context.Context, dest string) error {
	if fi, err := w.client.Stat(ctx, collection(dest)); err == nil {
		if !fi.IsDir {
			return fmt.Errorf("%s exists and is not a collection", dest)
		}
		return nil
	}

	if err := w.client.Mkdir(ctx, collection(dest)); err != nil {
		return fmt.Errorf("cannot mkdir %s: %w", dest, err)
	}
	return nil
}

func (w *WebDAV) Export(ctx context.Context, _ map[string]string, records <-chan *integration.Record, results chan<- *integration.Result) error {
	defer close(results)

	for record := range records {
		if record.Err != nil || record.IsXattr {
			results <- record.Ok()
			continue
		}

		dest, err := contained(w.Root(), record.Pathname)
		if err != nil {
			results <- record.Error(err)
			continue
		}

		if record.FileInfo.IsDir() {
			results <- record.Error(w.mkdir(ctx, dest))
			continue
		}

		if !record.FileInfo.Mode().IsRegular() {
			results <- record.Ok()
			continue
		}

		fp, err := w.client.Create(ctx, dest)
		if err != nil {
			err = fmt.Errorf("cannot create %s: %w", dest, err)
			results <- record.Error(err)
			continue
		}

		if record.Reader != nil {
			if _, err := io.Copy(fp, record.Reader); err != nil {
				_ = fp.Close()
				err = fmt.Errorf("write failed: %w", err)
				results <- record.Error(err)
				continue
			}
		}

		if err := fp.Close(); err != nil {
			err = fmt.Errorf("close failed: %w", err)
			results <- record.Error(err)
			continue
		}

		results <- record.Ok()
	}

	return nil
}

func (w *WebDAV) Close(ctx context.Context) error {
	return nil
}
