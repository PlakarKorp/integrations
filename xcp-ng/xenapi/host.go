package xenapi

import (
	"context"
	"errors"
)

type PoolService struct {
	objects[PoolRecord]
}

// PoolRecord holds the pool.get_record fields we use.
type PoolRecord struct {
	UUID   string  `json:"uuid"`
	Master HostRef `json:"master"`
	// DefaultSR is null if the pool has none.
	DefaultSR SRRef `json:"default_SR"`
}

// Get returns the pool. A XAPI database holds exactly one.
func (s PoolService) Get(ctx context.Context) (PoolRecord, error) {
	var refs []PoolRef
	if err := s.rpc.Call(ctx, "pool.get_all", &refs); err != nil {
		return PoolRecord{}, err
	}
	if len(refs) == 0 {
		return PoolRecord{}, errors.New("xapi: pool.get_all: no pool")
	}
	return s.GetRecord(ctx, refs[0])
}

type HostService struct {
	objects[HostRecord]
}

// HostRecord holds the host.get_record fields we use.
type HostRecord struct {
	UUID string `json:"uuid"`
	// Address is the host's management IP.
	Address string `json:"address"`
}
