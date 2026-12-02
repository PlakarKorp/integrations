//go:build capture

package simulator_test

// TestCapture records reference data from a real XCP-ng pool master into
// testdata/xcp-ng-<version>, for the simulator to be checked against:
//
//	XAPI_URL=https://pool-master XAPI_USERNAME=root XAPI_PASSWORD=... \
//	XAPI_VM=<vm-uuid> XAPI_INSECURE=true \
//	go test -tags capture -run TestCapture ./xapi/simulator
//
// XAPI_VM must be a VM that allows snapshots, with a disk, an ISO in a CD
// drive and a VIF on a network with a PIF. The capture snapshots it twice and destroys both snapshots; the VM
// itself is only read.

import (
	"bytes"
	"cmp"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type realPool struct {
	t       *testing.T
	base    string
	http    *http.Client
	session string
}

type rpcFailure struct {
	Message string   `json:"message"`
	Data    []string `json:"data"`
}

func (p *realPool) raw(method string, params ...any) (json.RawMessage, *rpcFailure) {
	p.t.Helper()
	if params == nil {
		params = []any{}
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	require.NoError(p.t, err)
	resp, err := p.http.Post(p.base+"/jsonrpc", "application/json", bytes.NewReader(body))
	require.NoError(p.t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(p.t, http.StatusOK, resp.StatusCode)
	var res struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcFailure     `json:"error"`
	}
	require.NoError(p.t, json.NewDecoder(resp.Body).Decode(&res))
	return res.Result, res.Error
}

// call runs a method that must succeed, with the session.
func (p *realPool) call(method string, params ...any) json.RawMessage {
	p.t.Helper()
	res, failure := p.raw(method, append([]any{p.session}, params...)...)
	require.Nil(p.t, failure, "%s: %+v", method, failure)
	return res
}

func (p *realPool) record(class, ref string) map[string]any {
	p.t.Helper()
	var out map[string]any
	require.NoError(p.t, json.Unmarshal(p.call(class+".get_record", ref), &out))
	return out
}

func (p *realPool) exists(class, ref string) bool {
	p.t.Helper()
	_, failure := p.raw(class+".get_uuid", p.session, ref)
	if failure == nil {
		return true
	}
	require.Equal(p.t, "HANDLE_INVALID", failure.Message)
	return false
}

func strs(v any) []string {
	var out []string
	for _, e := range v.([]any) {
		out = append(out, e.(string))
	}
	return out
}

func TestCapture(t *testing.T) {
	for _, env := range []string{"XAPI_URL", "XAPI_USERNAME", "XAPI_PASSWORD", "XAPI_VM"} {
		if os.Getenv(env) == "" {
			t.Fatalf("%s is required", env)
		}
	}
	insecure, _ := strconv.ParseBool(os.Getenv("XAPI_INSECURE"))
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: insecure} //nolint:gosec // opt-in, lab pools
	p := &realPool{t: t, base: strings.TrimRight(os.Getenv("XAPI_URL"), "/"), http: &http.Client{Transport: transport, Timeout: 5 * time.Minute}}

	res, failure := p.raw("session.login_with_password", os.Getenv("XAPI_USERNAME"), os.Getenv("XAPI_PASSWORD"), "0.1", "plakar-capture")
	require.Nil(t, failure, "login: %+v", failure)
	require.NoError(t, json.Unmarshal(res, &p.session))
	t.Cleanup(func() { p.raw("session.logout", p.session) })

	var hosts map[string]map[string]any
	require.NoError(t, json.Unmarshal(p.call("host.get_all_records"), &hosts))
	var version string
	for _, h := range hosts {
		version = h["software_version"].(map[string]any)["product_version"].(string)
	}
	dir := filepath.Join("testdata", "xcp-ng-"+version)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	write := func(name string, v any) {
		b, err := json.MarshalIndent(v, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), append(b, '\n'), 0o644))
	}

	var vmRef string
	require.NoError(t, json.Unmarshal(p.call("VM.get_by_uuid", os.Getenv("XAPI_VM")), &vmRef))

	// Records of the VM, one disk, one CD and what they sit on.
	records := map[string]map[string]any{recVM: p.record("VM", vmRef)}
	var diskVDI string
	for _, vbdRef := range byUserdevice(p, strs(records[recVM]["VBDs"])) {
		vbd := p.record("VBD", vbdRef)
		vdiRef := vbd["VDI"].(string)
		if vdiRef == nullRef {
			continue
		}
		key := "VBD/" + vbd["type"].(string)
		if _, seen := records[key]; seen {
			continue
		}
		vdi := p.record("VDI", vdiRef)
		sr := p.record("SR", vdi["SR"].(string))
		records[key] = vbd
		if vbd["type"] == "Disk" {
			records[recDiskVDI], records[recDiskSR] = vdi, sr
			diskVDI = vdiRef
		} else {
			records[recISOVDI], records[recISOSR] = vdi, sr
		}
	}
	for _, key := range []string{recDiskVBD, recCDVBD} {
		require.Contains(t, records, key, "XAPI_VM needs a disk and an ISO in a CD drive")
	}
	vifs := byDevice(p, strs(records[recVM]["VIFs"]))
	require.NotEmpty(t, vifs, "XAPI_VM needs a VIF")
	records[recVIF] = p.record("VIF", vifs[0])
	records[recNetwork] = p.record("network", records[recVIF]["network"].(string))
	pifs := strs(records[recNetwork]["PIFs"])
	require.NotEmpty(t, pifs, "XAPI_VM's first VIF needs a network with a PIF")
	records[recPIF] = p.record("PIF", pifs[0])
	scrub(records)
	write("records.json", records)

	// A snapshot as VM.snapshot leaves it.
	snapRef := takeSnapshot(p, vmRef)
	snap := map[string]map[string]any{recVM: p.record("VM", snapRef)}
	var snapDiskVDI, snapDiskVBD string
	for _, vbdRef := range byUserdevice(p, strs(snap[recVM]["VBDs"])) {
		vbd := p.record("VBD", vbdRef)
		key := "VBD/" + vbd["type"].(string)
		if _, seen := snap[key]; seen || vbd["VDI"] == nullRef {
			continue
		}
		snap[key] = vbd
		if vbd["type"] == "Disk" {
			snapDiskVDI, snapDiskVBD = vbd["VDI"].(string), vbdRef
			snap[recDiskVDI] = p.record("VDI", snapDiskVDI)
		}
	}
	if vifs := byDevice(p, strs(snap[recVM]["VIFs"])); len(vifs) > 0 {
		snap[recVIF] = p.record("VIF", vifs[0])
	}
	scrub(snap)
	write("snapshot.json", snap)

	write("export_raw_vdi.json", captureExports(p, snapDiskVDI, snap[recDiskVDI]["uuid"].(string)))

	// Destroying a snapshot disk first, then the snapshot VM.
	var obs destroyObservations
	destroyVDI(p, snapDiskVDI)
	obs.VDIDestroyRemovesVBD = !p.exists("VBD", snapDiskVBD)
	obs.VDIDestroyUpdatesVMVBDs = !slices.Contains(strs(p.record("VM", snapRef)["VBDs"]), snapDiskVBD)
	obs.VDIDestroyUpdatesSource = !slices.Contains(strs(p.record("VDI", diskVDI)["snapshots"]), snapDiskVDI)
	destroySnapshot(p, snapRef)

	// Destroying the snapshot VM first.
	snapRef = takeSnapshot(p, vmRef)
	snapRecord := p.record("VM", snapRef)
	var vbds, vdis []string
	for _, vbdRef := range strs(snapRecord["VBDs"]) {
		vbd := p.record("VBD", vbdRef)
		vbds = append(vbds, vbdRef)
		if vbd["type"] == "Disk" {
			vdis = append(vdis, vbd["VDI"].(string))
		}
	}
	for _, ref := range vdis {
		t.Cleanup(func() {
			if p.exists("VDI", ref) {
				destroyVDI(p, ref)
			}
		})
	}
	p.call("VM.destroy", snapRef)
	obs.VMDestroyRemovesVBDs = !slices.ContainsFunc(vbds, func(r string) bool { return p.exists("VBD", r) })
	obs.VMDestroyKeepsVDIs = !slices.ContainsFunc(vdis, func(r string) bool { return !p.exists("VDI", r) })
	obs.VMDestroyUpdatesParent = !slices.Contains(strs(p.record("VM", vmRef)["snapshots"]), snapRef)
	obs.VMDestroyLeavesVDIUnused = true
	for _, ref := range vdis {
		if p.exists("VDI", ref) {
			obs.VMDestroyLeavesVDIUnused = obs.VMDestroyLeavesVDIUnused && len(strs(p.record("VDI", ref)["VBDs"])) == 0
			destroyVDI(p, ref)
		}
	}
	write("destroy.json", obs)

	write("errors.json", captureErrors(p, vmRef, records[recVM]["uuid"].(string)))
}

const nullRef = "OpaqueRef:NULL"

// byUserdevice sorts VBD refs by slot, so the live VM and its snapshot
// capture the same disk.
func byUserdevice(p *realPool, vbds []string) []string {
	slot := map[string]int{}
	for _, ref := range vbds {
		var userdevice string
		require.NoError(p.t, json.Unmarshal(p.call("VBD.get_userdevice", ref), &userdevice))
		slot[ref], _ = strconv.Atoi(userdevice)
	}
	slices.SortFunc(vbds, func(a, b string) int { return slot[a] - slot[b] })
	return vbds
}

// byDevice sorts VIF refs by slot, so the live VM and its snapshot capture
// the same VIF.
func byDevice(p *realPool, vifs []string) []string {
	slot := map[string]int{}
	for _, ref := range vifs {
		var device string
		require.NoError(p.t, json.Unmarshal(p.call("VIF.get_device", ref), &device))
		slot[ref], _ = strconv.Atoi(device)
	}
	slices.SortFunc(vifs, func(a, b string) int { return slot[a] - slot[b] })
	return vifs
}

// takeSnapshot snapshots the VM and destroys the snapshot when the test
// ends, if it is still there.
func takeSnapshot(p *realPool, vmRef string) string {
	var ref string
	require.NoError(p.t, json.Unmarshal(p.call("VM.snapshot", vmRef, "Plakar-Backup-capture-"+time.Now().UTC().Format(time.RFC3339)), &ref))
	p.t.Cleanup(func() {
		if p.exists("VM", ref) {
			destroySnapshot(p, ref)
		}
	})
	return ref
}

func destroySnapshot(p *realPool, ref string) {
	for _, vbdRef := range strs(p.record("VM", ref)["VBDs"]) {
		vbd := p.record("VBD", vbdRef)
		if vbd["type"] == "Disk" && vbd["VDI"] != nullRef {
			destroyVDI(p, vbd["VDI"].(string))
		}
	}
	p.call("VM.destroy", ref)
}

// destroyVDI retries on VDI_IN_USE: the pool holds a disk for a few
// seconds after an export of it is cut short.
func destroyVDI(p *realPool, ref string) {
	for range 10 {
		_, failure := p.raw("VDI.destroy", p.session, ref)
		if failure == nil {
			return
		}
		require.Equal(p.t, "VDI_IN_USE", failure.Message, "VDI.destroy: %+v", failure)
		time.Sleep(time.Second)
	}
	p.t.Fatalf("VDI.destroy %s: still in use", ref)
}

// scrub replaces values tied to the capturing host: firmware variables,
// the disk serial, MACs and the CPU it booted on. A snapshot's
// snapshot_metadata repeats them all in one blob.
func scrub(records map[string]map[string]any) {
	for _, rec := range records {
		if _, ok := rec["snapshot_metadata"]; ok {
			rec["snapshot_metadata"] = "scrubbed"
		}
		if _, ok := rec["MAC"]; ok {
			rec["MAC"] = "scrubbed"
		}
		for _, field := range []string{"NVRAM", "last_boot_CPU_flags"} {
			if m, ok := rec[field].(map[string]any); ok {
				for k := range m {
					m[k] = "scrubbed"
				}
			}
		}
		for _, field := range []string{"sm_config", "other_config"} {
			if m, ok := rec[field].(map[string]any); ok {
				for _, k := range []string{"devserial", "mac_seed"} {
					if _, ok := m[k]; ok {
						m[k] = "scrubbed"
					}
				}
			}
		}
	}
}

func captureErrors(p *realPool, vmRef, vmUUID string) []errorCase {
	user := os.Getenv("XAPI_USERNAME")
	cases := []errorCase{
		{Name: "wrong password", Method: "session.login_with_password", Params: []any{user, "wrong", "0.1", "plakar-capture"}},
		{Name: "login param count", Method: "session.login_with_password", Params: []any{user}},
		{Name: "unknown session", Method: "VM.get_all", Params: []any{"OpaqueRef:bogus"}},
		{Name: "logout unknown session", Method: "session.logout", Params: []any{"OpaqueRef:bogus"}},
		{Name: "unknown ref", Method: "VM.get_record", Params: []any{phSession, "OpaqueRef:nope"}},
		{Name: "ref of another class", Method: "VDI.get_record", Params: []any{phSession, phVM}},
		{Name: "unknown uuid", Method: "VM.get_by_uuid", Params: []any{phSession, "00000000-0000-0000-0000-000000000000"}},
		{Name: "uuid of another class", Method: "VDI.get_by_uuid", Params: []any{phSession, phVMUUID}},
		{Name: "unknown method", Method: "VM.nope", Params: []any{phSession}},
		{Name: "unknown field getter", Method: "VM.get_nope", Params: []any{phSession, phVM}},
		{Name: "too few params", Method: "VM.get_record", Params: []any{phSession}},
		{Name: "too many params", Method: "VM.get_record", Params: []any{phSession, "a", "b"}},
		{Name: "no params", Method: "VM.get_record", Params: []any{}},
		{Name: "param count before session", Method: "VM.get_record", Params: []any{"OpaqueRef:bogus", "a", "b"}},
		{Name: "snapshot param count", Method: "VM.snapshot", Params: []any{phSession, phVM}},
		{Name: "get_all param count", Method: "VM.get_all", Params: []any{phSession, "x"}},
		{Name: "wrong param type", Method: "VM.get_record", Params: []any{phSession, 42}},
	}
	sub := map[string]string{phSession: p.session, phVM: vmRef, phVMUUID: vmUUID}
	back := map[string]string{p.session: phSession, vmRef: phVM, vmUUID: phVMUUID}
	for i, c := range cases {
		params := make([]any, len(c.Params))
		for j, v := range c.Params {
			if s, ok := v.(string); ok {
				v = cmp.Or(sub[s], s)
			}
			params[j] = v
		}
		_, failure := p.raw(c.Method, params...)
		require.NotNil(p.t, failure, "%s: expected an error", c.Name)
		cases[i].Message = failure.Message
		for _, d := range failure.Data {
			cases[i].Data = append(cases[i].Data, cmp.Or(back[d], d))
		}
	}
	return cases
}

func captureExports(p *realPool, vdiRef, vdiUUID string) []exportCase {
	cases := []exportCase{
		{Name: "by uuid", Query: map[string]string{"session_id": phSession, "vdi": phVDIUUID, "format": "raw"}},
		{Name: "by ref", Query: map[string]string{"session_id": phSession, "vdi": phVDI, "format": "raw"}},
		{Name: "no format", Query: map[string]string{"session_id": phSession, "vdi": phVDIUUID}},
		{Name: "unknown format", Query: map[string]string{"session_id": phSession, "vdi": phVDIUUID, "format": "bogus"}},
		{Name: "unknown session", Query: map[string]string{"session_id": "OpaqueRef:bogus", "vdi": phVDIUUID, "format": "raw"}},
		{Name: "no session", Query: map[string]string{"vdi": phVDIUUID, "format": "raw"}},
		{Name: "unknown vdi", Query: map[string]string{"session_id": phSession, "vdi": "00000000-0000-0000-0000-000000000000", "format": "raw"}},
		{Name: "no vdi", Query: map[string]string{"session_id": phSession, "format": "raw"}},
	}
	sub := map[string]string{phSession: p.session, phVDI: vdiRef, phVDIUUID: vdiUUID}
	for i, c := range cases {
		q := url.Values{}
		for k, v := range c.Query {
			q.Set(k, cmp.Or(sub[v], v))
		}
		resp, err := p.http.Get(p.base + "/export_raw_vdi?" + q.Encode())
		require.NoError(p.t, err, c.Name)
		// The headers are all we keep: do not download the disk.
		_, _ = io.CopyN(io.Discard, resp.Body, 512)
		_ = resp.Body.Close()
		cases[i].Status = resp.StatusCode
		cases[i].ContentLength = resp.Header.Get("Content-Length") != ""
	}
	return cases
}
