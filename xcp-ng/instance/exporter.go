package instance

import (
	"context"
	"errors"
	"fmt"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

// ErrRestoreNotImplemented is returned by Export until restore lands, so a
// restore never reports success without having written anything.
var ErrRestoreNotImplemented = errors.New("restore is not implemented")

// Exporter restores a backup in place, onto the VM it was taken from.
type Exporter struct {
	rpc    *xapi.Client
	api    *xenapi.Client
	vmUUID string
}

func init() {
	if err := integration.RegisterExporter(protocolName, 0, NewExporter); err != nil {
		panic(err)
	}
}

// NewExporter logs in to the pool of the VM at xcp-ng-instance://<vm-uuid>.
func NewExporter(ctx context.Context, opts *integration.Options, name string, config map[string]string) (integration.Exporter, error) {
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
	// Fail here on a bad URL or credentials rather than mid-restore. The
	// session is closed in Close.
	if err := rpc.Login(ctx); err != nil {
		return nil, fmt.Errorf("cannot log in to xapi: %w", err)
	}
	return &Exporter{
		rpc:    rpc,
		api:    xenapi.New(rpc),
		vmUUID: vmUUID,
	}, nil
}

func (exp *Exporter) Origin() string        { return exp.vmUUID }
func (exp *Exporter) Type() string          { return protocolName }
func (exp *Exporter) Root() string          { return "/" }
func (exp *Exporter) Flags() location.Flags { return 0 }

// Ping checks that the VM to restore onto exists.
func (exp *Exporter) Ping(ctx context.Context) error {
	if _, err := exp.api.VM.GetByUUID(ctx, exp.vmUUID); err != nil {
		return fmt.Errorf("find vm %s: %w", exp.vmUUID, err)
	}
	return nil
}

// Export checks the backup belongs to the target VM before anything else,
// so a mismatch fails without touching the VM.
func (exp *Exporter) Export(ctx context.Context, meta map[string]string, records <-chan *integration.Record, results chan<- *integration.Result) error {
	defer close(results)

	if err := checkImportMetadata(meta, exp.vmUUID); err != nil {
		return err
	}
	return ErrRestoreNotImplemented
}

// checkImportMetadata checks the metadata returned by Import.
func checkImportMetadata(meta map[string]string, vmUUID string) error {
	if v := meta["version"]; v != metadataVersion {
		return fmt.Errorf("unsupported backup metadata version %q", v)
	}
	if v := meta["vm_uuid"]; v != vmUUID {
		return fmt.Errorf("backup is of vm %q, not of the target vm %s", v, vmUUID)
	}
	return nil
}

// Close logs out.
func (exp *Exporter) Close(ctx context.Context) error {
	return exp.rpc.Logout(context.WithoutCancel(ctx))
}
