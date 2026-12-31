package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

// A task is normally finished by the time its transfer is.
const (
	taskPollInterval = 500 * time.Millisecond
	taskTimeout      = time.Minute
	// abortTimeout is how long XAPI gets to notice an upload was cut short.
	abortTimeout = 10 * time.Second
)

// ImportRawVDI writes the size bytes of r to the VDI, from its start. The VDI
// must be new: blocks of zeros are left out where the SR allows it. It
// fails with ErrSizeMismatch if r holds more or less, or more than the VDI
// can take. After an error the contents of the VDI are undefined. r is not
// read any more once ImportRawVDI has returned.
func (h *HTTP) ImportRawVDI(ctx context.Context, vdi xenapi.VDIRef, size int64, r io.Reader) error {
	record, err := h.api.VDI.GetRecord(ctx, vdi)
	if err != nil {
		return fmt.Errorf("get vdi: %w", err)
	}
	if err := h.importRawVDI(ctx, record, size, r); err != nil {
		return fmt.Errorf("import vdi %s: %w", record.UUID, err)
	}
	return nil
}

func (h *HTTP) importRawVDI(ctx context.Context, vdi xenapi.VDIRecord, size int64, r io.Reader) (err error) {
	if size <= 0 || size > int64(vdi.VirtualSize) {
		return fmt.Errorf("%w: %d bytes for a disk of %d", ErrSizeMismatch, size, vdi.VirtualSize)
	}
	host, err := h.hostOf(ctx, vdi.SR)
	if err != nil {
		return err
	}
	sr, err := h.api.SR.GetRecord(ctx, vdi.SR)
	if err != nil {
		return fmt.Errorf("get sr: %w", err)
	}
	task, err := h.api.Task.Create(ctx, "import_raw_vdi")
	if err != nil {
		return err
	}
	// Tasks we create are ours to remove, however the import went.
	defer func() {
		ctx := context.WithoutCancel(ctx)
		var refused *httpError
		if err != nil && !errors.As(err, &refused) {
			// XAPI may still be on it: it would ignore the destroy, and
			// refuse to destroy the disk.
			ctx, cancel := context.WithTimeout(ctx, abortTimeout)
			_ = h.waitTask(ctx, task)
			cancel()
		}
		_ = h.api.Task.Destroy(ctx, task)
	}()

	body := &uploadBody{r: r, remaining: size}
	query := url.Values{"vdi": {vdi.UUID}, "format": {"raw"}, "task_id": {string(task)}}
	var putErr error
	if zeroedSRs[sr.Type] && size%sectorSize == 0 {
		query.Set("chunked", "true")
		putErr = h.put(ctx, host, "import_raw_vdi", query, -1, newSparseReader(body))
	} else {
		putErr = h.put(ctx, host, "import_raw_vdi", query, size, body)
	}
	readErr := body.stop()

	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case readErr != nil:
		// The upload failed because of it, so XAPI's reason says less.
		return readErr
	case putErr != nil:
		if record, err := h.api.Task.GetRecord(ctx, task); err == nil && record.Finished() {
			return errors.Join(putErr, record.Err())
		}
		return putErr
	}
	// XAPI answers 200 before it reads the body: only the task tells
	// whether the disk was written.
	if err := h.waitTask(ctx, task); err != nil {
		return err
	}
	return body.expectEnd()
}

// hostOf returns the address of a host that can use the SR, or "" for the
// pool master. Sent elsewhere, an upload is answered with a redirect, which
// cannot be followed once part of the body is gone.
func (h *HTTP) hostOf(ctx context.Context, sr xenapi.SRRef) (string, error) {
	pool, err := h.api.Pool.Get(ctx)
	if err != nil {
		return "", fmt.Errorf("get pool: %w", err)
	}
	pbds, err := h.api.SR.PBDs(ctx, sr)
	if err != nil {
		return "", fmt.Errorf("get pbds: %w", err)
	}
	var host xenapi.HostRef
	for _, ref := range pbds {
		pbd, err := h.api.PBD.GetRecord(ctx, ref)
		if err != nil {
			return "", fmt.Errorf("get pbd: %w", err)
		}
		if !pbd.CurrentlyAttached {
			continue
		}
		if pbd.Host == pool.Master {
			// Its configured URL is known to work, its address may not.
			return "", nil
		}
		host = pbd.Host
	}
	if host.IsNull() {
		return "", errors.New("no host can use the disk's SR")
	}
	record, err := h.api.Host.GetRecord(ctx, host)
	if err != nil {
		return "", fmt.Errorf("get host: %w", err)
	}
	return record.Address, nil
}

// put sends body to the transfer handler on host, "" being the pool master,
// and returns once the host has closed the connection after a 200. A size of
// -1 sends no length: the body must tell its own end.
func (h *HTTP) put(ctx context.Context, host, path string, query url.Values, size int64, body io.Reader) error {
	var u *url.URL
	var err error
	if host == "" {
		u, err = h.ep.TransferURL(path, query)
	} else {
		u, err = h.ep.HostTransferURL(host, path, query)
	}
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), body)
	if err != nil {
		return redact(err)
	}
	// XAPI refuses a chunked transfer encoding, Go's default without a length.
	req.ContentLength = size
	if size < 0 {
		req.TransferEncoding = []string{"identity"}
	}
	resp, err := h.upload.Do(req)
	if err != nil {
		return redact(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return statusError(resp)
	}
	// The body is still being sent. Closing the response now would cut it
	// short.
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return redact(err)
	}
	return nil
}

// waitTask returns the outcome of the task once it is finished.
func (h *HTTP) waitTask(ctx context.Context, task xenapi.TaskRef) error {
	ctx, cancel := context.WithTimeout(ctx, taskTimeout)
	defer cancel()
	for {
		record, err := h.api.Task.GetRecord(ctx, task)
		if err != nil {
			return fmt.Errorf("get task: %w", err)
		}
		if record.Finished() {
			return record.Err()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for task: %w", ctx.Err())
		case <-time.After(taskPollInterval):
		}
	}
}

// uploadBody hands the first remaining bytes of r to the HTTP transport,
// which may go on reading a request body after the request has returned.
type uploadBody struct {
	mu        sync.Mutex
	r         io.Reader
	remaining int64
	err       error // why r could not be read to the end
	stopped   bool
}

func (b *uploadBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.err != nil:
		return 0, b.err
	case b.stopped:
		return 0, errors.New("upload is over")
	case b.remaining == 0:
		return 0, io.EOF
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.r.Read(p)
	b.remaining -= int64(n)
	switch {
	case !errors.Is(err, io.EOF):
	case b.remaining == 0:
		err = nil // expectEnd reads on
	default:
		err = fmt.Errorf("%w: %d bytes short", ErrSizeMismatch, b.remaining)
	}
	b.err = err
	return n, err
}

// stop waits for a pending Read, keeps later ones off r, and returns why r
// could not be read to the end, if that is what stopped the upload.
func (b *uploadBody) stop() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	return b.err
}

// expectEnd fails unless r was read whole.
func (b *uploadBody) expectEnd() error {
	if b.remaining > 0 {
		return fmt.Errorf("%w: %d bytes not sent", ErrSizeMismatch, b.remaining)
	}
	n, err := io.ReadFull(b.r, make([]byte, 1))
	switch {
	case n > 0:
		return fmt.Errorf("%w: more data than announced", ErrSizeMismatch)
	case !errors.Is(err, io.EOF):
		return err
	}
	return nil
}
