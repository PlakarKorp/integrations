/*
 * Copyright (c) 2021 Gilles Chehade <gilles@poolp.org>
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

package storage

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
)

const (
	defaultTimeout = 5 * time.Minute // cap for the requests to complete.
	maxErrorBody   = 64 << 10        // cap for http error messages.
)

type Store struct {
	Repository string
	location   *url.URL
	authToken  string
	httpClient *http.Client
}

func init() {
	integration.RegisterStore("http", 0, NewStore)
	integration.RegisterStore("https", 0, NewStore)
}

func checkRedirect(allowCrossHost bool) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("stopped after 5 redirects")
		}
		if req.URL.Scheme != via[0].URL.Scheme {
			return fmt.Errorf("refusing redirect from %s to %s: %s",
				via[0].URL.Scheme, req.URL.Scheme, req.URL.Redacted())
		}
		if !allowCrossHost && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			return fmt.Errorf("refusing redirect to a different host: %s", req.URL.Redacted())
		}
		return nil
	}
}

func NewStore(ctx context.Context, proto string, storeConfig map[string]string) (integration.Store, error) {
	location, err := url.Parse(storeConfig["location"])
	if err != nil {
		return nil, fmt.Errorf("invalid URL %q: %w", storeConfig["location"], err)
	}

	authToken := storeConfig["auth_token"]

	// auth_token and URL userinfo are bearer credentials: over http://, or
	// over https:// without certificate verification, they are readable by
	// anyone on path or on the other end of a spoofed cert.  Both schemes
	// are registered here, to make the insecure case deliberate rather than
	// incidental, the way the webdav connector gates dav://.
	insecureChannel := location.Scheme == "http" || storeConfig["tls_no_verify"] == "true"
	if insecureChannel && (authToken != "" || location.User != nil) {
		insecure, _ := strconv.ParseBool(storeConfig["insecure"])
		if !insecure {
			return nil, fmt.Errorf("credentials would be exposed over an insecure channel " +
				"(http:// or tls_no_verify=true); use https:// with certificate verification " +
				"or set insecure=true to acknowledge it")
		}
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if storeConfig["tls_no_verify"] == "true" {
		transport.TLSClientConfig = &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true,
		}
	}

	timeout := defaultTimeout
	if v, ok := storeConfig["timeout"]; ok && v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("invalid timeout %q: %w", v, err)
		}
		timeout = d
	}

	allowCrossHostRedirects := false
	if v := storeConfig["allow_cross_host_redirects"]; v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid allow_cross_host_redirects value %q", v)
		}
		allowCrossHostRedirects = b
	}

	return &Store{
		location:  location,
		authToken: authToken,
		httpClient: &http.Client{
			Transport:     transport,
			Timeout:       timeout,
			CheckRedirect: checkRedirect(allowCrossHostRedirects),
		},
	}, nil
}

// errorBody reads back a bounded amount of a failed response for the error
// message, with control characters stripped so a hostile server cannot inject
// escape sequences into a terminal or a log.
func errorBody(r *http.Response) string {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxErrorBody))
	if err != nil {
		return r.Status
	}

	msg := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || unicode.IsGraphic(r) {
			return r
		}
		return -1
	}, string(b))

	msg = strings.TrimSpace(msg)
	if msg == "" {
		return r.Status
	}
	return msg
}

func (s *Store) Ping(ctx context.Context) error {
	return nil
}

func (s *Store) Origin() string        { return s.location.Host }
func (s *Store) Root() string          { return s.location.Path }
func (s *Store) Type() string          { return "http" }
func (s *Store) Flags() location.Flags { return 0 }

func (s *Store) sendRequest(ctx context.Context, method string, requestType string, payload io.Reader, rg *integration.Range, flag integration.StorageFlag) (*http.Response, error) {
	u := *s.location
	u.Path = path.Join(u.Path, requestType)

	if flag != 0 {
		q := u.Query()
		q.Set("flag", strconv.Itoa(int(flag)))
		u.RawQuery = q.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), payload)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")
	if s.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.authToken)
	}
	if rg != nil {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", rg.Offset, rg.Offset+uint64(rg.Length)))
	}

	return s.httpClient.Do(req)
}

func (s *Store) Create(ctx context.Context, config []byte) error {
	r, err := s.sendRequest(ctx, "GET", "/", nil, nil, 0)
	if err != nil {
		return err
	}
	defer r.Body.Close()

	if r.StatusCode != 200 {
		return fmt.Errorf("%s", errorBody(r))
	}

	return nil
}

func (s *Store) Open(ctx context.Context) ([]byte, error) {
	const maxConfigSize = 1 << 20

	r, err := s.sendRequest(ctx, "GET", "/", nil, nil, 0)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()

	if r.StatusCode != 200 {
		return nil, fmt.Errorf("%s", errorBody(r))
	}

	data, err := io.ReadAll(io.LimitReader(r.Body, maxConfigSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigSize {
		return nil, fmt.Errorf("CONFIG larger than %d bytes", maxConfigSize)
	}

	return data, nil
}

func (s *Store) Close(ctx context.Context) error {
	return nil
}

func (s *Store) Mode(ctx context.Context) (integration.Mode, error) {
	return integration.ModeRead | integration.ModeWrite, nil
}

func (s *Store) Size(ctx context.Context) (int64, error) {
	return -1, nil
}

func (s *Store) List(ctx context.Context, res integration.StorageResource, flag integration.StorageFlag) iter.Seq2[*integration.StorageResourceEntry, error] {
	return func(yield func(*integration.StorageResourceEntry, error) bool) {
		uri := fmt.Sprintf("/resources/%s", strres(res))
		r, err := s.sendRequest(ctx, "GET", uri, nil, nil, flag)
		if err != nil {
			yield(nil, err)
			return
		}

		defer r.Body.Close()

		if r.StatusCode != 200 {
			yield(nil, fmt.Errorf("%s", errorBody(r)))
			return
		}

		// decode each entry, one by one, without materalizing the
		// whole list.
		const maxEntrySize = 64 << 10

		body := &io.LimitedReader{R: r.Body, N: maxEntrySize}
		dec := json.NewDecoder(body)

		tok, err := dec.Token()
		if err != nil {
			yield(nil, fmt.Errorf("invalid listing: %w", err))
			return
		}
		if tok == nil {
			return // null is an empty list
		}
		if tok != json.Delim('[') {
			yield(nil, fmt.Errorf("invalid listing: unexpected %v", tok))
			return
		}

		for {
			body.N = maxEntrySize
			if !dec.More() {
				break
			}

			var entry integration.StorageResourceEntry
			if err := dec.Decode(&entry); err != nil {
				yield(nil, fmt.Errorf("invalid listing: %w", err))
				return
			}
			if !yield(&entry, nil) {
				return
			}
		}

		if _, err := dec.Token(); err != nil {
			yield(nil, fmt.Errorf("truncated listing: %w", err))
		}
	}
}

func (s *Store) Put(ctx context.Context, res integration.StorageResource, flag integration.StorageFlag, mac integration.MAC, rd io.Reader) (int64, error) {
	uri := fmt.Sprintf("/resources/%s/%016x", strres(res), mac)
	cr := &countingReader{rc: rd}
	r, err := s.sendRequest(ctx, "PUT", uri, cr, nil, flag)
	if err != nil {
		return -1, err
	}
	defer r.Body.Close()

	if r.StatusCode != 200 {
		return -1, fmt.Errorf("%s", errorBody(r))
	}

	return cr.n, nil
}

func (s *Store) Get(ctx context.Context, res integration.StorageResource, flag integration.StorageFlag, mac integration.MAC, rg *integration.Range) (io.ReadCloser, error) {
	uri := fmt.Sprintf("/resources/%s/%016x", strres(res), mac)
	r, err := s.sendRequest(ctx, "GET", uri, nil, rg, flag)
	if err != nil {
		return nil, err
	}
	if r.StatusCode != 200 {
		defer r.Body.Close()
		return nil, fmt.Errorf("%s", errorBody(r))
	}
	return r.Body, nil
}

func (s *Store) Delete(ctx context.Context, res integration.StorageResource, flag integration.StorageFlag, mac integration.MAC) error {
	uri := fmt.Sprintf("/resources/%s/%016x", strres(res), mac)
	r, err := s.sendRequest(ctx, "DELETE", uri, nil, nil, flag)
	if err != nil {
		return err
	}
	defer r.Body.Close()

	if r.StatusCode != 200 {
		return fmt.Errorf("%s", errorBody(r))
	}
	return nil
}

// we need a stringer on that enum
func strres(s integration.StorageResource) string {
	switch s {
	case integration.StorageResourceUndefined:
		return "undefined"
	case integration.StorageResourcePackfile:
		return "packfiles"
	case integration.StorageResourceState:
		return "states"
	case integration.StorageResourceLock:
		return "locks"
	case integration.StorageResourceECCPackfile:
		return "eccpackfiles"
	case integration.StorageResourceECCState:
		return "eccstates"
	default:
		return ""
	}
}

type countingReader struct {
	rc io.Reader
	n  int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	k, err := c.rc.Read(p)
	c.n += int64(k)
	return k, err
}
