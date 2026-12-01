package xenapi

import (
	"context"

	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/xapi"
)

type VDIService struct {
	objects[VDIRecord]
}

// Destroy removes the VDI and its data.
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
