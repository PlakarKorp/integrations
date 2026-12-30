// Package simulator is an in-memory XCP-ng pool master for tests. It speaks
// XAPI JSON-RPC and the transfer handlers, keeps
// the pool's objects in memory and applies XAPI's semantics to them, so a
// test can assert on the state the code leaves behind rather than on the
// calls it made.
//
// Faults are injected on top of the real behaviour with Fail, Intercept and
// InterceptHTTP.
package simulator

import (
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
)

// Credentials the simulator accepts.
const (
	User     = "root"
	Password = "secret"
)

// NullRef is the ref XAPI uses for "no object".
const NullRef = "OpaqueRef:NULL"

// Simulator is one pool master. Its methods are safe for concurrent use.
type Simulator struct {
	// URL is the base URL of the pool master, over plain HTTP.
	URL string
	// Master is the pool master, the only host until AddHost adds another.
	Master Object
	// LocalSR holds disks unless a Disk names another SR. ISOSR holds the
	// ISOs behind CD drives.
	LocalSR, ISOSR Object
	// Network is the untagged network VIFs are on unless a VIF names
	// another.
	Network Object

	t   testing.TB
	srv *httptest.Server

	mu               sync.Mutex
	objects          map[string]*object // by ref
	uuids            map[string]string  // uuid -> ref
	sessions         map[string]bool
	calls            []Call
	interceptors     map[string][]Interceptor
	httpInterceptors map[string][]HTTPInterceptor
}

// New starts a simulator with a local SR, an ISO SR and an untagged network. It stops when the
// test ends, and fails the test if a session is still open then: XAPI caps
// sessions per user, so a leaked one is a bug.
func New(t testing.TB) *Simulator {
	t.Helper()
	s := &Simulator{
		t:                t,
		objects:          map[string]*object{},
		uuids:            map[string]string{},
		sessions:         map[string]bool{},
		interceptors:     map[string][]Interceptor{},
		httpInterceptors: map[string][]HTTPInterceptor{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /jsonrpc", s.serveRPC)
	mux.HandleFunc("GET /export_raw_vdi", s.serveTransfer("export_raw_vdi", "vdi", s.exportRawVDI))
	mux.HandleFunc("GET /export_metadata", s.serveTransfer("export_metadata", "uuid", s.exportMetadata))
	mux.HandleFunc("PUT /import_raw_vdi", s.serveTransfer("import_raw_vdi", "vdi", s.importRawVDI))
	s.srv = httptest.NewServer(mux)
	s.URL = s.srv.URL

	s.Master = s.AddHost(Host{Address: s.srv.Listener.Addr().(*net.TCPAddr).IP.String()})
	s.mu.Lock()
	s.build("pool", map[string]any{"master": s.Master.Ref}, nil)
	s.mu.Unlock()
	s.LocalSR = s.AddSR(SR{NameLabel: "Local storage", Type: "ext"})
	s.Update(s.Refs("pool")[0], map[string]any{"default_SR": s.LocalSR.Ref})
	s.ISOSR = s.AddSR(SR{NameLabel: "ISO library", Type: "iso", ContentType: "iso"})
	s.Network = s.AddNetwork(Network{NameLabel: "Pool-wide network associated with eth0"}).Object

	t.Cleanup(func() {
		s.srv.Close()
		if n := s.Sessions(); n > 0 {
			t.Errorf("xapi simulator: %d session(s) left open", n)
		}
	})
	return s
}

// Call is one request the simulator received. Params leave out the session
// ref; login records none, to keep the password out.
type Call struct {
	Method string
	Params []any
}

// Calls returns every request received, in order. Transfers are recorded
// under the handler name (export_raw_vdi, export_metadata, import_raw_vdi)
// with the vdi or VM uuid as only param.
func (s *Simulator) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// CallsTo returns the params of every call to method, in order.
func (s *Simulator) CallsTo(method string) [][]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out [][]any
	for _, c := range s.calls {
		if c.Method == method {
			out = append(out, c.Params)
		}
	}
	return out
}

func (s *Simulator) record(method string, params []any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, Call{Method: method, Params: params})
}

// Sessions returns the number of open sessions.
func (s *Simulator) Sessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// Exists reports whether ref names a live object.
func (s *Simulator) Exists(ref string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.objects[ref]
	return ok
}

// Record returns the object's fields as a JSON client decodes get_record,
// numbers as float64, or nil when ref names no live object.
func (s *Simulator) Record(ref string) map[string]any {
	s.mu.Lock()
	o, ok := s.objects[ref]
	var b []byte
	var err error
	if ok {
		b, err = json.Marshal(o.fields)
	}
	s.mu.Unlock()
	if !ok {
		return nil
	}
	var out map[string]any
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		s.t.Errorf("xapi simulator: record %s: %v", ref, err)
	}
	return out
}

// Contents returns what was written to the VDI, without the zeros up to its
// virtual size.
func (s *Simulator) Contents(ref string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[ref]
	if !ok {
		return nil
	}
	return slices.Clone(o.contents)
}

// Refs returns the refs of every live object of class, sorted.
func (s *Simulator) Refs(class string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for ref, o := range s.objects {
		if o.class == class {
			out = append(out, ref)
		}
	}
	slices.Sort(out)
	return out
}

// SnapshotsOf returns the snapshots of a VM or a VDI.
func (s *Simulator) SnapshotsOf(ref string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[ref]
	if !ok {
		return nil
	}
	return o.refs("snapshots")
}

// Update overwrites fields of a live object, for states the builders do not
// cover. It may be called from an interceptor.
func (s *Simulator) Update(ref string, fields map[string]any) {
	norm, err := normalize(fields)
	if err != nil {
		s.t.Errorf("xapi simulator: update %s: %v", ref, err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[ref]
	if !ok {
		s.t.Errorf("xapi simulator: update %s: no such object", ref)
		return
	}
	maps.Copy(o.fields, norm)
}
