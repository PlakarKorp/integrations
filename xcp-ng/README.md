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

Restores a backup to a new VM, on any pool: it does not need to know the
original.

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

### Configuration

| Key | Description |
|-----|-------------|
| `location` | `xcp-ng-instance://spawn` for a new VM. Restoring onto an existing one is not implemented yet |
| `xapi_url` | URL of the pool master, e.g. `https://xcp.example.com` |
| `xapi_username`, `xapi_password` | XAPI credentials |
| `sr_uuid` | SR for the disks; the pool's default SR if not set |
| `vm_name` | Name of the new VM; the original's name if not set |
| `start_vm` | Start the VM once it is restored (default `false`). Refused if a running VM of the pool has one of its MACs on the same network |
| `network_adapter_restore_mode` | `preserve` (default) recreates the NICs, and fails if a network is not on the pool, by UUID or by a name only one network has. `disconnected` does the same, but blocks all their traffic, until the locking mode of each NIC is set back to `network_default`. `remove` restores the VM without NICs |
| `network_mapping` | Networks to use instead of the original ones: `<original>=<uuid>`, separated by commas. The original is a UUID or a name, the replacement the UUID of a network of the pool. Entries for networks the VM is not on are ignored, so one mapping can serve every VM |
| `network_recovery_uuid` | Put all NICs on this network, whatever their original one and `network_mapping`: to rehearse a restore, or for a VM that may be infected. Nothing checks that the network is isolated. Cannot be used with `remove` |
| `restore_mac_address` | Keep the MACs of the original (default `true`). With `false`, XCP-ng generates new ones: the guest may then see new NICs, and lose settings, DHCP leases or licences tied to the MAC |
| `tls_insecure_no_verify` | Disable TLS certificate verification (default `false`); for testing only |
| `insecure` | Allow an `http://` `xapi_url`, which sends the password in cleartext (default `false`); for testing only |

To rehearse a recovery next to production, on a network without a physical
interface:

```sh
plakar at @store restore -to @dr -o network_recovery_uuid=<uuid> -o vm_name=web-01-rehearsal -o start_vm=true <snapshot>:/
```

### Limits

- Disks take their full size on the SR, even a thin provisioned one.
- A VM with a virtual TPM is refused: the TPM is not part of the backup.
- CD drives, GPUs and PCI devices are not recreated.

## Trademarks

XCP-ng and the XCP-ng logo (`assets/icon.svg`) are trademarks of Vates, used to
identify the platform this integration works with. They are not covered by this
repository's license.
