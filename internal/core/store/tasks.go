package store

import (
	"context"
	"database/sql"
	"time"
)

type TaskKind string

const (
	TaskCopy TaskKind = "copy"
	TaskMove TaskKind = "move"
)

type ConflictPolicy string

const (
	ConflictResume    ConflictPolicy = "resume"
	ConflictOverwrite ConflictPolicy = "overwrite"
	ConflictSkip      ConflictPolicy = "skip"
	ConflictRename    ConflictPolicy = "rename"
)

type VerifyMode string

const (
	VerifyFullSHA256   VerifyMode = "full_sha256"
	VerifySampleSHA256 VerifyMode = "sample_sha256"
	VerifyRemoteSHA256 VerifyMode = "remote_sha256"
	VerifyRsync        VerifyMode = "rsync_checksum"
	VerifyServerCopy   VerifyMode = "server_copy"
)

type RouteMode string

const (
	RouteLocal        RouteMode = "local"
	RouteSFTP         RouteMode = "sftp"
	RouteSameHost     RouteMode = "same_host"
	RouteSameHostCopy RouteMode = "same_host_copy"
	RouteS2SPush      RouteMode = "s2s_push"
	RouteS2SPull      RouteMode = "s2s_pull"
	RouteRelay        RouteMode = "relay"
)

type ItemState string

const (
	StatePending                ItemState = "pending"
	StateTransferring           ItemState = "transferring"
	StateVerifying              ItemState = "verifying"
	StateCommitting             ItemState = "committing"
	StateTargetCommitted        ItemState = "target_committed"
	StateQuarantiningSource     ItemState = "quarantining_source"
	StateDeletingSource         ItemState = "deleting_source"
	StateDone                   ItemState = "done"
	StateCompletedSourceRetain  ItemState = "completed_source_retained"
	StateCompletedSourceChanged ItemState = "completed_source_changed"
	StatePaused                 ItemState = "paused"
	StateFailed                 ItemState = "failed"
	StateCanceled               ItemState = "canceled"
)

func (s ItemState) IsTerminal() bool {
	switch s {
	case StateDone, StateCompletedSourceRetain, StateCompletedSourceChanged, StateCanceled:
		return true
	default:
		return false
	}
}

type TransferTask struct {
	ID               string         `json:"id"`
	Kind             TaskKind       `json:"kind"`
	SrcEndpoint      string         `json:"srcEndpoint"`
	DstEndpoint      string         `json:"dstEndpoint"`
	SrcPath          string         `json:"srcPath"`
	DstPath          string         `json:"dstPath"`
	IsDir            bool           `json:"isDir"`
	SnapshotDownload bool           `json:"snapshotDownload,omitempty"`
	ConflictPolicy   ConflictPolicy `json:"conflictPolicy"`
	RouteMode        RouteMode      `json:"routeMode"`
	State            ItemState      `json:"state"`
	TotalBytes       int64          `json:"totalBytes"`
	TransferredBytes int64          `json:"transferredBytes"`
	ErrorMsg         string         `json:"errorMsg"`
	Running          bool           `json:"running"`
	CreatedAt        int64          `json:"createdAt"`
	UpdatedAt        int64          `json:"updatedAt"`
}

type TransferItem struct {
	ID               string         `json:"id"`
	TaskID           string         `json:"taskId"`
	RelPath          string         `json:"relPath"`
	SrcPath          string         `json:"srcPath"`
	DstPath          string         `json:"dstPath"`
	IsDir            bool           `json:"isDir"`
	Skipped          bool           `json:"skipped"`
	StagePath        string         `json:"stagePath"`
	BackupPath       string         `json:"backupPath"`
	QuarantinePath   string         `json:"quarantinePath"`
	State            ItemState      `json:"state"`
	VerifyMode       VerifyMode     `json:"verifyMode"`
	SourceSize       int64          `json:"sourceSize"`
	SourceMtime      int64          `json:"sourceMtime"`
	SourceSampleHash string         `json:"sourceSampleHash"`
	ExpectedDigest   string         `json:"expectedDigest"`
	CommittedOffset  int64          `json:"committedOffset"`
	ConflictPolicy   ConflictPolicy `json:"conflictPolicy"`
	RouteMode        RouteMode      `json:"routeMode"`
	ErrorMsg         string         `json:"errorMsg"`
	UpdatedAt        int64          `json:"updatedAt"`
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func insertTask(ex execer, task TransferTask) error {
	now := time.Now().Unix()
	if task.CreatedAt == 0 {
		task.CreatedAt = now
	}
	task.UpdatedAt = now
	_, err := ex.Exec(`
		INSERT INTO transfer_tasks (
			id, kind, src_endpoint, dst_endpoint, src_path, dst_path, is_dir, snapshot_download,
			conflict_policy, route_mode, state, total_bytes, transferred_bytes,
			error_msg, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		task.ID, string(task.Kind), task.SrcEndpoint, task.DstEndpoint,
		task.SrcPath, task.DstPath, boolToInt(task.IsDir), boolToInt(task.SnapshotDownload),
		string(task.ConflictPolicy), string(task.RouteMode), string(task.State),
		task.TotalBytes, task.TransferredBytes, task.ErrorMsg,
		task.CreatedAt, task.UpdatedAt,
	)
	return err
}

func (d *DB) CreateTask(task TransferTask) error {
	return insertTask(d.sql, task)
}

// CreateTaskWithItems persists the task and all its items atomically so a crash
// or insert failure never leaves a half-created task behind.
func (d *DB) CreateTaskWithItems(task TransferTask, items []TransferItem) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := insertTask(tx, task); err != nil {
		return err
	}
	for _, it := range items {
		if err := upsertItem(tx, it); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) UpdateTask(task TransferTask) error {
	task.UpdatedAt = time.Now().Unix()
	_, err := d.sql.Exec(`
		UPDATE transfer_tasks SET
			route_mode = ?, state = ?, total_bytes = ?, transferred_bytes = ?,
			error_msg = ?, updated_at = ?, dst_path = CASE WHEN snapshot_download != 0 THEN ? ELSE dst_path END
		WHERE id = ?`,
		string(task.RouteMode), string(task.State), task.TotalBytes,
		task.TransferredBytes, task.ErrorMsg, task.UpdatedAt, task.DstPath, task.ID,
	)
	return err
}

// ReconcileTaskToPaused atomically transitions a stale active task to paused only
// if its state and updated_at still match the snapshot observed before checking
// live peer windows. This prevents clobbering a concurrent completion or update.
func (d *DB) ReconcileTaskToPaused(id string, expectedState ItemState, expectedUpdatedAt int64, errorMsg string) (bool, error) {
	now := time.Now().Unix()
	res, err := d.sql.Exec(`
		UPDATE transfer_tasks
		SET state = ?, error_msg = ?, updated_at = ?
		WHERE id = ? AND state = ? AND updated_at = ?`,
		string(StatePaused), errorMsg, now, id, string(expectedState), expectedUpdatedAt,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (d *DB) GetTask(id string) (TransferTask, error) {
	var t TransferTask
	var kind, cp, rm, st string
	var isDir, snapshotDownload int
	err := d.sql.QueryRow(`
		SELECT id, kind, src_endpoint, dst_endpoint, src_path, dst_path, is_dir, snapshot_download,
		       conflict_policy, route_mode, state, total_bytes, transferred_bytes,
		       error_msg, created_at, updated_at
		FROM transfer_tasks WHERE id = ?`, id).Scan(
		&t.ID, &kind, &t.SrcEndpoint, &t.DstEndpoint, &t.SrcPath, &t.DstPath,
		&isDir, &snapshotDownload, &cp, &rm, &st, &t.TotalBytes, &t.TransferredBytes,
		&t.ErrorMsg, &t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		return TransferTask{}, err
	}
	t.Kind = TaskKind(kind)
	t.IsDir = isDir != 0
	t.SnapshotDownload = snapshotDownload != 0
	t.ConflictPolicy = ConflictPolicy(cp)
	t.RouteMode = RouteMode(rm)
	t.State = ItemState(st)
	return t, nil
}

func (d *DB) ListTasks() ([]TransferTask, error) {
	rows, err := d.sql.Query(`
		SELECT id, kind, src_endpoint, dst_endpoint, src_path, dst_path, is_dir, snapshot_download,
		       conflict_policy, route_mode, state, total_bytes, transferred_bytes,
		       error_msg, created_at, updated_at
		FROM transfer_tasks
		ORDER BY created_at DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tasks := make([]TransferTask, 0)
	for rows.Next() {
		var t TransferTask
		var kind, cp, rm, st string
		var isDir, snapshotDownload int
		if err := rows.Scan(
			&t.ID, &kind, &t.SrcEndpoint, &t.DstEndpoint, &t.SrcPath, &t.DstPath,
			&isDir, &snapshotDownload, &cp, &rm, &st, &t.TotalBytes, &t.TransferredBytes,
			&t.ErrorMsg, &t.CreatedAt, &t.UpdatedAt,
		); err != nil {
			return nil, err
		}
		t.Kind = TaskKind(kind)
		t.IsDir = isDir != 0
		t.SnapshotDownload = snapshotDownload != 0
		t.ConflictPolicy = ConflictPolicy(cp)
		t.RouteMode = RouteMode(rm)
		t.State = ItemState(st)
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// LastDirectTransferInitiator returns the SSH initiator of the most recent
// verified direct file between two endpoints, regardless of file direction.
func (d *DB) LastDirectTransferInitiator(ctx context.Context, a, b string) (string, error) {
	var initiator string
	err := d.sql.QueryRowContext(ctx, `
		SELECT CASE i.route_mode WHEN ? THEN t.src_endpoint ELSE t.dst_endpoint END
		FROM transfer_tasks t
		JOIN transfer_items i ON i.task_id = t.id
		WHERE ((t.src_endpoint = ? AND t.dst_endpoint = ?) OR (t.src_endpoint = ? AND t.dst_endpoint = ?))
		  AND i.is_dir = 0 AND i.skipped = 0 AND i.verify_mode IN (?, ?)
		  AND i.route_mode IN (?, ?) AND i.state IN (?, ?, ?)
		ORDER BY i.updated_at DESC, t.rowid DESC, i.rowid DESC
		LIMIT 1`,
		RouteS2SPush, a, b, b, a, VerifyRemoteSHA256, VerifyRsync, RouteS2SPush, RouteS2SPull,
		StateDone, StateCompletedSourceRetain, StateCompletedSourceChanged,
	).Scan(&initiator)
	return initiator, err
}

func upsertItem(ex execer, item TransferItem) error {
	item.UpdatedAt = time.Now().Unix()
	_, err := ex.Exec(`
		INSERT INTO transfer_items (
			id, task_id, rel_path, src_path, dst_path, is_dir, skipped, stage_path, backup_path,
			quarantine_path, state, verify_mode, source_size, source_mtime,
			source_sample_hash, expected_digest, committed_offset, conflict_policy,
			route_mode, error_msg, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			dst_path = excluded.dst_path,
			is_dir = excluded.is_dir,
			skipped = excluded.skipped,
			stage_path = excluded.stage_path,
			backup_path = excluded.backup_path,
			quarantine_path = excluded.quarantine_path,
			state = excluded.state,
			verify_mode = excluded.verify_mode,
			source_size = excluded.source_size,
			source_mtime = excluded.source_mtime,
			source_sample_hash = excluded.source_sample_hash,
			expected_digest = excluded.expected_digest,
			committed_offset = excluded.committed_offset,
			conflict_policy = excluded.conflict_policy,
			route_mode = excluded.route_mode,
			error_msg = excluded.error_msg,
			updated_at = excluded.updated_at`,
		item.ID, item.TaskID, item.RelPath, item.SrcPath, item.DstPath, boolToInt(item.IsDir),
		boolToInt(item.Skipped),
		item.StagePath, item.BackupPath, item.QuarantinePath, string(item.State),
		string(item.VerifyMode), item.SourceSize, item.SourceMtime,
		item.SourceSampleHash, item.ExpectedDigest, item.CommittedOffset,
		string(item.ConflictPolicy), string(item.RouteMode), item.ErrorMsg,
		item.UpdatedAt,
	)
	return err
}

func (d *DB) UpsertItem(item TransferItem) error {
	return upsertItem(d.sql, item)
}

// UpsertItemsBatch persists multiple transfer items in a single SQLite transaction.
func (d *DB) UpsertItemsBatch(items []TransferItem) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, it := range items {
		if err := upsertItem(tx, it); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpsertItemsAndTask persists a batch of transfer items together with the parent
// task's progress in a single SQLite transaction.
func (d *DB) UpsertItemsAndTask(task TransferTask, items []TransferItem) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, it := range items {
		if err := upsertItem(tx, it); err != nil {
			return err
		}
	}
	task.UpdatedAt = time.Now().Unix()
	if _, err := tx.Exec(`
		UPDATE transfer_tasks SET
			route_mode = ?, state = ?, total_bytes = ?, transferred_bytes = ?,
			error_msg = ?, updated_at = ?, dst_path = CASE WHEN snapshot_download != 0 THEN ? ELSE dst_path END
		WHERE id = ?`,
		string(task.RouteMode), string(task.State), task.TotalBytes,
		task.TransferredBytes, task.ErrorMsg, task.UpdatedAt, task.DstPath, task.ID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) ListItemsByTask(taskID string) ([]TransferItem, error) {
	rows, err := d.sql.Query(`
		SELECT id, task_id, rel_path, src_path, dst_path, is_dir, skipped, stage_path, backup_path,
		       quarantine_path, state, verify_mode, source_size, source_mtime,
		       source_sample_hash, expected_digest, committed_offset, conflict_policy,
		       route_mode, error_msg, updated_at
		FROM transfer_items WHERE task_id = ? ORDER BY rowid ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]TransferItem, 0)
	for rows.Next() {
		var it TransferItem
		var isDir, skipped int
		var st, vm, cp, rm string
		if err := rows.Scan(
			&it.ID, &it.TaskID, &it.RelPath, &it.SrcPath, &it.DstPath, &isDir, &skipped,
			&it.StagePath, &it.BackupPath, &it.QuarantinePath, &st, &vm,
			&it.SourceSize, &it.SourceMtime, &it.SourceSampleHash,
			&it.ExpectedDigest, &it.CommittedOffset, &cp, &rm,
			&it.ErrorMsg, &it.UpdatedAt,
		); err != nil {
			return nil, err
		}
		it.IsDir = isDir != 0
		it.Skipped = skipped != 0
		it.State = ItemState(st)
		it.VerifyMode = VerifyMode(vm)
		it.ConflictPolicy = ConflictPolicy(cp)
		it.RouteMode = RouteMode(rm)
		items = append(items, it)
	}
	return items, rows.Err()
}

func (d *DB) DeleteTask(id string) error {
	_, err := d.sql.Exec(`DELETE FROM transfer_tasks WHERE id = ?`, id)
	return err
}

func (d *DB) ClearFinishedTasks() error {
	_, err := d.sql.Exec(`DELETE FROM transfer_tasks WHERE state IN ('done', 'canceled', 'completed_source_retained', 'completed_source_changed')`)
	return err
}
