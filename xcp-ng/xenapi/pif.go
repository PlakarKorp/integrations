package xenapi

import (
	"encoding/json"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
)

type PIFService struct {
	objects[PIFRecord]
}

// NoVLAN is PIF.VLAN on an untagged interface.
const NoVLAN = -1

// PIFRecord holds the PIF.get_record fields we use.
type PIFRecord struct {
	// Raw is the record as XAPI sent it, and what the record encodes to.
	Raw json.RawMessage `json:"-"`

	UUID    string     `json:"uuid"`
	Device  string     `json:"device"`
	VLAN    xapi.Int64 `json:"VLAN"`
	Network NetworkRef `json:"network"`
}

func (r *PIFRecord) UnmarshalJSON(b []byte) error {
	type plain PIFRecord
	return unmarshalRaw(b, (*plain)(r), &r.Raw)
}

func (r PIFRecord) MarshalJSON() ([]byte, error) {
	type plain PIFRecord
	return marshalRaw(r.Raw, plain(r))
}
