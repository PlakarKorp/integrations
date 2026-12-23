# PostgreSQL Integration

## Overview

This integration provides two independent backup strategies for PostgreSQL,
and a WAL archive backup for point-in-time recovery:

| Protocol | Tool | Granularity | Restore requires |
|---|---|---|---|
| `postgres://` | `pg_dump` + `pg_dumpall --globals-only` | logical (SQL) | a running PostgreSQL server |
| `postgres+aws://` | `pg_dump` + `pg_dumpall --globals-only` + AWS IAM token | logical (SQL) | a running PostgreSQL server |
| `postgres+bin://` | `pg_basebackup` | physical (binary) | any file-restore connector |
| `postgres+wal://` | `archive_command` output | WAL segments | any file-restore connector |

---

## Logical backup — `postgres://`

### How it works

The importer connects to a running PostgreSQL server and produces a logical
dump — a portable, version-independent representation of the data.

Both single-database and all-databases backups follow the same layout:

- `/00000-globals.sql` — a `pg_dumpall --globals-only` dump containing
  roles and tablespaces of the whole cluster.
- `/00001-<dbname>.dump`, `/00002-<dbname>.dump`, … — one `pg_dump -Fc`
  custom-format file per database, numbered in alphabetical order.

When a **single database** is requested (`database` parameter or `/dbname`
in the URI), only the matching database is dumped — the globals file and
one numbered `.dump` file are produced.  When **all databases** are
requested (no `database` parameter), every database with
`datallowconn = true` is dumped (this naturally excludes `template0`).

The numeric prefix guarantees that globals are always restored before any
database dump (restores process files in lexicographic order).

In both cases a `/manifest.json` record is also written to the snapshot
before the dump data, containing cluster-level metadata (roles, tablespaces,
database list, schema and relation details).  See the [Manifest](#manifest)
section below for details.

Restore dispatches on file name and extension: `.dump` files are fed to
`pg_restore` (the database name is inferred from the filename);
`00000-globals.sql` is fed to `psql` automatically (unless `no_globals`
is set).

### Pros and cons

**Pros**
- Works across PostgreSQL major versions — dump on PG 15, restore on PG 16.
- Selectively back up individual databases or the whole cluster.
- The custom format (`-Fc`) supports selective table/schema restore with
  `pg_restore -t`.
- No server downtime required.

**Cons**
- Requires a live, accessible PostgreSQL server for both backup and restore.
- Logical dumps do not capture low-level objects (e.g. unlogged tables'
  content, certain system catalog details).
- Restore time scales with data volume — large databases take longer than
  a binary restore.

### Restoring untrusted snapshots

`00000-globals.sql` is fed to `psql`, which runs backslash meta-commands.
A globals file containing `\! <command>` runs that command on the machine
that runs `plakar restore`, with its privileges. `ON_ERROR_STOP` and
`--no-psqlrc` do not prevent it. The same applies to `postgres+aws://`.

This only matters when the snapshot's content is not trusted: a snapshot
or `.ptar` received from someone else, or a repository that is not
encrypted and can be written by others. Do not restore such a snapshot
with this integration. Set `no_globals=true` to skip the globals file, and
create the roles and tablespaces on the target yourself.

### Prerequisites

The following PostgreSQL client tools must be in `$PATH` on the machine
running Plakar (typically provided by the `postgresql-client` package):

- `pg_dump` — single-database backup
- `pg_dumpall` — full-server backup
- `pg_restore` — single-database restore
- `psql` — full-server restore and connectivity checks

The backup user should be a **superuser** so that `pg_dumpall` can include
role passwords from `pg_authid`.  On managed services such as Amazon RDS the
administrative user (e.g. `postgres`) is a *restricted* superuser that cannot
read `pg_authid`.  In that case the importer automatically falls back to
`--no-role-passwords` and logs a warning — the dump is otherwise complete, but
restored roles will have no password set.

### Importer options (`postgres://`)

| Parameter | Default | Description |
|---|---|---|
| `location` | — | Connection URI: `postgres://[user[:password]@]host[:port][/database]` |
| `host` | `localhost` | Server hostname. Overrides the URI host. |
| `port` | `5432` | Server port. Overrides the URI port. |
| `username` | — | PostgreSQL username. Overrides the URI user. |
| `password` | — | PostgreSQL password. Overrides the URI password. |
| `database` | — | Database to back up. If omitted, all connectable databases are backed up. Overrides the URI path. |
| `exclude_databases` | — | Comma-separated list of database names to skip during a full backup (e.g. `rdsadmin,template1`). Has no effect when a single database is selected. |
| `exclude_tables` | — | Comma-separated list of tables to leave out of the dump, definition and rows, as `pg_dump --exclude-table` patterns (e.g. `public.audit,log_*`). Applies to every database dumped. A pattern without a schema only matches tables on the `search_path` (use `*.log_*` for every schema), and a partitioned table's partitions must be listed too. |
| `exclude_table_data` | — | Comma-separated list of tables whose rows are left out of the dump; their definition is kept, so they are restored empty. `pg_dump --exclude-table-data` patterns, applied to every database dumped. A pattern without a schema only matches tables on the `search_path` (use `*.log_*` for every schema), and a partitioned table's partitions must be listed too. |
| `compress` | `false` | Enable `pg_dump` compression. By default dumps are stored uncompressed so that Plakar's own compression is not degraded. |
| `format` | `custom` | Dump format. `custom`: one `pg_dump -Fc` file per database. `directory`: one directory per database with one file per table (`/00001-<db>/toc.dat`, …), dumped in parallel with `pg_dump -Fd -j` into a FUSE mount, without using local disk. `directory` needs Linux with `/dev/fuse` and `fusermount3` (Debian package `fuse3`), and its snapshots cannot be restored with `plakar restore` yet: mount the snapshot with `plakar mount` and run `pg_restore -Fd` on the database directory. |
| `parallel_dumps` | `4` | Number of parallel `pg_dump` jobs per database with `format=directory`. Each job is a connection running a `COPY` on the server. Defaults to 4, or to plakar's concurrency if lower. |
| `schema_only` | `false` | Dump only the schema (no data). Mutually exclusive with `data_only`. |
| `data_only` | `false` | Dump only the data (no schema). Mutually exclusive with `schema_only`. |
| `pg_bin_dir` | — | Directory containing the PostgreSQL client binaries (`pg_dump`, `pg_dumpall`, `psql`). When omitted, binaries are resolved via `$PATH`. Useful when multiple PostgreSQL versions are installed. |
| `ssl_mode` | `prefer` | SSL mode: `disable`, `allow`, `prefer`, `require`, `verify-ca`, or `verify-full`. Passed via `PGSSLMODE`. |
| `ssl_cert` | — | Path to the client SSL certificate file (PEM). Passed via `PGSSLCERT`. |
| `ssl_cert_data` | — | Inline PEM content of the client SSL certificate. Alternative to `ssl_cert`. |
| `ssl_key` | — | Path to the client SSL private key file (PEM). Passed via `PGSSLKEY`. |
| `ssl_key_data` | — | Inline PEM content of the client SSL private key. Alternative to `ssl_key`. |
| `ssl_root_cert` | — | Path to the root CA certificate used to verify the server (PEM). Passed via `PGSSLROOTCERT`. |
| `ssl_root_cert_data` | — | Inline PEM content of the root CA certificate. Alternative to `ssl_root_cert`. |

### Exporter options (`postgres://`)

| Parameter | Default | Description |
|---|---|---|
| `location` | — | Connection URI: `postgres://[user[:password]@]host[:port][/database]` |
| `host` | `localhost` | Server hostname. Overrides the URI host. |
| `port` | `5432` | Server port. Overrides the URI port. |
| `username` | — | PostgreSQL username. Overrides the URI user. |
| `password` | — | PostgreSQL password. Overrides the URI password. |
| `database` | — | Target database for `pg_restore`. If omitted, the name is inferred from the dump filename (e.g. `00001-myapp.dump` → `myapp`). Not used with `recreate` (the target database name is taken from the archive in that case). |
| `databases` | — | Comma-separated list of database names to restore from a full backup. Only `.dump` files matching one of these names are restored; others are skipped. Globals are always restored unless `no_globals=true`. Example: `myapp,myother`. |
| `clean` | `false` | Pass `--clean --if-exists` to `pg_restore`: drop objects within the target database before recreating them. The database itself must already exist. Mutually exclusive with `recreate`. |
| `recreate` | `false` | Pass `-C --clean --if-exists` to `pg_restore`: drop the entire target database and recreate it from the archive metadata. Safe to use on both empty and populated clusters. The `postgres` database is never dropped — it is restored with `--clean --if-exists` instead, mirroring `pg_dumpall` behaviour. Mutually exclusive with `clean`. |
| `no_globals` | `false` | When `true`, skips feeding `00000-globals.sql` to `psql`. By default globals are restored automatically when present, recreating roles and tablespaces on the target server before any database dump is applied. Set to `true` when the target server already has the required roles and tablespaces and you want to skip the globals step. |
| `no_owner` | `false` | Pass `--no-owner` to `pg_restore`, skipping `ALTER OWNER` statements. Useful when roles from the source server do not exist on the target. |
| `schema_only` | `false` | Restore only the schema (no data). Mutually exclusive with `data_only`. |
| `data_only` | `false` | Restore only the data (no schema). Mutually exclusive with `schema_only`. |
| `exit_on_error` | `false` | Stop on the first restore error. Applies to both `pg_restore` (`-e`) and `psql` (`ON_ERROR_STOP=1`). |
| `pg_bin_dir` | — | Directory containing the PostgreSQL client binaries (`pg_restore`, `psql`). When omitted, binaries are resolved via `$PATH`. Useful when multiple PostgreSQL versions are installed. |
| `ssl_mode` | `prefer` | SSL mode: `disable`, `allow`, `prefer`, `require`, `verify-ca`, or `verify-full`. Passed via `PGSSLMODE`. |
| `ssl_cert` | — | Path to the client SSL certificate file (PEM). Passed via `PGSSLCERT`. |
| `ssl_cert_data` | — | Inline PEM content of the client SSL certificate. Alternative to `ssl_cert`. |
| `ssl_key` | — | Path to the client SSL private key file (PEM). Passed via `PGSSLKEY`. |
| `ssl_key_data` | — | Inline PEM content of the client SSL private key. Alternative to `ssl_key`. |
| `ssl_root_cert` | — | Path to the root CA certificate used to verify the server (PEM). Passed via `PGSSLROOTCERT`. |
| `ssl_root_cert_data` | — | Inline PEM content of the root CA certificate. Alternative to `ssl_root_cert`. |

### Examples

```bash
# Back up a single database
plakar source add mypg postgres://postgres:secret@db.example.com/myapp
plakar backup @mypg

# Back up all databases (roles, tablespaces, and data)
plakar source add mypg postgres://postgres:secret@db.example.com/
plakar backup @mypg

# Restore into an existing database (default — database must already exist)
plakar destination add mypgdst postgres://postgres:secret@db.example.com/myapp
plakar restore -to @mypgdst <snapid>

# Restore, dropping objects first so stale objects do not linger (database must exist)
plakar destination add mypgdst postgres://postgres:secret@db.example.com/myapp \
    clean=true
plakar restore -to @mypgdst <snapid>

# Restore, dropping and recreating the database entirely (safe for fresh or existing clusters)
plakar destination add mypgdst postgres://postgres:secret@db.example.com/ \
    recreate=true
plakar restore -to @mypgdst <snapid>

# Restore a single database from a full backup
plakar destination add mypgdst postgres://postgres:secret@db.example.com/ \
    databases=myapp recreate=true
plakar restore -to @mypgdst <snapid>

# Restore, skipping owner assignment (e.g. roles differ on target)
plakar destination add mypgdst postgres://postgres:secret@db.example.com/myapp \
    no_owner=true
plakar restore -to @mypgdst <snapid>
```

---

## Logical backup with AWS IAM authentication — `postgres+aws://`

### How it works

`postgres+aws://` performs the same logical backup as `postgres://` but
authenticates using a short-lived IAM token instead of a static password.
The token is generated in-process via the AWS SDK before `pg_dump` /
`pg_dumpall` runs, using the standard SDK credential chain (environment
variables, `~/.aws/credentials`, EC2/ECS instance metadata, etc.).  No
`password` parameter is needed (or accepted) in the configuration.

The backup output is identical to `postgres://` and can be restored with the
same `postgres://` exporter.

### AWS setup

#### 1. Enable IAM authentication on the RDS instance

In the AWS console (or via CLI/Terraform), enable **IAM database
authentication** on the RDS instance.  Without this, the token is
accepted by the SDK but rejected by RDS.

#### 2. Create an IAM policy with `rds-db:connect`

Attach the following policy to the IAM user or role that will run Plakar:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": "rds-db:connect",
      "Resource": "arn:aws:rds-db:REGION:ACCOUNT_ID:dbuser:DB_RESOURCE_ID/DB_USER"
    }
  ]
}
```

- `REGION` — e.g. `eu-west-3`
- `ACCOUNT_ID` — your 12-digit AWS account ID
- `DB_RESOURCE_ID` — the resource ID of the RDS instance (e.g. `db-ABCDEFGHIJKL1234`), found in the RDS console under **Configuration**
- `DB_USER` — the PostgreSQL username Plakar will connect as

To allow any user on any instance in the account, use `"Resource": "*"`.
This is convenient for testing but too broad for production.

#### 3. Create the PostgreSQL user with IAM login

Connect to the database as a superuser and run:

```sql
CREATE USER myuser WITH LOGIN;
GRANT rds_iam TO myuser;
```

`rds_iam` is a special RDS role that marks the user as IAM-authenticated.
The user must not have a password set — authentication is handled entirely
via the IAM token.

### Providing credentials

#### Option A — Environment variables (local testing)

Export the credentials before running Plakar:

```bash
export AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE
export AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY
export AWS_REGION=eu-west-3   # or set region= in the source config

plakar source add myrds postgres+aws://myuser@mydb.cluster-xyz.eu-west-3.rds.amazonaws.com/myapp \
    region=eu-west-3 ssl_mode=require
plakar source ping myrds
plakar backup @myrds
```

If your IAM user requires a session token (assumed role, temporary
credentials from `aws sts assume-role`, etc.):

```bash
export AWS_SESSION_TOKEN=AQoDYXdzEJr...
```

#### Option B — `~/.aws` profile (local testing)

```ini
# ~/.aws/credentials
[default]
aws_access_key_id     = AKIAIOSFODNN7EXAMPLE
aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY
```

```ini
# ~/.aws/config
[default]
region = eu-west-3
```

Then run Plakar without any environment variables — the SDK picks up the
profile automatically.  To use a named profile instead of `default`:

```bash
export AWS_PROFILE=myprofile
plakar backup @myrds
```

#### Option C — EC2 instance profile (production)

Attach an IAM role with the `rds-db:connect` policy to the EC2 instance
that runs Plakar.  No credentials need to be configured anywhere — the
SDK automatically retrieves short-lived credentials from the instance
metadata service (IMDS).

```bash
# No AWS_* variables needed on the instance.
plakar source add myrds postgres+aws://myuser@mydb.cluster-xyz.eu-west-3.rds.amazonaws.com/myapp \
    region=eu-west-3 ssl_mode=require
plakar backup @myrds
```

The same approach works for **ECS tasks** (task IAM role) and **Lambda**
functions (execution role).

### Importer options (`postgres+aws://`)

| Parameter | Default | Description |
|---|---|---|
| `location` | — | Connection URI: `postgres+aws://[user@]host[:port][/database]`. No password component — the IAM token is fetched automatically. |
| `host` | `localhost` | RDS instance hostname. Overrides the URI host. |
| `port` | `5432` | RDS instance port. Overrides the URI port. |
| `username` | — | PostgreSQL username (required). Must be an IAM-enabled database user. Overrides the URI user. |
| `region` | — | AWS region of the RDS instance (required), e.g. `us-east-1`. |
| `database` | — | Database to back up. If omitted, all connectable databases are backed up individually (`/00000-globals.sql` + one `.dump` per database). Overrides the URI path. |
| `exclude_databases` | `rdsadmin` | Comma-separated list of database names to skip during a full backup. Defaults to `rdsadmin` (an internal AWS system database that cannot be dumped). Set to an empty string to disable all exclusions. |
| `exclude_tables` | — | Comma-separated list of tables to leave out of the dump, definition and rows, as `pg_dump --exclude-table` patterns (e.g. `public.audit,log_*`). Applies to every database dumped. A pattern without a schema only matches tables on the `search_path` (use `*.log_*` for every schema), and a partitioned table's partitions must be listed too. |
| `exclude_table_data` | — | Comma-separated list of tables whose rows are left out of the dump; their definition is kept, so they are restored empty. `pg_dump --exclude-table-data` patterns, applied to every database dumped. A pattern without a schema only matches tables on the `search_path` (use `*.log_*` for every schema), and a partitioned table's partitions must be listed too. |
| `compress` | `false` | Enable `pg_dump` compression. By default dumps are stored uncompressed so that Plakar's own compression is not degraded. |
| `format` | `custom` | Dump format. `custom`: one `pg_dump -Fc` file per database. `directory`: one directory per database with one file per table (`/00001-<db>/toc.dat`, …), dumped in parallel with `pg_dump -Fd -j` into a FUSE mount, without using local disk. `directory` needs Linux with `/dev/fuse` and `fusermount3` (Debian package `fuse3`), and its snapshots cannot be restored with `plakar restore` yet: mount the snapshot with `plakar mount` and run `pg_restore -Fd` on the database directory. |
| `parallel_dumps` | `4` | Number of parallel `pg_dump` jobs per database with `format=directory`. Each job is a connection running a `COPY` on the server. Defaults to 4, or to plakar's concurrency if lower. |
| `schema_only` | `false` | Dump only the schema (no data). Mutually exclusive with `data_only`. |
| `data_only` | `false` | Dump only the data (no schema). Mutually exclusive with `schema_only`. |
| `pg_bin_dir` | — | Directory containing the PostgreSQL client binaries. When omitted, binaries are resolved via `$PATH`. |
| `ssl_mode` | `prefer` | SSL mode. IAM authentication requires an encrypted connection — use `require` or higher. |
| `ssl_cert` | — | Path to the client SSL certificate file (PEM). Passed via `PGSSLCERT`. |
| `ssl_cert_data` | — | Inline PEM content of the client SSL certificate. Alternative to `ssl_cert`. |
| `ssl_key` | — | Path to the client SSL private key file (PEM). Passed via `PGSSLKEY`. |
| `ssl_key_data` | — | Inline PEM content of the client SSL private key. Alternative to `ssl_key`. |
| `ssl_root_cert` | — | Path to the root CA certificate used to verify the server (PEM). Passed via `PGSSLROOTCERT`. |
| `ssl_root_cert_data` | — | Inline PEM content of the root CA certificate. Alternative to `ssl_root_cert`. |

### Importer examples

```bash
# Back up a single RDS database using IAM authentication
plakar source add myrds postgres+aws://myuser@mydb.cluster-xyz.us-east-1.rds.amazonaws.com/myapp \
    region=us-east-1 ssl_mode=require
plakar backup @myrds

# Back up all databases on an RDS instance
plakar source add myrds postgres+aws://myuser@mydb.cluster-xyz.us-east-1.rds.amazonaws.com/ \
    region=us-east-1 ssl_mode=require
plakar backup @myrds
```

### Exporter options (`postgres+aws://`)

The `postgres+aws://` exporter supports the same options as `postgres://`, minus
`password`, plus `region`.  An IAM token is generated automatically and used as
the password for the restore connection.

| Parameter | Default | Description |
|---|---|---|
| `location` | — | Connection URI: `postgres+aws://[user@]host[:port][/database]`. No password component — the IAM token is fetched automatically. |
| `host` | `localhost` | RDS instance hostname. Overrides the URI host. |
| `port` | `5432` | RDS instance port. Overrides the URI port. |
| `username` | — | PostgreSQL username (required). Must be an IAM-enabled database user. Overrides the URI user. |
| `region` | — | AWS region of the RDS instance (required), e.g. `us-east-1`. |
| `database` | — | Target database for `pg_restore`. If omitted, the name is inferred from the dump filename. Not used with `recreate`. |
| `databases` | — | Comma-separated list of database names to restore from a full backup. Only `.dump` files matching one of these names are restored; others are skipped. Globals are always restored unless `no_globals=true`. Example: `myapp,myother`. |
| `clean` | `false` | Pass `--clean --if-exists` to `pg_restore`: drop objects within the target database before recreating them. The database must already exist. Mutually exclusive with `recreate`. |
| `recreate` | `false` | Pass `-C --clean --if-exists` to `pg_restore`: drop the entire target database and recreate it from the archive metadata. The `postgres` database is never dropped — it is restored with `--clean --if-exists` instead. Mutually exclusive with `clean`. |
| `no_globals` | `false` | When `true`, skips feeding the globals file to `psql`. By default globals are restored automatically when present. |
| `no_owner` | `false` | Pass `--no-owner` to `pg_restore`, skipping `ALTER OWNER` statements. |
| `schema_only` | `false` | Restore only the schema (no data). Mutually exclusive with `data_only`. |
| `data_only` | `false` | Restore only the data (no schema). Mutually exclusive with `schema_only`. |
| `exit_on_error` | `false` | Stop on the first restore error. |
| `pg_bin_dir` | — | Directory containing the PostgreSQL client binaries. When omitted, binaries are resolved via `$PATH`. |
| `ssl_mode` | `prefer` | SSL mode. IAM authentication requires an encrypted connection — use `require` or higher. |
| `ssl_cert` | — | Path to the client SSL certificate file (PEM). Passed via `PGSSLCERT`. |
| `ssl_cert_data` | — | Inline PEM content of the client SSL certificate. Alternative to `ssl_cert`. |
| `ssl_key` | — | Path to the client SSL private key file (PEM). Passed via `PGSSLKEY`. |
| `ssl_key_data` | — | Inline PEM content of the client SSL private key. Alternative to `ssl_key`. |
| `ssl_root_cert` | — | Path to the root CA certificate used to verify the server (PEM). Passed via `PGSSLROOTCERT`. |
| `ssl_root_cert_data` | — | Inline PEM content of the root CA certificate. Alternative to `ssl_root_cert`. |

### Exporter examples

```bash
# Restore into an existing database on RDS using IAM authentication
plakar destination add myrds postgres+aws://myuser@mydb.cluster-xyz.us-east-1.rds.amazonaws.com/myapp \
    region=us-east-1 ssl_mode=require
plakar restore -to @myrds <snapid>

# Restore, dropping and recreating the database entirely
plakar destination add myrds postgres+aws://myuser@mydb.cluster-xyz.us-east-1.rds.amazonaws.com/ \
    region=us-east-1 ssl_mode=require recreate=true
plakar restore -to @myrds <snapid>

# Restore, skipping owner assignment (e.g. roles differ on target)
plakar destination add myrds postgres+aws://myuser@mydb.cluster-xyz.us-east-1.rds.amazonaws.com/myapp \
    region=us-east-1 ssl_mode=require no_owner=true
plakar restore -to @myrds <snapid>
```

---

## Physical backup — `postgres+bin://`

### How it works

The importer runs `pg_basebackup -D - -F tar -X fetch`, which streams a
tar archive of the entire PostgreSQL data directory (`PGDATA`) directly
from the server's replication interface.  Each file inside the tar is
stored as an individual record in the snapshot, preserving paths,
permissions, and timestamps.

Because the backup is at the file level, it captures the **whole cluster**
— all databases, configuration files, and WAL segments needed for a
consistent recovery.

No subpath can be specified in the URI: `pg_basebackup` always backs up
the entire cluster.

A `/manifest.json` record is also written to the snapshot before the backup
data, containing cluster-level metadata.  See the [Manifest](#manifest)
section below for details.

### Pros and cons

**Pros**
- Fast backup and restore regardless of data volume — it is a file copy,
  not a query.
- Captures everything: all databases, configuration, global objects, and
  WAL in a single operation.
- The restored cluster can be started directly with any PostgreSQL binary
  of the **same major version** — no running server needed at restore time.


**Cons**
- Version-locked: the backup must be restored with the same PostgreSQL
  major version.
- Cannot selectively restore a single database or table.
- Requires a replication-capable user (or superuser) and
  `wal_level >= replica` on the server.
- The PostgreSQL server must be **stopped** before the data directory is
  replaced with the restored files.

### Prerequisites

`pg_basebackup` must be in `$PATH` on the machine running Plakar
(same `postgresql-client` package, or `postgresql` on macOS via Homebrew).

The PostgreSQL server must have:
- `wal_level = replica` (or higher) in `postgresql.conf`
- A user with the `REPLICATION` privilege (or a superuser)
- `pg_hba.conf` allowing a replication connection from the backup host

### Importer options (`postgres+bin://`)

| Parameter | Default | Description |
|---|---|---|
| `location` | — | Connection URI: `postgres+bin://[user[:password]@]host[:port]`. A subpath is not allowed. |
| `host` | `localhost` | Server hostname. Overrides the URI host. |
| `port` | `5432` | Server port. Overrides the URI port. |
| `username` | — | PostgreSQL replication username. Overrides the URI user. |
| `password` | — | PostgreSQL password. Overrides the URI password. |
| `pg_bin_dir` | — | Directory containing the PostgreSQL client binaries (`pg_basebackup`, `psql`). When omitted, binaries are resolved via `$PATH`. Useful when multiple PostgreSQL versions are installed. |
| `fast_checkpoint` | `false` | Request an immediate checkpoint (`pg_basebackup -c fast`). By default the checkpoint is spread, which can delay the start of the backup by up to `checkpoint_timeout * checkpoint_completion_target` but avoids an I/O spike on the server. |
| `ssl_mode` | `prefer` | SSL mode: `disable`, `allow`, `prefer`, `require`, `verify-ca`, or `verify-full`. Passed via `PGSSLMODE`. |
| `ssl_cert` | — | Path to the client SSL certificate file (PEM). Passed via `PGSSLCERT`. |
| `ssl_cert_data` | — | Inline PEM content of the client SSL certificate. Alternative to `ssl_cert`. |
| `ssl_key` | — | Path to the client SSL private key file (PEM). Passed via `PGSSLKEY`. |
| `ssl_key_data` | — | Inline PEM content of the client SSL private key. Alternative to `ssl_key`. |
| `ssl_root_cert` | — | Path to the root CA certificate used to verify the server (PEM). Passed via `PGSSLROOTCERT`. |
| `ssl_root_cert_data` | — | Inline PEM content of the root CA certificate. Alternative to `ssl_root_cert`. |

### Restoring a physical backup

There is no dedicated exporter for `postgres+bin://`.  Because the snapshot
contains plain files, any file-restore connector can be used to write them
back to disk.  The data directory is restored under `data/`, next to the
snapshot's `manifest.json`, and can be started directly.

```bash
# Restore the data directory to ./pgdata using the built-in fs connector
plakar restore -to ./pgdata <snapid>

# Start PostgreSQL against the restored data directory
docker run --rm \
    -e PGDATA=/var/lib/postgresql/data \
    -v "$PWD/pgdata/data:/var/lib/postgresql/data" \
    postgres:<postgres_version>
```

Replace `<postgres_version>` with the **same major version** that was
running when the backup was taken (e.g. `17`).  `PGDATA` is set explicitly
because images 18 and later default to `/var/lib/postgresql/<major>/docker`.

> **Important:** the data directory must not be in use by a running
> PostgreSQL instance before restoration begins.  Stop the server first,
> or restore to a fresh directory as shown above.

### Examples

```bash
# Back up the entire cluster
plakar source add mypg postgres+bin://replicator:secret@db.example.com
plakar backup @mypg

# Restore to a local directory and start with Docker
plakar restore -to ./pgdata <snapid>
docker run --rm -e PGDATA=/var/lib/postgresql/data \
    -v "$PWD/pgdata/data:/var/lib/postgresql/data" postgres:17

# Restore to a remote host via SFTP (the cluster lands in .../data)
plakar restore -to sftp://user@host/var/lib/postgresql <snapid>
# then on the remote host: pg_ctl -D /var/lib/postgresql/data start
```

---

## WAL archive — `postgres+wal://`

### How it works

The importer backs up the local directory where the server's
`archive_command` stores WAL segments.  Together with a `postgres+bin://`
snapshot, these segments allow point-in-time recovery.

The first backup takes the whole directory.  Each snapshot records
`last_wal`, the newest segment it covers, in its metadata (`plakar info
<snapshot>` shows it).  A backup with `-onto <snapshot>` keeps the files of
that snapshot and adds the files archived since its `last_wal`:

```bash
plakar backup postgres+wal:///var/lib/postgresql/wal-archive
plakar backup -onto <snapshot> postgres+wal:///var/lib/postgresql/wal-archive
```

Files are stored under `/wal/`:

- the segments named at or after `last_wal` (`.partial` and compressed
  `.gz`, `.bz2`, `.xz`, `.lz4`, `.zst` included).  `last_wal` itself is
  taken again, as it may have been captured before it was complete;
- every `.history` and `.backup` file, needed to follow a timeline switch.

Anything else in the directory (temporary files, subdirectories) is skipped.

The directory is read locally: Plakar must run on the PostgreSQL host, or
see the archive through a shared mount.  Use one archive directory per
cluster: segment names do not identify the cluster.

### Prerequisites

The server needs `archive_mode = on` (a restart) and an `archive_command`
that writes each segment under its final name only once it is complete, for
instance:

```
archive_mode = on
archive_timeout = 60
archive_command = 'if [ -f /var/lib/postgresql/wal-archive/%f ]; then cmp -s %p /var/lib/postgresql/wal-archive/%f; else cp %p /var/lib/postgresql/wal-archive/%f.tmp && mv /var/lib/postgresql/wal-archive/%f.tmp /var/lib/postgresql/wal-archive/%f; fi'
```

### Importer options (`postgres+wal://`)

The location is the archive directory, `postgres+wal:///path/to/archive`.
A relative path is resolved against the current directory.

| Option | Default | Description |
|---|---|---|
| `cleanup` | `false` | On a backup with `-onto`, delete from the archive the segments named before the previous snapshot's `last_wal` (`.partial` and compressed files included): that snapshot holds them.  `.history` and `.backup` files are kept.  A file that cannot be deleted is reported and left for the next backup. |

Leave `cleanup` off when something else, such as a standby, reads the
archive.

---

## Manifest

Every snapshot written by this integration, except `postgres+wal://`
snapshots, contains a `/manifest.json` record (schema version 2) that is
written **before** the backup data begins.  It captures the cluster state at
the moment the backup was initiated.

Top-level fields include the server version, host, port, `pg_dump_version`
(logical backups only), `cluster_system_identifier` (unique cluster ID from
`pg_control_system()`), `in_recovery` (true when the backup was taken from a
hot standby), target database, dump format, and backup options.

| Field | Description |
|---|---|
| `cluster_config` | Key server GUCs: `data_directory`, `timezone`, `max_connections`, `wal_level`, `server_encoding`, `data_checksums`, `block_size`, `wal_block_size`, `shared_preload_libraries`, `lc_collate`, `lc_ctype`, `archive_mode`, `archive_command_set` (boolean — the command itself is not stored to avoid leaking credentials). |
| `roles` | All PostgreSQL roles with `superuser`, `replication`, `can_login`, `create_db`, `create_role`, `inherit`, `bypass_rls`, `connection_limit`, `valid_until`, and `member_of` (list of parent roles). |
| `tablespaces` | All tablespaces with name, owner, filesystem location, and storage options. |
| `databases` | One entry per database: name, owner, encoding, collation, `default_tablespace`, `connection_limit`, installed extensions (name, version, schema), schemas (name, owner), and a `relations` array. |

The `relations` array covers ordinary tables, partitioned tables, foreign
tables, views, materialized views, and sequences.  Each entry includes:
schema, name, owner, persistence, kind, tablespace, row estimates
(`row_estimate` from `reltuples`, `live_row_estimate` from autovacuum),
column count, primary-key and trigger flags, row-level security flags,
partitioning metadata (`is_partition`, `partition_parent`,
`partition_strategy`), storage options (reloptions), last vacuum and analyze
timestamps, `columns` (position, name, type, nullable, default), `constraints`
(name, type code, column names), and `indexes` (name, method, definition,
`is_unique`, `is_primary`, `is_valid`, `is_partial`, `constraint_name`).

Row counts are estimates from `reltuples` (`pg_class`) and `n_live_tup`
(`pg_stat_user_tables`), not exact values.

Both `postgres://` and `postgres+bin://` produce the full manifest including
per-database relation detail.  The manifest also records `pg_dump_version`
(logical backups) or `pg_basebackup_version` (physical backups).

Metadata collection is best-effort: if a query fails the affected field is
omitted and the backup continues normally.

---

## Development

### Building

```bash
make build
```

### Installing into Plakar

```bash
make reinstall                            # build, package, uninstall old, install
make reinstall PLAKAR=~/dev/plakar/plakar # use a development build of Plakar
make reinstall VERSION=v1.2.0            # override the package version
```

`reinstall` is the usual iteration loop: it removes the previously installed
package (if any), rebuilds the binaries, creates a fresh `.ptar`, and installs
it.  The individual steps are also available as separate targets:

| Target | Description |
|---|---|
| `make build` | Compile the three plugin binaries |
| `make package` | Build then create the `.ptar` package |
| `make install` | Package then install into Plakar |
| `make uninstall` | Remove the installed `postgresql` package |
| `make reinstall` | `uninstall` + `install` in one step |

### Integration tests

The test suite uses [testcontainers-go](https://golang.testcontainers.org) to spin up real Docker containers — no mocks.  Requires Docker to be running.

```bash
make integration-test
```

---

### Testing restores with a local database

`make testdb` starts a throw-away PostgreSQL container on port 9999 and
prints the commands needed to restore a snapshot to it:

```bash
make testdb
```

The container runs in the foreground.  In a second terminal, use the printed
commands to configure the destination and trigger a restore:

```bash
plakar destination rm mydb
plakar destination add mydb postgres://postgres@localhost:9999 password=postgres
plakar restore -to @mydb <snapid>
```

---

## Open questions

### Compression default

`pg_dump` compression is currently **disabled by default** (`compress=false`)
so that Plakar's own compression and deduplication can operate on
uncompressed data.  Pre-compressing the dump would produce an
incompressible stream, defeating both Plakar's compression ratio and
its ability to deduplicate chunks across snapshots.

However, the trade-off is not clear-cut.  Depending on the size of the
database, the network bandwidth between the backup host and the
PostgreSQL server, and the Plakar store backend in use, it may be more
efficient to let `pg_dump` compress the stream and simply store it
opaquely.  More benchmarks across a variety of workloads are needed
before settling on a final default.

This is something to revisit after more testing.

---

> This integration was mostly vibe-coded with [Claude](https://claude.ai) but has been manually tested and reviewed throughout.
