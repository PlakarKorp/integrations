package k8s

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

type fakeImporter struct {
	records []*integration.Record
	err     error
	acked   []string
}

func (f *fakeImporter) Origin() string              { return "test" }
func (f *fakeImporter) Type() string                { return "test" }
func (f *fakeImporter) Root() string                { return "/" }
func (f *fakeImporter) Flags() location.Flags       { return location.FLAG_STREAM | location.FLAG_NEEDACK }
func (f *fakeImporter) Ping(context.Context) error  { return nil }
func (f *fakeImporter) Close(context.Context) error { return nil }

func (f *fakeImporter) Import(ctx context.Context, records chan<- *integration.Record, results <-chan *integration.Result) (map[string]string, error) {
	go func() {
		defer close(records)
		for _, record := range f.records {
			records <- record
		}
	}()

	for result := range results {
		f.acked = append(f.acked, result.Record.Pathname)
	}
	return nil, f.err
}

func mkrecords(pathnames ...string) []*integration.Record {
	out := make([]*integration.Record, 0, len(pathnames))
	for _, pathname := range pathnames {
		out = append(out, integration.NewRecord(pathname, "", integration.FileInfo{
			Lname: path.Base(pathname),
		}, nil, func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("")), nil
		}))
	}
	return out
}

// sink simulates kloset.  Like its cache stage, it holds the records back
// until window of them are queued or Records is closed; then workers ack
// each of them, out of order when there's more than one.  It closes
// Results once Records is closed and everything is acked.
type sink struct {
	Records chan *integration.Record
	Results chan *integration.Result

	mu   sync.Mutex
	seen []string

	stop    chan struct{}
	running sync.WaitGroup
	once    sync.Once
}

func newSink(t *testing.T, size, workers, window int) *sink {
	s := &sink{
		Records: make(chan *integration.Record, size),
		Results: make(chan *integration.Result, size),
		stop:    make(chan struct{}),
	}

	batches := make(chan []*integration.Record)
	s.running.Go(func() {
		defer close(batches)

		var batch []*integration.Record
		flush := func() bool {
			select {
			case batches <- batch:
				batch = nil
				return true
			case <-s.stop:
				return false
			}
		}

		for {
			select {
			case <-s.stop:
				return
			case record, ok := <-s.Records:
				if !ok {
					if len(batch) > 0 {
						flush()
					}
					return
				}
				batch = append(batch, record)
				if len(batch) == window && !flush() {
					return
				}
			}
		}
	})

	var workersDone sync.WaitGroup
	for range workers {
		workersDone.Go(func() {
			for batch := range batches {
				for _, record := range batch {
					s.mu.Lock()
					s.seen = append(s.seen, record.Pathname)
					s.mu.Unlock()
					if workers > 1 {
						time.Sleep(time.Duration(rand.IntN(100)) * time.Microsecond)
					}
					select {
					case s.Results <- record.Ok():
					case <-s.stop:
						return
					}
				}
			}
		})
	}
	s.running.Go(func() {
		workersDone.Wait()
		close(s.Results)
	})

	t.Cleanup(s.close)
	return s
}

func (s *sink) close() {
	s.once.Do(func() {
		close(s.stop)
		s.running.Wait()
	})
}

func (s *sink) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

func numbered(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = "/" + strconv.Itoa(i)
	}
	return names
}

func under(prefix string) func(*integration.Record) *integration.Record {
	return func(record *integration.Record) *integration.Record {
		out := *record
		out.Pathname = path.Join(prefix, record.Pathname)
		return &out
	}
}

func TestFilter(t *testing.T) {
	keep := func(record *integration.Record) *integration.Record { return record }

	t.Run("forwards the records the callback keeps", func(t *testing.T) {
		imp := &fakeImporter{records: mkrecords("/a", "/b")}
		s := newSink(t, 4, 1, 1)
		m := newMux(s.Records, s.Results)
		defer m.Close()

		require.NoError(t, filter(t.Context(), imp, m, nil, under("/disk")))

		require.Equal(t, []string{"/disk/a", "/disk/b"}, s.paths())
		// the importer gets the results for its own records
		require.ElementsMatch(t, []string{"/a", "/b"}, imp.acked)
	})

	t.Run("acks the records the callback drops without forwarding them", func(t *testing.T) {
		imp := &fakeImporter{records: mkrecords("/", "/a")}
		s := newSink(t, 4, 1, 1)
		m := newMux(s.Records, s.Results)
		defer m.Close()

		err := filter(t.Context(), imp, m, nil, func(record *integration.Record) *integration.Record {
			if record.Pathname == "/" {
				return nil
			}
			return record
		})
		require.NoError(t, err)

		// only /a reached kloset, but the importer saw both
		require.Equal(t, []string{"/a"}, s.paths())
		require.ElementsMatch(t, []string{"/", "/a"}, imp.acked)
	})

	t.Run("yields the importer's error", func(t *testing.T) {
		imp := &fakeImporter{records: mkrecords("/a"), err: errors.New("boom")}
		s := newSink(t, 4, 1, 1)
		m := newMux(s.Records, s.Results)
		defer m.Close()

		require.ErrorContains(t, filter(t.Context(), imp, m, nil, keep), "boom")
	})

	t.Run("runs back to back between manifests like a vm backup", func(t *testing.T) {
		names := numbered(50)
		s := newSink(t, 2, 4, 1)
		m := newMux(s.Records, s.Results)
		defer m.Close()

		var want []string
		for _, disk := range []string{"/disk1", "/disk2", "/disk3"} {
			config := path.Join(disk, "config.yaml")
			require.NoError(t, manifest(t.Context(), m, config, []byte("x")))
			want = append(want, config)

			imp := &fakeImporter{records: mkrecords(names...)}
			err := filter(t.Context(), imp, m, nil, under(path.Join(disk, "data")))
			require.NoError(t, err, "disk %s", disk)
			require.ElementsMatch(t, names, imp.acked, "disk %s", disk)

			for _, name := range names {
				want = append(want, path.Join(disk, "data", name))
			}
		}

		require.ElementsMatch(t, want, s.paths())
	})

	t.Run("chains sources while kloset holds every result back", func(t *testing.T) {
		names := numbered(50)
		s := newSink(t, 2, 4, 1000)
		m := newMux(s.Records, s.Results)

		var (
			g    errgroup.Group
			imps []*fakeImporter
		)
		for _, disk := range []string{"/disk1", "/disk2", "/disk3"} {
			require.NoError(t, manifest(t.Context(), m, path.Join(disk, "config.yaml"), []byte("x")))

			imp := &fakeImporter{records: mkrecords(names...)}
			imps = append(imps, imp)

			sent := make(chan struct{})
			g.Go(func() error {
				return filter(t.Context(), imp, m, func() { close(sent) }, under(path.Join(disk, "data")))
			})
			<-sent
		}
		m.Close()

		require.NoError(t, g.Wait())
		for _, imp := range imps {
			require.ElementsMatch(t, names, imp.acked)
		}
		require.Len(t, s.paths(), 3*(1+len(names)))
	})

	t.Run("keeps acking while kloset is blocked on an ack", func(t *testing.T) {
		names := numbered(100)
		imp := &fakeImporter{records: mkrecords(names...)}
		s := newSink(t, 0, 1, 1)
		m := newMux(s.Records, s.Results)
		defer m.Close()

		require.NoError(t, filter(t.Context(), imp, m, nil, keep))
		require.Equal(t, names, s.paths())
		require.Len(t, imp.acked, len(names))
	})

	t.Run("calls done before waiting for results held back until Records closes", func(t *testing.T) {
		imp := &fakeImporter{records: mkrecords("/a", "/b", "/c")}
		s := newSink(t, 8, 1, 1000)
		m := newMux(s.Records, s.Results)

		require.NoError(t, filter(t.Context(), imp, m, m.Close, keep))
		require.Len(t, imp.acked, 3)
	})

	t.Run("fails when kloset closes the results early", func(t *testing.T) {
		imp := &fakeImporter{records: mkrecords("/a", "/b", "/c")}
		Records := make(chan *integration.Record)
		Results := make(chan *integration.Result)
		m := newMux(Records, Results)

		go func() {
			<-Records
			close(Results)
		}()

		err := filter(t.Context(), imp, m, nil, keep)
		require.ErrorContains(t, err, "result channel early closed")
	})

	t.Run("does not leak goroutines", func(t *testing.T) {
		before := runtime.NumGoroutine()

		s := newSink(t, 2, 1, 1)
		m := newMux(s.Records, s.Results)
		for range 3 {
			imp := &fakeImporter{records: mkrecords("/a", "/b")}
			require.NoError(t, filter(t.Context(), imp, m, nil, keep))
		}
		m.Close()
		s.close()

		// not require.Eventually: it polls from a goroutine of its own
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
			if runtime.NumGoroutine() <= before {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		require.LessOrEqual(t, runtime.NumGoroutine(), before,
			"a goroutine is still running after filter() returned")
	})
}

func TestMuxSendAfterClose(t *testing.T) {
	t.Parallel()

	Records := make(chan *integration.Record, 1)
	Results := make(chan *integration.Result)
	defer close(Results)

	m := newMux(Records, Results)
	m.Close()
	m.Close()

	err := m.send(t.Context(), mkrecords("/a")[0])
	require.ErrorIs(t, err, errMuxClosed)
}
