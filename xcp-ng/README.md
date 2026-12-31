# XCP-ng

Plakar inventory for XCP-ng, through the Xen Orchestra REST API, and backup
and restore of its VMs, through XAPI.

## Inventory

The inventory talks to one Xen Orchestra instance and covers every pool it
manages.

### Configuration

| Key | Description |
|-----|-------------|
| `xo_url` | Xen Orchestra base URL, e.g. `https://xo.example.com` |
| `xo_token` | Xen Orchestra authentication token |
| `tls_insecure_no_verify` | Disable TLS certificate verification (default `false`); for testing only |
| `insecure` | Allow an `http://` `xo_url`, which sends the token in cleartext (default `false`); for testing only |

Create the token in Xen Orchestra under *User → Authentication tokens*, for a
user that can see the pools to inventory.

### Resources

One entry per VM, across all pools:

| Field | Value |
|-------|-------|
| URN | `urn:xcp-ng:pool:<pool-uuid>:vm:<vm-uuid>` |
| Name | VM name |
| Region | Pool name |
| Tags | XO tags |
| Endpoints | VM UUID, then the IPv4 and IPv6 addresses reported by the guest tools, without link-local ones |

VMs without guest tools have no IP endpoints.

### Usage

Build and install the package:

```sh
make package
plakar pkg add ./xcp-ng_v0.0.1_*.ptar
```

## Restore

A backup can be restored to a new VM, or onto the VM it is from.

### To a new VM

On any pool: it does not need to know the original.

```sh
plakar destination add dr xcp-ng-instance://spawn xapi_url=https://pool-master xapi_username=root xapi_password=...
plakar at @store restore -to @dr <snapshot>:/
```

The VM is left halted, unless `start_vm` is set. It has the MACs and addresses
of the original, so check that one is off before starting it. If the restore
fails, the new VM and its disks are removed; if only the start fails, they stay.

Interrupting plakar 1.1.8 kills the restore before it can clean up: no VM is
created, but the disks written so far stay on the SR, with `plakar-restore` in
their `other_config`. Remove them by hand.

### Onto the existing VM

Replaces the disks of the VM, which must be halted, or running with
`shutdown_vm`. Everything else stays as it is now: its UUID, CPUs, memory, NICs and MACs are not taken from the backup.

```sh
plakar destination add web-01 xcp-ng-instance://<vm-uuid> xapi_url=https://pool-master xapi_username=root xapi_password=...
plakar at @store restore -to @web-01 <snapshot>:/
```

The new disks are written to the SRs of the old ones, which need room for both.
They are swapped in once they are all there, and the VM cannot start meanwhile.
If anything fails, the VM keeps its old disks and the new ones are removed.

With `shutdown_vm`, a running VM goes on until the new disks are all there, and
is shut down only for the swap. What it writes to its disks meanwhile is lost.
If its guest cannot be asked to shut down, or is not done after 3 minutes, the
restore fails, unless `force_shutdown` is set. A guest that is only slow may still
shut down after that: start it by hand then. The VM is left halted, unless
`start_vm` is set. If the restore fails once the VM is down, it is started again.

The replaced disks stay on the SR, attached to no VM, and their UUIDs are
logged. Remove them once the VM is fine, or set `delete_orphan_disks`.

The restore is refused, before anything is written, if:

- the backup is of another VM, or older than `/.disks.json`;
- the VM is not halted, or not running if `shutdown_vm` is set;
- the VM would have to be started, and its `blocked_operations` forbids it;
- the VM and the backup do not have disks in the same slots;
- another VM uses one of the disks.

If only the start fails, the VM stays restored, and `delete_orphan_disks` is ignored.

#### A swap that was cut off

If plakar dies during the swap, the VM may have some of its disks replaced, or
missing. It then refuses to start, with a message that names `plakar-old-disks`,
and to be restored again. If it does start, all its disks were replaced already:
only the last command is left to do. Else put the old disks back, on the pool
master:

```sh
xe vm-param-get uuid=<vm> param-name=other-config param-key=plakar-old-disks  # <slot>=<vdi>,...
xe vbd-list vm-uuid=<vm> type=Disk params=uuid,userdevice,vdi-uuid
# For each slot that does not have its old disk:
xe vbd-destroy uuid=<vbd>                                                     # if there is one
xe vbd-create vm-uuid=<vm> vdi-uuid=<vdi> device=<slot> type=Disk mode=RW bootable=<true for the boot disk>
# Then let the VM start again:
xe vm-param-remove uuid=<vm> param-name=blocked-operations param-key=start
xe vm-param-remove uuid=<vm> param-name=blocked-operations param-key=start_on
xe vm-param-remove uuid=<vm> param-name=other-config param-key=plakar-old-disks
```

This does not set the I/O priority of the disks again, if they had one.

The new disks have `plakar-restore` in their `other_config`: remove those that no
VM uses. So do disks from an earlier restore that was itself replaced.

### Configuration

| Key | Description |
|-----|-------------|
| `location` | `xcp-ng-instance://spawn` for a new VM, or `xcp-ng-instance://<vm-uuid>` for an existing one |
| `xapi_url` | URL of the pool master, e.g. `https://xcp.example.com` |
| `xapi_username`, `xapi_password` | XAPI credentials |
| `delete_orphan_disks` | Existing VM only: remove the replaced disks once the restore is done (default `false`) |
| `shutdown_vm` | Existing VM only: shut it down for the swap if it is running (default `false`) |
| `force_shutdown` | With `shutdown_vm`: cut the power if the guest does not shut down (default `false`). It may lose data it has not written to its disks, which are replaced anyway, unless the restore fails |
| `sr_uuid` | SR for the disks; the pool's default SR if not set |
| `vm_name` | Name of the new VM; the original's name if not set |
| `start_vm` | Start the VM once it is restored (default `false`). For a new VM, refused if a running VM of the pool has one of its MACs on the same network |
| `network_adapter_restore_mode` | `preserve` (default) recreates the NICs, and fails if a network is not on the pool, by UUID or by a name only one network has. `disconnected` does the same, but blocks all their traffic, until the locking mode of each NIC is set back to `network_default`. `remove` restores the VM without NICs |
| `network_mapping` | Networks to use instead of the original ones: `<original>=<uuid>`, separated by commas. The original is a UUID or a name, the replacement the UUID of a network of the pool. Entries for networks the VM is not on are ignored, so one mapping can serve every VM |
| `network_recovery_uuid` | Put all NICs on this network, whatever their original one and `network_mapping`: to rehearse a restore, or for a VM that may be infected. Nothing checks that the network is isolated. Cannot be used with `remove` |
| `restore_mac_address` | Keep the MACs of the original (default `true`). With `false`, XCP-ng generates new ones: the guest may then see new NICs, and lose settings, DHCP leases or licences tied to the MAC |
| `tls_insecure_no_verify` | Disable TLS certificate verification (default `false`); for testing only |
| `insecure` | Allow an `http://` `xapi_url`, which sends the password in cleartext (default `false`); for testing only |

`sr_uuid`, `vm_name` and the NIC and network options are for a new VM only.

To rehearse a recovery next to production, on a network without a physical
interface:

```sh
plakar at @store restore -to @dr -o network_recovery_uuid=<uuid> -o vm_name=web-01-rehearsal -o start_vm=true <snapshot>:/
```

### Limits

- Zeros are left out on `ext`, `nfs` and `smb` SRs, so disks take about the room of
  their data. On other SRs they take their full size. Either way, the SR must have
  room for the full size when the restore starts.
- A VM with a virtual TPM cannot be restored to a new VM: the TPM is not part of
  the backup.
- CD drives, GPUs and PCI devices are not recreated on a new VM.
- Onto an existing VM, disks keep their name, but not their description, tags or
  changed block tracking.

## Trademarks

XCP-ng and the XCP-ng logo (`assets/icon.svg`) are trademarks of Vates, used to
identify the platform this integration works with. They are not covered by this
repository's license.
