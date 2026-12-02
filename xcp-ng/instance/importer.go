package instance

import (
	"context"
	"fmt"
	"log"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

const protocolName = "xcp-ng-instance"

type Importer struct {
	rpc      *xapi.Client
	api      *xenapi.Client
	transfer *transfer.HTTP
	serverID string

	// snapshot is taken by Import and destroyed by Close, which runs
	// however Import ended.
	snapshot xenapi.VMRef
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
		transfer: transfer.NewHTTP(rpc),
		serverID: vmUUID,
	}, nil
}

func (imp *Importer) Origin() string        { return imp.serverID }
func (imp *Importer) Type() string          { return protocolName }
func (imp *Importer) Root() string          { return "/" }
func (imp *Importer) Flags() location.Flags { return location.FLAG_STREAM }

func (imp *Importer) Import(ctx context.Context, records chan<- *integration.Record, results <-chan *integration.Result) (map[string]string, error) {
	defer close(records)

	vmSnap, err := snapshot(ctx, imp.api, imp.serverID)
	if err != nil {
		return nil, err
	}
	imp.snapshot = vmSnap.Ref

	meta, err := importMetadata(vmSnap)
	if err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}

	disks, err := snapshotDisks(ctx, imp.api, vmSnap.Ref)
	if err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}

	config, err := vmConfigRecord(vmSnap)
	if err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}
	if err := sendRecord(ctx, records, config); err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}
	for _, d := range disks {
		if err := imp.backupDisk(ctx, records, d); err != nil {
			return nil, fmt.Errorf("vm %s: disk %s: %w", imp.serverID, d.VBD.Userdevice, err)
		}
	}
	return meta, nil
}

// Ping checks that the VM to back up exists.
func (imp *Importer) Ping(ctx context.Context) error {
	if _, err := imp.api.VM.GetByUUID(ctx, imp.serverID); err != nil {
		return fmt.Errorf("find vm %s: %w", imp.serverID, err)
	}
	return nil
}

// Close destroys the snapshot taken by Import, if any, and logs out. A
// snapshot left behind does not invalidate the backup, so failing to
// destroy it is only logged.
func (imp *Importer) Close(ctx context.Context) error {
	// A cancelled backup must still clean up its snapshot.
	ctx = context.WithoutCancel(ctx)

	snap := imp.snapshot
	imp.snapshot = ""

	if !snap.IsNull() {
		if err := destroySnapshot(ctx, imp.api, snap); err != nil {
			log.Printf("[warning] vm %s: %v; manual cleanup may be required", imp.serverID, err)
		}
	}
	return imp.rpc.Logout(ctx)
}
