# SMB Integration

## Overview

**SMB (Server Message Block), also known as CIFS,** is the file-sharing protocol
used by Windows networks and by NAS appliances and Samba servers on Unix. It is
the standard way to share folders ("shares") across a LAN.

This integration speaks **SMB2/3 directly over TCP** — it does not rely on a
kernel mount or a system `smbclient`, and needs no root privileges. It uses the
[cloudsoda/go-smb2](https://github.com/cloudsoda/go-smb2) library and
authenticates with NTLMv2.

This integration allows:

* **Backup of files hosted on SMB shares into a Kloset repository:**
  Walk a share (or a subtree of it) and capture files, directories and symlinks
  with their size and modification time.

* **Restoration of snapshots to SMB destinations:**
  Restore previously backed-up snapshots directly onto an SMB share, recreating
  the directory hierarchy, file contents and symlinks.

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
* `username` / `password`: NTLM credentials, if not given in the URL userinfo.
  Anonymous access uses `Guest`.
* `domain`: NTLM authentication domain or workgroup.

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
```

---

## Limitations

* Authentication is **NTLMv2**; Kerberos is not supported.
* SMB has no native Unix ownership or permission model: imported files carry a
  mode synthesized from DOS attributes (directory / read-only), and **uid/gid,
  inode and link count are not available**. On restore, file contents,
  directories and symlinks are recreated and modification time is preserved on a
  best-effort basis, but Unix permission bits and ownership are not.
* Device nodes, sockets and FIFOs have no SMB representation and are reported as
  errors on export.
* Samba, like NTFS, refuses to delete or replace a file that another client
  holds open, and go-smb2 opens files without `FILE_SHARE_DELETE`. A
  maintenance run that deletes a packfile while another client is restoring
  from it fails on that packfile; rerun it once the restore has finished.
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
