package instance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
)

// metadataVersion is bumped when the keys of the import metadata change
// meaning.
const metadataVersion = "1"

// importMetadata returns server metadata that are critical to know up front during a restore
func importMetadata(vmSnap vmSnapshot) (map[string]string, error) {
	vm := vmSnap.VM
	tags := vm.Tags
	if tags == nil {
		tags = []string{}
	}
	// Tags may hold commas, so they go as a JSON array.
	encodedTags, err := json.Marshal(tags)
	if err != nil {
		return nil, fmt.Errorf("encode tags: %w", err)
	}

	// XAPI boots with BIOS when firmware is unset; PV guests leave it unset.
	firmware := vm.HVMBootParams["firmware"]
	if firmware == "" {
		firmware = "bios"
	}

	meta := map[string]string{
		"version":            metadataVersion,
		"vm_uuid":            vm.UUID,
		"firmware":           firmware,
		"vcpus_max":          strconv.FormatInt(int64(vm.VCPUsMax), 10),
		"vcpus_at_startup":   strconv.FormatInt(int64(vm.VCPUsAtStartup), 10),
		"memory_static_min":  strconv.FormatInt(int64(vm.MemoryStaticMin), 10),
		"memory_static_max":  strconv.FormatInt(int64(vm.MemoryStaticMax), 10),
		"memory_dynamic_min": strconv.FormatInt(int64(vm.MemoryDynamicMin), 10),
		"memory_dynamic_max": strconv.FormatInt(int64(vm.MemoryDynamicMax), 10),
		"power_state":        vm.PowerState,
		"consistency":        string(vmSnap.Consistency),
		"tags":               string(encodedTags),
	}
	if v, ok := vm.Platform["secureboot"]; ok {
		meta["secureboot"] = v
	}
	if v, ok := vm.Platform["cores-per-socket"]; ok {
		meta["cores_per_socket"] = v
	}
	return meta, nil
}

// vmConfig returns the VM's record as XAPI sent it, using its Raw contents rather then what
// we have defined, which is a subset of all available parameters from a vm record
func vmConfig(vmSnap vmSnapshot) ([]byte, error) {
	var config bytes.Buffer
	if err := json.Indent(&config, vmSnap.VM.Raw, "", "  "); err != nil {
		return nil, fmt.Errorf("encode vm config: %w", err)
	}
	return config.Bytes(), nil
}
