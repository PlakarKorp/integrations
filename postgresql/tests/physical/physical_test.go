package physical

import (
	"context"
	"testing"

	"github.com/PlakarKorp/integrations/postgresql/tests/testhelpers"
)

// TestPhysicalBackup verifies the full backup cycle for a physical
// (postgres+bin://) backup using pg_basebackup:
//  1. Spin up a PostgreSQL container configured for replication.
//  2. Spin up a plakar container with the plugin installed.
//  3. Create a plakar store, run a physical backup, inspect the snapshot.
func TestPhysicalBackup(t *testing.T) {
	ctx := context.Background()

	net := testhelpers.NewNetwork(ctx, t)

	// Step 1 — start a PostgreSQL container with replication enabled.
	testhelpers.StartPostgresContainer(ctx, t, net, "postgres")

	// Step 2 — start the plakar container on the same network.
	plakarContainer := testhelpers.StartPlakarContainer(ctx, t, net)

	// Step 3 — initialise a plakar store.
	testhelpers.ExecOK(ctx, t, plakarContainer, "plakar", "at", "/var/backups", "create", "-plaintext")

	// Step 4 — run the physical backup.
	testhelpers.ExecOK(ctx, t, plakarContainer,
		"plakar", "at", "/var/backups", "backup",
		"postgres+bin://postgres:secret@postgres",
	)

	// Step 5 — inspect the snapshot.
	snapshots := testhelpers.ListSnapshots(ctx, t, plakarContainer, "/var/backups")
	if len(snapshots) == 0 {
		t.Fatal("no snapshots found after backup")
	}
	testhelpers.LsSnapshot(ctx, t, plakarContainer, "/var/backups", snapshots[0].ID)
	testhelpers.CatFile(ctx, t, plakarContainer, "/var/backups", snapshots[0].ID, "/manifest.json")
}

// TestPhysicalBackupTwice verifies that a second backup into the same store
// completes.  Once a previous snapshot exists, kloset's VFS cache warmer
// batches records before acking them and deadlocked this NEEDACK importer.
func TestPhysicalBackupTwice(t *testing.T) {
	ctx := context.Background()

	net := testhelpers.NewNetwork(ctx, t)
	testhelpers.StartPostgresContainer(ctx, t, net, "postgres")
	plakarContainer := testhelpers.StartPlakarContainer(ctx, t, net)

	testhelpers.ExecOK(ctx, t, plakarContainer, "plakar", "at", "/var/backups", "create", "-plaintext")
	for range 2 {
		testhelpers.ExecOK(ctx, t, plakarContainer,
			"timeout", "120",
			"plakar", "at", "/var/backups", "backup", "-o", "fast_checkpoint=true",
			"postgres+bin://postgres:secret@postgres",
		)
	}
}

// TestPhysicalBackupFastCheckpoint verifies that fast_checkpoint=true does
// not wait for a spread checkpoint. With checkpoint_timeout=1h and dirty
// buffers to flush, a spread checkpoint would take minutes.
func TestPhysicalBackupFastCheckpoint(t *testing.T) {
	ctx := context.Background()

	net := testhelpers.NewNetwork(ctx, t)
	pg := testhelpers.StartPostgresContainer(ctx, t, net, "postgres")
	plakarContainer := testhelpers.StartPlakarContainer(ctx, t, net)

	testhelpers.ExecOK(ctx, t, pg, "psql", "-U", "postgres", "-d", "testdb", "-c",
		"ALTER SYSTEM SET checkpoint_timeout = '1h'")
	testhelpers.ExecOK(ctx, t, pg, "psql", "-U", "postgres", "-d", "testdb", "-c",
		"SELECT pg_reload_conf()")
	testhelpers.ExecOK(ctx, t, pg, "psql", "-U", "postgres", "-d", "testdb", "-c",
		"CREATE TABLE t AS SELECT g AS id FROM generate_series(1, 1000000) g")

	testhelpers.ExecOK(ctx, t, plakarContainer, "plakar", "at", "/var/backups", "create", "-plaintext")
	testhelpers.ExecOK(ctx, t, plakarContainer,
		"timeout", "60",
		"plakar", "at", "/var/backups", "backup", "-o", "fast_checkpoint=true",
		"postgres+bin://postgres:secret@postgres",
	)
}
