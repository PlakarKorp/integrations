package instance

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

// ErrRestoreNotImplemented is returned by Export until restore lands, so a
// restore never reports success without having written anything.
var ErrRestoreNotImplemented = errors.New("restore is not implemented")

// Exporter restores a backup to a new VM, or in place onto the VM it was
// taken from.
type Exporter struct {
	rpc *xapi.Client
	api *xenapi.Client
	// vmUUID is the VM to restore onto, "" to spawn a new one.
	vmUUID string
	spawn  SpawnOptions

	// Close cancels a running Export through stop, and waits for it.
	closing context.Context
	stop    context.CancelFunc
	running sync.WaitGroup
}

func init() {
	if err := integration.RegisterExporter(protocolName, 0, NewExporter); err != nil {
		panic(err)
	}
}

// NewExporter logs in to the pool to restore to, as xcp-ng-instance://spawn
// or xcp-ng-instance://<vm-uuid>.
func NewExporter(ctx context.Context, opts *integration.Options, name string, config map[string]string) (integration.Exporter, error) {
	vmUUID, err := ParseRestoreLocation(config["location"])
	if err != nil {
		return nil, err
	}
	spawnOpts, err := ParseSpawnOptions(config)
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
	closing, stop := context.WithCancel(context.Background())
	return &Exporter{
		rpc:    rpc,
		api:    xenapi.New(rpc),
		vmUUID: vmUUID,
		spawn:  spawnOpts,

		closing: closing,
		stop:    stop,
	}, nil
}

func (exp *Exporter) Origin() string        { return exp.vmUUID }
func (exp *Exporter) Type() string          { return protocolName }
func (exp *Exporter) Root() string          { return "/" }
func (exp *Exporter) Flags() location.Flags { return 0 }

// Ping checks that the VM to restore onto exists, or that the pool answers.
func (exp *Exporter) Ping(ctx context.Context) error {
	if exp.vmUUID == "" {
		if _, err := exp.api.Pool.Get(ctx); err != nil {
			return fmt.Errorf("get pool: %w", err)
		}
		return nil
	}
	if _, err := exp.api.VM.GetByUUID(ctx, exp.vmUUID); err != nil {
		return fmt.Errorf("find vm %s: %w", exp.vmUUID, err)
	}
	return nil
}

// Export spawns a VM, or restores onto the target one. For the latter, it
// checks the backup belongs to the target VM before anything else, so a
// mismatch fails without touching the VM.
func (exp *Exporter) Export(ctx context.Context, meta map[string]string, records <-chan *integration.Record, results chan<- *integration.Result) error {
	defer close(results)

	exp.running.Add(1)
	defer exp.running.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(exp.closing, cancel)()

	if exp.vmUUID == "" {
		s := &spawn{api: exp.api, transfer: transfer.NewHTTP(exp.rpc), opts: exp.spawn}
		return s.run(ctx, records, results)
	}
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

// Close logs out, once a cancelled Export has cleaned up: it needs the
// session to.
func (exp *Exporter) Close(ctx context.Context) error {
	exp.stop()
	exp.running.Wait()
	return exp.rpc.Logout(context.WithoutCancel(ctx))
}
