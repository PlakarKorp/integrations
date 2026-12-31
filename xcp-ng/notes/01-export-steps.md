# Export step plan

Splits the exporter part of `00-master-plan.md` into steps.
Based on `integration/xcp-ng` at 1fd0fc10, xapi 26.1.11 sources and the lab pool (XCP-ng 8.3).

## Problem

Backup works end to end on a real pool. Restore does not exist: `instance/exporter.go` logs in,
checks the import metadata and returns `ErrRestoreNotImplemented`.

The target is disaster recovery first: spawn the backup as a new VM, on a pool that may not be the one
it came from. In-place restore onto the original VM comes after, and must leave that VM as it was when
it fails. XAPI makes this harder than it looks:

- **`import_raw_vdi` answers 200 before it reads the body.** The outcome is only in the task, so we
  pass our own `task_id` and check it. With Go's client the call returns as soon as the 200 is in, and
  closing the response at that point cuts the upload short. A half-written disk looks like a success.
- **An upload smaller than the disk succeeds**, and one that is larger fails with a bare `VDI_IO_ERROR`.
  We have to check the size ourselves.
- **It redirects with a 302** when the pool master cannot see the SR. Go replays a 302'd PUT as a GET
  without a body, and our stream cannot be rewound. We have to pick the right host before sending.
- **It refuses `Transfer-Encoding`**, so the PUT needs a `Content-Length`.
- **A VBD's disk cannot be swapped.** It is `VBD.destroy` then `VBD.create`, per disk, on a halted VM.
  There is no atomic swap as with VMware's `ReconfigureVM`, so rollback is ours to write (in-place only).
- **On another pool, no uuid resolves.** SRs and networks from the backup do not exist there, so the
  user has to say where disks and NICs go.
- **Calls time out after one minute** in `xapi.Client`. `VM.clean_shutdown` can take longer, so it needs
  `Async` and task polling, which we do not have yet.
- **Kloset only passes the import metadata from v1.2.0-rc.1 on.** Earlier versions pass nil, so
  `checkImportMetadata` fails every restore from a released plakar or today's edge. We do not work
  around that for now: spawn does not need the metadata, in-place requires a kloset that sends it.

## Solutions

Spawn before in-place. It is what DR needs, and the simpler one: no shutdown, no swap, and undoing it
is deleting what we created. Both write each disk to a new, unattached VDI first, so in-place
reuses the staging from spawn.

When to stop the VM, for in-place:

1. Shut down, then write the disks. This is the order in the master plan. The VM is down for the whole transfer.
2. Write every disk to a new, unattached VDI while the VM runs, then shut down and swap.

We retain 2. The VM is only down for the swap, and a failed transfer never touches it. It needs no more
space than 1, since both write new VDIs.

Which disk replaces which (TBD in the master plan): match on `userdevice`. The VDI uuid changes with
every restore, so matching on it would break the second restore of the same backup.

## Step 1: one disk back into the pool

Riskiest part first: get bytes in and know they arrived. Nothing is attached to a VM.

- `xenapi`: `task` (create, get_record, destroy), `VDI.create`, `pool`, `PBD` and `host` records
- `transfer.ImportRawVDI`: PUT with `Content-Length` and `task_id`, sent to a host with a plugged PBD on
  the SR, response read to the end, then the task decides. Never more or fewer bytes than announced
- simulator: `import_raw_vdi` with the early 200, the 302, and a task that fails after the 200
- on the lab: import `disk-0` of an existing backup into a new VDI, export it again, compare hashes.
  Note the duration and the space used, to see whether zeros are skipped

=> We know a restore can be trusted. If the hashes differ or it is too slow, we stop and look at
VHD or NBD before building on it.

Result: the 20 GiB disk of `debian-1` comes back identical on the second host, written at 117 MiB/s.
Zeros are not skipped: it takes 20 GiB on the SR, 3.3 GiB on the source.

NOTE: the redirect needs a real two-host pool to test, see "Lab" below.

## Step 2: spawn a VM

The first usable restore, and the DR one. The VM is created halted.

- `xcp-ng-instance://spawn` as the location, as openstack does: `ParseLocation`, the schema, and no
  VM uuid check on this path
- tried by hand first: `VM.create` from `/.vm-config.json` keeps everything but the BIOS strings, which
  have their own call. `import_metadata` with the XVA we back up only works with `force`, and then drops
  the disks and the NIC
- target SR as an option, else the pool's default SR. Check it has room for the
  disks' virtual sizes before writing
- stage each disk into a new VDI, tagged `other_config["plakar-restore"]` so leftovers can be found
- once all disks are in: create the VM with its vCPUs, memory, boot params, platform, NVRAM and BIOS
  strings, then the VBDs with their original `userdevice`, `mode` and `bootable`
- drop what belongs to the old pool: affinity, `resident_on`, every other ref
- NICs from `/.nics.json`: same network uuid if it exists, else the only network of the same name, else
  fail. `network_adapter_restore_mode=remove`, named as in vmware, restores without NICs: losing them is
  a choice, never a warning. MACs are kept
- networks, SR and vTPM are checked before anything is written, and reported all at once. Room on the SR
  is checked disk by disk: a disk's size arrives with the disk
- fail if any disk is missing. Restoring a single disk is not supported
- on failure: destroy the VM and the VDIs we created
- simulator: `VM.create`, `VBD.create`, `VIF.create`
- on the lab: spawn `debian-1` next to the original and boot it with no NIC, then on a second pool

=> DR works: a lost VM comes back on any pool. Ship as an alpha.

## Step 3: spawn options for DR

- `vm_name`, and `start_vm` (default false). XAPI starts two VMs with the same MAC on a network without
  complaint, so we refuse to: checked before the disks are written, and again before the start
- a VM that is restored but does not start is kept, and reported as an error
- `restore_mac_address` (default true). With false, XAPI generates new MACs. It derives them from
  `other_config["mac_seed"]`, so the seed is dropped too, or the copy can get the MACs of the original
- `network_adapter_restore_mode=disconnected`: `locking_mode=disabled`. On the lab, XCP-ng then does not
  even plug the NIC into the bridge, and nothing gets out, boot included. VMware requires a recovery
  network for this mode, we do not
- `network_mapping`: networks to use instead of the original ones, one mapping for every VM
- `network_recovery_uuid`: one network for all NICs, for a rehearsal or a VM that may be infected
- host affinity: only if someone asks

=> A DR run needs no manual fixing in Xen Orchestra afterwards, and can be rehearsed next to production.

## Step 4: in-place, VM already off

A running VM is refused.

- the backup must be of this VM: `/.vm-config.json` has its uuid. The import metadata has it too, but
  neither plakar 1.1.8 nor plaklet 1.1.15 sends it
- a backup without `/.disks.json` is refused: a missing disk would only show at the end
- a disk that another VM uses is refused: the two would drift apart
- before writing: every backup disk has a VM disk on the same `userdevice` and the other way around,
  or we fail, as VMware does
- stage as in step 2, on the SR of the disk being replaced, then swap the VBDs, copying their settings
  from the live VBD
- plakar can be killed during the swap. Before it, the old disks go in `other_config` of the VM, which also
  keeps a second restore out, and `start` and `start_on` are blocked: XAPI refuses even a forced start
- rollback: any failed swap puts the old VBDs back, then the new VDIs are destroyed
- `delete_orphan_disks` (default false): destroy the replaced VDIs, only after every disk is swapped.
  When false, log their uuids. Never one that is in use again: XAPI takes a disk off a halted VM
  without an error when it is destroyed
- simulator: `VBD.destroy`; one test per point where the swap can fail
- on the lab: restore a scratch VM, boot it; then kill a restore mid-transfer and mid-swap

=> Recover a VM and keep its identity.

## Step 5: in-place, power and config

- `Async` for the shutdowns: we poll the task, and cancel it when `ctx` is cancelled
- `shutdown_vm` (default false): `clean_shutdown`, only after all disks are staged. When false, a running
  VM fails before any transfer
- a guest that cannot be asked, or is not done after 3 minutes, fails the restore. `force_shutdown` (default
  false) cuts its power instead
- `start_vm` (default false) starts it afterwards; after a rollback, start it again if we stopped it
- firmware mismatch: fail before the shutdown
- memory, vCPUs, boot order, platform keys, NVRAM and NICs back to their values at backup time, with the
  previous values kept for rollback
- BIOS strings: compare and warn. XAPI refuses to set them on a VM that already has some

=> One-click restore from the control plane.

## Step 6: profit

$$$

## Lab

A second XCP-ng 8.3 host is installed, with its own pool. It covers both cases, in this order:

- as its own pool, for spawning on a pool that never saw the VM (step 2)
- then joined to the current pool, keeping its local SR, for the redirect (step 1's open end)

## Open questions

- Zeros are left out with `import_raw_vdi?chunked=true` on `ext`, `nfs` and `smb`. The 20 GiB disk of `debian-1`
  takes 3.4 GiB. Only `ext` was tried. XAPI has its own list of SRs with disks that are not zeroed
  (`must_write_zeroes_into_new_vdi`): some LVM setups are on it, and `iscsi` and `hba` are not, without a word on
  whether they are safe. Other types can be added once someone has checked them
- Does `clean_shutdown` work on a VM without guest tools? The lab VM reports none, yet XAPI allows it.
- vTPM: we do not back it up. Refuse to spawn such a VM, or warn?
- Least privilege: `import_raw_vdi` needs the `vm-admin` role, more than the `backup-operator` the
  master plan suggests.
