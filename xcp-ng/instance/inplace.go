package instance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

// OldDisksKey is set in other_config of a VM while its disks are swapped, to
// the disks it had, as <slot>=<uuid>[,...]. It stays there if plakar dies
// half way.
const OldDisksKey = "plakar-old-disks"

// startOperations are blocked during the swap: the VM must not boot with some
// of its disks replaced.
var startOperations = []string{"start", "start_on"}

// inPlace replaces the disks of the VM a backup is from. The new disks are
// written next to the old ones, attached to nothing, and only then swapped in:
// whatever goes wrong before that, the VM is not touched.
type inPlace struct {
	api      *xenapi.Client
	transfer *transfer.HTTP
	vmUUID   string
	// deleteOrphans removes the replaced disks after the swap.
	deleteOrphans bool
	// shutdown allows shutting the VM down, forceShutdown to cut its power if
	// the guest does not comply. start starts it once restored.
	shutdown, forceShutdown, start bool

	restoreSource

	// Set by check, once nothing stands in the way of the restore.
	vm      xenapi.VMRef
	old     map[string]liveDisk // by slot
	staging map[xenapi.SRRef]*Staging

	blocked []string // the operations we blocked
	// stopping is set once we asked the VM to shut down.
	stopping bool
	// keep is set once the VM may use the new disks.
	keep bool
}

// liveDisk is a disk of the VM as it is on the pool.
type liveDisk struct {
	ref xenapi.VBDRef
	vbd xenapi.VBDRecord
	vdi xenapi.VDIRecord
}

// run restores the records, or leaves the VM as it was on error.
func (p *inPlace) run(ctx context.Context, records <-chan *integration.Record, results chan<- *integration.Result) (err error) {
	defer func() {
		if err != nil && !p.keep {
			// A cancelled restore must still clean up.
			if cleanupErr := p.destroyNewDisks(context.WithoutCancel(ctx)); cleanupErr != nil {
				err = fmt.Errorf("%w; %w", err, cleanupErr)
			}
		}
	}()
	if err := p.walk(ctx, records, results, p.writeDisk); err != nil {
		return err
	}
	if err := p.check(ctx); err != nil {
		return err
	}
	if err := p.checkDisks(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.swap(ctx); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	if p.start {
		if err := p.startVM(ctx); err != nil {
			// The old disks may be the way out, so they stay.
			return fmt.Errorf("the vm is restored, but not started: %w; the replaced disks are still there: %s", err, p.oldDisks())
		}
	}
	return p.dropOldDisks(ctx)
}

// check fails with everything that stands in the way of the restore, before
// anything is written.
func (p *inPlace) check(ctx context.Context) error {
	if p.staging != nil {
		return nil
	}
	if p.config == nil {
		return fmt.Errorf("no %s before the first disk: restore the whole backup", vmConfigPath)
	}
	if !strings.EqualFold(p.config.UUID, p.vmUUID) {
		return fmt.Errorf("the backup is of vm %s, not of the target vm %s", p.config.UUID, p.vmUUID)
	}
	if p.slots == nil {
		return fmt.Errorf("the backup has no %s, cannot tell whether a disk is missing: restore it to a new vm", disksPath)
	}
	if len(p.slots) == 0 {
		return errors.New("no disks in the backup")
	}
	var err error
	if p.vm, err = p.api.VM.GetByUUID(ctx, p.vmUUID); err != nil {
		return fmt.Errorf("find vm %s: %w", p.vmUUID, err)
	}
	record, err := p.api.VM.GetRecord(ctx, p.vm)
	if err != nil {
		return fmt.Errorf("get vm: %w", err)
	}

	var problems []error
	if !record.IsRegularVM() {
		problems = append(problems, errors.New("the target is a template, a snapshot or a control domain"))
	}
	running := record.PowerState == xenapi.PowerStateRunning
	if !running || !p.shutdown {
		if err := checkHalted(record); err != nil {
			if running {
				err = fmt.Errorf("%w, or set %s=true", err, shutdownParam)
			}
			problems = append(problems, err)
		}
	}
	if reason, ok := record.BlockedOperations["start"]; ok && (p.start || running && p.shutdown) {
		problems = append(problems, fmt.Errorf("the vm could not be started again, its blocked_operations has start: %s", reason))
	}
	if disks, ok := record.OtherConfig[OldDisksKey]; ok {
		problems = append(problems, fmt.Errorf("another restore is swapping the disks of the vm, or was cut off: its disks before that were %s, see %s in its other_config", disks, OldDisksKey))
	}
	if p.old, err = p.liveDisks(ctx); err != nil {
		return err
	}
	inBackup := map[string]bool{}
	for _, slot := range p.slots {
		inBackup[slot] = true
		if _, ok := p.old[slot]; !ok {
			problems = append(problems, fmt.Errorf("disk %s is in the backup, but not on the vm", slot))
		}
	}
	staging := map[xenapi.SRRef]*Staging{}
	for _, slot := range sortedSlots(p.old) {
		if !inBackup[slot] {
			problems = append(problems, fmt.Errorf("disk %s is on the vm, but not in the backup", slot))
			continue
		}
		if err := p.checkNotShared(ctx, slot, p.old[slot]); err != nil {
			problems = append(problems, err)
		}
		sr := p.old[slot].vdi.SR
		if staging[sr] != nil {
			continue
		}
		if staging[sr], err = p.newStaging(ctx, sr); err != nil {
			problems = append(problems, fmt.Errorf("disk %s: %w", slot, err))
		}
	}
	if err := joinLine(problems); err != nil {
		return err
	}
	p.staging = staging
	return nil
}

func checkHalted(vm xenapi.VMRecord) error {
	if vm.PowerState != xenapi.PowerStateHalted {
		return fmt.Errorf("the vm is %s, shut it down first", strings.ToLower(vm.PowerState))
	}
	return nil
}

// checkNotShared fails if something else uses the disk: it would go on with
// the old one, and the two would drift apart.
func (p *inPlace) checkNotShared(ctx context.Context, slot string, d liveDisk) error {
	vbds, err := p.api.VDI.VBDs(ctx, d.vbd.VDI)
	if err != nil {
		return fmt.Errorf("find who uses disk %s: %w", slot, err)
	}
	if len(vbds) > 1 {
		return fmt.Errorf("disk %s (%s) is attached to another vm too", slot, d.vdi.UUID)
	}
	return nil
}

func (p *inPlace) newStaging(ctx context.Context, sr xenapi.SRRef) (*Staging, error) {
	record, err := p.api.SR.GetRecord(ctx, sr)
	if err != nil {
		return nil, fmt.Errorf("get sr: %w", err)
	}
	return NewStaging(ctx, p.api, p.transfer, record.UUID)
}

// liveDisks returns the disks the VM has now, by slot, without CD and floppy
// drives.
func (p *inPlace) liveDisks(ctx context.Context) (map[string]liveDisk, error) {
	record, err := p.api.VM.GetRecord(ctx, p.vm)
	if err != nil {
		return nil, fmt.Errorf("get vm: %w", err)
	}
	disks := map[string]liveDisk{}
	for _, ref := range record.VBDs {
		vbd, err := p.api.VBD.GetRecord(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("get vbd: %w", err)
		}
		if vbd.Type != xenapi.VBDTypeDisk || vbd.VDI.IsNull() {
			continue
		}
		vdi, err := p.api.VDI.GetRecord(ctx, vbd.VDI)
		if err != nil {
			return nil, fmt.Errorf("get disk %s: %w", vbd.Userdevice, err)
		}
		disks[vbd.Userdevice] = liveDisk{ref: ref, vbd: vbd, vdi: vdi}
	}
	return disks, nil
}

// writeDisk writes the disk next to the one it replaces.
func (p *inPlace) writeDisk(ctx context.Context, slot string, d *restoreDisk, r io.Reader) error {
	if err := p.check(ctx); err != nil {
		return err
	}
	if d.metadata.Format != diskFormat {
		return fmt.Errorf("unsupported disk format %q", d.metadata.Format)
	}
	old, ok := p.old[slot]
	if !ok {
		return fmt.Errorf("disk %s is not in %s", slot, disksPath)
	}
	var err error
	d.vdi, err = p.staging[old.vdi.SR].Write(ctx, old.vdi.NameLabel, int64(d.metadata.SnapshotVDI.VirtualSize), r)
	return err
}

// swap puts the new disks in the slots of the old ones, once the VM is halted.
// On error it puts all the old ones back, and starts the VM again if it shut
// it down.
func (p *inPlace) swap(cancellable context.Context) error {
	// Stopping half way is worse than finishing.
	ctx := context.WithoutCancel(cancellable)
	log.Printf("xcp-ng: swapping the disks of vm %s, the old ones are %s", p.vmUUID, p.oldDisks())
	if err := p.api.VM.AddToOtherConfig(ctx, p.vm, OldDisksKey, p.oldDisks()); err != nil {
		if xapi.IsCode(err, "MAP_DUPLICATE_KEY") {
			return errors.New("another restore is swapping the disks of the vm")
		}
		return p.release(ctx, fmt.Errorf("record the old disks: %w", err))
	}
	if err := p.blockStart(ctx); err != nil {
		return p.release(ctx, err)
	}
	if err := p.shutDown(cancellable); err != nil {
		return p.release(ctx, err)
	}
	if err := p.checkUnchanged(ctx); err != nil {
		return p.release(ctx, err)
	}
	for _, slot := range sortedSlots(p.old) {
		if err := p.plug(ctx, slot, p.disks[slot].vdi); err != nil {
			err = fmt.Errorf("swap disk %s: %w", slot, err)
			if rollbackErr := p.rollback(ctx); rollbackErr != nil {
				// The VM stays blocked. Destroying a new disk would take it
				// off the VM, so they stay too.
				p.keep = true
				return fmt.Errorf("%w; put the old disks back by hand, they are %s: %w", err, p.oldDisks(), rollbackErr)
			}
			return p.release(ctx, err)
		}
	}
	p.keep = true
	if err := p.release(ctx, nil); err != nil {
		return fmt.Errorf("the disks are restored, but the vm cannot start yet: %w", err)
	}
	log.Printf("xcp-ng: restored the disks of vm %s", p.vmUUID)
	return nil
}

// blockStart keeps the VM off, once it is.
func (p *inPlace) blockStart(ctx context.Context) error {
	record, err := p.api.VM.GetRecord(ctx, p.vm)
	if err != nil {
		return fmt.Errorf("get vm: %w", err)
	}
	for _, operation := range startOperations {
		if _, ok := record.BlockedOperations[operation]; ok {
			continue // not ours to unblock
		}
		p.blocked = append(p.blocked, operation)
		reason := "plakar is swapping the disks of this vm, or was cut off doing so: see " + OldDisksKey + " in its other_config"
		if err := p.api.VM.BlockOperation(ctx, p.vm, operation, reason); err != nil {
			return fmt.Errorf("block the start of the vm: %w", err)
		}
	}
	return nil
}

// checkUnchanged checks nobody started the VM or changed its disks during the
// transfer.
func (p *inPlace) checkUnchanged(ctx context.Context) error {
	record, err := p.api.VM.GetRecord(ctx, p.vm)
	if err != nil {
		return fmt.Errorf("get vm: %w", err)
	}
	if err := checkHalted(record); err != nil {
		return err
	}
	disks, err := p.liveDisks(ctx)
	if err != nil {
		return err
	}
	same := len(disks) == len(p.old)
	for slot, d := range disks {
		same = same && d.ref == p.old[slot].ref
	}
	if !same {
		return errors.New("the disks of the vm were changed during the restore")
	}
	return nil
}

// release lets the VM start again, and does so if it failed with err after we
// shut it down. It returns err with what went wrong.
func (p *inPlace) release(ctx context.Context, err error) error {
	errs := []error{}
	if err != nil {
		errs = append(errs, err)
	}
	for _, operation := range p.blocked {
		if err := retry(func() error { return p.api.VM.UnblockOperation(ctx, p.vm, operation) }); err != nil {
			errs = append(errs, fmt.Errorf("remove %s from its blocked_operations: %w", operation, err))
		}
	}
	if err := retry(func() error { return p.api.VM.RemoveFromOtherConfig(ctx, p.vm, OldDisksKey) }); err != nil {
		errs = append(errs, fmt.Errorf("remove %s from its other_config: %w", OldDisksKey, err))
	}
	if err != nil && p.stopping {
		if err := p.startVM(ctx); err != nil {
			errs = append(errs, fmt.Errorf("start the vm again: %w", err))
		}
	}
	return joinLine(errs)
}

// plug puts vdi in the slot, with the settings of the old disk. It looks at
// what is there first: a call that failed may still have done its work.
func (p *inPlace) plug(ctx context.Context, slot string, vdi xenapi.VDIRef) error {
	disks, err := p.liveDisks(ctx)
	if err != nil {
		return err
	}
	if d, ok := disks[slot]; ok {
		if d.vbd.VDI == vdi {
			return nil
		}
		if err := p.api.VBD.Destroy(ctx, d.ref); err != nil {
			return fmt.Errorf("detach: %w", err)
		}
	}
	vbd := p.old[slot].vbd
	vbd.VDI = vdi
	if _, err := p.api.VBD.Create(ctx, vbd); err != nil {
		return fmt.Errorf("attach: %w", err)
	}
	return nil
}

// rollback puts every old disk back.
func (p *inPlace) rollback(ctx context.Context) error {
	var errs []error
	for _, slot := range sortedSlots(p.old) {
		if err := retry(func() error { return p.plug(ctx, slot, p.old[slot].vbd.VDI) }); err != nil {
			errs = append(errs, fmt.Errorf("disk %s: %w", slot, err))
		}
	}
	return joinLine(errs)
}

func (p *inPlace) oldDisks() string {
	var disks []string
	for _, slot := range sortedSlots(p.old) {
		disks = append(disks, slot+"="+p.old[slot].vdi.UUID)
	}
	return strings.Join(disks, ",")
}

// dropOldDisks removes the replaced disks, if asked to.
func (p *inPlace) dropOldDisks(ctx context.Context) error {
	if !p.deleteOrphans {
		log.Printf("xcp-ng: the replaced disks are still there: %s", p.oldDisks())
		return nil
	}
	var errs []error
	for _, slot := range sortedSlots(p.old) {
		if err := p.dropOldDisk(ctx, p.old[slot]); err != nil {
			errs = append(errs, fmt.Errorf("remove replaced disk %s: %w", p.old[slot].vdi.UUID, err))
		}
	}
	if err := joinLine(errs); err != nil {
		return fmt.Errorf("the vm is restored, but: %w", err)
	}
	return nil
}

func (p *inPlace) dropOldDisk(ctx context.Context, d liveDisk) error {
	// XAPI would take it off a halted VM without a word.
	vbds, err := p.api.VDI.VBDs(ctx, d.vbd.VDI)
	if err != nil {
		return err
	}
	if len(vbds) > 0 {
		return errors.New("a vm uses it")
	}
	return retry(func() error { return p.api.VDI.Destroy(ctx, d.vbd.VDI) })
}

// destroyNewDisks removes the disks of a failed restore.
func (p *inPlace) destroyNewDisks(ctx context.Context) error {
	var errs []error
	for _, staging := range p.staging {
		if err := staging.Destroy(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if err := joinLine(errs); err != nil {
		return fmt.Errorf("clean up, remove by hand: %w", err)
	}
	return nil
}
