package instance

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

// abortTimeout is how long XAPI gets to give up on a shutdown.
const abortTimeout = 10 * time.Second

// shutdownTimeout is how long the VM gets to shut down. Tests shorten it.
var shutdownTimeout = 3 * time.Minute

// shutDown halts the VM if we may and it is running.
func (p *inPlace) shutDown(ctx context.Context) error {
	halted, err := p.isHalted(ctx)
	if err != nil || halted || !p.shutdown {
		return err // checkUnchanged refuses a VM that runs
	}
	log.Printf("xcp-ng: shutting down vm %s", p.vmUUID)
	p.stopping = true
	// There is no way back for a guest that was asked: when cancelled, wait
	// until it is down all the same, for the VM to be started again.
	err = p.runShutdown(context.WithoutCancel(ctx), p.api.VM.CleanShutdown)
	if err != nil && p.forceShutdown && ctx.Err() == nil {
		log.Printf("xcp-ng: vm %s does not shut down, cutting its power: %v", p.vmUUID, err)
		err = p.runShutdown(context.WithoutCancel(ctx), p.api.VM.HardShutdown)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		// The guest may have complied all the same.
		if halted, stateErr := p.isHalted(ctx); stateErr != nil || !halted {
			return fmt.Errorf("shut down the vm: %w", err)
		}
	}
	return nil
}

func (p *inPlace) runShutdown(ctx context.Context, call func(context.Context, xenapi.VMRef) (xenapi.TaskRef, error)) error {
	waitCtx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()
	task, err := call(waitCtx, p.vm)
	if err != nil {
		return err
	}
	// Giving up on one failed poll would leave a guest that is shutting down.
	err = retry(func() error { return p.api.Task.Wait(waitCtx, task) })

	if waitCtx.Err() != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("not halted after %s, but it may still get there: start it by hand then", shutdownTimeout)
		}
		// Until XAPI has given up, it refuses to do anything else with the VM.
		abortCtx, cancel := context.WithTimeout(ctx, abortTimeout)
		defer cancel()
		if p.api.Task.Cancel(abortCtx, task) == nil {
			_ = p.api.Task.Wait(abortCtx, task)
		}
	}
	_ = p.api.Task.Destroy(ctx, task)
	return err
}

// startVM starts the VM, unless it runs already.
func (p *inPlace) startVM(ctx context.Context) error {
	return retry(func() error {
		// A start that failed may still have done its work.
		halted, err := p.isHalted(ctx)
		if err != nil || !halted {
			return err
		}
		log.Printf("xcp-ng: starting vm %s", p.vmUUID)
		return p.api.VM.Start(ctx, p.vm)
	})
}

func (p *inPlace) isHalted(ctx context.Context) (bool, error) {
	record, err := p.api.VM.GetRecord(ctx, p.vm)
	if err != nil {
		return false, fmt.Errorf("get vm: %w", err)
	}
	return record.PowerState == xenapi.PowerStateHalted, nil
}
