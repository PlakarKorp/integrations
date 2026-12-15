package k8s

import (
	"context"
	"errors"
	"sync"

	"github.com/PlakarKorp/integration-sdk"
)

var errMuxClosed = errors.New("records already closed")

// mux shares kloset's Records and Results among multiple sources of a
// backup.  Each source gets back the results for the records it
// registered; the others, e.g. the manifests, are dropped.
//
// kloset may hold the results back until Records is closed, so a source must
// not wait for them before the next one starts sending.
type mux struct {
	records chan<- *integration.Record

	mu     sync.Mutex
	routes map[ackKey]*route

	// not mu: send holds it while blocked on Records, which kloset
	// only drains once dispatch got its results through.
	closing sync.RWMutex
	closed  bool

	// closed once kloset closes Results
	gone chan struct{}
}

// route is to handle one source.  close quit when done.
type route struct {
	results chan *integration.Result
	quit    chan struct{}
}

func newRoute() *route {
	return &route{
		results: make(chan *integration.Result),
		quit:    make(chan struct{}),
	}
}

func newMux(records chan<- *integration.Record, results <-chan *integration.Result) *mux {
	m := &mux{
		records: records,
		routes:  map[ackKey]*route{},
		gone:    make(chan struct{}),
	}
	go m.dispatch(results)
	return m
}

func (m *mux) dispatch(results <-chan *integration.Result) {
	// results are handed over unbuffered, so a source sees all of
	// its results before gone.
	defer close(m.gone)

	for result := range results {
		key := keyOf(&result.Record)

		m.mu.Lock()
		rt := m.routes[key]
		delete(m.routes, key)
		m.mu.Unlock()

		if rt == nil {
			continue
		}

		select {
		case rt.results <- result:
		case <-rt.quit:
		}
	}
}

// expect routes the result for r to rt.  Call it before sending r.
func (m *mux) expect(r *integration.Record, rt *route) {
	m.mu.Lock()
	m.routes[keyOf(r)] = rt
	m.mu.Unlock()
}

// send sends r without waiting for its result.  It fails once m is closed.
func (m *mux) send(ctx context.Context, r *integration.Record) error {
	m.closing.RLock()
	defer m.closing.RUnlock()

	if m.closed {
		return errMuxClosed
	}

	select {
	case m.records <- r:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Close closes Records, so kloset flushes what it holds back.  Call it as
// soon as nothing else will be sent; calling it again is a no-op.
func (m *mux) Close() {
	m.closing.Lock()
	defer m.closing.Unlock()

	if !m.closed {
		m.closed = true
		close(m.records)
	}
}
