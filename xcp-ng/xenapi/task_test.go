package xenapi_test

import (
	"context"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
	"github.com/stretchr/testify/require"
)

func TestTaskCreate(t *testing.T) {
	rpc := &fakeRPC{result: `"OpaqueRef:task-1"`}

	ref, err := xenapi.New(rpc).Task.Create(context.Background(), "import_raw_vdi")
	require.NoError(t, err)

	require.Equal(t, xenapi.TaskRef("OpaqueRef:task-1"), ref)
	require.Equal(t, "task.create", rpc.method)
	require.Equal(t, []any{"import_raw_vdi", ""}, rpc.params)
}

func TestTaskDestroy(t *testing.T) {
	rpc := &fakeRPC{}

	require.NoError(t, xenapi.New(rpc).Task.Destroy(context.Background(), "OpaqueRef:task-1"))

	require.Equal(t, "task.destroy", rpc.method)
	require.Equal(t, []any{xenapi.TaskRef("OpaqueRef:task-1")}, rpc.params)
}

func TestTaskCancel(t *testing.T) {
	rpc := &fakeRPC{}

	require.NoError(t, xenapi.New(rpc).Task.Cancel(context.Background(), "OpaqueRef:task-1"))

	require.Equal(t, "task.cancel", rpc.method)
	require.Equal(t, []any{xenapi.TaskRef("OpaqueRef:task-1")}, rpc.params)
}

func TestTaskWait(t *testing.T) {
	const task = xenapi.TaskRef("OpaqueRef:task-1")

	require.NoError(t, xenapi.New(&fakeRPC{result: `{"status": "success"}`}).Task.Wait(context.Background(), task))

	err := xenapi.New(&fakeRPC{result: `{"status": "failure", "error_info": ["VM_LACKS_FEATURE", "vm"]}`}).Task.Wait(context.Background(), task)
	require.True(t, xapi.IsCode(err, "VM_LACKS_FEATURE"))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = xenapi.New(&fakeRPC{result: `{"status": "pending"}`}).Task.Wait(ctx, task)
	require.ErrorIs(t, err, context.Canceled)
}

func TestTaskOutcome(t *testing.T) {
	for name, tc := range map[string]struct {
		record   string
		finished bool
		code     string // of the *xapi.Error
		wantErr  string
	}{
		"success":    {record: `{"status": "success", "error_info": []}`, finished: true},
		"pending":    {record: `{"status": "pending", "error_info": []}`, wantErr: "pending"},
		"cancelling": {record: `{"status": "cancelling", "error_info": []}`, wantErr: "cancelling"},
		"cancelled":  {record: `{"status": "cancelled", "error_info": []}`, finished: true, wantErr: "cancelled"},
		"failure": {
			record:   `{"name_label": "import_raw_vdi", "status": "failure", "error_info": ["VDI_IO_ERROR", "Device I/O errors"]}`,
			finished: true, code: "VDI_IO_ERROR", wantErr: "import_raw_vdi: VDI_IO_ERROR (Device I/O errors)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			task, err := xenapi.New(&fakeRPC{result: tc.record}).Task.GetRecord(context.Background(), "OpaqueRef:task-1")
			require.NoError(t, err)

			require.Equal(t, tc.finished, task.Finished())
			if tc.wantErr == "" {
				require.NoError(t, task.Err())
				return
			}
			require.ErrorContains(t, task.Err(), tc.wantErr)
			if tc.code != "" {
				require.True(t, xapi.IsCode(task.Err(), tc.code))
			}
		})
	}
}
