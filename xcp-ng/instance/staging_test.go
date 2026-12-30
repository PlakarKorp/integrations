package instance_test

import (
	"context"
	"strings"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/instance"
	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
	"github.com/stretchr/testify/require"
)

func newStaging(t *testing.T, sim *simulator.Simulator, srUUID string) (*instance.Staging, error) {
	t.Helper()
	ctx := context.Background()
	rpc, err := xapi.New(xapi.Config{URL: sim.URL, User: simulator.User, Password: simulator.Password, AllowHTTP: true})
	require.NoError(t, err)
	require.NoError(t, rpc.Login(ctx))
	t.Cleanup(func() { require.NoError(t, rpc.Logout(ctx)) })
	return instance.NewStaging(ctx, xenapi.New(rpc), transfer.NewHTTP(rpc), srUUID)
}

func TestStagingWritesToTheChosenSR(t *testing.T) {
	sim := simulator.New(t)
	other := sim.AddSR(simulator.SR{NameLabel: "other"})

	for name, tc := range map[string]struct {
		srUUID string
		want   simulator.Object
	}{
		"pool default": {"", sim.LocalSR},
		"by uuid":      {other.UUID, other},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := newStaging(t, sim, tc.srUUID)
			require.NoError(t, err)

			vdi, err := s.Write(context.Background(), "root", 4, strings.NewReader("disk"))
			require.NoError(t, err)

			require.Equal(t, "disk", string(sim.Contents(string(vdi))))
			record := sim.Record(string(vdi))
			require.Equal(t, "root", record["name_label"])
			require.Equal(t, tc.want.Ref, record["SR"])
			require.Contains(t, record["other_config"], instance.RestoreTag)
		})
	}
}

func TestStagingNeedsAnSR(t *testing.T) {
	sim := simulator.New(t)
	_, err := newStaging(t, sim, vmUUID)
	require.ErrorContains(t, err, "UUID_INVALID")

	sim.Update(sim.Refs("pool")[0], map[string]any{"default_SR": simulator.NullRef})
	_, err = newStaging(t, sim, "")
	require.ErrorContains(t, err, "sr_uuid")
}

func TestStagingKeepsWithinTheFreeSpace(t *testing.T) {
	sim := simulator.New(t)
	sim.Update(sim.LocalSR.Ref, map[string]any{"physical_size": 10, "physical_utilisation": 3})
	s, err := newStaging(t, sim, "")
	require.NoError(t, err)

	_, err = s.Write(context.Background(), "root", 4, strings.NewReader("disk"))
	require.NoError(t, err)
	_, err = s.Write(context.Background(), "data", 4, strings.NewReader("disk"))

	require.ErrorContains(t, err, "3 bytes free, disk needs 4")
	require.Len(t, sim.Refs("VDI"), 1)
}

func TestStagingNoticesAnSRFillingUp(t *testing.T) {
	sim := simulator.New(t)
	s, err := newStaging(t, sim, "")
	require.NoError(t, err)
	_, err = s.Write(context.Background(), "root", 4, strings.NewReader("disk"))
	require.NoError(t, err)

	sim.Update(sim.LocalSR.Ref, map[string]any{"physical_size": 10, "physical_utilisation": 7})
	_, err = s.Write(context.Background(), "data", 4, strings.NewReader("disk"))

	require.ErrorContains(t, err, "3 bytes free, disk needs 4")
	require.Len(t, sim.Refs("VDI"), 1)
}

func TestStagingDestroy(t *testing.T) {
	sim := simulator.New(t)
	instance.SetRetryDelay(t, 0)
	s, err := newStaging(t, sim, "")
	require.NoError(t, err)
	_, err = s.Write(context.Background(), "root", 4, strings.NewReader("disk"))
	require.NoError(t, err)
	// The disk of a failed write goes too.
	_, err = s.Write(context.Background(), "data", 4, strings.NewReader("dis"))
	require.ErrorIs(t, err, transfer.ErrSizeMismatch)
	require.Len(t, sim.Refs("VDI"), 2)

	sim.Fail("VDI.destroy", 1, "VDI_IN_USE", "OpaqueRef:x", "destroy")
	require.NoError(t, s.Destroy(context.Background()))
	require.Empty(t, sim.Refs("VDI"))
}

func TestStagingDestroyReportsWhatIsLeft(t *testing.T) {
	sim := simulator.New(t)
	instance.SetRetryDelay(t, 0)
	s, err := newStaging(t, sim, "")
	require.NoError(t, err)
	_, err = s.Write(context.Background(), "root", 4, strings.NewReader("disk"))
	require.NoError(t, err)

	sim.Fail("VDI.destroy", simulator.Always, "VDI_IN_USE", "OpaqueRef:x", "destroy")
	require.ErrorContains(t, s.Destroy(context.Background()), "VDI_IN_USE")
}
