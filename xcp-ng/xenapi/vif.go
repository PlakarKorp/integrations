package xenapi

import (
	"encoding/json"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
)

type VIFService struct {
	objects[VIFRecord]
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
