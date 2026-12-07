package syncdiff

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tuu-sftp/internal/core/transfer"
	"tuu-sftp/internal/core/vfs"
)

func TestCompareDirsAndBuildSyncPlan(t *testing.T) {
	tmp := t.TempDir()
	leftDir := filepath.Join(tmp, "left")
	rightDir := filepath.Join(tmp, "right")
	if err := os.MkdirAll(filepath.Join(leftDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rightDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	oldTime := now.Add(-10 * time.Minute)
	newTime := now.Add(-1 * time.Minute)

	writeWithTime := func(p, content string, mt time.Time) {
		t.Helper()
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	// Same file
	writeWithTime(filepath.Join(leftDir, "same.txt"), "hello", oldTime)
	writeWithTime(filepath.Join(rightDir, "same.txt"), "hello", oldTime)

	// Left only
	writeWithTime(filepath.Join(leftDir, "sub", "only_left.txt"), "L", newTime)

	// Right only
	writeWithTime(filepath.Join(rightDir, "only_right.txt"), "R", newTime)

	// Left newer
	writeWithTime(filepath.Join(leftDir, "newer_l.txt"), "updated-left", newTime)
	writeWithTime(filepath.Join(rightDir, "newer_l.txt"), "old-right", oldTime)

	// Right newer
	writeWithTime(filepath.Join(leftDir, "newer_r.txt"), "old-left", oldTime)
	writeWithTime(filepath.Join(rightDir, "newer_r.txt"), "updated-right", newTime)

	// Internal temp files must be ignored completely!
	writeWithTime(filepath.Join(leftDir, "foo.tuu-part.1234"), "temp", newTime)
	if err := os.MkdirAll(filepath.Join(rightDir, ".tuu-stage.5678"), 0o755); err != nil {
		t.Fatal(err)
	}

	localFS := vfs.NewLocalFS()
	resolver := func(id string) (transfer.EndpointInfo, error) {
		return transfer.EndpointInfo{FS: localFS}, nil
	}

	summary, err := CompareDirs(context.Background(), resolver, CompareRequest{
		LeftEndpoint:  "local",
		LeftDir:       leftDir,
		RightEndpoint: "local",
		RightDir:      rightDir,
		Recursive:     true,
		IncludeHidden: true,
	})
	if err != nil {
		t.Fatalf("compare dirs: %v", err)
	}

	if summary.LeftOnly != 1 || summary.RightOnly != 1 || summary.LeftNewer != 1 || summary.RightNewer != 1 {
		t.Fatalf("unexpected diff summary counts: %+v", summary)
	}
	for _, e := range summary.Entries {
		if isInternalTempName(filepath.Base(e.RelPath)) {
			t.Fatalf("internal temp artifact leaked into diff: %s", e.RelPath)
		}
	}

	planL2R := BuildSyncPlan("local", leftDir, "local", rightDir, SyncLeftToRight, summary.Entries)
	if len(planL2R) != 2 { // only_left + newer_l
		t.Fatalf("expected 2 L->R sync tasks, got %d", len(planL2R))
	}

	planR2L := BuildSyncPlan("local", leftDir, "local", rightDir, SyncRightToLeft, summary.Entries)
	if len(planR2L) != 2 { // only_right + newer_r
		t.Fatalf("expected 2 R->L sync tasks, got %d", len(planR2L))
	}

	planBi := BuildSyncPlan("local", leftDir, "local", rightDir, SyncBidirectional, summary.Entries)
	if len(planBi) != 4 { // all 4 directional updates
		t.Fatalf("expected 4 bidirectional sync tasks, got %d", len(planBi))
	}
}

func TestCompareHashDistinguishesEqualMetadataAndRecognizesEqualContent(t *testing.T) {
	left, right := t.TempDir(), t.TempDir()
	stamp := time.Now().Truncate(time.Second)
	write := func(dir, name, content string, mtime time.Time) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	write(left, "equal-metadata.txt", "one", stamp)
	write(right, "equal-metadata.txt", "two", stamp)
	write(left, "equal-content.txt", "same bytes", stamp)
	write(right, "equal-content.txt", "same bytes", stamp.Add(time.Minute))
	local := vfs.NewLocalFS()
	resolve := func(string) (transfer.EndpointInfo, error) { return transfer.EndpointInfo{FS: local}, nil }
	request := CompareRequest{LeftDir: left, RightDir: right}
	quick, err := CompareDirs(context.Background(), resolve, request)
	if err != nil || quick.Entries[0].Status != DiffRightNewer || quick.Entries[1].Status != DiffSame {
		t.Fatalf("unexpected quick comparison: %+v, %v", quick, err)
	}
	request.CompareHash = true
	hashes, err := CompareDirs(context.Background(), resolve, request)
	if err != nil || hashes.Entries[0].Status != DiffSame || hashes.Entries[1].Status != DiffDifferent {
		t.Fatalf("unexpected content comparison: %+v, %v", hashes, err)
	}
	plan := BuildSyncPlan("local", left, "local", right, SyncLeftToRight, hashes.Entries[1:])
	if len(plan) != 1 || filepath.Base(plan[0].SrcPath) != "equal-metadata.txt" {
		t.Fatalf("unexpected plan for selected difference: %+v", plan)
	}
}

func TestTypeConflictIsFlaggedAndNeverPlanned(t *testing.T) {
	tmp := t.TempDir()
	leftDir := filepath.Join(tmp, "left")
	rightDir := filepath.Join(tmp, "right")
	if err := os.MkdirAll(leftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rightDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Left has a regular file where right has a directory, and vice versa.
	if err := os.WriteFile(filepath.Join(leftDir, "clash"), []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rightDir, "clash"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(leftDir, "clash2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rightDir, "clash2"), []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}

	localFS := vfs.NewLocalFS()
	resolver := func(id string) (transfer.EndpointInfo, error) {
		return transfer.EndpointInfo{FS: localFS}, nil
	}
	summary, err := CompareDirs(context.Background(), resolver, CompareRequest{
		LeftEndpoint: "local", LeftDir: leftDir,
		RightEndpoint: "local", RightDir: rightDir,
		Recursive: true, IncludeHidden: true,
	})
	if err != nil {
		t.Fatalf("compare: %v", err)
	}
	if summary.Different != 2 {
		t.Fatalf("expected 2 type conflicts, got %+v", summary)
	}
	for _, e := range summary.Entries {
		if !e.TypeConflict {
			t.Fatalf("entry %s not flagged as type conflict", e.RelPath)
		}
		if e.RelPath == "clash" && e.IsDir {
			t.Fatalf("file-vs-dir conflict reported as directory: %+v", e)
		}
		if e.RelPath == "clash2" && !e.IsDir {
			t.Fatalf("dir-vs-file conflict lost the known directory side: %+v", e)
		}
	}
	for _, dir := range []SyncDirection{SyncLeftToRight, SyncRightToLeft, SyncBidirectional} {
		if plan := BuildSyncPlan("local", leftDir, "local", rightDir, dir, summary.Entries); len(plan) != 0 {
			t.Fatalf("direction %s planned %d tasks for type conflicts", dir, len(plan))
		}
	}
}
