package xenapi

import "context"

type VDIService struct {
	objects[VDIRecord]
}

// Destroy removes the VDI and its data.
func (s VDIService) Destroy(ctx context.Context, vdi VDIRef) error {
	return s.rpc.Call(ctx, "VDI.destroy", nil, vdi)
}

// VDIRecord holds the VDI.get_record fields we use.
type VDIRecord struct{}
