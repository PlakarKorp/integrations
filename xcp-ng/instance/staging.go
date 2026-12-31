package instance

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

// RestoreTag is set in other_config of every disk a restore creates: one
// that no VM uses was left behind by a restore that could not clean up.
const RestoreTag = "plakar-restore"

// Staging writes backed up disks to new disks of one SR, before any VM uses
// them.
type Staging struct {
	api      *xenapi.Client
	transfer *transfer.HTTP
	sr       xenapi.SRRef
	srUUID   string
	// free is what is left on the SR for the disks still to come.
	free  int64
	disks []xenapi.VDIRef
}

// NewStaging stages disks on the SR with the given UUID, or on the pool's
// default one if srUUID is empty.
func NewStaging(ctx context.Context, api *xenapi.Client, xfer *transfer.HTTP, srUUID string) (*Staging, error) {
	var sr xenapi.SRRef
	var err error
	if srUUID != "" {
		sr, err = api.SR.GetByUUID(ctx, srUUID)
	} else {
		var pool xenapi.PoolRecord
		pool, err = api.Pool.Get(ctx)
		sr = pool.DefaultSR
	}
	if err != nil {
		return nil, fmt.Errorf("find sr: %w", err)
	}
	if sr.IsNull() {
		return nil, errors.New("the pool has no default sr: set sr_uuid")
	}
	record, err := api.SR.GetRecord(ctx, sr)
	if err != nil {
		return nil, fmt.Errorf("get sr: %w", err)
	}
	free, err := api.SR.FreeSpace(ctx, sr)
	if err != nil {
		return nil, fmt.Errorf("get free space of sr %s: %w", record.UUID, err)
	}
	return &Staging{api: api, transfer: xfer, sr: sr, srUUID: record.UUID, free: free}, nil
}

// Write creates a disk of size bytes and fills it from r, which must hold
// exactly as many.
func (s *Staging) Write(ctx context.Context, name string, size int64, r io.Reader) (xenapi.VDIRef, error) {
	// Even a thin SR needs room for the whole disk: how much of it is zeros is
	// not known yet, and the SR would fill up under the VMs already on it.
	free, err := s.api.SR.FreeSpace(ctx, s.sr)
	if err != nil {
		return "", fmt.Errorf("get free space of sr %s: %w", s.srUUID, err)
	}
	// XAPI may not count the last disks yet.
	s.free = min(s.free, free)
	if size > s.free {
		return "", fmt.Errorf("sr %s has %d bytes free, disk needs %d", s.srUUID, s.free, size)
	}
	vdi, err := s.api.VDI.Create(ctx, xenapi.NewVDI{
		NameLabel:   name,
		SR:          s.sr,
		VirtualSize: size,
		OtherConfig: map[string]string{RestoreTag: "true"},
	})
	if err != nil {
		return "", fmt.Errorf("create disk: %w", err)
	}
	s.disks = append(s.disks, vdi)
	s.free -= size
	if err := s.transfer.ImportRawVDI(ctx, vdi, size, r); err != nil {
		return "", err
	}
	return vdi, nil
}

// Destroy removes every disk written so far.
func (s *Staging) Destroy(ctx context.Context) error {
	var errs []error
	for _, vdi := range s.disks {
		if err := retry(func() error { return s.api.VDI.Destroy(ctx, vdi) }); err != nil {
			errs = append(errs, fmt.Errorf("destroy disk: %w", err))
		}
	}
	return errors.Join(errs...)
}
