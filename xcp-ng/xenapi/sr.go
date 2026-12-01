package xenapi

type SRService struct {
	objects[SRRecord]
}

// SRRecord holds the SR.get_record fields we use.
type SRRecord struct {
	UUID      string `json:"uuid"`
	NameLabel string `json:"name_label"`
	// Type is the storage driver (ext, lvm, nfs, ...), which decides
	// whether disks are thin or thick provisioned.
	Type     string            `json:"type"`
	SMConfig map[string]string `json:"sm_config"`
}
