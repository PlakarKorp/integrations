package instance

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"regexp"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

// settableBIOSStrings are the BIOS strings XAPI lets us set. It adds the
// others itself.
var settableBIOSStrings = regexp.MustCompile(`^(bios|system|baseboard)-|^enclosure-asset-tag$`)

// spawn creates a new VM from a backup, on a pool that may never have seen
// the original. The VM is left halted unless asked otherwise: the original
// may still be running, with the same MACs and addresses.
type spawn struct {
	api      *xenapi.Client
	transfer *transfer.HTTP
	opts     SpawnOptions

	restoreSource

	// Set by check, once nothing stands in the way of the restore.
	staging  *Staging
	networks []xenapi.NetworkRef // of each of nics, none to leave them out

	vm       xenapi.VMRef
	restored bool // vm is complete, and stays whatever happens next
}

// run restores the records, or leaves nothing behind on error.
func (s *spawn) run(ctx context.Context, records <-chan *integration.Record, results chan<- *integration.Result) (err error) {
	defer func() {
		if err != nil && !s.restored {
			// A cancelled restore must still clean up.
			if cleanupErr := s.cleanup(context.WithoutCancel(ctx)); cleanupErr != nil {
				err = fmt.Errorf("%w; %w", err, cleanupErr)
			}
		}
	}()
	if err := s.walk(ctx, records, results, s.writeDisk); err != nil {
		return err
	}
	if err := s.finish(ctx); err != nil {
		return err
	}
	return s.start(ctx)
}

// check fails with everything that stands in the way of the restore, before
// anything is written. The files at the root of the backup sort before the
// disks, so they are all there when the first one arrives.
func (s *spawn) check(ctx context.Context) error {
	if s.staging != nil {
		return nil
	}
	if s.config == nil {
		return fmt.Errorf("no %s before the first disk: restore the whole backup", vmConfigPath)
	}
	var problems []error
	if len(s.config.VTPMs) > 0 {
		problems = append(problems, errors.New("the vm has a virtual TPM, which is not part of the backup"))
	}
	if err := s.findNetworks(ctx); err != nil {
		problems = append(problems, err)
	} else if err := s.checkMACs(ctx); err != nil {
		problems = append(problems, err)
	}
	staging, err := NewStaging(ctx, s.api, s.transfer, s.opts.SRUUID)
	if err != nil {
		problems = append(problems, err)
	}
	if err := joinLine(problems); err != nil {
		return err
	}
	s.staging = staging
	return nil
}

// findNetworks looks up the network of every NIC on the target pool.
func (s *spawn) findNetworks(ctx context.Context) error {
	if s.opts.NICMode == NICModeRemove {
		return nil
	}
	if s.nics == nil {
		return fmt.Errorf("no %s before the first disk, so the vm's nics are not known: set %s=%s to restore without them", nicsPath, nicModeParam, NICModeRemove)
	}
	var problems []error
	for _, nic := range s.nics {
		network, err := s.findNetwork(ctx, nic.Network)
		if err != nil {
			problems = append(problems, fmt.Errorf("nic %s: %w", nic.VIF.Device, err))
		}
		s.networks = append(s.networks, network)
	}
	if len(problems) > 0 {
		problems = append(problems, fmt.Errorf("choose other networks with %s, or set %s=%s to restore without nics", mappingParam, nicModeParam, NICModeRemove))
	}
	return joinLine(problems)
}

// checkMACs fails if starting the VM would put a MAC twice on a network:
// XAPI lets it happen.
func (s *spawn) checkMACs(ctx context.Context) error {
	if !s.opts.StartVM || s.opts.NewMACs || s.opts.NICMode != NICModePreserve {
		return nil
	}
	vifs, err := s.api.VIF.GetAllRecords(ctx)
	if err != nil {
		return fmt.Errorf("list nics: %w", err)
	}
	var problems []error
	for i, network := range s.networks {
		mac := s.nics[i].VIF.MAC
		for j := range i {
			if s.networks[j] == network && strings.EqualFold(s.nics[j].VIF.MAC, mac) {
				problems = append(problems, fmt.Errorf("nics %s and %s have the same mac on the same network", s.nics[j].VIF.Device, s.nics[i].VIF.Device))
			}
		}
		for _, vif := range vifs {
			if vif.CurrentlyAttached && vif.Network == network && strings.EqualFold(vif.MAC, mac) {
				problems = append(problems, fmt.Errorf("nic %s: mac %s is in use by a running vm on its network", s.nics[i].VIF.Device, mac))
				break
			}
		}
	}
	if len(problems) > 0 {
		problems = append(problems, fmt.Errorf("set %s=false for new macs, or restore without start_vm", macParam))
	}
	return joinLine(problems)
}

// joinLine is errors.Join on one line, as plakar shows errors.
func joinLine(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	err := errs[0]
	for _, next := range errs[1:] {
		err = fmt.Errorf("%w; %w", err, next)
	}
	return err
}

// findNetwork returns the network the user chose, else the network itself on
// the pool it is from, else the only one of the same name.
func (s *spawn) findNetwork(ctx context.Context, network xenapi.NetworkRecord) (xenapi.NetworkRef, error) {
	if uuid := cmp.Or(s.opts.RecoveryNetwork, s.opts.NetworkMapping[network.UUID], s.opts.NetworkMapping[network.NameLabel]); uuid != "" {
		ref, err := s.api.Network.GetByUUID(ctx, uuid)
		if err != nil {
			return "", fmt.Errorf("find network %s, to use for %q: %w", uuid, network.NameLabel, err)
		}
		log.Printf("xcp-ng: using network %s for %q", uuid, network.NameLabel)
		return ref, nil
	}
	ref, err := s.api.Network.GetByUUID(ctx, network.UUID)
	if err == nil {
		return ref, nil
	}
	if !xapi.IsCode(err, "UUID_INVALID") {
		return "", fmt.Errorf("find network %q: %w", network.NameLabel, err)
	}
	refs, err := s.api.Network.GetByNameLabel(ctx, network.NameLabel)
	switch {
	case err != nil:
		return "", fmt.Errorf("find network %q: %w", network.NameLabel, err)
	case len(refs) == 0:
		return "", fmt.Errorf("no network %q (%s) on the pool", network.NameLabel, network.UUID)
	case len(refs) > 1:
		return "", fmt.Errorf("%d networks are named %q on the pool", len(refs), network.NameLabel)
	}
	log.Printf("xcp-ng: network %q (%s) is not on the pool, using the one of the same name", network.NameLabel, network.UUID)
	return refs[0], nil
}

func (s *spawn) writeDisk(ctx context.Context, _ string, d *restoreDisk, r io.Reader) error {
	if err := s.check(ctx); err != nil {
		return err
	}
	if d.metadata.Format != diskFormat {
		return fmt.Errorf("unsupported disk format %q", d.metadata.Format)
	}
	name := d.metadata.SnapshotVDI.NameLabel
	if d.metadata.VDI != nil {
		name = d.metadata.VDI.NameLabel
	}
	var err error
	d.vdi, err = s.staging.Write(ctx, name, int64(d.metadata.SnapshotVDI.VirtualSize), r)
	return err
}

// finish creates the VM, once all the disks are there.
func (s *spawn) finish(ctx context.Context) error {
	if err := s.check(ctx); err != nil {
		return err
	}
	if err := s.checkDisks(); err != nil {
		return err
	}
	slots := sortedSlots(s.disks)
	record, err := portableConfig(s.config.Raw)
	if err != nil {
		return err
	}
	if s.opts.VMName != "" {
		if record["name_label"], err = json.Marshal(s.opts.VMName); err != nil {
			return fmt.Errorf("encode vm name: %w", err)
		}
	}
	if s.opts.NewMACs {
		// XAPI derives MACs from this seed: with it, they would come out as
		// the original's if XAPI generated those too.
		otherConfig := maps.Clone(s.config.OtherConfig)
		delete(otherConfig, "mac_seed")
		if record["other_config"], err = json.Marshal(otherConfig); err != nil {
			return fmt.Errorf("encode other_config: %w", err)
		}
	}
	if s.vm, err = s.api.VM.Create(ctx, record); err != nil {
		return fmt.Errorf("create vm: %w", err)
	}
	bios := maps.Clone(s.config.BIOSStrings)
	maps.DeleteFunc(bios, func(key, value string) bool {
		return value == "" || !settableBIOSStrings.MatchString(key)
	})
	if len(bios) > 0 {
		if err := s.api.VM.SetBIOSStrings(ctx, s.vm, bios); err != nil {
			return fmt.Errorf("set bios strings: %w", err)
		}
	}
	for _, slot := range slots {
		vbd := s.disks[slot].metadata.VBD
		vbd.VM, vbd.VDI = s.vm, s.disks[slot].vdi
		if _, err := s.api.VBD.Create(ctx, vbd); err != nil {
			return fmt.Errorf("attach disk %s: %w", slot, err)
		}
	}
	for i, network := range s.networks {
		vif := s.nics[i].VIF
		if s.opts.NewMACs {
			vif.MAC = ""
		}
		if s.opts.NICMode == NICModeDisconnected {
			vif.LockingMode = xenapi.LockingModeDisabled
		}
		if _, err := s.api.VIF.Create(ctx, s.vm, network, vif); err != nil {
			return fmt.Errorf("create nic %s: %w", vif.Device, err)
		}
	}
	created, err := s.api.VM.GetRecord(ctx, s.vm)
	if err != nil {
		return fmt.Errorf("get vm: %w", err)
	}
	s.restored = true
	log.Printf("xcp-ng: restored vm %s as %s (%s), halted", s.config.UUID, created.UUID, created.NameLabel)
	return nil
}

// start starts the restored VM if asked to.
func (s *spawn) start(ctx context.Context) error {
	if !s.opts.StartVM {
		return nil
	}
	// The original may have been started during the transfer.
	err := s.checkMACs(ctx)
	if err == nil {
		err = s.api.VM.Start(ctx, s.vm)
	}
	if err != nil {
		return fmt.Errorf("the vm is restored, but not started: %w", err)
	}
	log.Printf("xcp-ng: started the restored vm")
	return nil
}

// portableConfig returns the VM record without its refs: they name objects
// of the pool the backup is from.
func portableConfig(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var record map[string]json.RawMessage
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, fmt.Errorf("decode vm config: %w", err)
	}
	for field, value := range record {
		if strings.HasPrefix(string(value), `"OpaqueRef:`) {
			record[field] = json.RawMessage(`"` + xenapi.NullRef + `"`)
		}
	}
	return record, nil
}

// cleanup removes the VM and the disks of a failed restore.
func (s *spawn) cleanup(ctx context.Context) error {
	var errs []error
	if !s.vm.IsNull() {
		if err := retry(func() error { return s.api.VM.Destroy(ctx, s.vm) }); err != nil {
			errs = append(errs, fmt.Errorf("destroy vm: %w", err))
		}
	}
	if s.staging != nil {
		if err := s.staging.Destroy(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if err := joinLine(errs); err != nil {
		return fmt.Errorf("clean up, remove by hand: %w", err)
	}
	return nil
}
