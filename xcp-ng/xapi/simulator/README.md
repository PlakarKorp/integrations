# XAPI simulator

An in-memory XCP-ng pool master for tests. It speaks XAPI JSON-RPC and the
`export_raw_vdi`, `export_metadata` and `import_raw_vdi` handlers, keeps the pool's objects in
memory and applies XAPI's semantics to them. A test describes the starting
pool, runs the code, and asserts on the state left behind. Faults are
injected on top of the real behaviour, not instead of it.

## Usage

```go
sim := simulator.New(t) // stops at test end, fails the test on a leaked session
vm := sim.AddVM(simulator.VM{
	Disks: []simulator.Disk{{NameLabel: "root", Contents: []byte("raw disk contents")}},
	CDs:   []simulator.CD{{}, {Empty: true}}, // an ISO, an empty drive
})

imp := newImporter(t, sim, vm.UUID) // sim.URL, simulator.User, simulator.Password
_, err := runImport(imp)
require.NoError(t, err)
require.NoError(t, imp.Close(ctx))

assert.Empty(t, sim.SnapshotsOf(vm.Ref))                // snapshot VM gone
assert.ElementsMatch(t, vm.VDIRefs(), sim.Refs("VDI")) // snapshot disk gone, own disk and ISO kept
```

`New` starts with a local `ext` SR, an ISO SR and an untagged network,
`sim.Network`, with a PIF. `AddNetwork` adds others, VLAN-tagged or internal
(no PIF). There is one host, `sim.Master`, until `AddHost`
adds another; `SR.Hosts` says which ones an SR is plugged into. `AddVM` fills every field from the defaults in `defaults.go`, then
applies `VM.Record` (raw fields: `is_a_template`, `power_state`,
`allowed_operations`, `platform`, ...). `Disk.Record`, `Disk.VBDRecord` and
`VIF.Record` do the same for the VDI, VBD and VIF. A VIF without a MAC gets a
random one, on `sim.Network` unless it names another. Refs are
random `OpaqueRef:<uuid>`: take them from what the builders return.

## Faults

```go
// First two calls fail, the third runs for real.
sim.Fail("VDI.destroy", 2, "VDI_IN_USE", "OpaqueRef:x", "destroy")
sim.Fail("VM.destroy", simulator.Always, "OPERATION_NOT_ALLOWED", "busy")

// Answer yourself, or call next and act on the pool around it.
sim.Intercept("VM.snapshot", func(params []any, next simulator.Handler) (any, error) {
	ref, err := next(params)
	sim.Update(ref.(string), map[string]any{"name_label": "renamed"})
	return ref, err
})

// Transfers.
sim.InterceptHTTP("export_raw_vdi", func(w http.ResponseWriter, r *http.Request, next http.Handler) {
	http.Error(w, "VDI_IN_USE", http.StatusInternalServerError)
})
```

Interceptors run without the simulator's lock, so they may call `Update`,
`Record`, `SnapshotsOf`. A method the simulator does not implement can be
intercepted too, to stub it until it lands.

## Inspection

- `Calls()`, `CallsTo(method)`: the call log, params without the session
  ref. Keep these for where order is the behaviour.
- `Contents(ref)`: what was written to a VDI.
- `Record(ref)`, `Exists(ref)`, `Refs(class)`, `SnapshotsOf(ref)`: state.
- `Sessions()`: open sessions.

## Semantics

| Call | Behaviour |
|------|-----------|
| errors | code in `message`, params in `data`, as XAPI sends them |
| `session.login_with_password` | `root`/`secret`, else `SESSION_AUTHENTICATION_FAILED` |
| `session.logout` | drops the session |
| unknown or dropped session | `SESSION_INVALID` |
| unknown method or field | `MESSAGE_METHOD_UNKNOWN` |
| wrong param count | `MESSAGE_PARAMETER_COUNT_MISMATCH [method, expected, got]`, counted without the session ref |
| param not a string | `INTERNAL_ERROR` |
| ref of another class, or gone | `HANDLE_INVALID [class, ref]` |
| `get_by_uuid` miss | `UUID_INVALID [class, uuid]` |
| `<class>.get_record`, `get_by_uuid`, `get_all`, `get_all_records`, `get_<field>` | VM, VBD, VDI, SR, VIF, network, PIF, pool, host, PBD, task |
| `VM.snapshot` | halted copy with `is_a_snapshot`, `is_a_template`, `snapshot_of`, `snapshot_time`, `snapshot_info`. Drives keep their `device`. Disks get a new VDI with `snapshot_of` set, sharing contents; CDs keep their ISO; empty drives stay empty. VIFs are copied with their MAC and network. `OPERATION_NOT_ALLOWED` without `snapshot` in `allowed_operations` |
| `VM.create` | a halted VM from a record, without drives, VIFs or BIOS strings. A missing required field fails with `INTERNAL_ERROR`; `uuid`, `power_state` and other fields that do not describe the VM are ignored, refs are not checked |
| `VM.set_bios_strings` | `INVALID_VALUE` on an empty value or a key XAPI does not let users set, `VM_BIOS_STRINGS_ALREADY_SET` the second time |
| `VM.start` | runs the VM and attaches its drives and VIFs. `VM_BAD_POWER_STATE` unless halted |
| `VBD.create`, `VIF.create` | `DEVICE_ALREADY_EXISTS` on a taken slot, `HANDLE_INVALID` on an unknown VM, VDI or network, `INTERNAL_ERROR` on a missing field. A VIF with an empty MAC gets one derived from its slot and the `mac_seed` in the `other_config` of its VM, which `VM.create` adds if it is not there |
| `VM.destroy` | removes the VM, its VBDs and VIFs, leaves VDIs. `VM_BAD_POWER_STATE` unless halted or suspended |
| `VDI.create` | an empty disk of `virtual_size`, not rounded up as an SR may do. `HANDLE_INVALID` on an unknown SR |
| `VDI.destroy` | removes the VDI and its VBDs. `VDI_IN_USE` if one is attached |
| `GET /export_raw_vdi` | `vdi` by uuid or ref, `format=raw`; contents then zeros up to `virtual_size`, without `Content-Length`. 401 bad session, 404 other format, 500 unknown VDI |
| `VM.clean_shutdown`, `VM.hard_shutdown` | halt a running VM. `VM_BAD_POWER_STATE` otherwise, `OPERATION_BLOCKED` as for `start`. To play a guest that cannot be asked, as seen on XCP-ng 8.3: `Fail` with `VM_LACKS_FEATURE` |
| `Async.*` | any method, in the background, with a task for its outcome. Interceptors are those of the method: one that waits keeps the task pending |
| `task.cancel` | marks a pending task as cancelled, the call behind it goes on |
| `task.create`, `task.destroy` | a pending task for a transfer to finish. `task.destroy` leaves a pending task in place and still succeeds, from the XAPI source |
| `PUT /import_raw_vdi` | writes the body to `vdi`. Answers 200 before reading it; the outcome is in the task named by `task_id`. A body smaller than the disk succeeds, a larger one fails with `VDI_IO_ERROR`. 302 to a host with the SR if this one has none, 401 bad session, 404 chunked, 500 unknown VDI. As seen on XCP-ng 8.3, except the redirect, which is from the XAPI source |
| `GET /export_metadata` | `uuid` of a VM; a tar holding `ova.xml` (XML-RPC) with the VM, its snapshots unless `export_snapshots=false`, their VBDs, VDIs and SRs. Objects keep their refs as ids, VIFs are left out. 401 bad session, 500 unknown VM. Not captured from a real pool yet |

Only what our code calls is implemented. New methods land with the feature
that needs them, in `methods.go`.

## Reference data

`testdata/xcp-ng-8.3.0` holds what an XCP-ng 8.3 pool master answered:
records of a VM, its drives and SRs, a snapshot of it, errors, transfers and
what each way of destroying a snapshot leaves. The `*MatchCapture` tests
fail when the simulator drifts from it: a default field XCP-ng does not
have or of another type, an error, a status or a snapshot field that
differs.

To capture again, against a VM with a disk, an ISO in a CD drive and a VIF
on a network with a PIF (it is snapshotted twice, both snapshots are
destroyed):

```sh
XAPI_URL=https://pool-master XAPI_USERNAME=root XAPI_PASSWORD=... \
XAPI_VM=<vm-uuid> XAPI_INSECURE=true \
go test -tags capture -run TestCapture ./xapi/simulator
```

Values tied to the host (NVRAM, disk serial, MACs, MAC seed, CPU flags,
`snapshot_metadata`) are scrubbed.

The VIF, network and PIF records are not captured yet: their defaults are
written from the XAPI docs, and `TestDefaultsMatchCapture` skips them until
the next capture.

Not modelled yet: the few seconds a pool keeps a VDI in use after an export
of it is cut short (`VDI.destroy` answers `VDI_IN_USE` meanwhile).

## Next

- Restore in place: VM setters.
