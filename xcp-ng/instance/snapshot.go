package instance

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/xenapi"
)

// SnapshotPrefix starts the name of every snapshot we take, so snapshots
// left behind by a crashed run can be found and removed.
const SnapshotPrefix = "Plakar-Backup-"

const destroyAttempts = 3

// retryDelay is the pause between destroy attempts. Tests shorten it.
var retryDelay = 2 * time.Second

// snapshot takes a snapshot of the VM with the given UUID.
func snapshot(ctx context.Context, api *xenapi.Client, vmUUID string) (xenapi.VMRef, error) {
	vm, err := api.VM.GetByUUID(ctx, vmUUID)
	if err != nil {
		return "", fmt.Errorf("find vm %s: %w", vmUUID, err)
	}
	record, err := api.VM.GetRecord(ctx, vm)
	if err != nil {
		return "", fmt.Errorf("get vm %s: %w", vmUUID, err)
	}
	if !record.IsRegularVM() {
		return "", fmt.Errorf("vm %s is a template, a snapshot or dom0", vmUUID)
	}
	if !record.CanSnapshot() {
		return "", fmt.Errorf("vm %s cannot be snapshotted right now, allowed operations: %v", vmUUID, record.AllowedOperations)
	}

	name := SnapshotPrefix + time.Now().UTC().Format(time.RFC3339)
	snap, err := api.VM.Snapshot(ctx, vm, name)
	if err != nil {
		return "", fmt.Errorf("snapshot vm %s: %w", vmUUID, err)
	}
	return snap, nil
}

// destroySnapshot removes a snapshot and its disks. VM.destroy alone would
// leave the snapshot VDIs behind, taking up space in the SR.
func destroySnapshot(ctx context.Context, api *xenapi.Client, snap xenapi.VMRef) error {
	record, err := api.VM.GetRecord(ctx, snap)
	if err != nil {
		return fmt.Errorf("get snapshot: %w", err)
	}
	// Guard against destroying the VM itself if a wrong ref gets here.
	if !record.IsASnapshot {
		return fmt.Errorf("refusing to destroy %s: not a snapshot", record.UUID)
	}

	// Disks go first: once the VM record is gone, nothing ties them to the
	// snapshot. Only disks belong to the snapshot: a CD VBD points to a
	// shared ISO.
	var errs []error
	for _, vbdRef := range record.VBDs {
		vbd, err := api.VBD.GetRecord(ctx, vbdRef)
		if err != nil {
			errs = append(errs, fmt.Errorf("get snapshot %s vbd: %w", record.UUID, err))
			continue
		}
		if vbd.Type != xenapi.VBDTypeDisk || vbd.VDI.IsNull() {
			continue
		}
		err = retry(ctx, func() error { return api.VDI.Destroy(ctx, vbd.VDI) })
		if err != nil {
			errs = append(errs, fmt.Errorf("destroy snapshot %s vdi: %w", record.UUID, err))
		}
	}
	// Keep the VM record over leftover disks so they can still be found by
	// the snapshot name.
	if len(errs) > 0 {
		return fmt.Errorf("snapshot %s (%s) kept: %w", record.UUID, record.NameLabel, errors.Join(errs...))
	}

	err = retry(ctx, func() error { return api.VM.Destroy(ctx, snap) })
	if err != nil {
		return fmt.Errorf("destroy snapshot %s: %w", record.UUID, err)
	}
	return nil
}

func retry(ctx context.Context, fn func() error) error {
	var err error
	for attempt := range destroyAttempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return errors.Join(err, ctx.Err())
			case <-time.After(retryDelay):
			}
		}
		if err = fn(); err == nil {
			return nil
		}
	}
	return err
}
