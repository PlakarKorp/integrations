package instance

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

// nic is a network interface of the snapshot and the network it is on.
// Records are stored as XAPI sent them; refs in them name objects of the
// source pool, so match on uuid.
type nic struct {
	VIF     xenapi.VIFRecord     `json:"vif"`
	Network xenapi.NetworkRecord `json:"network"`
	// PIF is one of the network's interfaces, for its VLAN: all of them
	// share it. It is null for an internal network.
	PIF *xenapi.PIFRecord `json:"pif"`
}

// snapshotNICs returns the NICs of the snapshot, by VIF device.
// The snapshot holds copies of the VM's VIFs, with the same device, MAC and
// network.
func snapshotNICs(ctx context.Context, api *xenapi.Client, snap xenapi.VMRef) ([]nic, error) {
	record, err := api.VM.GetRecord(ctx, snap)
	if err != nil {
		return nil, fmt.Errorf("get snapshot: %w", err)
	}
	nics := make([]nic, 0, len(record.VIFs))
	for _, ref := range record.VIFs {
		v, err := snapshotNIC(ctx, api, ref)
		if err != nil {
			return nil, fmt.Errorf("snapshot %s: %w", record.UUID, err)
		}
		nics = append(nics, v)
	}
	slices.SortFunc(nics, func(a, b nic) int {
		return cmp.Compare(deviceSlot(a.VIF.Device), deviceSlot(b.VIF.Device))
	})
	return nics, nil
}

func snapshotNIC(ctx context.Context, api *xenapi.Client, ref xenapi.VIFRef) (nic, error) {
	var v nic
	var err error
	if v.VIF, err = api.VIF.GetRecord(ctx, ref); err != nil {
		return nic{}, fmt.Errorf("get vif: %w", err)
	}
	if v.Network, err = api.Network.GetRecord(ctx, v.VIF.Network); err != nil {
		return nic{}, fmt.Errorf("get network of vif %s: %w", v.VIF.Device, err)
	}
	if len(v.Network.PIFs) == 0 {
		return v, nil
	}
	pif, err := api.PIF.GetRecord(ctx, v.Network.PIFs[0])
	if err != nil {
		return nic{}, fmt.Errorf("get pif of vif %s: %w", v.VIF.Device, err)
	}
	v.PIF = &pif
	return v, nil
}

// deviceSlot orders VIF devices, which XAPI numbers "0", "1", ...
func deviceSlot(device string) int {
	n, err := strconv.Atoi(device)
	if err != nil {
		return -1
	}
	return n
}
