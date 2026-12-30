package xenapi

import (
	"context"
	"fmt"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
)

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
