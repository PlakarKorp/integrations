# webdav integration

This integration allow [plakar][plakar] to backup and restore WebDAV
remotes.

[plakar]: https://plakar.io/


## Installation

To install the webdav connector:

	$ plakar pkg add webdav


## Configuration

- `username`: optional user name
- `password`: optional password, used only if `username` is defined
- `insecure`: set to `true` to use the unencrypted `dav://` protocol


## Protocols

This integrations supports the unencrypted `dav://` and TLS-encrypted
`davs://` protocols.  `davs://` is recommended.

To use the `dav://` protocol, the `insecure` options must be turned on.


## Examples

This example shows how to back up the data of a nextcloud user.  First,
define a `@nextcloud` source:

	$ plakar source add nextcloud davs://<nextcloud-url>/remote.php/dav/files/<your-user>
	$ plakar source set nextcloud username=your-username password=your-password

Then, back it up:

	$ plakar backup @nextcloud


## Behaviour worth knowing

* HTTP redirects are never followed. A collection may be given with or
  without its trailing slash; the connector works out which form the server
  wants (Apache mod_dav, for one, redirects the unslashed form). Any other
  redirect is reported as an error: following one would let a `davs://`
  server send the credentials on to a plain `http://` URL, and would turn a
  redirected upload into a GET that reports success without writing anything.
* Restoring into a collection that already exists is fine; a restore path
  that exists as a plain file where the snapshot has a directory is an error.
* Only entries the server lists directly below the collection being walked
  are backed up, once each. A server that lists its parent, a sibling, a
  deeper descendant or an unrelated path as a member gets an error record
  for it instead of having it followed.
* Files are recorded with mode `0644` and directories with `0755`: WebDAV
  carries no permissions, ownership or extended attributes, and none are
  restored.

## Limitations

* The exporter has no symlink case: a symlink in a snapshot is skipped on
  restore rather than recreated.
* WebDAV has no protocol-level way to tell a symlink from a real directory,
  so if the destination already has one, this connector cannot detect it and
  a restore can write through it, outside the restore root. Whether that is
  possible, and how to prevent it, is entirely up to the WebDAV server, not
  this connector. Restore only into a destination you know to be free of
  symlinks you don't control.
