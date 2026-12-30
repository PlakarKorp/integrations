# SMB Integration

## Overview

**SMB (Server Message Block), also known as CIFS,** is the file-sharing protocol
used by Windows networks and by NAS appliances and Samba servers on Unix. It is
the standard way to share folders ("shares") across a LAN.

This integration speaks **SMB2/3 directly over TCP** — it does not rely on a
kernel mount or a system `smbclient`, and needs no root privileges. It uses the
[PlakarKorp/go-smb](https://github.com/PlakarKorp/go-smb) library and
authenticates with NTLMv2 or Kerberos.

This integration allows:

* **Backup of files hosted on SMB shares into a Kloset repository:**
  Walk a share (or a subtree of it) and capture files, directories and symlinks
  with their size, modification time and NT ACL.

* **Restoration of snapshots to SMB destinations:**
  Restore previously backed-up snapshots directly onto an SMB share, recreating
  the directory hierarchy, file contents, symlinks and, on request, NT ACLs.

* **Hosting a Kloset repository on an SMB share:**
  Use a share (or a directory within it) as the storage backend for a Plakar
  repository.

---

## Configuration

The supported configuration options are:

* `location` (**required**): the SMB target as
  `smb://[<user>[:<password>]@]<host>[:<port>]/<share>[/<subpath>]`. The first
  path segment is the share to mount; an optional deeper subpath (or the `root`
  option) narrows the walk within that share.
* `root`: path to walk/restore, or to the repository when used as storage,
  relative to the share (default: the whole share).
* `port`: SMB TCP port (default `445`).
* `username` / `password`: credentials, if not given in the URL userinfo.
  Anonymous access uses `Guest` (NTLM only).
* `domain`: NTLM domain or workgroup, or Kerberos realm (default: the
  `default_realm` of `krb5.conf`).
* `auth`: `ntlm` (default) or `kerberos`.
* `restore_acls` (restore only): restore owners, groups and NT ACLs (default:
  `false`). See [NT ACLs](#nt-acls).

With `auth=kerberos`:

* `keytab`: keytab holding the key of `username`, instead of a password.
* `ccache`: credential cache file. Without a password, a keytab or this option,
  `$KRB5CCNAME` is used. Only file caches are supported, not the macOS
  (`API:`) or Linux keyring ones.
* `krb5_conf`: path to `krb5.conf` (default: `$KRB5_CONFIG` or
  `/etc/krb5.conf`).
* `spn`: service principal of the server (default: `cifs/<host>`). Set it when
  the location uses an IP address or an alias.

---

## Examples

```sh
# back up a share (credentials in the URL)
$ plakar backup smb://alice:secret@nas.example.com/documents

# back up a subtree, credentials passed as options
$ plakar backup -o username=alice -o password=secret \
    smb://nas.example.com/documents/projects

# restore the snapshot "abc" onto a share
$ plakar restore -to smb://alice:secret@nas.example.com/restore abc

# create a repository on a share and back up into it; registering the store
# keeps the password out of the command line and shell history
$ plakar store add nas smb://nas.example.com/backups/plakar username=alice password=secret
$ plakar at @nas create
$ plakar at @nas backup /home/alice

# back up with Kerberos, from a keytab
$ plakar backup -o auth=kerberos -o username=backup -o keytab=/etc/backup.keytab \
    smb://nas.example.com/documents

# restore a snapshot with its owners and ACLs
$ plakar restore -o restore_acls=true -to smb://admin:secret@nas.example.com/restore abc
```

---

## NT ACLs

The owner, group and DACL of files and directories are backed up as the
`system.cifs_ntsd` extended attribute; `-no-xattr` leaves them out. They are
restored only with `restore_acls=true`:

* Setting owners takes an administrator or a member of Backup Operators. For
  any other account the DACL is restored alone and an error reported for the
  entry.
* SIDs are restored as they are. Those of another domain or of another server's
  local accounts mean nothing to the destination.
* The ACL of the restore root itself is left alone.
* Audit rules (SACL) and the ACLs of symlinks are not backed up.
* With plakar up to v1.2.0-beta.1, ACLs are only restored from a backup of a
  whole share, restored in full. Anything involving a subdirectory, on either
  side, restores the data without ACLs and reports errors: these versions send
  ACL paths that do not match the restored entries.

---

## Limitations

* With a credential cache, a backup or restore cannot outlast the TGT in it on
  a server that enforces ticket expiry. A password or a keytab has no such limit.
* SMB has no native Unix ownership or permission model: imported files carry a
  mode synthesized from DOS attributes (directory / read-only), and **uid/gid,
  inode and link count are not available**. On restore, file contents,
  directories and symlinks are recreated and modification time is preserved on a
  best-effort basis, but Unix permission bits and ownership are not. NT ACLs
  are, on request.
* Device nodes, sockets and FIFOs have no SMB representation and are reported as
  errors on export.
* If the destination already has a symlink where the restore has a file or
  directory, a restore can write through it, outside the restore root.
  Samba resolves such a symlink before answering any query this connector
  can make, so it cannot be detected or refused here. Restore only into a
  destination you know to be free of symlinks you don't control.
* A restore only writes into the restore root and into directories it created
  itself, and never over an entry that is already there. The server resolves
  symlinks on the connector's behalf and, on most Samba versions, hides them
  from it, so an existing directory cannot be told apart from a symlink to one
  and a write through it could land anywhere on the share. Restore into an
  empty directory, and re-run an interrupted restore into a fresh one.
