// Package transfer moves disk contents in and out of an XCP-ng pool.
package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Endpoint is the part of *xapi.Client the HTTP transfer uses.
type Endpoint interface {
	TransferURL(path string, query url.Values) (*url.URL, error)
	Transport() http.RoundTripper
}

// HTTP transfers disks through the XAPI HTTP handlers.
type HTTP struct {
	ep     Endpoint
	client *http.Client
}

func NewHTTP(ep Endpoint) *HTTP {
	// No Timeout: it covers reading the body too, and would cut off any
	// disk that takes longer to download. The request context bounds it.
	return &HTTP{ep: ep, client: &http.Client{Transport: ep.Transport()}}
}

// ErrSizeMismatch is returned when an export is not the size of the disk.
var ErrSizeMismatch = errors.New("export size does not match the disk size")

// ExportRawVDI streams the raw contents of the VDI. The reader returns
// ErrSizeMismatch unless it delivers exactly size bytes, so an export cut
// short is not taken for a whole disk.
func (h *HTTP) ExportRawVDI(ctx context.Context, vdiUUID string, size int64) (io.ReadCloser, error) {
	body, err := h.get(ctx, "export_raw_vdi", url.Values{"vdi": {vdiUUID}, "format": {"raw"}})
	if err != nil {
		return nil, fmt.Errorf("export vdi %s: %w", vdiUUID, err)
	}
	return &sizedReader{body: body, remaining: size}, nil
}

// ExportMetadata streams a metadata-only XVA of the VM: a tar holding
// ova.xml with the records of the VM and its VBDs, VIFs and VDIs, without
// disk contents. Snapshots of the VM are left out.
func (h *HTTP) ExportMetadata(ctx context.Context, vmUUID string) (io.ReadCloser, error) {
	body, err := h.get(ctx, "export_metadata", url.Values{"uuid": {vmUUID}, "export_snapshots": {"false"}})
	if err != nil {
		return nil, fmt.Errorf("export metadata of vm %s: %w", vmUUID, err)
	}
	return body, nil
}

// get sends a GET to the transfer handler and returns the body of a 200.
func (h *HTTP) get(ctx context.Context, path string, query url.Values) (io.ReadCloser, error) {
	u, err := h.ep.TransferURL(path, query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, redact(err)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, redact(err)
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return resp.Body, nil
}

// redact drops the URL, which carries the session ref, from a request
// error.
func redact(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr.Err
	}
	return err
}

type sizedReader struct {
	body      io.ReadCloser
	remaining int64
}

func (r *sizedReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	r.remaining -= int64(n)
	switch {
	case r.remaining < 0:
		return n, ErrSizeMismatch
	case errors.Is(err, io.EOF) && r.remaining > 0:
		return n, fmt.Errorf("%w: %d bytes short", ErrSizeMismatch, r.remaining)
	case err != nil && !errors.Is(err, io.EOF):
		return n, redact(err)
	}
	return n, err
}

func (r *sizedReader) Close() error {
	return r.body.Close()
}
