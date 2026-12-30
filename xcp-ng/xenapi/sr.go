package xenapi

import "context"

type SRService struct {
	objects[SRRecord]
}

// PBDs returns the SR's links to hosts. They are not part of SRRecord,
// which goes into backups.
func (s SRService) PBDs(ctx context.Context, sr SRRef) ([]PBDRef, error) {
	var refs []PBDRef
	err := s.rpc.Call(ctx, "SR.get_PBDs", &refs, sr)
	return refs, err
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
