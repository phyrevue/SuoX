package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

type DB struct {
	sql *sql.DB
}

func Open(dbPath string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}
	conn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single-writer discipline avoids SQLITE_BUSY under concurrent transfer updates.
	conn.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
	}
	for _, p := range pragmas {
		if _, err := conn.Exec(p); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}

	db := &DB{sql: conn}
	if err := db.migrate(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	// The database holds site metadata and transfer watermarks; keep it owner-only.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(dbPath+suffix, 0o600); err != nil && !os.IsNotExist(err) {
			_ = conn.Close()
			return nil, fmt.Errorf("restrict db permissions: %w", err)
		}
	}
	return db, nil
}

func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	return d.sql.Close()
}

func (d *DB) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS sites (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	group_name TEXT NOT NULL DEFAULT '',
	host TEXT NOT NULL,
	port INTEGER NOT NULL DEFAULT 22,
	username TEXT NOT NULL,
	auth_type TEXT NOT NULL DEFAULT 'password',
	key_path TEXT NOT NULL DEFAULT '',
	default_remote_dir TEXT NOT NULL DEFAULT '',
	allow_s2s_ephemeral_key INTEGER NOT NULL DEFAULT 0,
	conservative_move INTEGER NOT NULL DEFAULT 0,
	sftp_copy_full_hash INTEGER NOT NULL DEFAULT 0,
	s2s_password_initiator_id TEXT NOT NULL DEFAULT '',
	s2s_password_initiator_ids TEXT NOT NULL DEFAULT '[]',
	agent_opt_in INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS transfer_tasks (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	src_endpoint TEXT NOT NULL,
	dst_endpoint TEXT NOT NULL,
	src_path TEXT NOT NULL,
	dst_path TEXT NOT NULL,
	is_dir INTEGER NOT NULL DEFAULT 0,
	snapshot_download INTEGER NOT NULL DEFAULT 0,
	conflict_policy TEXT NOT NULL DEFAULT 'resume',
	route_mode TEXT NOT NULL DEFAULT 'sftp',
	state TEXT NOT NULL,
	total_bytes INTEGER NOT NULL DEFAULT 0,
	transferred_bytes INTEGER NOT NULL DEFAULT 0,
	error_msg TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS transfer_items (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	rel_path TEXT NOT NULL DEFAULT '',
	src_path TEXT NOT NULL,
	dst_path TEXT NOT NULL,
	is_dir INTEGER NOT NULL DEFAULT 0,
	skipped INTEGER NOT NULL DEFAULT 0,
	stage_path TEXT NOT NULL DEFAULT '',
	backup_path TEXT NOT NULL DEFAULT '',
	quarantine_path TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL,
	verify_mode TEXT NOT NULL DEFAULT '',
	source_size INTEGER NOT NULL DEFAULT 0,
	source_mtime INTEGER NOT NULL DEFAULT 0,
	source_sample_hash TEXT NOT NULL DEFAULT '',
	expected_digest TEXT NOT NULL DEFAULT '',
	committed_offset INTEGER NOT NULL DEFAULT 0,
	conflict_policy TEXT NOT NULL DEFAULT 'resume',
	route_mode TEXT NOT NULL DEFAULT 'sftp',
	error_msg TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL,
	FOREIGN KEY(task_id) REFERENCES transfer_tasks(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_transfer_items_task_id ON transfer_items(task_id);
CREATE INDEX IF NOT EXISTS idx_transfer_items_state ON transfer_items(state);

CREATE TABLE IF NOT EXISTS agent_settings (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	enabled INTEGER NOT NULL DEFAULT 0,
	tier TEXT NOT NULL DEFAULT 'read_only',
	kill_generation INTEGER NOT NULL DEFAULT 0,
	pinned_window_id TEXT NOT NULL DEFAULT '',
	allow_local INTEGER NOT NULL DEFAULT 1,
	updated_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS agent_path_rules (
	id TEXT PRIMARY KEY,
	endpoint_id TEXT NOT NULL,
	path_prefix TEXT NOT NULL,
	op_mask TEXT NOT NULL DEFAULT 'rw',
	enabled INTEGER NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agent_path_rules_endpoint ON agent_path_rules(endpoint_id);

CREATE TABLE IF NOT EXISTS agent_approvals (
	id TEXT PRIMARY KEY,
	requester TEXT NOT NULL,
	tool_name TEXT NOT NULL,
	target_window_id TEXT NOT NULL,
	endpoint_id TEXT NOT NULL DEFAULT '',
	path_summary TEXT NOT NULL DEFAULT '',
	summary_json TEXT NOT NULL DEFAULT '{}',
	risk_level TEXT NOT NULL DEFAULT 'medium',
	status TEXT NOT NULL,
	decision TEXT NOT NULL DEFAULT '',
	deadline_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	resolved_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_agent_approvals_status ON agent_approvals(status);

CREATE TABLE IF NOT EXISTS agent_audit_log (
	id TEXT PRIMARY KEY,
	ts INTEGER NOT NULL,
	client_name TEXT NOT NULL,
	tool_name TEXT NOT NULL,
	endpoint_id TEXT NOT NULL DEFAULT '',
	path_summary TEXT NOT NULL DEFAULT '',
	args_hash TEXT NOT NULL DEFAULT '',
	policy_result TEXT NOT NULL,
	approval_id TEXT NOT NULL DEFAULT '',
	outcome TEXT NOT NULL,
	error_code TEXT NOT NULL DEFAULT '',
	duration_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_agent_audit_log_ts ON agent_audit_log(ts DESC);
`
	if _, err := d.sql.Exec(schema); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	// Idempotent column migration for existing Phase 1 SQLite databases.
	var version int
	if err := d.sql.QueryRow(`PRAGMA user_version;`).Scan(&version); err != nil {
		return fmt.Errorf("read sqlite user_version: %w", err)
	}
	if version < 1 {
		if _, err := d.sql.Exec(`ALTER TABLE transfer_items ADD COLUMN is_dir INTEGER NOT NULL DEFAULT 0;`); err != nil {
			// Databases created before versioning already carry the column.
			if !strings.Contains(err.Error(), "duplicate column name") {
				return fmt.Errorf("migrate transfer_items.is_dir: %w", err)
			}
		}
		if _, err := d.sql.Exec(`PRAGMA user_version = 1;`); err != nil {
			return fmt.Errorf("set sqlite user_version: %w", err)
		}
	}
	if version < 2 {
		if _, err := d.sql.Exec(`ALTER TABLE transfer_items ADD COLUMN skipped INTEGER NOT NULL DEFAULT 0;`); err != nil {
			if !strings.Contains(err.Error(), "duplicate column name") {
				return fmt.Errorf("migrate transfer_items.skipped: %w", err)
			}
		}
		if _, err := d.sql.Exec(`PRAGMA user_version = 2;`); err != nil {
			return fmt.Errorf("set sqlite user_version: %w", err)
		}
	}
	if version < 3 {
		tx, err := d.sql.Begin()
		if err != nil {
			return fmt.Errorf("begin remote directory migration: %w", err)
		}
		defer tx.Rollback()
		// Older versions stored / for omitted directories. Check the version
		// again when writing in case another instance already migrated the DB.
		if _, err := tx.Exec(`
UPDATE sites SET default_remote_dir = ''
WHERE default_remote_dir = '/' AND (SELECT user_version FROM pragma_user_version) < 3;
PRAGMA user_version = 3;
`); err != nil {
			return fmt.Errorf("migrate default remote directories: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit remote directory migration: %w", err)
		}
	}
	if version < 4 {
		if _, err := d.sql.Exec(`ALTER TABLE sites ADD COLUMN s2s_password_initiator_id TEXT NOT NULL DEFAULT '';`); err != nil {
			if !strings.Contains(err.Error(), "duplicate column name") {
				return fmt.Errorf("migrate sites.s2s_password_initiator_id: %w", err)
			}
		}
		if _, err := d.sql.Exec(`PRAGMA user_version = 4;`); err != nil {
			return fmt.Errorf("set sqlite user_version: %w", err)
		}
	}
	if version < 5 {
		if _, err := d.sql.Exec(`ALTER TABLE transfer_tasks ADD COLUMN snapshot_download INTEGER NOT NULL DEFAULT 0;`); err != nil {
			if !strings.Contains(err.Error(), "duplicate column name") {
				return fmt.Errorf("migrate transfer_tasks.snapshot_download: %w", err)
			}
		}
		if _, err := d.sql.Exec(`PRAGMA user_version = 5;`); err != nil {
			return fmt.Errorf("set sqlite user_version: %w", err)
		}
	}
	if version < 6 {
		tx, err := d.sql.Begin()
		if err != nil {
			return fmt.Errorf("begin password S2S initiator migration: %w", err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`ALTER TABLE sites ADD COLUMN s2s_password_initiator_ids TEXT NOT NULL DEFAULT '[]';`); err != nil {
			if !strings.Contains(err.Error(), "duplicate column name") {
				return fmt.Errorf("migrate sites.s2s_password_initiator_ids: %w", err)
			}
		}
		rows, err := tx.Query(`SELECT id, s2s_password_initiator_id FROM sites WHERE s2s_password_initiator_id <> ''`)
		if err != nil {
			return fmt.Errorf("read legacy password S2S initiators: %w", err)
		}
		type legacyInitiator struct {
			id, initiator string
		}
		var legacy []legacyInitiator
		for rows.Next() {
			var item legacyInitiator
			if err := rows.Scan(&item.id, &item.initiator); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan legacy password S2S initiator: %w", err)
			}
			legacy = append(legacy, item)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read legacy password S2S initiators: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close legacy password S2S initiators: %w", err)
		}
		for _, item := range legacy {
			encoded, err := json.Marshal([]string{item.initiator})
			if err != nil {
				return fmt.Errorf("encode legacy password S2S initiator: %w", err)
			}
			if _, err := tx.Exec(`UPDATE sites SET s2s_password_initiator_ids = ? WHERE id = ? AND s2s_password_initiator_ids = '[]'`, string(encoded), item.id); err != nil {
				return fmt.Errorf("write migrated password S2S initiator: %w", err)
			}
		}
		if _, err := tx.Exec(`PRAGMA user_version = 6;`); err != nil {
			return fmt.Errorf("set sqlite user_version: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit password S2S initiator migration: %w", err)
		}
	}
	if version < 7 {
		if _, err := d.sql.Exec(`ALTER TABLE sites ADD COLUMN agent_opt_in INTEGER NOT NULL DEFAULT 0;`); err != nil {
			if !strings.Contains(err.Error(), "duplicate column name") {
				return fmt.Errorf("migrate sites.agent_opt_in: %w", err)
			}
		}
		if _, err := d.sql.Exec(`PRAGMA user_version = 7;`); err != nil {
			return fmt.Errorf("set sqlite user_version: %w", err)
		}
	}
	return nil
}
