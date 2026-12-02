package simulator_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureDir holds what TestCapture recorded from a real pool master.
const captureDir = "testdata/xcp-ng-8.3.0"

// Placeholders in captured params and error data, for values that differ
// between pools.
const (
	phSession = "<session>"
	phVM      = "<vm>"
	phVMUUID  = "<vm-uuid>"
	phVDI     = "<vdi>"
	phVDIUUID = "<vdi-uuid>"
)

// errorCase is a call and the error XAPI answered.
type errorCase struct {
	Name    string   `json:"name"`
	Method  string   `json:"method"`
	Params  []any    `json:"params"`
	Message string   `json:"message"`
	Data    []string `json:"data"`
}

// exportCase is an export_raw_vdi request and how XAPI answered.
type exportCase struct {
	Name          string            `json:"name"`
	Query         map[string]string `json:"query"`
	Status        int               `json:"status"`
	ContentLength bool              `json:"content_length"`
}

// destroyObservations is what is left of a snapshot after each way of
// destroying it.
type destroyObservations struct {
	// VDI.destroy on a snapshot disk, then VM.destroy.
	VDIDestroyRemovesVBD     bool `json:"vdi_destroy_removes_vbd"`
	VDIDestroyUpdatesVMVBDs  bool `json:"vdi_destroy_updates_vm_vbds"`
	VDIDestroyUpdatesSource  bool `json:"vdi_destroy_updates_source_snapshots"`
	VMDestroyRemovesVBDs     bool `json:"vm_destroy_removes_vbds"`
	VMDestroyKeepsVDIs       bool `json:"vm_destroy_keeps_vdis"`
	VMDestroyUpdatesParent   bool `json:"vm_destroy_updates_parent_snapshots"`
	VMDestroyLeavesVDIUnused bool `json:"vm_destroy_leaves_vdi_without_vbds"`
}

// Captured record keys, class/kind.
const (
	recVM      = "VM"
	recDiskVBD = "VBD/Disk"
	recCDVBD   = "VBD/CD"
	recDiskVDI = "VDI/Disk"
	recISOVDI  = "VDI/ISO"
	recDiskSR  = "SR/user"
	recISOSR   = "SR/iso"
	recVIF     = "VIF"
	recNetwork = "network"
	recPIF     = "PIF"
)

func readCapture(t *testing.T, name string, out any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(captureDir, name))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(b, out))
}

// kind names the JSON type of a decoded value.
func kind(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case bool:
		return "bool"
	case float64:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", v)
}

func TestDefaultsMatchCapture(t *testing.T) {
	var captured map[string]map[string]any
	readCapture(t, "records.json", &captured)

	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Disks: []simulator.Disk{{Contents: []byte("x")}}, CDs: []simulator.CD{{}}, VIFs: []simulator.VIF{{}}})
	pif := sim.Record(sim.Network.Ref)["PIFs"].([]any)[0].(string)

	for key, ref := range map[string]string{
		recVM:      vm.Ref,
		recDiskVBD: vm.Disks[0].VBD.Ref,
		recDiskVDI: vm.Disks[0].VDI.Ref,
		recCDVBD:   vm.CDs[0].VBD.Ref,
		recISOVDI:  vm.CDs[0].VDI.Ref,
		recDiskSR:  sim.LocalSR.Ref,
		recISOSR:   sim.ISOSR.Ref,
		recVIF:     vm.VIFs[0].Ref,
		recNetwork: sim.Network.Ref,
		recPIF:     pif,
	} {
		t.Run(key, func(t *testing.T) {
			want := captured[key]
			if want == nil && (key == recVIF || key == recNetwork || key == recPIF) {
				t.Skip("not captured yet: run TestCapture again")
			}
			require.NotEmpty(t, want)
			for field, v := range sim.Record(ref) {
				if assert.Contains(t, want, field, "XCP-ng has no field %s", field) {
					assert.Equal(t, kind(want[field]), kind(v), "type of %s", field)
				}
			}
		})
	}
}

// rawCall returns the error of a JSON-RPC call as sent, or nil.
func rawCall(t *testing.T, sim *simulator.Simulator, method string, params []any) *errorCase {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	require.NoError(t, err)
	resp, err := http.Post(sim.URL+"/jsonrpc", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var res struct {
		Error *errorCase `json:"error"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&res))
	return res.Error
}

func TestErrorsMatchCapture(t *testing.T) {
	var cases []errorCase
	readCapture(t, "errors.json", &cases)

	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{})
	session := login(t, sim)
	sub := map[string]string{phSession: session, phVM: vm.Ref, phVMUUID: vm.UUID}
	back := map[string]string{session: phSession, vm.Ref: phVM, vm.UUID: phVMUUID}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			params := make([]any, len(c.Params))
			for i, v := range c.Params {
				if s, ok := v.(string); ok {
					v = cmp.Or(sub[s], s)
				}
				params[i] = v
			}
			got := rawCall(t, sim, c.Method, params)
			require.NotNil(t, got)
			data := make([]string, len(got.Data))
			for i, d := range got.Data {
				data[i] = cmp.Or(back[d], d)
			}
			assert.Equal(t, c.Message, got.Message)
			assert.Equal(t, c.Data, data)
		})
	}
	// A failed login opens no session.
	assert.Equal(t, 1, sim.Sessions())
}

func TestExportMatchesCapture(t *testing.T) {
	var cases []exportCase
	readCapture(t, "export_raw_vdi.json", &cases)

	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Disks: []simulator.Disk{{Contents: []byte("raw disk")}}})
	disk := vm.Disks[0].VDI
	session := login(t, sim)
	sub := map[string]string{phSession: session, phVDI: disk.Ref, phVDIUUID: disk.UUID}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			q := url.Values{}
			for k, v := range c.Query {
				q.Set(k, cmp.Or(sub[v], v))
			}
			resp, err := http.Get(sim.URL + "/export_raw_vdi?" + q.Encode())
			require.NoError(t, err)
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			assert.Equal(t, c.Status, resp.StatusCode)
			if c.Status == http.StatusOK {
				assert.Equal(t, c.ContentLength, resp.ContentLength >= 0, "Content-Length sent")
			}
		})
	}
}

// refShape hides which object a ref names, keeping whether it names one.
func refShape(v any) any {
	if s, ok := v.(string); ok && strings.HasPrefix(s, "OpaqueRef:") && s != simulator.NullRef {
		return "<ref>"
	}
	return v
}

func TestSnapshotMatchesCapture(t *testing.T) {
	var live, snap map[string]map[string]any
	readCapture(t, "records.json", &live)
	readCapture(t, "snapshot.json", &snap)

	// The captured VM: a running VM with a disk and an ISO in a CD drive.
	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{
		Disks: []simulator.Disk{{
			Userdevice: live[recDiskVBD]["userdevice"].(string),
			Contents:   []byte("x"),
			VBDRecord:  map[string]any{"device": live[recDiskVBD]["device"]},
			Record:     map[string]any{"allowed_operations": live[recDiskVDI]["allowed_operations"]},
		}},
		CDs:  []simulator.CD{{Userdevice: live[recCDVBD]["userdevice"].(string)}},
		VIFs: []simulator.VIF{{}},
		Record: map[string]any{
			"allowed_operations": live[recVM]["allowed_operations"],
			"domid":              live[recVM]["domid"],
			"resident_on":        "OpaqueRef:host",
		},
	})
	sim.Update(vm.CDs[0].VBD.Ref, map[string]any{"device": live[recCDVBD]["device"]})
	session := login(t, sim)
	snapRef := result[string](t, sim, "VM.snapshot", session, vm.Ref, "snap")

	got := map[string]map[string]any{recVM: sim.Record(snapRef)}
	for _, ref := range got[recVM]["VBDs"].([]any) {
		vbd := sim.Record(ref.(string))
		got["VBD/"+vbd["type"].(string)] = vbd
		if vbd["type"] == "Disk" {
			got[recDiskVDI] = sim.Record(vbd["VDI"].(string))
		}
	}
	got[recVIF] = sim.Record(got[recVM]["VIFs"].([]any)[0].(string))
	if snap[recVIF] != nil {
		for _, f := range []string{"device", "network", "currently_attached", "MAC_autogenerated"} {
			assert.Equal(t, refShape(snap[recVIF][f]), refShape(got[recVIF][f]), "VIF %s", f)
		}
	}

	for key, fields := range map[string][]string{
		recVM:      {"power_state", "domid", "is_a_snapshot", "is_a_template", "resident_on", "snapshot_of", "snapshot_info"},
		recDiskVBD: {"type", "userdevice", "device", "mode", "bootable", "empty", "currently_attached", "VDI"},
		recCDVBD:   {"type", "userdevice", "device", "mode", "bootable", "empty", "currently_attached", "VDI"},
		recDiskVDI: {"is_a_snapshot", "snapshot_of", "read_only", "sharable", "type"},
	} {
		require.Contains(t, got, key)
		for _, f := range fields {
			assert.Equal(t, refShape(snap[key][f]), refShape(got[key][f]), "%s %s", key, f)
		}
	}
	assert.ElementsMatch(t, snap[recVM]["allowed_operations"], got[recVM]["allowed_operations"], "VM allowed_operations")
	assert.ElementsMatch(t, snap[recDiskVDI]["allowed_operations"], got[recDiskVDI]["allowed_operations"], "VDI allowed_operations")
	assert.Equal(t, snap[recDiskVDI]["uuid"] == snap[recDiskVDI]["location"], got[recDiskVDI]["uuid"] == got[recDiskVDI]["location"], "VDI location is its uuid")
	assert.Regexp(t, `^\d{8}T\d{2}:\d{2}:\d{2}Z$`, snap[recVM]["snapshot_time"])
	assert.Regexp(t, `^\d{8}T\d{2}:\d{2}:\d{2}Z$`, got[recVM]["snapshot_time"])
	// The CD keeps the VM's ISO, the disk gets a new VDI.
	assert.Equal(t, vm.CDs[0].VDI.Ref, got[recCDVBD]["VDI"])
	assert.Equal(t, vm.Disks[0].VDI.Ref, got[recDiskVDI]["snapshot_of"])
	assert.Contains(t, sim.SnapshotsOf(vm.Ref), snapRef)
}

func TestDestroyMatchesCapture(t *testing.T) {
	var want destroyObservations
	readCapture(t, "destroy.json", &want)

	sim := simulator.New(t)
	vm := sim.AddVM(simulator.VM{Disks: []simulator.Disk{{Contents: []byte("x")}}, CDs: []simulator.CD{{}}})
	session := login(t, sim)
	diskVBDs := func(snapRef string) (vbds, vdis []string) {
		for _, ref := range sim.Record(snapRef)["VBDs"].([]any) {
			vbd := sim.Record(ref.(string))
			vbds = append(vbds, ref.(string))
			if vbd["type"] == "Disk" {
				vdis = append(vdis, vbd["VDI"].(string))
			}
		}
		return vbds, vdis
	}
	refs := func(ref, field string) []any { return sim.Record(ref)[field].([]any) }

	var got destroyObservations
	snapRef := result[string](t, sim, "VM.snapshot", session, vm.Ref, "a")
	vbds, vdis := diskVBDs(snapRef)
	var diskVBD string
	for _, ref := range vbds {
		if sim.Record(ref)["VDI"] == vdis[0] {
			diskVBD = ref
		}
	}
	_, failure := call(t, sim, "VDI.destroy", session, vdis[0])
	require.Nil(t, failure)
	got.VDIDestroyRemovesVBD = !sim.Exists(diskVBD)
	got.VDIDestroyUpdatesVMVBDs = !slices.Contains(refs(snapRef, "VBDs"), any(diskVBD))
	got.VDIDestroyUpdatesSource = !slices.Contains(refs(vm.Disks[0].VDI.Ref, "snapshots"), any(vdis[0]))
	_, failure = call(t, sim, "VM.destroy", session, snapRef)
	require.Nil(t, failure)

	snapRef = result[string](t, sim, "VM.snapshot", session, vm.Ref, "b")
	vbds, vdis = diskVBDs(snapRef)
	_, failure = call(t, sim, "VM.destroy", session, snapRef)
	require.Nil(t, failure)
	got.VMDestroyRemovesVBDs = !slices.ContainsFunc(vbds, sim.Exists)
	got.VMDestroyKeepsVDIs = !slices.ContainsFunc(vdis, func(r string) bool { return !sim.Exists(r) })
	got.VMDestroyUpdatesParent = !slices.Contains(refs(vm.Ref, "snapshots"), any(snapRef))
	got.VMDestroyLeavesVDIUnused = len(refs(vdis[0], "VBDs")) == 0

	assert.Equal(t, want, got)
}
