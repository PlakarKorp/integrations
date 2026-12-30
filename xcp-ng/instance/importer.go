package instance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"path"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

const protocolName = "xcp-ng-instance"

// Files at the root of the backup, next to the disks in /block-storage.
const (
	// vmConfigPath holds the VM's full record, for what a restore applies
	// once the disks are in place.
	vmConfigPath = "/.vm-config.json"
	// vmMetadataPath holds the metadata-only XVA of the VM.
	vmMetadataPath = "/.vm-metadata-export.xva"
	// nicsPath holds the VM's NICs, for a restore to recreate them. Its dot
	// matters: plakar 1.1.8 restores in path order, and a restore needs the
	// NICs before the first disk.
	nicsPath = "/.nics.json"
	// disksPath lists the slots of the VM's disks, for a restore to notice a
	// missing one.
	disksPath = "/.disks.json"
)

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

	nics, err := snapshotNICs(ctx, imp.api, vmSnap.Ref)
	if err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}

	config, err := vmConfig(vmSnap)
	if err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}
	if err := sendRecord(ctx, records, fileRecord(vmConfigPath, config)); err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}
	xva, err := vmMetadata(ctx, imp.transfer, imp.serverID)
	if err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}
	if err := sendRecord(ctx, records, fileRecord(vmMetadataPath, xva)); err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}
	encodedNICs, err := json.MarshalIndent(nics, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("vm %s: encode nics: %w", imp.serverID, err)
	}
	if err := sendRecord(ctx, records, fileRecord(nicsPath, encodedNICs)); err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}
	slots := make([]string, 0, len(disks))
	for _, d := range disks {
		slots = append(slots, d.VBD.Userdevice)
	}
	encodedSlots, err := json.Marshal(slots)
	if err != nil {
		return nil, fmt.Errorf("vm %s: encode disk list: %w", imp.serverID, err)
	}
	if err := sendRecord(ctx, records, fileRecord(disksPath, encodedSlots)); err != nil {
		return nil, fmt.Errorf("vm %s: %w", imp.serverID, err)
	}
	for _, d := range disks {
		if err := imp.backupDisk(ctx, records, d); err != nil {
			return nil, fmt.Errorf("vm %s: disk %s: %w", imp.serverID, d.VBD.Userdevice, err)
		}
	}
	return meta, nil
}

// fileRecord returns data as the file at pathname.
func fileRecord(pathname string, data []byte) *integration.Record {
	return &integration.Record{
		Pathname: pathname,
		FileInfo: integration.FileInfo{Lname: path.Base(pathname), Lsize: int64(len(data)), Lmode: 0o600, LmodTime: time.Now()},
		Reader:   io.NopCloser(bytes.NewReader(data)),
	}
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
