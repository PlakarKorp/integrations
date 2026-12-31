package instance

import (
	"context"
	"fmt"
	"sync"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

// Exporter restores a backup to a new VM, or in place onto the VM it was
// taken from.
type Exporter struct {
	rpc *xapi.Client
	api *xenapi.Client
	// vmUUID is the VM to restore onto, "" to spawn a new one.
	vmUUID string
	spawn  SpawnOptions
	// deleteOrphans removes the disks a restore onto a VM replaced.
	deleteOrphans bool
	shutdown      bool
	forceShutdown bool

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
	if err := validateRestoreParams(vmUUID, config); err != nil {
		return nil, err
	}
	spawnOpts, err := ParseSpawnOptions(config)
	if err != nil {
		return nil, err
	}
	deleteOrphans, err := boolParam(config, orphansParam)
	if err != nil {
		return nil, err
	}
	shutdown, err := boolParam(config, shutdownParam)
	if err != nil {
		return nil, err
	}
	forceShutdown, err := boolParam(config, forceParam)
	if err != nil {
		return nil, err
	}
	if forceShutdown && !shutdown {
		return nil, fmt.Errorf("%s is meaningless without %s", forceParam, shutdownParam)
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

		deleteOrphans: deleteOrphans,
		shutdown:      shutdown,
		forceShutdown: forceShutdown,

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

// Export spawns a VM, or replaces the disks of the target one. A failed
// restore leaves no new VM behind, and the target one as it was.
func (exp *Exporter) Export(ctx context.Context, _ map[string]string, records <-chan *integration.Record, results chan<- *integration.Result) error {
	defer close(results)

	exp.running.Add(1)
	defer exp.running.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(exp.closing, cancel)()

	xfer := transfer.NewHTTP(exp.rpc)
	if exp.vmUUID == "" {
		s := &spawn{api: exp.api, transfer: xfer, opts: exp.spawn}
		return s.run(ctx, records, results)
	}
	p := &inPlace{
		api: exp.api, transfer: xfer, vmUUID: exp.vmUUID,
		deleteOrphans: exp.deleteOrphans, shutdown: exp.shutdown, forceShutdown: exp.forceShutdown, start: exp.spawn.StartVM,
	}
	return p.run(ctx, records, results)
}

// Close logs out, once a cancelled Export has cleaned up: it needs the
// session to.
func (exp *Exporter) Close(ctx context.Context) error {
	exp.stop()
	exp.running.Wait()
	return exp.rpc.Logout(context.WithoutCancel(ctx))
}
