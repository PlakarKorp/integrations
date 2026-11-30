package instance

import (
	"context"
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

const diskFormat = "raw"

var userdeviceRe = regexp.MustCompile(`^[0-9]+$`)

// disk is one disk of the snapshot.
type disk struct {
	vbd xenapi.VBDRecord
	vdi xenapi.VDIRecord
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
		// The slot names the disk's directory in the backup.
		if !userdeviceRe.MatchString(vbd.Userdevice) {
			return nil, fmt.Errorf("snapshot %s vbd %s: unexpected userdevice %q", record.UUID, vbd.UUID, vbd.Userdevice)
		}
		vdi, err := api.VDI.GetRecord(ctx, vbd.VDI)
		if err != nil {
			return nil, fmt.Errorf("get snapshot %s disk %s: %w", record.UUID, vbd.Userdevice, err)
		}
		disks = append(disks, disk{vbd: vbd, vdi: vdi})
	}
	return disks, nil
}

// backupDisk sends the disk's contents and returns once they have been
// read. Disks thus go one at a time, a failed download fails the backup, and
// Close never destroys a disk still being exported.
func (imp *Importer) backupDisk(ctx context.Context, records chan<- *integration.Record, d disk) error {
	name := "disk." + diskFormat
	size := int64(d.vdi.VirtualSize)
	contents := newDoneReader(integration.NewLazyReader(func() (io.ReadCloser, error) {
		return imp.transfer.ExportRawVDI(ctx, d.vdi.UUID, size)
	}))
	err := sendRecord(ctx, records, &integration.Record{
		Pathname: path.Join("/block-storage", "disk-"+d.vbd.Userdevice, name),
		FileInfo: integration.FileInfo{Lname: name, Lsize: size, Lmode: 0o600, LmodTime: time.Now()},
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
