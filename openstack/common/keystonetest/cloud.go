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

package keystonetest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

const (
	Region  = "RegionOne"
	Project = "p1"
)

// imageFields are the image create request's own top-level fields; anything
// else is a custom property, e.g. cinder_encryption_key_id.
var imageFields = map[string]struct{}{
	"name": {}, "disk_format": {}, "visibility": {}, "container_format": {}, "tags": {},
}

// Cloud is a Keystone, Cinder and Glance for one project in Region. Any call
// it does not expect, including deleting a resource twice or deleting a
// volume it did not create, fails the test.
type Cloud struct {
	AuthURL string
	// MetadataURL is the metadata service a Nova server reaches at a
	// link-local address, served here instead. It answers 404 unless HostID
	// is set.
	MetadataURL string
	// HostID is the Nova server the test host pretends to be, as the
	// metadata service reports it; empty means the host is off the cloud.
	HostID string
	// HostProject is the project the metadata service reports; Project if
	// empty.
	HostProject string
	// DeviceDir stands in for the host's /dev/disk/by-id: attaching a volume
	// to any server puts a file named after it there, holding Disk, as the
	// host's kernel would show a volume attached to it; detaching removes
	// it. The name is the one Nova's libvirt driver gives a volume,
	// virtio-<first 20 characters of its ID>.
	DeviceDir string
	// NoDevice makes an attached volume never turn up in DeviceDir.
	NoDevice bool
	// DeviceUnreadable makes the device turn up with no permissions, as a
	// real one has for a process that is neither root nor in the disk
	// group.
	DeviceUnreadable bool
	// DeviceReadOnly makes the device turn up readable but not writable.
	DeviceReadOnly bool
	// DetachingPolls is how many reads report a detached volume as detaching
	// before it is available again.
	DetachingPolls int
	// Disk is the content of every image, and of every attached volume.
	Disk []byte
	// ImageSize overrides an image's reported byte size; 0 means len(Disk).
	ImageSize int
	// FailUpload makes Cinder refuse to upload a volume to an image.
	FailUpload bool
	// UploadDies makes Cinder's upload of a volume fail once the volume is
	// done uploading: the image is deleted, as Cinder does, and the volume
	// is available again.
	UploadDies   bool
	FailDownload bool
	// FailDeletes is how many deletes fail with a 500, leaving the resource.
	FailDeletes int
	// CreatingPolls is how many reads report a new snapshot or volume as
	// creating.
	CreatingPolls int
	// SavingPolls is how many reads report an image that just received its
	// data as saving.
	SavingPolls int
	// UploadingPolls is how many reads report a volume uploading to Glance as
	// uploading, and its image as saving.
	UploadingPolls int
	// DeletingPolls is how many reads report a deleted volume as deleting
	// before it is gone.
	DeletingPolls int
	// SnapshotStatus and ImageStatus, when set, are the statuses new
	// snapshots and images end in, instead of available and active.
	SnapshotStatus string
	ImageStatus    string
	// FailImageData makes uploading an image's data fail with a 500.
	FailImageData bool
	// VolumeErrors is how many volumes created from an image end in error.
	VolumeErrors int
	// FailVolumeList makes listing volumes fail with a 500.
	FailVolumeList bool
	// BootFromVolume makes every image carry a block_device_mapping
	// property, as the one Nova creates for a boot-from-volume server does.
	BootFromVolume bool
	// FailSetBootable makes marking a volume bootable fail with a 400.
	FailSetBootable bool
	// FailVolumeAttach makes attaching a volume to a server fail with a 400.
	FailVolumeAttach bool
	// AttachedStatus, when set, is what reads report for an attached volume
	// instead of in-use: "attaching" for an attachment that never finishes,
	// "error_attaching" for one Nova gave up on.
	AttachedStatus string
	// FailImageReads is how many image reads fail with a 500 before succeeding.
	FailImageReads int
	// EncryptionKeyID, when set, is the cinder_encryption_key_id Glance
	// reports on an image created from an encrypted volume, including
	// through a snapshot.
	EncryptionKeyID string

	t              *testing.T
	mu             sync.Mutex
	next           int
	resources      map[string]*resource
	vanished       map[string]bool
	uploads        []Upload
	requests       []VolumeRequest
	written        map[string][]byte
	serversCreated int
	bootVolumes    []string
	mux            *http.ServeMux
}

// Upload is an image created through Glance, and the data uploaded to it.
type Upload struct {
	ID, Name, DiskFormat, Visibility string
	Properties                       map[string]string
	Tags                             []string
	Data                             []byte
}

// VolumeRequest is a request to create a volume from an image, or a blank
// one when ImageID is empty.
type VolumeRequest struct {
	ImageID          string            `json:"imageRef"`
	Name             string            `json:"name"`
	Description      string            `json:"description"`
	VolumeType       string            `json:"volume_type"`
	AvailabilityZone string            `json:"availability_zone"`
	Size             int               `json:"size"`
	Metadata         map[string]string `json:"metadata"`
}

type resource struct {
	kind       string // volume, snapshot or image
	ours       bool   // created during the test, not given to NewCloud
	source     string // the snapshot a volume was made from, or an image's volume
	creating   int    // reads left reporting creating
	uploading  int    // reads left reporting uploading
	deleting   int    // reads left reporting deleting, once deleted
	deleted    bool
	queued     bool   // an image created through Glance, waiting for its data
	format     string // an image's disk_format, when not qcow2
	final      string // the status a volume ends in, when not available
	encrypted  bool   // a volume of an encrypted type
	blank      bool   // a volume created from nothing: its device is empty
	bootable   bool   // a volume marked bootable through os-set_bootable
	attachedTo string // the server a volume is attached to
	detaching  int    // reads left reporting detaching, once detached
	fromCinder bool   // an image Cinder uploads a volume to
	// imageMetadata is a volume's image metadata, set through
	// os-set_image_metadata or copied from the image it was created from.
	imageMetadata map[string]string
	// metadata is a volume's or snapshot's metadata, or the properties of an
	// image created through Glance, as given on create.
	metadata map[string]string
	// tags are an image's Glance tags, as given on create.
	tags []string
}

// Encrypt marks an existing volume as being of an encrypted type.
func (c *Cloud) Encrypt(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.resources[id]; ok {
		r.encrypted = true
	}
}

// NewCloud serves a cloud holding the given volumes.
func NewCloud(t *testing.T, volumes ...string) *Cloud {
	t.Helper()
	c := &Cloud{
		DeviceDir: t.TempDir(),
		Disk:      []byte("disk bytes"),
		t:         t,
		resources: map[string]*resource{},
		vanished:  map[string]bool{},
		written:   map[string][]byte{},
	}
	for _, v := range volumes {
		c.resources[v] = &resource{kind: "volume"}
	}

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c.AuthURL = srv.URL + "/identity/v3/"
	c.MetadataURL = srv.URL + "/openstack/latest/meta_data.json"

	block := "/volume/v3/" + Project
	mux.HandleFunc("POST /identity/v3/auth/tokens", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Subject-Token", "fake-token")
		c.reply(w, http.StatusCreated, map[string]any{"token": map[string]any{
			"expires_at": "2999-01-01T00:00:00.000000Z",
			"project":    map[string]any{"id": Project},
			"catalog": []any{
				catalogEntry("volumev3", srv.URL+block),
				catalogEntry("image", srv.URL+"/image/"),
				catalogEntry("compute", srv.URL+"/compute/"),
				catalogEntry("network", srv.URL+"/network/"),
			},
		}})
	})
	mux.HandleFunc("GET "+block+"/volumes/detail", func(w http.ResponseWriter, r *http.Request) {
		if c.FailVolumeList {
			c.reply(w, http.StatusInternalServerError, nil)
			return
		}
		c.reply(w, http.StatusOK, map[string]any{"volumes": []any{}})
	})
	mux.HandleFunc("GET "+block+"/volumes/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		status, ok := c.read(id, "volume")
		if !ok {
			c.reply(w, http.StatusNotFound, nil)
			return
		}
		v := volume(id, status)
		// A volume made from an encrypted one's snapshot is encrypted too.
		if c.isEncryptedChain(id) {
			v["encrypted"] = true
		}
		c.reply(w, http.StatusOK, map[string]any{"volume": v})
	})
	mux.HandleFunc("POST "+block+"/volumes", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Volume struct {
				SnapshotID string `json:"snapshot_id"`
				VolumeRequest
			} `json:"volume"`
		}
		c.decode(r, &body)
		var id string
		var ok bool
		switch {
		case body.Volume.ImageID != "":
			id, ok = c.createFromImage(body.Volume.VolumeRequest)
		case body.Volume.SnapshotID != "":
			id, ok = c.create("volume", "tmp", body.Volume.SnapshotID, body.Volume.Metadata)
		default:
			id, ok = c.createBlank(body.Volume.VolumeRequest), true
		}
		if !ok {
			c.unexpected(w, r)
			return
		}
		c.reply(w, http.StatusAccepted, map[string]any{"volume": volume(id, "creating")})
	})
	mux.HandleFunc("POST "+block+"/volumes/{id}/action", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Upload *struct {
				DiskFormat string `json:"disk_format"`
			} `json:"os-volume_upload_image"`
			SetImageMetadata *struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"os-set_image_metadata"`
			SetBootable *struct {
				Bootable bool `json:"bootable"`
			} `json:"os-set_bootable"`
		}
		c.decode(r, &body)
		switch {
		case body.SetBootable != nil:
			if c.FailSetBootable || !c.setBootable(r.PathValue("id"), body.SetBootable.Bootable) {
				c.reply(w, http.StatusBadRequest, nil)
				return
			}
			w.WriteHeader(http.StatusOK)
		case body.SetImageMetadata != nil:
			// Cinder copies a new volume's image metadata from its snapshot
			// while creating it: refuse, so callers must wait for available.
			if !c.setImageMetadata(r.PathValue("id"), body.SetImageMetadata.Metadata) {
				c.reply(w, http.StatusBadRequest, nil)
				return
			}
			c.reply(w, http.StatusOK, map[string]any{"metadata": body.SetImageMetadata.Metadata})
		case body.Upload != nil:
			if c.FailUpload {
				c.reply(w, http.StatusBadRequest, nil)
				return
			}
			id, ok := c.create("image", "image", r.PathValue("id"), nil)
			if !ok {
				c.unexpected(w, r)
				return
			}
			c.setImageFormat(id, body.Upload.DiskFormat)
			c.reply(w, http.StatusAccepted, map[string]any{"os-volume_upload_image": map[string]any{"image_id": id}})
		default:
			c.unexpected(w, r)
		}
	})
	mux.HandleFunc("DELETE "+block+"/volumes/{id}", c.delete)
	mux.HandleFunc("POST "+block+"/snapshots", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Snapshot struct {
				VolumeID string            `json:"volume_id"`
				Metadata map[string]string `json:"metadata"`
			} `json:"snapshot"`
		}
		c.decode(r, &body)
		id, ok := c.create("snapshot", "snapshot", body.Snapshot.VolumeID, body.Snapshot.Metadata)
		if !ok {
			c.unexpected(w, r)
			return
		}
		c.reply(w, http.StatusAccepted, map[string]any{"snapshot": snapshot(id, body.Snapshot.VolumeID, "creating")})
	})
	mux.HandleFunc("GET "+block+"/snapshots/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		status, ok := c.read(id, "snapshot")
		if !ok {
			c.reply(w, http.StatusNotFound, nil)
			return
		}
		c.reply(w, http.StatusOK, map[string]any{"snapshot": snapshot(id, c.source(id), status)})
	})
	mux.HandleFunc("DELETE "+block+"/snapshots/{id}", c.delete)
	// Glance's catalog URL is unversioned, so gophercloud reads its versions.
	mux.HandleFunc("GET /image/{$}", func(w http.ResponseWriter, r *http.Request) {
		c.reply(w, http.StatusMultipleChoices, map[string]any{"versions": []any{
			map[string]any{"id": "v2.16", "status": "CURRENT"},
		}})
	})
	mux.HandleFunc("POST /image/v2/images", func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]any
		c.decode(r, &raw)
		name, _ := raw["name"].(string)
		diskFormat, _ := raw["disk_format"].(string)
		visibility, _ := raw["visibility"].(string)
		// Custom image properties, e.g. cinder_encryption_key_id, ride along
		// as top-level string fields alongside Glance's own.
		var properties map[string]string
		for k, v := range raw {
			if _, known := imageFields[k]; known {
				continue
			}
			s, ok := v.(string)
			if !ok {
				continue
			}
			if properties == nil {
				properties = make(map[string]string)
			}
			properties[k] = s
		}
		var tags []string
		if list, ok := raw["tags"].([]any); ok {
			for _, v := range list {
				if s, ok := v.(string); ok {
					tags = append(tags, s)
				}
			}
		}
		id := c.createImage(Upload{Name: name, DiskFormat: diskFormat, Visibility: visibility, Properties: properties, Tags: tags})
		c.reply(w, http.StatusCreated, map[string]any{
			"id": id, "name": name, "status": "queued", "disk_format": diskFormat, "container_format": "bare",
		})
	})
	mux.HandleFunc("PUT /image/v2/images/{id}/file", func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		assert.NoError(c.t, err, "read the image data")
		switch status := c.storeImageData(r.PathValue("id"), data); status {
		case 0:
			c.unexpected(w, r)
		case http.StatusNoContent:
			w.WriteHeader(status)
		default:
			c.reply(w, status, nil)
		}
	})
	mux.HandleFunc("GET /image/v2/images/{id}", func(w http.ResponseWriter, r *http.Request) {
		if c.consumeFailImageRead() {
			c.reply(w, http.StatusInternalServerError, nil)
			return
		}
		id := r.PathValue("id")
		status, ok := c.read(id, "image")
		if !ok {
			c.reply(w, http.StatusNotFound, nil)
			return
		}
		size := len(c.Disk)
		if c.ImageSize != 0 {
			size = c.ImageSize
		}
		body := map[string]any{
			"id": id, "status": status, "disk_format": c.imageFormat(id), "container_format": "bare", "size": size,
		}
		if c.BootFromVolume {
			body["block_device_mapping"] = "[]"
		}
		if c.EncryptionKeyID != "" && c.isEncryptedChain(id) {
			body["cinder_encryption_key_id"] = c.EncryptionKeyID
			body["cinder_encryption_key_deletion_policy"] = "on_image_deletion"
		}
		c.reply(w, http.StatusOK, body)
	})
	mux.HandleFunc("GET /image/v2/images/{id}/file", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := c.read(r.PathValue("id"), "image"); !ok {
			c.unexpected(w, r)
			return
		}
		if c.FailDownload {
			c.reply(w, http.StatusInternalServerError, nil)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(c.Disk)
	})
	mux.HandleFunc("DELETE /image/v2/images/{id}", c.delete)
	// Nova and Neutron's catalog URLs are unversioned, like Glance's.
	mux.HandleFunc("GET /compute/{$}", func(w http.ResponseWriter, r *http.Request) {
		c.reply(w, http.StatusMultipleChoices, map[string]any{"versions": []any{
			map[string]any{"id": "v2.1", "status": "CURRENT"},
		}})
	})
	mux.HandleFunc("GET /network/{$}", func(w http.ResponseWriter, r *http.Request) {
		c.reply(w, http.StatusMultipleChoices, map[string]any{"versions": []any{
			map[string]any{"id": "v2.0", "status": "CURRENT"},
		}})
	})
	mux.HandleFunc("POST /compute/servers", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Server struct {
				ImageRef     string `json:"imageRef"`
				BlockDevices []struct {
					UUID            string `json:"uuid"`
					SourceType      string `json:"source_type"`
					DestinationType string `json:"destination_type"`
					BootIndex       int    `json:"boot_index"`
				} `json:"block_device_mapping_v2"`
			} `json:"server"`
		}
		c.decode(r, &body)
		c.mu.Lock()
		c.next++
		id := fmt.Sprintf("server-%d", c.next)
		c.mu.Unlock()
		for _, d := range body.Server.BlockDevices {
			if body.Server.ImageRef != "" || d.SourceType != "volume" || d.DestinationType != "volume" || d.BootIndex != 0 {
				c.unexpected(w, r)
				return
			}
			if !c.boot(d.UUID, id) {
				c.reply(w, http.StatusBadRequest, nil)
				return
			}
		}
		c.mu.Lock()
		c.serversCreated++
		c.mu.Unlock()
		c.reply(w, http.StatusAccepted, map[string]any{"server": map[string]any{"id": id, "status": "BUILD"}})
	})
	mux.HandleFunc("POST /compute/servers/{id}/os-volume_attachments", func(w http.ResponseWriter, r *http.Request) {
		if c.FailVolumeAttach {
			c.reply(w, http.StatusBadRequest, nil)
			return
		}
		var body struct {
			VolumeAttachment struct {
				VolumeID string `json:"volumeId"`
				Device   string `json:"device"`
			} `json:"volumeAttachment"`
		}
		c.decode(r, &body)
		switch status := c.attach(body.VolumeAttachment.VolumeID, r.PathValue("id")); status {
		case 0:
			c.unexpected(w, r)
		case http.StatusOK:
			c.reply(w, status, map[string]any{"volumeAttachment": map[string]any{
				"id":       body.VolumeAttachment.VolumeID,
				"volumeId": body.VolumeAttachment.VolumeID,
				"device":   body.VolumeAttachment.Device,
				"serverId": r.PathValue("id"),
			}})
		default:
			c.reply(w, status, nil)
		}
	})
	mux.HandleFunc("DELETE /compute/servers/{id}/os-volume_attachments/{volume}", func(w http.ResponseWriter, r *http.Request) {
		if !c.detach(r.PathValue("volume"), r.PathValue("id")) {
			c.unexpected(w, r)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /openstack/latest/meta_data.json", func(w http.ResponseWriter, r *http.Request) {
		if c.HostID == "" {
			c.reply(w, http.StatusNotFound, nil)
			return
		}
		c.reply(w, http.StatusOK, map[string]any{"uuid": c.HostID, "project_id": cmp.Or(c.HostProject, Project)})
	})
	mux.HandleFunc("/", c.unexpected)
	c.mux = mux
	return c
}

// Overrule registers a handler for pattern (as http.ServeMux expects, e.g.
// "GET /servers/{id}"), checked ahead of Cloud's own routes. For endpoints
// Cloud does not fake, such as Nova and Neutron.
func (c *Cloud) Overrule(pattern string, handler http.HandlerFunc) {
	c.mux.HandleFunc(pattern, handler)
}

// Leftovers lists the resources the test created that still exist.
func (c *Cloud) Leftovers() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, id := range slices.Sorted(maps.Keys(c.resources)) {
		if c.resources[id].ours {
			out = append(out, id)
		}
	}
	return out
}

// Uploads lists the images created through Glance, in order.
func (c *Cloud) Uploads() []Upload {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.uploads)
}

// VolumeRequests lists the requests to create a volume from an image or
// from nothing, in order.
func (c *Cloud) VolumeRequests() []VolumeRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

// Written is what the volume's device held when it was last detached: the
// bytes a restore wrote to it. nil for a volume never detached.
func (c *Cloud) Written(volumeID string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.written[volumeID]
}

// ServersCreated is how many Nova server-create calls this cloud has seen.
func (c *Cloud) ServersCreated() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.serversCreated
}

// BootVolumes lists the volumes servers were booted from, in order.
func (c *Cloud) BootVolumes() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.bootVolumes)
}

// Vanish deletes resources behind the client's back, as another user would.
// Reading or deleting them then gets a 404.
func (c *Cloud) Vanish(ids ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		delete(c.resources, id)
		c.vanished[id] = true
	}
}

// SeedImage registers an image Nova created directly from a server snapshot,
// bypassing the Cinder upload-to-image flow createImage tracks.
func (c *Cloud) SeedImage(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resources[id] = &resource{kind: "image", ours: true, creating: c.SavingPolls}
}

// createImage creates an image through Glance: queued until its data comes.
func (c *Cloud) createImage(u Upload) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	id := fmt.Sprintf("image-%d", c.next)
	c.resources[id] = &resource{kind: "image", ours: true, queued: true, format: u.DiskFormat, metadata: u.Properties, tags: u.Tags}
	u.ID = id
	c.uploads = append(c.uploads, u)
	return id
}

// storeImageData returns the status of an image data upload, or 0 for one the
// client must not make: only a queued image takes data.
func (c *Cloud) storeImageData(id string, data []byte) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	res, ok := c.resources[id]
	if !ok || res.kind != "image" || !res.queued {
		return 0
	}
	if c.FailImageData {
		return http.StatusInternalServerError
	}
	res.queued = false
	res.creating = c.SavingPolls
	for i := range c.uploads {
		if c.uploads[i].ID == id {
			c.uploads[i].Data = data
		}
	}
	return http.StatusNoContent
}

func (c *Cloud) imageFormat(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if res, ok := c.resources[id]; ok && res.format != "" {
		return res.format
	}
	return "qcow2"
}

// setImageFormat records the disk_format an upload requested, so a later read
// of the image reflects it.
func (c *Cloud) setImageFormat(id, format string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if res, ok := c.resources[id]; ok {
		res.format = format
	}
}

// setImageMetadata merges md into volume id's image metadata, as
// os-set_image_metadata does. It refuses a volume that is still creating.
func (c *Cloud) setImageMetadata(id string, md map[string]string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	res, ok := c.resources[id]
	if !ok || res.kind != "volume" || res.deleted || res.creating > 0 {
		return false
	}
	if res.imageMetadata == nil {
		res.imageMetadata = map[string]string{}
	}
	maps.Copy(res.imageMetadata, md)
	return true
}

// setBootable reports whether the volume exists, and marks it.
func (c *Cloud) setBootable(id string, bootable bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	res, ok := c.resources[id]
	if !ok || res.kind != "volume" || res.deleted {
		return false
	}
	res.bootable = bootable
	return true
}

// boot attaches the volume to a new server as its root disk. Like Nova, it
// refuses one that is not bootable or not available.
func (c *Cloud) boot(volumeID, serverID string) bool {
	c.mu.Lock()
	res, ok := c.resources[volumeID]
	bootable := ok && res.bootable
	c.mu.Unlock()
	if !bootable || c.attach(volumeID, serverID) != http.StatusOK {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bootVolumes = append(c.bootVolumes, volumeID)
	return true
}

// ImageMetadata returns the image metadata set on volume id.
func (c *Cloud) ImageMetadata(id string) map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if res, ok := c.resources[id]; ok {
		return maps.Clone(res.imageMetadata)
	}
	return nil
}

// Tags returns image id's Glance tags.
func (c *Cloud) Tags(id string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if res, ok := c.resources[id]; ok {
		return slices.Clone(res.tags)
	}
	return nil
}

// Metadata returns what a client reading resource id sees of its metadata: a
// volume's or snapshot's metadata, or an image's properties. An image Cinder
// uploaded a volume to has that volume's image metadata, as Cinder copies it.
func (c *Cloud) Metadata(id string) map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	res, ok := c.resources[id]
	switch {
	case !ok:
		return nil
	case res.fromCinder:
		return maps.Clone(c.resources[res.source].imageMetadata)
	default:
		return maps.Clone(res.metadata)
	}
}

// isEncryptedChain reports whether id, or whatever it was ultimately
// snapshotted or uploaded from, is marked encrypted: real Cinder volumes and
// images created along that chain inherit the source's encrypted type.
func (c *Cloud) isEncryptedChain(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for range c.resources {
		r, ok := c.resources[id]
		if !ok {
			return false
		}
		if r.encrypted {
			return true
		}
		if r.source == "" {
			return false
		}
		id = r.source
	}
	return false
}

// createFromImage creates a volume from an active image, ending in error for
// the first VolumeErrors of them.
func (c *Cloud) createFromImage(req VolumeRequest) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	img, ok := c.resources[req.ImageID]
	// Cinder only creates a volume from an active image.
	if !ok || img.kind != "image" || img.queued || img.creating > 0 || img.deleted {
		return "", false
	}
	c.next++
	id := fmt.Sprintf("restored-%d", c.next)
	// Cinder copies the image's properties, not its tags, into the volume's
	// image metadata.
	r := &resource{kind: "volume", ours: true, source: req.ImageID, creating: c.CreatingPolls, metadata: req.Metadata, imageMetadata: maps.Clone(img.metadata)}
	if c.VolumeErrors > 0 {
		c.VolumeErrors--
		r.final = "error"
	}
	c.resources[id] = r
	c.requests = append(c.requests, req)
	return id, true
}

// createBlank creates a volume from nothing, as a restore that writes the
// disk itself does, ending in error for the first VolumeErrors of them.
func (c *Cloud) createBlank(req VolumeRequest) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	id := fmt.Sprintf("restored-%d", c.next)
	r := &resource{kind: "volume", ours: true, blank: true, creating: c.CreatingPolls, metadata: req.Metadata}
	if c.VolumeErrors > 0 {
		c.VolumeErrors--
		r.final = "error"
	}
	c.resources[id] = r
	c.requests = append(c.requests, req)
	return id
}

func (c *Cloud) create(kind, prefix, source string, metadata map[string]string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if src, ok := c.resources[source]; !ok || src.deleted {
		return "", false
	}
	c.next++
	id := fmt.Sprintf("%s-%d", prefix, c.next)
	r := &resource{kind: kind, ours: true, source: source, metadata: metadata}
	switch kind {
	case "image":
		c.resources[source].uploading = c.UploadingPolls
		r.fromCinder = true
	default:
		r.creating = c.CreatingPolls
	}
	c.resources[id] = r
	return id, true
}

// attach returns the status of attaching the volume to the server, or 0 for
// one the client must not make. Like Nova, it refuses a volume that is not
// available. The device turns up in DeviceDir at once, holding Disk, or
// nothing for a blank volume.
func (c *Cloud) attach(volumeID, serverID string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.resources[volumeID]
	switch {
	case !ok || r.kind != "volume" || r.deleted:
		return 0
	case r.creating > 0 || r.uploading > 0 || r.detaching > 0 || r.attachedTo != "" || r.final != "":
		return http.StatusBadRequest
	}
	r.attachedTo = serverID
	if !c.NoDevice {
		mode := os.FileMode(0o600)
		switch {
		case c.DeviceUnreadable:
			mode = 0
		case c.DeviceReadOnly:
			mode = 0o400
		}
		content := c.Disk
		if r.blank {
			content = nil
		}
		assert.NoError(c.t, os.WriteFile(c.devicePath(volumeID), content, mode))
	}
	return http.StatusOK
}

// detach reports whether the volume was attached to the server, and detaches
// it: the device goes at once, its content kept for Written, and the volume
// reports detaching for a while.
func (c *Cloud) detach(volumeID, serverID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.resources[volumeID]
	if !ok || r.attachedTo != serverID {
		return false
	}
	r.attachedTo = ""
	r.detaching = c.DetachingPolls
	device := c.devicePath(volumeID)
	if data, err := os.ReadFile(device); err == nil {
		c.written[volumeID] = data
	}
	if err := os.Remove(device); err != nil {
		assert.ErrorIs(c.t, err, os.ErrNotExist)
	}
	return true
}

func (c *Cloud) devicePath(volumeID string) string {
	return filepath.Join(c.DeviceDir, "virtio-"+volumeID[:min(len(volumeID), 20)])
}

// Attached lists the volumes attached to any server, for checking that a
// backup detached what it attached.
func (c *Cloud) Attached() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, id := range slices.Sorted(maps.Keys(c.resources)) {
		if c.resources[id].attachedTo != "" {
			out = append(out, id)
		}
	}
	return out
}

// consumeFailImageRead reports whether this read should fail, decrementing FailImageReads.
func (c *Cloud) consumeFailImageRead() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.FailImageReads > 0 {
		c.FailImageReads--
		return true
	}
	return false
}

// source returns what the resource was made from: a snapshot's volume.
func (c *Cloud) source(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.resources[id]; ok {
		return r.source
	}
	return ""
}

// read returns the resource's status, counting down its transient states.
func (c *Cloud) read(id, kind string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.resources[id]
	if !ok || r.kind != kind {
		return "", false
	}
	switch {
	case r.deleted && r.deleting > 0:
		r.deleting--
		return "deleting", true
	case r.deleted:
		delete(c.resources, id)
		return "", false
	case r.creating > 0 && kind == "image":
		r.creating--
		return "saving", true
	case r.creating > 0:
		r.creating--
		return "creating", true
	case r.uploading > 0:
		r.uploading--
		return "uploading", true
	case r.detaching > 0:
		r.detaching--
		return "detaching", true
	case r.attachedTo != "":
		return cmp.Or(c.AttachedStatus, "in-use"), true
	case r.final != "":
		return r.final, true
	case kind == "image" && r.queued:
		return "queued", true
	case kind == "image" && c.resources[r.source] != nil && c.resources[r.source].uploading > 0:
		return "saving", true
	case kind == "image" && r.fromCinder && c.UploadDies:
		// Cinder deletes the image once its upload fails, behind the
		// client's back.
		delete(c.resources, id)
		c.vanished[id] = true
		return "", false
	case kind == "image":
		return cmp.Or(c.ImageStatus, "active"), true
	case kind == "snapshot":
		return cmp.Or(c.SnapshotStatus, "available"), true
	}
	return "available", true
}

func (c *Cloud) delete(w http.ResponseWriter, r *http.Request) {
	switch status := c.applyDelete(r.PathValue("id")); status {
	case 0:
		c.unexpected(w, r)
	case http.StatusAccepted:
		w.WriteHeader(status)
	default:
		c.reply(w, status, nil)
	}
}

// applyDelete returns the status of a delete, or 0 for one the client must not
// make. Like Cinder, it refuses to delete a snapshot or volume that is still
// busy, and a snapshot a volume made from it still depends on, as some backends
// do.
func (c *Cloud) applyDelete(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vanished[id] {
		return http.StatusNotFound
	}
	res, ok := c.resources[id]
	switch {
	case !ok || !res.ours || res.deleted:
		return 0
	// Glance deletes an image in any state; Cinder refuses a busy or attached
	// resource.
	case res.kind != "image" && (res.creating > 0 || res.uploading > 0 || res.detaching > 0 || res.attachedTo != ""),
		res.kind == "snapshot" && c.dependedOn(id):
		return http.StatusBadRequest
	case c.FailDeletes > 0:
		c.FailDeletes--
		return http.StatusInternalServerError
	}
	res.deleted = true
	if res.kind == "volume" {
		res.deleting = c.DeletingPolls
	}
	if res.deleting == 0 {
		delete(c.resources, id)
	}
	return http.StatusAccepted
}

// dependedOn reports whether a volume made from snapshot id still exists.
func (c *Cloud) dependedOn(id string) bool {
	for _, r := range c.resources {
		if r.kind == "volume" && r.source == id {
			return true
		}
	}
	return false
}

func catalogEntry(kind, url string) map[string]any {
	return map[string]any{"type": kind, "endpoints": []any{
		map[string]any{"interface": "public", "region": Region, "region_id": Region, "url": url},
	}}
}

func volume(id, status string) map[string]any {
	return map[string]any{"id": id, "status": status, "size": 1, "volume_type": "lvmdriver-1", "attachments": []any{}}
}

func snapshot(id, volumeID, status string) map[string]any {
	return map[string]any{"id": id, "volume_id": volumeID, "status": status, "size": 1}
}

func (c *Cloud) decode(r *http.Request, v any) {
	assert.NoError(c.t, json.NewDecoder(r.Body).Decode(v), "%s %s: decode body", r.Method, r.URL.Path)
}

func (c *Cloud) reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		assert.NoError(c.t, json.NewEncoder(w).Encode(body))
	}
}

func (c *Cloud) unexpected(w http.ResponseWriter, r *http.Request) {
	c.t.Errorf("unexpected call: %s %s", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusTeapot)
}
