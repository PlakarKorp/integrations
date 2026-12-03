package instance_test

import (
	"context"
	"testing"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/xcp-ng/instance"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newExporter(t *testing.T, sim *simulator.Simulator, vmUUID string) integration.Exporter {
	t.Helper()
	exp, err := instance.NewExporter(context.Background(), &integration.Options{}, "xcp-ng-instance", params(sim, vmUUID, simulator.Password))
	require.NoError(t, err)
	t.Cleanup(func() { _ = exp.Close(context.Background()) })
	return exp
}

// runExport runs Export with no records and returns its error once it has
// closed results.
func runExport(exp integration.Exporter, meta map[string]string) error {
	records := make(chan *integration.Record)
	close(records)
	results := make(chan *integration.Result)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range results {
		}
	}()
	err := exp.Export(context.Background(), meta, records, results)
	<-done
	return err
}

func TestNewExporterLogsInAndCloseLogsOut(t *testing.T) {
	ctx := context.Background()
	sim := simulator.New(t)

	exp, err := instance.NewExporter(ctx, &integration.Options{}, "xcp-ng-instance", params(sim, vmUUID, simulator.Password))
	require.NoError(t, err)
	assert.Equal(t, vmUUID, exp.Origin())
	assert.Equal(t, 1, sim.Sessions())
	require.NoError(t, exp.Close(ctx))

	assert.Equal(t, []string{"session.login_with_password", "session.logout"}, called(sim))
	assert.Zero(t, sim.Sessions())
}

func TestNewExporterRejectsBadConfig(t *testing.T) {
	sim := simulator.New(t)
	for name, mutate := range map[string]func(map[string]string){
		"bad credentials": func(p map[string]string) { p["xapi_password"] = "wrong" },
		"bad location":    func(p map[string]string) { p["location"] = "xcp-ng-instance://not-a-uuid" },
		"no url":          func(p map[string]string) { delete(p, "xapi_url") },
	} {
		t.Run(name, func(t *testing.T) {
			p := params(sim, vmUUID, simulator.Password)
			mutate(p)
			_, err := instance.NewExporter(context.Background(), &integration.Options{}, "xcp-ng-instance", p)
			assert.Error(t, err)
		})
	}
}

func TestExporterPing(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)

	for name, tc := range map[string]struct {
		uuid    string
		wantErr bool
	}{
		"known vm":   {uuid: vm.UUID},
		"unknown vm": {uuid: vmUUID, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			err := newExporter(t, sim, tc.uuid).Ping(context.Background())
			if tc.wantErr {
				require.ErrorContains(t, err, "UUID_INVALID")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestExportChecksMetadataBeforeRestoring(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)

	for name, tc := range map[string]struct {
		meta    map[string]string
		wantErr string
	}{
		"no metadata":     {meta: nil, wantErr: "version"},
		"unknown version": {meta: map[string]string{"version": "999", "vm_uuid": vm.UUID}, wantErr: "version"},
		"other vm":        {meta: map[string]string{"version": "1", "vm_uuid": vmUUID}, wantErr: vmUUID},
	} {
		t.Run(name, func(t *testing.T) {
			exp := newExporter(t, sim, vm.UUID)
			err := runExport(exp, tc.meta)
			require.ErrorContains(t, err, tc.wantErr)
			assert.NotErrorIs(t, err, instance.ErrRestoreNotImplemented)
		})
	}
}

func TestExportIsNotImplemented(t *testing.T) {
	sim := simulator.New(t)
	vm := snapshottableVM(sim)
	exp := newExporter(t, sim, vm.UUID)

	err := runExport(exp, map[string]string{"version": "1", "vm_uuid": vm.UUID})
	require.ErrorIs(t, err, instance.ErrRestoreNotImplemented)
}
