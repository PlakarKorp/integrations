# NFS Integration

## Overview

**NFS (Network File System)** is a distributed file system protocol that lets a
client access files on a remote server as if they were local. It is ubiquitous
in datacenter and enterprise environments for shared storage, home directories
and appliance exports (NAS).

This integration speaks **NFSv3 and NFSv4 (4.0, 4.1 and 4.2) directly over
ONC-RPC**, with Unix or Kerberos authentication — it does not rely on a
kernel mount and needs no root privileges or `mount` capability on the host. It
uses the [PlakarKorp/go-nfs](https://github.com/PlakarKorp/go-nfs) library.

This integration allows:

* **Backup of files hosted on NFS exports into a Kloset repository:**
  Walk an exported directory tree and capture files and directories with their
  size, mode, ownership (uid/gid) and modification time.

* **Restoration of snapshots to NFS destinations:**
  Restore previously backed-up snapshots directly onto an NFS export,
  recreating the directory hierarchy and file contents.

* **Hosting a Kloset repository on an NFS export:**
  Use an export (or a directory within it) as the storage backend for a Plakar
  repository.

---

## Configuration

The supported configuration options are:

* `location` (**required**): the NFS target as `nfs://<host>/<export>[/<subpath>]`.
  Everything in the path is the server-side export to mount; an optional deeper
  subpath (or the `root` option) narrows the walk within that export.
* `root`: path to walk/restore, or to the repository when used as storage,
  relative to the mounted export (default: the whole export).
* `version`: `3` (default), `4` for the highest minor version the server has, or
  `4.0`, `4.1` or `4.2` for that one only.
* `uid` / `gid`: numeric credentials presented to the server as the `AUTH_UNIX`
  identity used for authorization (default: `0`). Not used with Kerberos, except
  to mount an NFSv3 export.
* `sec`: `sys` (default) for `AUTH_UNIX`, or `krb5` for Kerberos authentication,
  `krb5i` to add integrity and `krb5p` encryption.

With Kerberos:

* `principal` (**required**): who to log in as, `user@REALM`.
* `keytab` (**required**): path to the keytab holding the key of the principal.
* `krb5_conf`: path to the Kerberos configuration (default: `$KRB5_CONFIG`, then
  `/etc/krb5.conf`).
* `service_principal`: the principal of the server, `nfs/<host>` by default. Set
  it when the location names the server by its address or an alias.

---

## Examples

```sh
# back up an NFS export
$ plakar backup nfs://nas.example.com/exports/data

# back up only a subtree of an export, as a specific uid/gid
$ plakar backup -o uid=1000 -o gid=1000 nfs://nas.example.com/exports/home/alice

# restore the snapshot "abc" onto an NFS export
$ plakar restore -to nfs://nas.example.com/exports/restore abc

# back up an NFSv4 export, encrypted and authenticated with Kerberos
$ plakar source add nas nfs://nas.example.com/exports/data version=4 \
    sec=krb5p principal=backup@EXAMPLE.COM keytab=/etc/plakar/backup.keytab
$ plakar backup @nas

# create a repository on an export and back up into it
$ plakar at nfs://nas.example.com/exports/backups create
$ plakar at nfs://nas.example.com/exports/backups backup /home/alice
```

---

## Limitations

* NFS-over-UDP and RPC-with-TLS are not supported.
* Ports cannot be set by hand, and one in the location is rejected. NFSv3 servers
  are reached through their **portmapper on port 111**, which hands out the MOUNT
  and NFS ports, NFSv4 servers on **port 2049**.
* NFSv4 paths start at the root the server chose: a Linux export with `fsid=0`
  is `/`, and the exports below it lose its path. The location of an export may
  differ from the NFSv3 one.
* NFSv4 servers may send the names of owners instead of their ids, most do with
  Kerberos. The backup then holds the name, and `65534` for the id.
* Some Linux kernels (seen on 7.2 and 7.3) corrupt the checksum of `krb5i` READ
  replies under load. The corruption is detected and the file reported as an
  error. `krb5p` is not affected.
* With `sec=sys`, authorization uses `AUTH_UNIX` (numeric uid/gid). The export
  must permit the presented credentials (e.g. an `*(rw,no_root_squash)`-style export, or a
  matching uid).
* On restore, only **regular files and directories** are reconstructed. Symlinks,
  device nodes, sockets and FIFOs are reported as errors. File modes are applied
  at creation time; ownership and timestamps are not restored.
* A restore never follows a symlink on the server: an entry below one is
  reported as an error instead.
