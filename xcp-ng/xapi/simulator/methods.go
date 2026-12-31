package simulator

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// vmSnapshot follows xapi_vm_snapshot.ml: the snapshot is a halted copy of
// the VM's config; each disk gets a new VDI linked to its source by
// snapshot_of, CD drives keep pointing to the same ISO, and empty drives stay
// empty. VIFs are copied onto the same networks, with the same MAC.
func (s *Simulator) vmSnapshot(_ string, params []any) (any, error) {
	vmRef, err := stringParam(params, 0)
	if err != nil {
		return nil, err
	}
	name, err := stringParam(params, 1)
	if err != nil {
		return nil, err
	}
	vm, err := s.get("VM", vmRef)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(vm.refs("allowed_operations"), "snapshot") {
		return nil, Error{"OPERATION_NOT_ALLOWED", "snapshot not in allowed_operations of " + vmRef}
	}

	now := xapiTime(time.Now())
	fields := vm.record()
	fields["uuid"] = newUUID()
	fields["name_label"] = name
	fields["is_a_snapshot"] = true
	fields["is_a_template"] = true
	fields["snapshot_of"] = vmRef
	fields["snapshot_info"] = map[string]any{
		"disk-snapshot-type":      "crash_consistent",
		"power-state-at-snapshot": vm.str("power_state"),
	}
	fields["snapshots"] = []any{}
	fields["snapshot_time"] = now
	fields["power_state"] = "Halted"
	fields["resident_on"] = NullRef
	fields["domid"] = json.Number("-1")
	fields["allowed_operations"] = []any{"destroy", "metadata_export", "export", "revert", "copy", "clone"}
	fields["VBDs"] = []any{}
	fields["VIFs"] = []any{}
	snapRef := s.add("VM", fields)
	vm.appendRef("snapshots", snapRef)

	for _, vbdRef := range vm.refs("VBDs") {
		vbd := s.objects[vbdRef]
		vbdFields := vbd.record()
		vbdFields["uuid"] = newUUID()
		vbdFields["VM"] = snapRef
		vbdFields["currently_attached"] = false

		vdi, ok := s.objects[vbd.str("VDI")]
		if ok && vbd.str("type") == "Disk" {
			vbdFields["VDI"] = s.snapshotVDI(vbd.str("VDI"), vdi, now)
		}
		s.link(s.add("VBD", vbdFields))
	}

	for _, vifRef := range vm.refs("VIFs") {
		vifFields := s.objects[vifRef].record()
		vifFields["uuid"] = newUUID()
		vifFields["VM"] = snapRef
		vifFields["currently_attached"] = false
		s.linkVIF(s.add("VIF", vifFields))
	}
	return snapRef, nil
}

// snapshotVDI copies a disk for a snapshot and returns the copy's ref. The
// copy shares the source's contents.
func (s *Simulator) snapshotVDI(srcRef string, src *object, now string) string {
	fields := src.record()
	fields["uuid"] = newUUID()
	fields["location"] = fields["uuid"]
	fields["is_a_snapshot"] = true
	fields["snapshot_of"] = srcRef
	fields["allowed_operations"] = []any{"copy", "generate_config", "clone", "forget", "update", "resize", "snapshot", "destroy"}
	fields["snapshots"] = []any{}
	fields["snapshot_time"] = now
	fields["VBDs"] = []any{}
	ref := s.add("VDI", fields)
	s.objects[ref].contents = src.contents
	src.appendRef("snapshots", ref)
	if sr, ok := s.objects[src.str("SR")]; ok {
		sr.appendRef("VDIs", ref)
	}
	return ref
}

// vmStart boots the VM and attaches its drives and VIFs.
func (s *Simulator) vmStart(_ string, params []any) (any, error) {
	ref, err := stringParam(params, 0)
	if err != nil {
		return nil, err
	}
	vm, err := s.get("VM", ref)
	if err != nil {
		return nil, err
	}
	if state := vm.str("power_state"); state != "Halted" {
		return nil, Error{"VM_BAD_POWER_STATE", ref, "halted", strings.ToLower(state)}
	}
	if err := checkBlocked(vm, ref, "start"); err != nil {
		return nil, err
	}
	vm.fields["power_state"] = "Running"
	vm.fields["resident_on"] = s.Master.Ref
	for _, device := range slices.Concat(vm.refs("VBDs"), vm.refs("VIFs")) {
		s.objects[device].fields["currently_attached"] = true
	}
	return "", nil
}

// vmShutdown halts a running VM: its guest always complies.
func vmShutdown(operation string) func(*Simulator, string, []any) (any, error) {
	return func(s *Simulator, _ string, params []any) (any, error) {
		ref, err := stringParam(params, 0)
		if err != nil {
			return nil, err
		}
		vm, err := s.get("VM", ref)
		if err != nil {
			return nil, err
		}
		if state := vm.str("power_state"); state != "Running" {
			return nil, Error{"VM_BAD_POWER_STATE", ref, "running", strings.ToLower(state)}
		}
		if err := checkBlocked(vm, ref, operation); err != nil {
			return nil, err
		}
		vm.fields["power_state"] = "Halted"
		vm.fields["resident_on"] = "OpaqueRef:NULL"
		for _, device := range slices.Concat(vm.refs("VBDs"), vm.refs("VIFs")) {
			s.objects[device].fields["currently_attached"] = false
		}
		return "", nil
	}
}

// checkBlocked fails if the VM's blocked_operations has the operation.
func checkBlocked(vm *object, ref, operation string) error {
	if blocked, ok := vm.fields["blocked_operations"].(map[string]any); ok {
		if reason, ok := blocked[operation].(string); ok {
			return Error{"OPERATION_BLOCKED", ref, reason}
		}
	}
	return nil
}

// vmDestroy removes the VM, its VBDs and its VIFs. VDIs stay: XAPI leaves
// disks to VDI.destroy.
func (s *Simulator) vmDestroy(_ string, params []any) (any, error) {
	ref, err := stringParam(params, 0)
	if err != nil {
		return nil, err
	}
	vm, err := s.get("VM", ref)
	if err != nil {
		return nil, err
	}
	if state := vm.str("power_state"); state != "Halted" && state != "Suspended" {
		return nil, Error{"VM_BAD_POWER_STATE", ref, "halted", strings.ToLower(state)}
	}
	for _, vbdRef := range vm.refs("VBDs") {
		if vdi, ok := s.objects[s.objects[vbdRef].str("VDI")]; ok {
			vdi.removeRef("VBDs", vbdRef)
		}
		s.remove(vbdRef)
	}
	for _, vifRef := range vm.refs("VIFs") {
		if network, ok := s.objects[s.objects[vifRef].str("network")]; ok {
			network.removeRef("VIFs", vifRef)
		}
		s.remove(vifRef)
	}
	if parent, ok := s.objects[vm.str("snapshot_of")]; ok {
		parent.removeRef("snapshots", ref)
	}
	s.remove(ref)
	return "", nil
}

// vbdDestroy unplugs a drive from a VM that is not running. The VDI stays.
func (s *Simulator) vbdDestroy(_ string, params []any) (any, error) {
	ref, err := stringParam(params, 0)
	if err != nil {
		return nil, err
	}
	vbd, err := s.get("VBD", ref)
	if err != nil {
		return nil, err
	}
	vm := s.objects[vbd.str("VM")]
	if vbd.bool("currently_attached") {
		return nil, Error{"OPERATION_NOT_ALLOWED", fmt.Sprintf("VBD '%s' still attached to '%s'", vbd.str("uuid"), vm.str("uuid"))}
	}
	vm.removeRef("VBDs", ref)
	if vdi, ok := s.objects[vbd.str("VDI")]; ok {
		vdi.removeRef("VBDs", ref)
	}
	s.remove(ref)
	return "", nil
}

// vdiCreate adds an empty disk from a record without uuid.
func (s *Simulator) vdiCreate(_ string, params []any) (any, error) {
	record, ok := params[0].(map[string]any)
	if !ok {
		return nil, Error{"INTERNAL_ERROR", "Failure(\"Expected a VDI record\")"}
	}
	fields, err := merge(vdiDefaults(), record)
	if err != nil {
		return nil, err
	}
	srRef, _ := fields["SR"].(string)
	sr, err := s.get("SR", srRef)
	if err != nil {
		return nil, err
	}
	fields["uuid"] = newUUID()
	fields["location"] = fields["uuid"]
	ref := s.add("VDI", fields)
	sr.appendRef("VDIs", ref)
	return ref, nil
}

// vdiDestroy removes the VDI and the VBDs that point to it, unless one of
// them has it attached.
func (s *Simulator) vdiDestroy(_ string, params []any) (any, error) {
	ref, err := stringParam(params, 0)
	if err != nil {
		return nil, err
	}
	vdi, err := s.get("VDI", ref)
	if err != nil {
		return nil, err
	}
	vbds := vdi.refs("VBDs")
	for _, vbdRef := range vbds {
		if s.objects[vbdRef].bool("currently_attached") {
			return nil, Error{"VDI_IN_USE", ref, "destroy"}
		}
	}
	for _, vbdRef := range vbds {
		if vm, ok := s.objects[s.objects[vbdRef].str("VM")]; ok {
			vm.removeRef("VBDs", vbdRef)
		}
		s.remove(vbdRef)
	}
	if parent, ok := s.objects[vdi.str("snapshot_of")]; ok {
		parent.removeRef("snapshots", ref)
	}
	if sr, ok := s.objects[vdi.str("SR")]; ok {
		sr.removeRef("VDIs", ref)
	}
	s.remove(ref)
	return "", nil
}

func (s *Simulator) taskCreate(_ string, params []any) (any, error) {
	label, err := stringParam(params, 0)
	if err != nil {
		return nil, err
	}
	description, err := stringParam(params, 1)
	if err != nil {
		return nil, err
	}
	fields, err := merge(taskDefaults(), map[string]any{
		"name_label": label, "name_description": description, "created": xapiTime(time.Now()),
	})
	if err != nil {
		return nil, err
	}
	return s.add("task", fields), nil
}

// taskCancel marks a pending task as cancelled. Unlike XAPI, it does so at
// once, and the call behind the task goes on.
func (s *Simulator) taskCancel(_ string, params []any) (any, error) {
	ref, err := stringParam(params, 0)
	if err != nil {
		return nil, err
	}
	task, err := s.get("task", ref)
	if err != nil {
		return nil, err
	}
	if task.str("status") == "pending" {
		task.fields["status"] = "cancelled"
	}
	return "", nil
}

// taskDestroy removes the task once it is finished. As XAPI does, it leaves
// a pending one in place and answers as if it had worked.
func (s *Simulator) taskDestroy(_ string, params []any) (any, error) {
	ref, err := stringParam(params, 0)
	if err != nil {
		return nil, err
	}
	task, err := s.get("task", ref)
	if err != nil {
		return nil, err
	}
	if task.str("status") == "pending" {
		return "", nil
	}
	s.remove(ref)
	return "", nil
}
