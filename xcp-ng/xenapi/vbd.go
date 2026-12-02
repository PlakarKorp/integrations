package xenapi

type VBDService struct {
	objects[VBDRecord]
}

// VBD.type values.
const (
	VBDTypeDisk   = "Disk"
	VBDTypeCD     = "CD"
	VBDTypeFloppy = "Floppy"
)

// VBDRecord holds the VBD.get_record fields we use.
type VBDRecord struct {
	UUID string `json:"uuid"`
	VM   VMRef  `json:"VM"`
	VDI  VDIRef `json:"VDI"`
	Type string `json:"type"`

	// Userdevice is the device slot the disk is plugged into ("0", "1", ...)
	Userdevice  string            `json:"userdevice"`
	Bootable    bool              `json:"bootable"`
	Mode        string            `json:"mode"`
	Unpluggable bool              `json:"unpluggable"`
	OtherConfig map[string]string `json:"other_config"`
}
