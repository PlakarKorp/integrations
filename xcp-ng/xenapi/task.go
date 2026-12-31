package xenapi

import (
	"context"
	"fmt"
	"time"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
)

const taskPollInterval = 500 * time.Millisecond

type TaskService struct {
	objects[TaskRecord]
}

// task.status values.
const (
	TaskPending    = "pending"
	TaskSuccess    = "success"
	TaskFailure    = "failure"
	TaskCancelling = "cancelling"
	TaskCancelled  = "cancelled"
)

// TaskRecord holds the task.get_record fields we use.
type TaskRecord struct {
	NameLabel string `json:"name_label"`
	Status    string `json:"status"`
	// ErrorInfo is ["CODE", "param", ...] once the task has failed.
	ErrorInfo []string `json:"error_info"`
}

// Create adds a pending task, to pass to a transfer handler as task_id. It
// must be destroyed by whoever created it.
func (s TaskService) Create(ctx context.Context, name string) (TaskRef, error) {
	var ref TaskRef
	err := s.rpc.Call(ctx, "task.create", &ref, name, "")
	return ref, err
}

// Destroy removes the task.
func (s TaskService) Destroy(ctx context.Context, task TaskRef) error {
	return s.rpc.Call(ctx, "task.destroy", nil, task)
}

// Cancel asks XAPI to give up on the task. What it did so far stays done.
func (s TaskService) Cancel(ctx context.Context, task TaskRef) error {
	return s.rpc.Call(ctx, "task.cancel", nil, task)
}

// Wait returns the outcome of the task once it is finished.
func (s TaskService) Wait(ctx context.Context, task TaskRef) error {
	for {
		record, err := s.GetRecord(ctx, task)
		if err != nil {
			return fmt.Errorf("get task: %w", err)
		}
		if record.Finished() {
			return record.Err()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for task: %w", ctx.Err())
		case <-time.After(taskPollInterval):
		}
	}
}

// Finished reports whether the task reached its final status.
func (t TaskRecord) Finished() bool {
	return t.Status != TaskPending && t.Status != TaskCancelling
}

// Err returns nil if the task succeeded, else why it did not, as an
// *xapi.Error when XAPI gave a reason.
func (t TaskRecord) Err() error {
	switch {
	case t.Status == TaskSuccess:
		return nil
	case len(t.ErrorInfo) > 0:
		return &xapi.Error{Method: t.NameLabel, Code: t.ErrorInfo[0], Params: t.ErrorInfo[1:]}
	default:
		return fmt.Errorf("task %s: %s", t.NameLabel, t.Status)
	}
}
