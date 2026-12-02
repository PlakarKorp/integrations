package xenapi

import (
	"encoding/json"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
)

type NetworkService struct {
	objects[NetworkRecord]
}

// NetworkRecord holds the network.get_record fields we use.
type NetworkRecord struct {
	// Raw is the record as XAPI sent it, and what the record encodes to.
	Raw json.RawMessage `json:"-"`

	UUID      string     `json:"uuid"`
	NameLabel string     `json:"name_label"`
	Bridge    string     `json:"bridge"`
	MTU       xapi.Int64 `json:"MTU"`
	// PIFs are the network's interfaces on each host; internal networks
	// have none.
	PIFs        []PIFRef          `json:"PIFs"`
	OtherConfig map[string]string `json:"other_config"`
}

func (r *NetworkRecord) UnmarshalJSON(b []byte) error {
	type plain NetworkRecord
	return unmarshalRaw(b, (*plain)(r), &r.Raw)
}

func (r NetworkRecord) MarshalJSON() ([]byte, error) {
	type plain NetworkRecord
	return marshalRaw(r.Raw, plain(r))
}
