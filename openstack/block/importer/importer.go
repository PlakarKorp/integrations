/*
 * Copyright (c) 2026 Peeyush Aggarwal <peeyushaggarwal94@gmail.com>
 *
 * Permission to use, copy, modify, and distribute this software for any
 * purpose with or without fee is hereby granted, provided that the above
 * copyright notice and this permission notice appear in all copies.
 *
 * THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
 * WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
 * MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
 * ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
 * WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
 * ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
 * OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
 */

package importer

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/PlakarKorp/integrations/openstack/block"
	"github.com/PlakarKorp/integrations/openstack/common"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
)

//go:embed schema.json
var ImporterSchema []byte

type Importer struct {
	client   *common.Client
	volumeID string
	// transfer is the openstack_transfer option: how the volume's bytes
	// reach plakar.
	transfer common.Transfer
	// snapshot is the openstack_snapshot option: false reads the volume
	// itself, attached in place, instead of a clone of its snapshot.
	snapshot bool
	// cleanup holds the snapshot, temporary volume and its attachment or
	// image a backup creates. Closing the disk reader runs it; Close runs
	// whatever is left, for when the reader was never opened.
	cleanup common.Cleanup
}

func NewImporter(ctx context.Context, opts *integration.Options, proto string, params map[string]string) (integration.Importer, error) {
	volumeID := strings.TrimPrefix(params["location"], proto+"://")
	if volumeID == common.SpawnLocation {
		return nil, fmt.Errorf("location: %q is the create-new placeholder, not a real volume to back up", params["location"])
	}
	if !common.IDFormat.MatchString(volumeID) {
		return nil, fmt.Errorf("location: bad value: %q is not %s://<volume-id>", params["location"], proto)
	}
	cfg, err := common.ParseConnectorConfig(params)
	if err != nil {
		return nil, err
	}
	snapshot, err := parseSnapshot(params["openstack_snapshot"])
	if err != nil {
		return nil, err
	}
	// Without a snapshot there is no clone to upload: Glance would have to
	// read the volume itself, which is attach's job here.
	if !snapshot && cfg.Transfer != common.TransferAttach {
		return nil, fmt.Errorf("openstack_snapshot=false needs openstack_transfer=attach, not %q", cfg.Transfer)
	}
	clients, err := common.Connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if len(clients) != 1 {
		return nil, fmt.Errorf("connect: expected one region, got %d", len(clients))
	}
	return &Importer{client: clients[0], volumeID: volumeID, transfer: cfg.Transfer, snapshot: snapshot}, nil
}

// parseSnapshot takes the option as written, as the schema's enum does;
// unset is true.
func parseSnapshot(value string) (bool, error) {
	switch value {
	case "", "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("openstack_snapshot: must be true or false, not %q", value)
	}
}

func (imp *Importer) Origin() string { return imp.volumeID }
func (imp *Importer) Type() string   { return block.Protocol }
func (imp *Importer) Root() string   { return "/" }

// FLAG_STREAM: Import is not safe to call twice, it creates a real snapshot.
func (imp *Importer) Flags() location.Flags { return location.FLAG_STREAM }

func (imp *Importer) Ping(ctx context.Context) error {
	_, err := imp.client.GetVolume(ctx, imp.volumeID)
	return err
}

// Import emits /<volume-id>.qcow2 and /.METADATA.json. The disk keeps its
// .qcow2 name whatever its format; the metadata's image carries the real one.
func (imp *Importer) Import(ctx context.Context, records chan<- *integration.Record, _ <-chan *integration.Result) (map[string]string, error) {
	defer close(records)

	vol, err := imp.client.GetVolume(ctx, imp.volumeID)
	if err != nil {
		return nil, err
	}

	// Resolve the transfer before the snapshot: one that cannot be taken
	// fails the backup with nothing to clean up.
	resolved, err := imp.client.ResolveTransfer(ctx, imp.transfer)
	if err != nil {
		return nil, err
	}

	disk, err := imp.readDisk(ctx, resolved, vol)
	if err != nil {
		return nil, err
	}

	// Emit the disk. Plakar reads it when it opens the record, and closing
	// the reader deletes the temporary resources.
	name := block.DiskName(imp.volumeID, common.DiskFormat(disk.Metadata))
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case records <- integration.NewRecord("/"+name, "", integration.FileInfo{
		Lname:    name,
		Lmode:    0600,
		Lsize:    -1,
		LmodTime: time.Now(),
	}, nil, disk.Reader):
	}

	// Emit what restore needs to recreate the volume, including the disk's
	// real format.
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case records <- integration.NewRecord("/"+block.MetadataName, "", integration.FileInfo{
		Lname:    block.MetadataName,
		Lmode:    0600,
		Lsize:    -1,
		LmodTime: time.Now(),
	}, nil, common.JSONReader(disk.Metadata)):
	}
	return nil, nil //nolint:nilnil // no import metadata
}

// readDisk reads the volume itself under openstack_snapshot=false, which
// NewImporter only allows with openstack_transfer=attach. Otherwise it
// snapshots and clones the volume, then attaches the clone or sends it
// through Glance as resolved. What it attaches or creates goes into
// imp.cleanup.
func (imp *Importer) readDisk(ctx context.Context, resolved common.ResolvedTransfer, vol *volumes.Volume) (*common.Disk, error) {
	if !imp.snapshot {
		disk, err := imp.client.ReadVolumeDirect(ctx, resolved.Host, vol, &imp.cleanup)
		if err != nil {
			return nil, fmt.Errorf("openstack_transfer=attach: %w", err)
		}
		return disk, nil
	}
	snap, err := imp.client.SnapshotVolume(ctx, vol.ID, &imp.cleanup)
	if err != nil {
		return nil, err
	}
	tmp, err := imp.client.CreateVolumeFromSnapshot(ctx, snap, &imp.cleanup)
	if err != nil {
		return nil, err
	}
	return imp.client.ReadCinderDisk(ctx, resolved, vol, snap, tmp, &imp.cleanup)
}

func (imp *Importer) Close(ctx context.Context) error {
	imp.cleanup.Run(ctx)
	return nil
}
