package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func testTask(id string) TransferTask {
	return TransferTask{
		ID:             id,
		Kind:           TaskCopy,
		SrcEndpoint:    "local",
		DstEndpoint:    "sftp:site-1",
		SrcPath:        "/src",
		DstPath:        "/dst",
		State:          StatePending,
		ConflictPolicy: ConflictResume,
		RouteMode:      RouteSFTP,
	}
}

func TestCreateTaskWithItemsPersistsBoth(t *testing.T) {
	db := openTestDB(t)
	task := testTask("task-ok")
	items := []TransferItem{
		{ID: "item-1", TaskID: task.ID, RelPath: "a.txt", SrcPath: "/src/a.txt", DstPath: "/dst/a.txt", State: StatePending},
		{ID: "item-2", TaskID: task.ID, RelPath: "b.txt", SrcPath: "/src/b.txt", DstPath: "/dst/b.txt", State: StatePending},
	}
	if err := db.CreateTaskWithItems(task, items); err != nil {
		t.Fatalf("CreateTaskWithItems: %v", err)
	}
	if _, err := db.GetTask(task.ID); err != nil {
		t.Fatalf("task not persisted: %v", err)
	}
	got, err := db.ListItemsByTask(task.ID)
	if err != nil {
		t.Fatalf("ListItemsByTask: %v", err)
	}
	if len(got) != len(items) {
		t.Fatalf("expected %d items, got %d", len(items), len(got))
	}
}

func TestCreateTaskWithItemsRollsBackOnItemFailure(t *testing.T) {
	db := openTestDB(t)
	task := testTask("task-bad")
	items := []TransferItem{
		{ID: "item-good", TaskID: task.ID, SrcPath: "/src/a", DstPath: "/dst/a", State: StatePending},
		// Foreign key violation: the referenced task does not exist.
		{ID: "item-orphan", TaskID: "missing-task", SrcPath: "/src/b", DstPath: "/dst/b", State: StatePending},
	}
	if err := db.CreateTaskWithItems(task, items); err == nil {
		t.Fatal("expected error from orphan item insert")
	}
	if _, err := db.GetTask(task.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("task row survived failed batch: err=%v", err)
	}
	got, err := db.ListItemsByTask(task.ID)
	if err != nil {
		t.Fatalf("ListItemsByTask: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected no items after rollback, got %d", len(got))
	}
}
