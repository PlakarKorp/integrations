package xenapi

import (
	"context"
	"encoding/json"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
)

type NetworkService struct {
	objects[NetworkRecord]
}

// GetByNameLabel returns the networks named name: names are not unique.
func (s NetworkService) GetByNameLabel(ctx context.Context, name string) ([]NetworkRef, error) {
	var refs []NetworkRef
	err := s.rpc.Call(ctx, "network.get_by_name_label", &refs, name)
	return refs, err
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
