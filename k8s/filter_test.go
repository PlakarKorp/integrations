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

// sink simulates kloset: workers read the records and ack each of them.
// With more than one worker the acks come back out of order.
type sink struct {
	Records chan *integration.Record
	Results chan *integration.Result

	mu   sync.Mutex
	seen []string

	stop    chan struct{}
	workers sync.WaitGroup
	once    sync.Once
}

func newSink(t *testing.T, size, workers int) *sink {
	s := &sink{
		Records: make(chan *integration.Record, size),
		Results: make(chan *integration.Result, size),
		stop:    make(chan struct{}),
	}

	for range workers {
		s.workers.Go(func() {
			for {
				select {
				case <-s.stop:
					return
				case record := <-s.Records:
					s.mu.Lock()
					s.seen = append(s.seen, record.Pathname)
					s.mu.Unlock()
					if workers > 1 {
						time.Sleep(time.Duration(rand.IntN(100)) * time.Microsecond)
					}
					select {
					case <-s.stop:
						return
					case s.Results <- record.Ok():
					}
				}
			}
		})
	}

	t.Cleanup(s.close)
	return s
}

func (s *sink) close() {
	s.once.Do(func() {
		close(s.stop)
		s.workers.Wait()
	})
}

func (s *sink) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

func TestFilter(t *testing.T) {
	keep := func(record *integration.Record) *integration.Record { return record }

	t.Run("forwards the records the callback keeps", func(t *testing.T) {
		imp := &fakeImporter{records: mkrecords("/a", "/b")}
		s := newSink(t, 4, 1)

		err := filter(t.Context(), imp, s.Records, s.Results, nil, func(record *integration.Record) *integration.Record {
			out := *record
			out.Pathname = "/disk" + record.Pathname
			return &out
		})
		require.NoError(t, err)

		require.Equal(t, []string{"/disk/a", "/disk/b"}, s.paths())
		// the importer gets the results for its own records
		require.ElementsMatch(t, []string{"/a", "/b"}, imp.acked)
	})

	t.Run("acks the records the callback drops without forwarding them", func(t *testing.T) {
		imp := &fakeImporter{records: mkrecords("/", "/a")}
		s := newSink(t, 4, 1)

		err := filter(t.Context(), imp, s.Records, s.Results, nil, func(record *integration.Record) *integration.Record {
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
		s := newSink(t, 4, 1)

		require.ErrorContains(t, filter(t.Context(), imp, s.Records, s.Results, nil, keep), "boom")
	})

	t.Run("leaves the shared channels alone once it returns", func(t *testing.T) {
		s := newSink(t, 2, 1)

		for _, disk := range []string{"/disk1", "/disk2", "/disk3"} {
			imp := &fakeImporter{records: mkrecords("/", "/disk.img")}

			err := filter(t.Context(), imp, s.Records, s.Results, nil, func(record *integration.Record) *integration.Record {
				out := *record
				out.Pathname = path.Join(disk, record.Pathname)
				return &out
			})
			require.NoError(t, err, "disk %s", disk)
			require.Len(t, imp.acked, 2, "disk %s", disk)
		}

		require.Equal(t, []string{
			"/disk1", "/disk1/disk.img",
			"/disk2", "/disk2/disk.img",
			"/disk3", "/disk3/disk.img",
		}, s.paths())
	})

	t.Run("runs back to back between manifests like a vm backup", func(t *testing.T) {
		names := make([]string, 50)
		for i := range names {
			names[i] = "/" + strconv.Itoa(i)
		}
		s := newSink(t, 2, 4)

		var want []string
		for _, disk := range []string{"/disk1", "/disk2", "/disk3"} {
			config := path.Join(disk, "config.yaml")
			require.NoError(t, manifest(s.Records, s.Results, config, []byte("x")))
			want = append(want, config)

			imp := &fakeImporter{records: mkrecords(names...)}
			err := filter(t.Context(), imp, s.Records, s.Results, nil, func(record *integration.Record) *integration.Record {
				out := *record
				out.Pathname = path.Join(disk, "data", record.Pathname)
				return &out
			})
			require.NoError(t, err, "disk %s", disk)
			require.Len(t, imp.acked, len(names), "disk %s", disk)

			for _, name := range names {
				want = append(want, path.Join(disk, "data", name))
			}
		}

		require.ElementsMatch(t, want, s.paths())
	})

	t.Run("keeps acking while kloset is blocked on an ack", func(t *testing.T) {
		names := make([]string, 100)
		for i := range names {
			names[i] = "/" + strconv.Itoa(i)
		}
		imp := &fakeImporter{records: mkrecords(names...)}
		s := newSink(t, 0, 1)

		require.NoError(t, filter(t.Context(), imp, s.Records, s.Results, nil, keep))
		require.Equal(t, names, s.paths())
		require.Len(t, imp.acked, len(names))
	})

	t.Run("calls done before waiting for results held back until Records closes", func(t *testing.T) {
		imp := &fakeImporter{records: mkrecords("/a", "/b", "/c")}
		Records := make(chan *integration.Record, 8)
		Results := make(chan *integration.Result, 8)

		// like kloset's cache stage: ack only once Records is closed
		go func() {
			var held []*integration.Record
			for record := range Records {
				held = append(held, record)
			}
			for _, record := range held {
				Results <- record.Ok()
			}
		}()

		var once sync.Once
		done := func() { once.Do(func() { close(Records) }) }

		require.NoError(t, filter(t.Context(), imp, Records, Results, done, keep))
		require.Len(t, imp.acked, 3)
	})

	t.Run("fails when kloset closes the results early", func(t *testing.T) {
		imp := &fakeImporter{records: mkrecords("/a", "/b", "/c")}
		Records := make(chan *integration.Record)
		Results := make(chan *integration.Result)

		go func() {
			<-Records
			close(Results)
		}()

		err := filter(t.Context(), imp, Records, Results, nil, keep)
		require.ErrorContains(t, err, "result channel early closed")
	})

	t.Run("fails on a result for a record it did not forward", func(t *testing.T) {
		imp := &fakeImporter{records: mkrecords("/a", "/b")}
		Records := make(chan *integration.Record)
		Results := make(chan *integration.Result, 1)

		go func() {
			<-Records
			Results <- mkrecords("/elsewhere")[0].Ok()
		}()

		err := filter(t.Context(), imp, Records, Results, nil, keep)
		require.ErrorContains(t, err, "unexpected result for /elsewhere")
	})

	t.Run("does not leak its drain goroutine", func(t *testing.T) {
		s := newSink(t, 2, 1)

		before := runtime.NumGoroutine()
		for range 3 {
			imp := &fakeImporter{records: mkrecords("/a", "/b")}
			require.NoError(t, filter(t.Context(), imp, s.Records, s.Results, nil, keep))
		}
		s.close()

		require.Eventually(t, func() bool {
			return runtime.NumGoroutine() <= before
		}, 10*time.Second, 20*time.Millisecond,
			"a drain goroutine is still running after filter() returned")
	})
}
