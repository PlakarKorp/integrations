package xenapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
)

type VIFService struct {
	objects[VIFRecord]
}

// LockingModeDisabled is the VIF.locking_mode that drops all traffic.
const LockingModeDisabled = "disabled"

// Create adds a NIC to vm, on network, with the MAC and locking mode of vif and
// everything else as in vif.Raw: device, MTU, ... XAPI generates an empty MAC.
func (s VIFService) Create(ctx context.Context, vm VMRef, network NetworkRef, vif VIFRecord) (VIFRef, error) {
	var record map[string]any
	if err := json.Unmarshal(vif.Raw, &record); err != nil {
		return "", fmt.Errorf("decode vif: %w", err)
	}
	if record == nil { // JSON null
		return "", errors.New("empty vif record")
	}
	record["VM"] = vm
	record["network"] = network
	record["MAC"] = vif.MAC
	record["locking_mode"] = vif.LockingMode
	var ref VIFRef
	err := s.rpc.Call(ctx, "VIF.create", &ref, record)
	return ref, err
}

// VIFRecord holds the VIF.get_record fields we use.
type VIFRecord struct {
	// Raw is the record as XAPI sent it, and what the record encodes to:
	// a backup keeps every field for a restore to use later.
	Raw json.RawMessage `json:"-"`

	UUID string `json:"uuid"`
	// Device is the VIF's slot ("0", "1", ...), what a restore matches on.
	Device      string            `json:"device"`
	MAC         string            `json:"MAC"`
	MTU         xapi.Int64        `json:"MTU"`
	Network     NetworkRef        `json:"network"`
	OtherConfig map[string]string `json:"other_config"`
	LockingMode string            `json:"locking_mode"`
	// CurrentlyAttached is true while the VM runs.
	CurrentlyAttached bool `json:"currently_attached"`
}

func (r *VIFRecord) UnmarshalJSON(b []byte) error {
	type plain VIFRecord
	return unmarshalRaw(b, (*plain)(r), &r.Raw)
}

func (r VIFRecord) MarshalJSON() ([]byte, error) {
	type plain VIFRecord
	return marshalRaw(r.Raw, plain(r))
}

// unmarshalRaw decodes b into fields and keeps a copy of b in raw.
func unmarshalRaw(b []byte, fields any, raw *json.RawMessage) error {
	if err := json.Unmarshal(b, fields); err != nil {
		return err
	}
	*raw = append(json.RawMessage(nil), b...)
	return nil
}

// marshalRaw encodes raw, or fields for a record built by hand.
func marshalRaw(raw json.RawMessage, fields any) ([]byte, error) {
	if raw != nil {
		return raw, nil
	}
	return json.Marshal(fields)
}
