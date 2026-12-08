package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenRestrictsDatabasePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "perm.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = db.Close() }()
	for _, suffix := range []string{"", "-wal"} {
		info, err := os.Stat(path + suffix)
		if err != nil {
			t.Fatalf("stat %s: %v", path+suffix, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 0600", path+suffix, info.Mode().Perm())
		}
	}
}

func TestMigrateAddsIsDirToLegacyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	legacy := `
CREATE TABLE transfer_tasks (
	id TEXT PRIMARY KEY, kind TEXT NOT NULL, src_endpoint TEXT NOT NULL, dst_endpoint TEXT NOT NULL,
	src_path TEXT NOT NULL, dst_path TEXT NOT NULL, is_dir INTEGER NOT NULL DEFAULT 0,
	conflict_policy TEXT NOT NULL DEFAULT 'resume', route_mode TEXT NOT NULL DEFAULT 'sftp',
	state TEXT NOT NULL, total_bytes INTEGER NOT NULL DEFAULT 0, transferred_bytes INTEGER NOT NULL DEFAULT 0,
	error_msg TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE TABLE transfer_items (
	id TEXT PRIMARY KEY, task_id TEXT NOT NULL, rel_path TEXT NOT NULL DEFAULT '',
	src_path TEXT NOT NULL, dst_path TEXT NOT NULL, stage_path TEXT NOT NULL DEFAULT '',
	backup_path TEXT NOT NULL DEFAULT '', quarantine_path TEXT NOT NULL DEFAULT '', state TEXT NOT NULL,
	verify_mode TEXT NOT NULL DEFAULT '', source_size INTEGER NOT NULL DEFAULT 0,
	source_mtime INTEGER NOT NULL DEFAULT 0, source_sample_hash TEXT NOT NULL DEFAULT '',
	expected_digest TEXT NOT NULL DEFAULT '', committed_offset INTEGER NOT NULL DEFAULT 0,
	conflict_policy TEXT NOT NULL DEFAULT 'resume', route_mode TEXT NOT NULL DEFAULT 'sftp',
	error_msg TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL
);`
	if _, err := raw.Exec(legacy); err != nil {
		t.Fatalf("legacy schema: %v", err)
	}
	_ = raw.Close()

	db, err := Open(path)
	if err != nil {
		t.Fatalf("open legacy: %v", err)
	}
	defer func() { _ = db.Close() }()
	task := testTask("legacy-task")
	if err := db.CreateTask(task); err != nil {
		t.Fatalf("create task: %v", err)
	}
	item := TransferItem{ID: "legacy-item", TaskID: task.ID, SrcPath: "/s", DstPath: "/d", State: StatePending, IsDir: true}
	if err := db.UpsertItem(item); err != nil {
		t.Fatalf("upsert item with is_dir: %v", err)
	}
	var version int
	if err := db.sql.QueryRow(`PRAGMA user_version;`).Scan(&version); err != nil || version != 5 {
		t.Fatalf("user_version = %d (err %v), want 5", version, err)
	}
}

func TestMigrateToleratesPreVersionedDatabaseWithColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pre.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := db.sql.Exec(`PRAGMA user_version = 0;`); err != nil {
		t.Fatalf("reset version: %v", err)
	}
	_ = db.Close()

	db2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen pre-versioned db: %v", err)
	}
	defer func() { _ = db2.Close() }()
	var version int
	if err := db2.sql.QueryRow(`PRAGMA user_version;`).Scan(&version); err != nil || version != 5 {
		t.Fatalf("user_version = %d (err %v), want 5", version, err)
	}
}

func TestMigrateLegacyRemoteDirectoryDefaultsOnlyOnce(t *testing.T) {
	db := openTestDB(t)
	for id, dir := range map[string]string{"root": "/", "custom": "/project/data"} {
		if _, err := db.UpsertSite(Site{ID: id, Name: id, Host: "example.com", Username: "user", DefaultRemoteDir: dir}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.sql.Exec(`PRAGMA user_version = 2;`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(); err != nil {
		t.Fatal(err)
	}
	root, err := db.GetSite("root")
	if err != nil || root.DefaultRemoteDir != "" {
		t.Fatalf("legacy default directory = %q (err %v), want empty", root.DefaultRemoteDir, err)
	}
	custom, err := db.GetSite("custom")
	if err != nil || custom.DefaultRemoteDir != "/project/data" {
		t.Fatalf("custom directory = %q (err %v), want /project/data", custom.DefaultRemoteDir, err)
	}
	root.DefaultRemoteDir = "/"
	if _, err := db.UpsertSite(root); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(); err != nil {
		t.Fatal(err)
	}
	root, err = db.GetSite("root")
	if err != nil || root.DefaultRemoteDir != "/" {
		t.Fatalf("explicit root directory = %q (err %v), want /", root.DefaultRemoteDir, err)
	}
}

func TestMigratePasswordS2SDefaultsOffAndPersistsPair(t *testing.T) {
	db := openTestDB(t)
	source, err := db.UpsertSite(Site{ID: "source", Name: "Source", Host: "compute.example", Port: 2222, Username: "operator", AuthType: AuthKey})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := db.UpsertSite(Site{ID: "peer", Name: "Peer", Host: "storage.example", Port: 9022, Username: "writer@gateway"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`ALTER TABLE sites DROP COLUMN s2s_password_initiator_id; PRAGMA user_version = 3;`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(); err != nil {
		t.Fatal(err)
	}
	migrated, err := db.GetSite(peer.ID)
	if err != nil || migrated.S2SPasswordInitiatorID != "" {
		t.Fatalf("migrated site password authorization=%q, err=%v", migrated.S2SPasswordInitiatorID, err)
	}
	peer.S2SPasswordInitiatorID = source.ID
	if _, err := db.UpsertSite(peer); err != nil {
		t.Fatal(err)
	}
	sites, err := db.ListSites()
	if err != nil || len(sites) != 2 || sites[0].ID != peer.ID || sites[0].S2SPasswordInitiatorID != source.ID {
		t.Fatalf("saved authorization missing from site list: %+v, err=%v", sites, err)
	}
	if err := db.DeleteSite(source.ID); err != nil {
		t.Fatal(err)
	}
	migrated, err = db.GetSite(peer.ID)
	if err != nil || migrated.S2SPasswordInitiatorID != "" {
		t.Fatalf("deleted site still authorized: %q, err=%v", migrated.S2SPasswordInitiatorID, err)
	}
}
