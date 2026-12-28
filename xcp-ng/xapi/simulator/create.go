package simulator

import (
	"fmt"
	"slices"
)

// Fields XCP-ng 8.3 refuses to create an object without.
var (
	vmRequired = []string{
		"user_version", "is_a_template", "affinity", "memory_static_max", "memory_dynamic_max",
		"memory_dynamic_min", "memory_static_min", "VCPUs_params", "VCPUs_max", "VCPUs_at_startup",
		"actions_after_shutdown", "actions_after_reboot", "actions_after_crash", "PV_bootloader",
		"PV_kernel", "PV_ramdisk", "PV_args", "PV_bootloader_args", "PV_legacy_args",
		"HVM_boot_policy", "HVM_boot_params", "platform", "PCI_bus", "other_config", "recommendations",
	}
	vbdRequired = []string{
		"VM", "VDI", "userdevice", "bootable", "mode", "type", "empty", "other_config",
		"qos_algorithm_type", "qos_algorithm_params",
	}
	vifRequired = []string{
		"device", "network", "VM", "MAC", "MTU", "other_config", "qos_algorithm_type", "qos_algorithm_params",
	}
)

// vmOptional are the other fields VM.create takes from the record.
var vmOptional = []string{"name_label", "name_description", "tags", "NVRAM"}

// biosKeys are the BIOS strings XAPI lets users set.
var biosKeys = []string{
	"bios-vendor", "bios-version", "system-manufacturer", "system-product-name", "system-version",
	"system-serial-number", "baseboard-manufacturer", "baseboard-product-name", "baseboard-version",
	"baseboard-serial-number", "baseboard-asset-tag", "baseboard-location-in-chassis", "enclosure-asset-tag",
}

// newRecord returns the record to create an object from, once it has every
// required field.
func newRecord(params []any, required []string) (map[string]any, error) {
	record, ok := params[0].(map[string]any)
	if !ok {
		return nil, Error{"INTERNAL_ERROR", "Failure(\"Expected a record\")"}
	}
	for _, field := range required {
		if _, ok := record[field]; !ok {
			return nil, Error{"INTERNAL_ERROR", fmt.Sprintf("Server_helpers.Dispatcher_FieldNotFound(%q)", field)}
		}
	}
	return record, nil
}

// known drops the fields of record that the class does not model.
func known(class string, record map[string]any) map[string]any {
	out := map[string]any{}
	for field := range defaults[class]() {
		if v, ok := record[field]; ok {
			out[field] = v
		}
	}
	return out
}

func (s *Simulator) vmCreate(_ string, params []any) (any, error) {
	record, err := newRecord(params, vmRequired)
	if err != nil {
		return nil, err
	}
	fields := map[string]any{
		"uuid": newUUID(), "power_state": "Halted", "allowed_operations": []any{"start", "snapshot", "destroy"},
	}
	for _, field := range slices.Concat(vmRequired, vmOptional) {
		if v, ok := record[field]; ok {
			fields[field] = v
		}
	}
	merged, err := merge(vmDefaults(), fields)
	if err != nil {
		return nil, err
	}
	return s.add("VM", merged), nil
}

func (s *Simulator) vmSetBIOSStrings(_ string, params []any) (any, error) {
	ref, err := stringParam(params, 0)
	if err != nil {
		return nil, err
	}
	vm, err := s.get("VM", ref)
	if err != nil {
		return nil, err
	}
	if current, _ := vm.fields["bios_strings"].(map[string]any); len(current) > 0 {
		return nil, Error{"VM_BIOS_STRINGS_ALREADY_SET"}
	}
	values, _ := params[1].(map[string]any)
	for key, v := range values {
		if !slices.Contains(biosKeys, key) {
			return nil, Error{"INVALID_VALUE", key, "Unknown key"}
		}
		if v == "" {
			return nil, Error{"INVALID_VALUE", key, "Value provided is empty"}
		}
	}
	vm.fields["bios_strings"] = values
	return "", nil
}

func (s *Simulator) vbdCreate(_ string, params []any) (any, error) {
	return s.createDevice("VBD", "userdevice", params, vbdRequired, map[string]string{"VM": "VM", "VDI": "VDI"}, s.link)
}

func (s *Simulator) vifCreate(_ string, params []any) (any, error) {
	return s.createDevice("VIF", "device", params, vifRequired, map[string]string{"VM": "VM", "network": "network"}, s.linkVIF)
}

// createDevice adds a VBD or VIF in a free slot of its VM. refs maps the
// fields that must name an existing object to their class.
func (s *Simulator) createDevice(class, slot string, params []any, required []string, refs map[string]string, link func(string)) (any, error) {
	record, err := newRecord(params, required)
	if err != nil {
		return nil, err
	}
	for field, refClass := range refs {
		ref, _ := record[field].(string)
		if field == "VDI" && record["empty"] == true {
			continue
		}
		if _, err := s.get(refClass, ref); err != nil {
			return nil, err
		}
	}
	vm := s.objects[record["VM"].(string)]
	for _, ref := range vm.refs(class + "s") {
		if s.objects[ref].str(slot) == record[slot] {
			return nil, Error{"DEVICE_ALREADY_EXISTS", s.objects[ref].str(slot)}
		}
	}
	fields, err := merge(defaults[class](), known(class, record))
	if err != nil {
		return nil, err
	}
	fields["uuid"] = newUUID()
	fields["currently_attached"] = false
	ref := s.add(class, fields)
	link(ref)
	return ref, nil
}

// networkGetByNameLabel returns every network of that name, none being no
// error.
func (s *Simulator) networkGetByNameLabel(_ string, params []any) (any, error) {
	name, err := stringParam(params, 0)
	if err != nil {
		return nil, err
	}
	out := []any{}
	for ref, o := range s.objects {
		if o.class == "network" && o.str("name_label") == name {
			out = append(out, ref)
		}
	}
	return out, nil
}
