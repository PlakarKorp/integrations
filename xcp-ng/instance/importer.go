package instance
<<<<<<< Updated upstream

import (
	"context"
	"errors"
	"fmt"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/xapi"
	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/xenapi"
)

const protocolName = "xcp-ng-instance"

type Importer struct {
	rpc      *xapi.Client
	api      *xenapi.Client
	serverID string
}

func init() {
	if err := integration.RegisterImporter(protocolName, 0, NewImporter); err != nil {
		panic(err)
	}
}

func NewImporter(ctx context.Context, opts *integration.Options, name string, config map[string]string) (integration.Importer, error) {
	vmUUID, err := ParseLocation(config["location"])
	if err != nil {
		return nil, err
	}
	cfg, err := ParseConfig(config)
	if err != nil {
		return nil, err
	}
	rpc, err := xapi.New(cfg)
	if err != nil {
		return nil, err
	}
	// Fail here on a bad URL or credentials rather than mid-backup. The
	// session is closed in Close.
	if err := rpc.Login(ctx); err != nil {
		return nil, fmt.Errorf("cannot log in to xapi: %w", err)
	}
	return &Importer{
		rpc:      rpc,
		api:      xenapi.New(rpc),
		serverID: vmUUID,
	}, nil
}

func (imp *Importer) Origin() string        { return imp.serverID }
func (imp *Importer) Type() string          { return protocolName }
func (imp *Importer) Root() string          { return "/" }
func (imp *Importer) Flags() location.Flags { return location.FLAG_STREAM }

func (imp *Importer) Import(ctx context.Context, records chan<- *integration.Record, results <-chan *integration.Result) (map[string]string, error) {
	defer close(records)

	return nil, errors.New("not implemented")
}

func (imp *Importer) Ping(ctx context.Context) error {
	return nil
}

func (imp *Importer) Close(ctx context.Context) error {
	return imp.rpc.Logout(ctx)
}
=======
>>>>>>> Stashed changes
