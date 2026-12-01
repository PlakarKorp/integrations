package instance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sync"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/xenapi"
)

const (
	diskFormat    = "raw"
	diskTransport = "http"
)

var userdeviceRe = regexp.MustCompile(`^[0-9]+$`)

// disk is one disk of the snapshot, as stored in .METADATA.json next to
// its contents. Refs in the records name objects of the source pool: match
// on uuid.
type disk struct {
	Format    string           `json:"format"`
	Transport string           `json:"transport"`
	VBD       xenapi.VBDRecord `json:"vbd"`
	// VDI is the VM's own disk, the one a restore replaces. It is null if
	// the snapshot VDI is not linked to it.
	VDI *xenapi.VDIRecord `json:"vdi"`
	// SnapshotVDI is the disk that gets exported.
	SnapshotVDI xenapi.VDIRecord `json:"snapshot_vdi"`
	SR          xenapi.SRRecord  `json:"sr"`
}

// snapshotDisks returns the disks of the snapshot. CD and floppy drives are
// skipped: they point to shared ISOs, not to data of the VM.
func snapshotDisks(ctx context.Context, api *xenapi.Client, snap xenapi.VMRef) ([]disk, error) {
	record, err := api.VM.GetRecord(ctx, snap)
	if err != nil {
		return nil, fmt.Errorf("get snapshot: %w", err)
	}
	var disks []disk
	for _, vbdRef := range record.VBDs {
		vbd, err := api.VBD.GetRecord(ctx, vbdRef)
		if err != nil {
			return nil, fmt.Errorf("get snapshot %s vbd: %w", record.UUID, err)
		}
		if vbd.Type != xenapi.VBDTypeDisk || vbd.VDI.IsNull() {
			continue
		}
		d, err := snapshotDisk(ctx, api, vbd)
		if err != nil {
			return nil, fmt.Errorf("snapshot %s: %w", record.UUID, err)
		}
		disks = append(disks, d)
	}
	return disks, nil
}

// snapshotDisk reads the disk behind a disk VBD of the snapshot.
func snapshotDisk(ctx context.Context, api *xenapi.Client, vbd xenapi.VBDRecord) (disk, error) {
	// The slot names the disk's directory in the backup.
	if !userdeviceRe.MatchString(vbd.Userdevice) {
		return disk{}, fmt.Errorf("vbd %s: unexpected userdevice %q", vbd.UUID, vbd.Userdevice)
	}
	d := disk{Format: diskFormat, Transport: diskTransport, VBD: vbd}

	var err error
	if d.SnapshotVDI, err = api.VDI.GetRecord(ctx, vbd.VDI); err != nil {
		return disk{}, fmt.Errorf("get disk %s: %w", vbd.Userdevice, err)
	}
	if !d.SnapshotVDI.SnapshotOf.IsNull() {
		source, err := api.VDI.GetRecord(ctx, d.SnapshotVDI.SnapshotOf)
		if err != nil {
			return disk{}, fmt.Errorf("get source of disk %s: %w", vbd.Userdevice, err)
		}
		d.VDI = &source
	}
	if d.SR, err = api.SR.GetRecord(ctx, d.SnapshotVDI.SR); err != nil {
		return disk{}, fmt.Errorf("get sr of disk %s: %w", vbd.Userdevice, err)
	}
	return d, nil
}

// backupDisk sends the disk's metadata and contents, and returns once the
// contents have been read. Disks thus go one at a time, a failed download
// fails the backup, and Close never destroys a disk still being exported.
func (imp *Importer) backupDisk(ctx context.Context, records chan<- *integration.Record, d disk) error {
	dir := path.Join("/block-storage", "disk-"+d.VBD.Userdevice)
	now := time.Now()

	meta, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return fmt.Errorf("encode metadata: %w", err)
	}
	err = sendRecord(ctx, records, &integration.Record{
		Pathname: path.Join(dir, ".METADATA.json"),
		FileInfo: integration.FileInfo{Lname: ".METADATA.json", Lsize: int64(len(meta)), Lmode: 0o600, LmodTime: now},
		Reader:   io.NopCloser(bytes.NewReader(meta)),
	})
	if err != nil {
		return err
	}

	name := "disk." + diskFormat
	size := int64(d.SnapshotVDI.VirtualSize)
	contents := newDoneReader(integration.NewLazyReader(func() (io.ReadCloser, error) {
		return imp.transfer.ExportRawVDI(ctx, d.SnapshotVDI.UUID, size)
	}))
	err = sendRecord(ctx, records, &integration.Record{
		Pathname: path.Join(dir, name),
		FileInfo: integration.FileInfo{Lname: name, Lsize: size, Lmode: 0o600, LmodTime: now},
		Reader:   contents,
	})
	if err != nil {
		return err
	}
	return contents.wait(ctx)
}

func sendRecord(ctx context.Context, records chan<- *integration.Record, record *integration.Record) error {
	select {
	case <-ctx.Done():
		_ = record.Close()
		return ctx.Err()
	case records <- record:
		return nil
	}
}

var errClosedEarly = errors.New("disk closed before it was read to the end")

// doneReader tells the importer when kloset is done with a disk.
type doneReader struct {
	rc   io.ReadCloser
	once sync.Once
	done chan struct{}
	err  error
}

func newDoneReader(rc io.ReadCloser) *doneReader {
	return &doneReader{rc: rc, done: make(chan struct{})}
}

func (r *doneReader) Read(p []byte) (int, error) {
	n, err := r.rc.Read(p)
	switch {
	case errors.Is(err, io.EOF):
		r.finish(nil)
	case err != nil:
		r.finish(err)
	}
	return n, err
}

func (r *doneReader) Close() error {
	err := r.rc.Close()
	r.finish(errClosedEarly)
	return err
}

// finish records how the read ended; only the first call counts.
func (r *doneReader) finish(err error) {
	r.once.Do(func() {
		r.err = err
		close(r.done)
	})
}

func (r *doneReader) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.done:
		return r.err
	}
}
