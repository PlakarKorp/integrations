package xenapi

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
)

type VMService struct {
	objects[VMRecord]
}

// VM.power_state values.
const (
	PowerStateHalted    = "Halted"
	PowerStatePaused    = "Paused"
	PowerStateRunning   = "Running"
	PowerStateSuspended = "Suspended"
)

// VMRecord holds the VM.get_record fields we use.
type VMRecord struct {
	// Raw is the record as XAPI sent it. We decode only some of its fields
	// for now, and a backup must keep them all for a restore to use later.
	Raw json.RawMessage `json:"-"`

	UUID            string `json:"uuid"`
	NameLabel       string `json:"name_label"`
	NameDescription string `json:"name_description"`
	PowerState      string `json:"power_state"`

	IsATemplate     bool `json:"is_a_template"`
	IsASnapshot     bool `json:"is_a_snapshot"`
	IsControlDomain bool `json:"is_control_domain"`

	AllowedOperations []string          `json:"allowed_operations"`
	Tags              []string          `json:"tags"`
	OtherConfig       map[string]string `json:"other_config"`
	// BlockedOperations holds the reason XAPI gives for refusing each.
	BlockedOperations map[string]string `json:"blocked_operations"`

	VBDs         []VBDRef        `json:"VBDs"`
	VIFs         []VIFRef        `json:"VIFs"`
	VTPMs        []string        `json:"VTPMs"`
	GuestMetrics GuestMetricsRef `json:"guest_metrics"`

	VCPUsMax         xapi.Int64 `json:"VCPUs_max"`
	VCPUsAtStartup   xapi.Int64 `json:"VCPUs_at_startup"`
	MemoryStaticMin  xapi.Int64 `json:"memory_static_min"`
	MemoryStaticMax  xapi.Int64 `json:"memory_static_max"`
	MemoryDynamicMin xapi.Int64 `json:"memory_dynamic_min"`
	MemoryDynamicMax xapi.Int64 `json:"memory_dynamic_max"`

	HVMBootParams map[string]string `json:"HVM_boot_params"`
	Platform      map[string]string `json:"platform"`
	NVRAM         map[string]string `json:"NVRAM"`
	BIOSStrings   map[string]string `json:"bios_strings"`
}

// UnmarshalJSON decodes the fields we use and keeps the whole record in Raw.
func (vm *VMRecord) UnmarshalJSON(b []byte) error {
	type plain VMRecord
	if err := json.Unmarshal(b, (*plain)(vm)); err != nil {
		return err
	}
	vm.Raw = append(json.RawMessage(nil), b...)
	return nil
}

// IsRegularVM reports whether the record is a VM proper, not a template,
// a snapshot or dom0.
func (vm VMRecord) IsRegularVM() bool {
	return !vm.IsATemplate && !vm.IsASnapshot && !vm.IsControlDomain
}

// CanSnapshot reports whether the VM may be snapshotted right now.
func (vm VMRecord) CanSnapshot() bool {
	return vm.IsRegularVM() && slices.Contains(vm.AllowedOperations, "snapshot")
}

// Snapshot takes a snapshot of vm named name and returns its ref.
func (s VMService) Snapshot(ctx context.Context, vm VMRef, name string) (VMRef, error) {
	var ref VMRef
	err := s.rpc.Call(ctx, "VM.snapshot", &ref, vm, name)
	return ref, err
}

// Create adds a halted VM without drives or NICs from a VM record. XAPI wants
// most fields to be there, sets the uuid itself and ignores what does not
// describe the VM, such as its power state.
func (s VMService) Create(ctx context.Context, record map[string]json.RawMessage) (VMRef, error) {
	var ref VMRef
	err := s.rpc.Call(ctx, "VM.create", &ref, record)
	return ref, err
}

// SetBIOSStrings sets the BIOS strings of a VM that has none. XAPI refuses
// empty values and keys other than bios-*, system-*, baseboard-* and
// enclosure-asset-tag.
func (s VMService) SetBIOSStrings(ctx context.Context, vm VMRef, strings map[string]string) error {
	return s.rpc.Call(ctx, "VM.set_bios_strings", nil, vm, strings)
}

// Start boots a halted VM, on a host XAPI picks.
func (s VMService) Start(ctx context.Context, vm VMRef) error {
	const startPaused, force = false, false
	return s.rpc.Call(ctx, "VM.start", nil, vm, startPaused, force)
}

// CleanShutdown asks the guest to shut down. The task, for the caller to
// destroy, ends once the VM is halted, and fails if the guest cannot be asked.
func (s VMService) CleanShutdown(ctx context.Context, vm VMRef) (TaskRef, error) {
	var ref TaskRef
	err := s.rpc.Call(ctx, "Async.VM.clean_shutdown", &ref, vm)
	return ref, err
}

// HardShutdown is CleanShutdown, but cuts the power instead of asking.
func (s VMService) HardShutdown(ctx context.Context, vm VMRef) (TaskRef, error) {
	var ref TaskRef
	err := s.rpc.Call(ctx, "Async.VM.hard_shutdown", &ref, vm)
	return ref, err
}

// Destroy removes the VM object. Its VDIs are left behind: destroy them
// separately.
func (s VMService) Destroy(ctx context.Context, vm VMRef) error {
	return s.rpc.Call(ctx, "VM.destroy", nil, vm)
}

// AddToOtherConfig sets a key of the VM's other_config. It fails with
// MAP_DUPLICATE_KEY if the key is there already.
func (s VMService) AddToOtherConfig(ctx context.Context, vm VMRef, key, value string) error {
	return s.rpc.Call(ctx, "VM.add_to_other_config", nil, vm, key, value)
}

// RemoveFromOtherConfig removes a key of the VM's other_config, if it is
// there.
func (s VMService) RemoveFromOtherConfig(ctx context.Context, vm VMRef, key string) error {
	return s.rpc.Call(ctx, "VM.remove_from_other_config", nil, vm, key)
}

// BlockOperation makes XAPI refuse an operation on the VM, such as "start",
// even a forced one. It fails with MAP_DUPLICATE_KEY if it is blocked already.
func (s VMService) BlockOperation(ctx context.Context, vm VMRef, operation, reason string) error {
	return s.rpc.Call(ctx, "VM.add_to_blocked_operations", nil, vm, operation, reason)
}

// UnblockOperation undoes BlockOperation.
func (s VMService) UnblockOperation(ctx context.Context, vm VMRef, operation string) error {
	return s.rpc.Call(ctx, "VM.remove_from_blocked_operations", nil, vm, operation)
}
