package walimporter

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/stretchr/testify/require"
)

func newImporter(dir string, prev map[string]string, options ...string) (integration.Importer, error) {
	opts := &integration.Options{Hostname: "pghost", Context: prev}
	config := map[string]string{"location": protocol + "://" + dir}
	for i := 0; i+1 < len(options); i += 2 {
		config[options[i]] = options[i+1]
	}
	return NewWALImporter(context.Background(), opts, protocol, config)
}

// runImport returns the metadata and the content of each record by pathname.
func runImport(t *testing.T, imp integration.Importer) (map[string]string, map[string]string) {
	t.Helper()
	records := make(chan *integration.Record)

	var meta map[string]string
	var importErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		meta, importErr = imp.Import(context.Background(), records, nil)
	}()

	files := map[string]string{}
	for rec := range records {
		b, err := io.ReadAll(rec.Reader)
		require.NoError(t, err)
		files[rec.Pathname] = string(b)
	}
	<-done
	require.NoError(t, importErr)
	return meta, files
}

func writeFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("content of "+name), 0o600))
	}
}

func TestImport(t *testing.T) {
	archive := []string{
		"000000010000000000000001",                 // oldest
		"000000010000000000000002",                 // last_wal below
		"000000010000000000000003.gz",              // compressed
		"000000010000000000000004.partial",         // end of timeline 1
		"000000020000000000000004",                 // timeline 2
		"000000020000000000000005.zst",             // newest
		"00000002.history",                         // always
		"000000010000000000000001.00000028.backup", // always, even if older
		"000000020000000000000006.tmp",             // archive_command in progress
		"README",                                   // not an archive name
	}
	tests := []struct {
		name     string
		files    []string
		prev     map[string]string
		want     []string
		wantMeta map[string]string
	}{
		{
			name:  "first run takes the whole archive",
			files: archive,
			want: []string{
				"000000010000000000000001",
				"000000010000000000000002",
				"000000010000000000000003.gz",
				"000000010000000000000004.partial",
				"000000020000000000000004",
				"000000020000000000000005.zst",
				"00000002.history",
				"000000010000000000000001.00000028.backup",
			},
			wantMeta: map[string]string{"last_wal": "000000020000000000000005"},
		},
		{
			name:  "next run sweeps from last_wal inclusive",
			files: archive,
			prev:  map[string]string{"last_wal": "000000010000000000000002"},
			want: []string{
				"000000010000000000000002",
				"000000010000000000000003.gz",
				"000000010000000000000004.partial",
				"000000020000000000000004",
				"000000020000000000000005.zst",
				"00000002.history",
				"000000010000000000000001.00000028.backup",
			},
			wantMeta: map[string]string{"last_wal": "000000020000000000000005"},
		},
		{
			name:     "nothing new keeps last_wal",
			files:    []string{"000000010000000000000001", "00000001.history"},
			prev:     map[string]string{"last_wal": "000000010000000000000002"},
			want:     []string{"00000001.history"},
			wantMeta: map[string]string{"last_wal": "000000010000000000000002"},
		},
		{
			name:     "empty archive keeps last_wal",
			prev:     map[string]string{"last_wal": "000000010000000000000002"},
			wantMeta: map[string]string{"last_wal": "000000010000000000000002"},
		},
		{
			name: "empty archive on a first run has no metadata",
		},
		{
			name:  "archive without segments on a first run has no metadata",
			files: []string{"00000002.history"},
			want:  []string{"00000002.history"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tt.files...)
			require.NoError(t, os.Mkdir(filepath.Join(dir, "000000030000000000000009"), 0o700))
			imp, err := newImporter(dir, tt.prev)
			require.NoError(t, err)
			t.Cleanup(func() { _ = imp.Close(context.Background()) })

			meta, files := runImport(t, imp)

			require.Equal(t, tt.wantMeta, meta)
			want := map[string]string{}
			for _, name := range tt.want {
				want["/wal/"+name] = "content of " + name
			}
			require.Equal(t, want, files)
		})
	}
}

func TestNewWALImporter(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, "file")
	valid := map[string]string{"last_wal": "000000010000000000000002"}

	tests := []struct {
		name    string
		dir     string
		prev    map[string]string
		options []string
		wantErr bool
	}{
		{name: "first run", dir: dir},
		{name: "empty context is a first run", dir: dir, prev: map[string]string{}},
		{name: "next run", dir: dir, prev: valid},
		{name: "missing path", wantErr: true},
		{name: "missing directory", dir: filepath.Join(dir, "missing"), wantErr: true},
		{name: "not a directory", dir: filepath.Join(dir, "file"), wantErr: true},
		{name: "missing last_wal", dir: dir, prev: map[string]string{"other": "x"}, wantErr: true},
		{name: "last_wal not a segment", dir: dir, prev: map[string]string{"last_wal": "000000010000000000000002.partial"}, wantErr: true},
		{name: "last_wal lowercase", dir: dir, prev: map[string]string{"last_wal": "00000001000000000000000a"}, wantErr: true},
		{name: "cleanup", dir: dir, options: []string{"cleanup", "true"}},
		{name: "cleanup not a boolean", dir: dir, options: []string{"cleanup", "maybe"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			imp, err := newImporter(tt.dir, tt.prev, tt.options...)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "pghost", imp.Origin())
			require.NoError(t, imp.Ping(context.Background()))
			require.NoError(t, imp.Close(context.Background()))
		})
	}
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestCleanup(t *testing.T) {
	archive := []string{
		"000000010000000000000001",                 // before last_wal
		"000000010000000000000002.gz",              // before last_wal, compressed
		"000000010000000000000003.partial",         // before last_wal, partial
		"000000020000000000000004",                 // last_wal itself
		"000000020000000000000005",                 // after last_wal
		"00000002.history",                         // kept
		"000000010000000000000001.00000028.backup", // kept
		"000000010000000000000001.tmp",             // not an archive name
	}
	kept := []string{
		"000000010000000000000001.00000028.backup",
		"000000010000000000000001.tmp",
		"00000002.history",
		"000000020000000000000004",
		"000000020000000000000005",
	}
	last := map[string]string{"last_wal": "000000020000000000000004"}

	tests := []struct {
		name    string
		prev    map[string]string
		options []string
		want    []string
	}{
		{name: "deletes the segments before last_wal", prev: last, options: []string{"cleanup", "true"}, want: kept},
		{name: "off by default", prev: last, want: archive},
		{name: "first run deletes nothing", options: []string{"cleanup", "true"}, want: archive},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, archive...)
			imp, err := newImporter(dir, tt.prev, tt.options...)
			require.NoError(t, err)

			runImport(t, imp)

			require.ElementsMatch(t, tt.want, listDir(t, dir))
		})
	}
}

func TestCleanupFailureKeepsBackingUp(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the test cannot write to")
	}
	dir := t.TempDir()
	writeFiles(t, dir, "000000010000000000000001", "000000010000000000000002")
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	imp, err := newImporter(dir, map[string]string{"last_wal": "000000010000000000000002"}, "cleanup", "true")
	require.NoError(t, err)

	meta, files := runImport(t, imp)

	require.Equal(t, map[string]string{"last_wal": "000000010000000000000002"}, meta)
	require.Equal(t, map[string]string{"/wal/000000010000000000000002": "content of 000000010000000000000002"}, files)
	require.ElementsMatch(t, []string{"000000010000000000000001", "000000010000000000000002"}, listDir(t, dir))
}
