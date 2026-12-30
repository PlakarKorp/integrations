// Package xenapi exposes XAPI classes as typed services on top of an
// *xapi.Client. Method names follow XAPI (get_record -> GetRecord), so the
// XAPI docs map 1:1 to the code.
package xenapi

import "context"

// RPC is the part of *xapi.Client the services use.
type RPC interface {
	Call(ctx context.Context, method string, out any, params ...any) error
}

type Client struct {
	VM  VMService
	VBD VBDService
	VDI VDIService
	SR  SRService

	VIF     VIFService
	Network NetworkService
	PIF     PIFService

	Pool PoolService
	Host HostService
	PBD  PBDService
	Task TaskService
}

func New(rpc RPC) *Client {
	return &Client{
		VM:  VMService{objects[VMRecord]{rpc: rpc, class: "VM"}},
		VBD: VBDService{objects[VBDRecord]{rpc: rpc, class: "VBD"}},
		VDI: VDIService{objects[VDIRecord]{rpc: rpc, class: "VDI"}},
		SR:  SRService{objects[SRRecord]{rpc: rpc, class: "SR"}},

		VIF:     VIFService{objects[VIFRecord]{rpc: rpc, class: "VIF"}},
		Network: NetworkService{objects[NetworkRecord]{rpc: rpc, class: "network"}},
		PIF:     PIFService{objects[PIFRecord]{rpc: rpc, class: "PIF"}},

		Pool: PoolService{objects[PoolRecord]{rpc: rpc, class: "pool"}},
		Host: HostService{objects[HostRecord]{rpc: rpc, class: "host"}},
		PBD:  PBDService{objects[PBDRecord]{rpc: rpc, class: "PBD"}},
		Task: TaskService{objects[TaskRecord]{rpc: rpc, class: "task"}},
	}
}

// objects holds the calls every XAPI class supports. Services embed it and
// add their own methods.
type objects[R any] struct {
	rpc   RPC
	class string // "VM", "VDI", ...
}

func (o objects[R]) GetRecord(ctx context.Context, ref Ref[R]) (R, error) {
	var record R
	err := o.rpc.Call(ctx, o.class+".get_record", &record, ref)
	return record, err
}

func (o objects[R]) GetAllRecords(ctx context.Context) (map[Ref[R]]R, error) {
	var records map[Ref[R]]R
	err := o.rpc.Call(ctx, o.class+".get_all_records", &records)
	return records, err
}

func (o objects[R]) GetByUUID(ctx context.Context, uuid string) (Ref[R], error) {
	var ref Ref[R]
	err := o.rpc.Call(ctx, o.class+".get_by_uuid", &ref, uuid)
	return ref, err
}
