package instance

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/xenapi"
)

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
	if !record.CanSnapshot() {
		return "", fmt.Errorf("vm %s cannot be snapshotted right now", vmUUID)
	}

	name := "plakar-" + time.Now().UTC().Format(time.RFC3339)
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

	// Collect the VDIs before VM.destroy removes the VBDs pointing to them.
	// Only disks belong to the snapshot: a CD VBD points to a shared ISO.
	var vdis []xenapi.VDIRef
	for _, vbdRef := range record.VBDs {
		vbd, err := api.VBD.GetRecord(ctx, vbdRef)
		if err != nil {
			return fmt.Errorf("get snapshot %s vbd: %w", record.UUID, err)
		}
		if vbd.Type == xenapi.VBDTypeDisk && !vbd.VDI.IsNull() {
			vdis = append(vdis, vbd.VDI)
		}
	}

	if err := api.VM.Destroy(ctx, snap); err != nil {
		return fmt.Errorf("destroy snapshot %s: %w", record.UUID, err)
	}
	var errs []error
	for _, vdi := range vdis {
		if err := api.VDI.Destroy(ctx, vdi); err != nil {
			errs = append(errs, fmt.Errorf("destroy snapshot %s vdi: %w", record.UUID, err))
		}
	}
	return errors.Join(errs...)
}
