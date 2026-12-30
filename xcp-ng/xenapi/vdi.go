package xenapi

import (
	"context"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
)

type VDIService struct {
	objects[VDIRecord]
}

// NewVDI describes a disk for Create.
type NewVDI struct {
	NameLabel       string
	NameDescription string
	SR              SRRef
	// VirtualSize is a minimum: the SR may round it up.
	VirtualSize int64
	OtherConfig map[string]string
}

// Create adds an empty, writable disk, attached to no VM.
func (s VDIService) Create(ctx context.Context, vdi NewVDI) (VDIRef, error) {
	otherConfig := vdi.OtherConfig
	if otherConfig == nil {
		otherConfig = map[string]string{}
	}
	var ref VDIRef
	err := s.rpc.Call(ctx, "VDI.create", &ref, map[string]any{
		"name_label":       vdi.NameLabel,
		"name_description": vdi.NameDescription,
		"SR":               vdi.SR,
		"virtual_size":     vdi.VirtualSize,
		"type":             "user",
		"sharable":         false,
		"read_only":        false,
		"other_config":     otherConfig,
		"xenstore_data":    map[string]string{},
		"sm_config":        map[string]string{},
		"tags":             []string{},
	})
	return ref, err
}

// VBDs returns the slots the disk is plugged into. They are not part of
// VDIRecord, which goes into backups.
func (s VDIService) VBDs(ctx context.Context, vdi VDIRef) ([]VBDRef, error) {
	var refs []VBDRef
	err := s.rpc.Call(ctx, "VDI.get_VBDs", &refs, vdi)
	return refs, err
}

// Destroy removes the VDI and its data. XAPI unplugs it from every VM that is
// not running, without an error.
func (s VDIService) Destroy(ctx context.Context, vdi VDIRef) error {
	return s.rpc.Call(ctx, "VDI.destroy", nil, vdi)
}

// VDIRecord holds the VDI.get_record fields we use.
type VDIRecord struct {
	UUID                string            `json:"uuid"`
	NameLabel           string            `json:"name_label"`
	Type                string            `json:"type"`
	VirtualSize         xapi.Int64        `json:"virtual_size"`
	PhysicalUtilisation xapi.Int64        `json:"physical_utilisation"`
	Location            string            `json:"location"`
	SMConfig            map[string]string `json:"sm_config"`
	SR                  SRRef             `json:"SR"`
	// SnapshotOf is the VDI this one is a snapshot of.
	SnapshotOf VDIRef `json:"snapshot_of"`
}
