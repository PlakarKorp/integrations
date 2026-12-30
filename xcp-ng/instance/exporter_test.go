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

		"spawn option for an existing vm": func(p map[string]string) { p["start_vm"] = "true" },
		"orphans of a new vm": func(p map[string]string) {
			p["location"], p["delete_orphan_disks"] = "xcp-ng-instance://spawn", "true"
		},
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
