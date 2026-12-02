package simulator

// Default records, before the builders apply what a test sets. They are
// hand-written subsets of what XCP-ng 8.3 sends; every field our code reads
// must be here so a missing one does not decode as a silent zero.

func vmDefaults() map[string]any {
	return map[string]any{
		"uuid":               "",
		"name_label":         "vm",
		"name_description":   "",
		"power_state":        "Running",
		"is_a_template":      false,
		"is_a_snapshot":      false,
		"is_control_domain":  false,
		"snapshot_of":        NullRef,
		"snapshots":          []any{},
		"snapshot_time":      epoch,
		"snapshot_info":      map[string]any{},
		"allowed_operations": []any{"snapshot", "clean_shutdown", "clean_reboot", "hard_shutdown", "hard_reboot", "suspend", "pause"},
		"current_operations": map[string]any{},
		"tags":               []any{},
		"other_config":       map[string]any{},
		"VBDs":               []any{},
		"VIFs":               []any{},
		"guest_metrics":      NullRef,
		"resident_on":        NullRef,
		"affinity":           NullRef,
		"domid":              -1,
		"VCPUs_max":          1,
		"VCPUs_at_startup":   1,
		"VCPUs_params":       map[string]any{},
		"memory_static_min":  1 << 30,
		"memory_static_max":  1 << 30,
		"memory_dynamic_min": 1 << 30,
		"memory_dynamic_max": 1 << 30,
		"HVM_boot_policy":    "BIOS order",
		"HVM_boot_params":    map[string]any{"order": "cd", "firmware": "bios"},
		"platform": map[string]any{
			"device-model": "qemu-upstream-compat",
			"viridian":     "false",
			"timeoffset":   "0",
			"nx":           "true",
			"acpi":         "1",
			"apic":         "true",
			"pae":          "true",
			"hpet":         "true",
		},
		"PV_bootloader": "",
		"PV_kernel":     "",
		"PV_ramdisk":    "",
		"PV_args":       "",
		"NVRAM":         map[string]any{},
		"bios_strings":  map[string]any{},
	}
}

func vbdDefaults() map[string]any {
	return map[string]any{
		"uuid":               "",
		"VM":                 NullRef,
		"VDI":                NullRef,
		"type":               "Disk",
		"userdevice":         "0",
		"device":             "",
		"bootable":           false,
		"mode":               "RW",
		"unpluggable":        true,
		"empty":              false,
		"currently_attached": false,
		"storage_lock":       false,
		"other_config":       map[string]any{},
		"allowed_operations": []any{},
		"current_operations": map[string]any{},
	}
}

func vdiDefaults() map[string]any {
	return map[string]any{
		"uuid":                 "",
		"name_label":           "disk",
		"name_description":     "",
		"type":                 "user",
		"virtual_size":         0,
		"physical_utilisation": 0,
		"location":             "",
		"sm_config":            map[string]any{},
		"SR":                   NullRef,
		"VBDs":                 []any{},
		"is_a_snapshot":        false,
		"snapshot_of":          NullRef,
		"snapshots":            []any{},
		"snapshot_time":        epoch,
		"read_only":            false,
		"sharable":             false,
		"managed":              true,
		"missing":              false,
		"other_config":         map[string]any{},
		"xenstore_data":        map[string]any{},
		"tags":                 []any{},
		"allowed_operations":   []any{"clone", "copy", "destroy", "snapshot"},
		"current_operations":   map[string]any{},
	}
}

func srDefaults() map[string]any {
	return map[string]any{
		"uuid":                 "",
		"name_label":           "sr",
		"name_description":     "",
		"type":                 "ext",
		"content_type":         "user",
		"shared":               false,
		"VDIs":                 []any{},
		"PBDs":                 []any{},
		"physical_size":        100 << 30,
		"physical_utilisation": 0,
		"virtual_allocation":   0,
		"sm_config":            map[string]any{},
		"other_config":         map[string]any{},
		"tags":                 []any{},
		"allowed_operations":   []any{},
		"current_operations":   map[string]any{},
	}
}

var defaults = map[string]func() map[string]any{
	"VM":  vmDefaults,
	"VBD": vbdDefaults,
	"VDI": vdiDefaults,
	"SR":  srDefaults,
}
