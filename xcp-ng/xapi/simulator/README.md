# XAPI simulator

An in-memory XCP-ng pool master for tests. It speaks XAPI JSON-RPC and the
`export_raw_vdi` handler, keeps the pool's objects in memory and applies
XAPI's semantics to them. A test describes the starting pool, runs the code,
and asserts on the state left behind. Faults are injected on top of the real
behaviour, not instead of it.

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

`New` starts with a local `ext` SR and an ISO SR. `AddVM` fills every field
from the defaults in `defaults.go`, then applies `VM.Record` (raw fields:
`is_a_template`, `power_state`, `allowed_operations`, `platform`, ...).
`Disk.Record` and `Disk.VBDRecord` do the same for the VDI and VBD. Refs are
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
- `Record(ref)`, `Exists(ref)`, `Refs(class)`, `SnapshotsOf(ref)`: state.
- `Sessions()`: open sessions.

## Semantics

| Call | Behaviour |
|------|-----------|
| `session.login_with_password` | `root`/`secret`, else `SESSION_AUTHENTICATION_FAILED` |
| `session.logout` | drops the session |
| unknown or dropped session | `SESSION_INVALID` |
| unknown method or field | `MESSAGE_METHOD_UNKNOWN` |
| wrong param count | `MESSAGE_PARAMETER_COUNT_MISMATCH` |
| ref of another class, or gone | `HANDLE_INVALID [class, ref]` |
| `get_by_uuid` miss | `UUID_INVALID [class, uuid]` |
| `<class>.get_record`, `get_by_uuid`, `get_all`, `get_all_records`, `get_<field>` | VM, VBD, VDI, SR |
| `VM.snapshot` | halted copy with `is_a_snapshot`, `snapshot_of`, `snapshot_time`. Disks get a new VDI with `snapshot_of` set, sharing contents; CDs keep their ISO; empty drives stay empty. `OPERATION_NOT_ALLOWED` without `snapshot` in `allowed_operations` |
| `VM.destroy` | removes the VM and its VBDs, leaves VDIs. `VM_BAD_POWER_STATE` unless halted or suspended |
| `VDI.destroy` | removes the VDI and its VBDs. `VDI_IN_USE` if one is attached |
| `GET /export_raw_vdi` | `vdi` by uuid or ref, `format=raw`; contents then zeros up to `virtual_size`. 401 bad session, 404 unknown VDI |

Only what our code calls is implemented. New methods land with the feature
that needs them, in `methods.go`.

## Next

- Records captured from a real XCP-ng 8.3 pool to replace the hand-written
  defaults in `defaults.go`.
- Confirm `VDI.destroy` removing its VBDs against `xapi_vdi.ml`.
- `Async.*` and tasks, with a way to hold a task pending, when `xenapi` moves
  long calls to `Async`.
- Restore: `VDI.create`, `VBD.create`, `import_raw_vdi`, VM setters, VIFs.
