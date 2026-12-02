package simulator

import (
	"bytes"
	"io"
	"net/http"
	"slices"
)

// HTTPInterceptor wraps a transfer handler. It may answer itself, e.g. with
// an error or a body cut short, or call next.ServeHTTP for the simulator's
// behaviour.
type HTTPInterceptor func(w http.ResponseWriter, r *http.Request, next http.Handler)

// InterceptHTTP wraps the transfer handler named name (export_raw_vdi).
// Interceptors registered later run first. They see requests whose session
// is valid.
func (s *Simulator) InterceptHTTP(name string, ic HTTPInterceptor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.httpInterceptors[name] = append(s.httpInterceptors[name], ic)
}

// serveTransfer records the request, checks its session, then runs the
// interceptors and h.
func (s *Simulator) serveTransfer(name string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		s.record(name, []any{q.Get("vdi")})

		s.mu.Lock()
		valid := s.sessions[q.Get("session_id")]
		ics := slices.Clone(s.httpInterceptors[name])
		s.mu.Unlock()
		if !valid {
			http.Error(w, "SESSION_INVALID", http.StatusUnauthorized)
			return
		}

		var handler http.Handler = h
		for _, ic := range ics {
			next := handler
			handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ic(w, r, next) })
		}
		handler.ServeHTTP(w, r)
	}
}

// exportRawVDI streams the VDI named by uuid or ref in the vdi param: its
// contents, then zeros up to its virtual size.
func (s *Simulator) exportRawVDI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if format := q.Get("format"); format != "" && format != "raw" {
		http.Error(w, "unsupported format "+format, http.StatusNotFound)
		return
	}

	s.mu.Lock()
	id := q.Get("vdi")
	ref, ok := s.uuids[id]
	if !ok {
		ref = id
	}
	vdi, err := s.get("VDI", ref)
	var contents []byte
	var size int64
	if err == nil {
		contents, size = vdi.contents, vdi.int64("virtual_size")
	}
	s.mu.Unlock()
	if err != nil {
		http.Error(w, "VDI not found", http.StatusInternalServerError)
		return
	}

	body := io.LimitReader(io.MultiReader(bytes.NewReader(contents), zeros{}), size)
	// XAPI sends no Content-Length: the body ends when the connection does.
	// Flushing the headers keeps net/http from adding one.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	http.NewResponseController(w).Flush() //nolint:errcheck // best effort
	_, _ = io.Copy(w, body)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
