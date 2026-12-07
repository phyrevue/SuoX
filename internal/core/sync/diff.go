package syncdiff

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"tuu-sftp/internal/core/store"
	"tuu-sftp/internal/core/transfer"
	"tuu-sftp/internal/core/vfs"
)

type DiffStatus string

const (
	DiffSame       DiffStatus = "same"
	DiffLeftOnly   DiffStatus = "left_only"
	DiffRightOnly  DiffStatus = "right_only"
	DiffLeftNewer  DiffStatus = "left_newer"
	DiffRightNewer DiffStatus = "right_newer"
	DiffDifferent  DiffStatus = "different" // Different files with no clear newer version, or a type conflict
)

type SyncDirection string

const (
	SyncLeftToRight   SyncDirection = "left_to_right"
	SyncRightToLeft   SyncDirection = "right_to_left"
	SyncBidirectional SyncDirection = "bidirectional"
)

type DiffEntry struct {
	RelPath         string     `json:"relPath"`
	IsDir           bool       `json:"isDir"`
	TypeConflict    bool       `json:"typeConflict"`
	Status          DiffStatus `json:"status"`
	LeftPath        string     `json:"leftPath,omitempty"`
	RightPath       string     `json:"rightPath,omitempty"`
	LeftSize        int64      `json:"leftSize"`
	RightSize       int64      `json:"rightSize"`
	LeftModTime     int64      `json:"leftModTime"`
	RightModTime    int64      `json:"rightModTime"`
	SuggestedAction string     `json:"suggestedAction"` // "copy_l2r", "copy_r2l", "none"
}

type CompareRequest struct {
	LeftEndpoint  string `json:"leftEndpoint"`
	LeftDir       string `json:"leftDir"`
	RightEndpoint string `json:"rightEndpoint"`
	RightDir      string `json:"rightDir"`
	Recursive     bool   `json:"recursive"`
	IncludeHidden bool   `json:"includeHidden"`
	CompareHash   bool   `json:"compareHash"`
}

type CompareSummary struct {
	Total      int         `json:"total"`
	Same       int         `json:"same"`
	LeftOnly   int         `json:"leftOnly"`
	RightOnly  int         `json:"rightOnly"`
	LeftNewer  int         `json:"leftNewer"`
	RightNewer int         `json:"rightNewer"`
	Different  int         `json:"different"`
	Entries    []DiffEntry `json:"entries"`
}

// isInternalTempName skips TUU-SFTP internal staging/backup/quarantine artifacts during directory diff.
func isInternalTempName(name string) bool {
	return strings.Contains(name, ".tuu-part.") ||
		strings.Contains(name, ".tuu-bak.") ||
		strings.Contains(name, ".tuu-del.") ||
		strings.Contains(name, ".tuu-edit.") ||
		strings.HasPrefix(name, ".tuu-stage.") ||
		strings.HasPrefix(name, ".tuu-partial.")
}

func CompareDirs(ctx context.Context, resolve transfer.FSResolver, req CompareRequest) (CompareSummary, error) {
	leftEp, err := resolve(req.LeftEndpoint)
	if err != nil {
		return CompareSummary{}, err
	}
	rightEp, err := resolve(req.RightEndpoint)
	if err != nil {
		return CompareSummary{}, err
	}

	leftMap := make(map[string]vfs.Entry)
	rightMap := make(map[string]vfs.Entry)

	if err := collectEntries(ctx, leftEp.FS, leftEp.FS.CleanPath(req.LeftDir), "", req.Recursive, req.IncludeHidden, leftMap); err != nil {
		return CompareSummary{}, err
	}
	if err := collectEntries(ctx, rightEp.FS, rightEp.FS.CleanPath(req.RightDir), "", req.Recursive, req.IncludeHidden, rightMap); err != nil {
		return CompareSummary{}, err
	}

	keySet := make(map[string]struct{}, len(leftMap)+len(rightMap))
	for k := range leftMap {
		keySet[k] = struct{}{}
	}
	for k := range rightMap {
		keySet[k] = struct{}{}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	summary := CompareSummary{Entries: make([]DiffEntry, 0, len(keys))}
	for _, rel := range keys {
		le, hasL := leftMap[rel]
		re, hasR := rightMap[rel]

		var item DiffEntry
		item.RelPath = rel
		if hasL {
			item.LeftPath = le.Path
			item.LeftSize = le.Size
			item.LeftModTime = le.ModTimeUnix
			item.IsDir = le.IsDir
		}
		if hasR {
			item.RightPath = re.Path
			item.RightSize = re.Size
			item.RightModTime = re.ModTimeUnix
			if !hasL {
				item.IsDir = re.IsDir
			}
		}

		switch {
		case hasL && !hasR:
			item.Status = DiffLeftOnly
			item.SuggestedAction = "copy_l2r"
			summary.LeftOnly++
		case !hasL && hasR:
			item.Status = DiffRightOnly
			item.SuggestedAction = "copy_r2l"
			summary.RightOnly++
		case le.IsDir && re.IsDir:
			item.Status = DiffSame
			item.SuggestedAction = "none"
			summary.Same++
		case le.IsDir != re.IsDir:
			// A file standing against a directory is not a directory: keep the side
			// we know about for display and flag the conflict so nothing syncs it.
			item.TypeConflict = true
			item.Status = DiffDifferent
			item.SuggestedAction = "none"
			summary.Different++
		default:
			timeDiff := le.ModTimeUnix - re.ModTimeUnix
			identical := le.Size == re.Size && timeDiff >= -2 && timeDiff <= 2
			if req.CompareHash && le.Size == re.Size {
				leftHash, err := leftEp.FS.FullHash(ctx, le.Path)
				if err != nil {
					return CompareSummary{}, fmt.Errorf("hash left file %q: %w", rel, err)
				}
				rightHash, err := rightEp.FS.FullHash(ctx, re.Path)
				if err != nil {
					return CompareSummary{}, fmt.Errorf("hash right file %q: %w", rel, err)
				}
				identical = leftHash == rightHash
			}
			if identical {
				item.Status = DiffSame
				item.SuggestedAction = "none"
				summary.Same++
			} else if timeDiff > 2 {
				item.Status = DiffLeftNewer
				item.SuggestedAction = "copy_l2r"
				summary.LeftNewer++
			} else if timeDiff < -2 {
				item.Status = DiffRightNewer
				item.SuggestedAction = "copy_r2l"
				summary.RightNewer++
			} else {
				item.Status = DiffDifferent
				item.SuggestedAction = "copy_l2r"
				summary.Different++
			}
		}
		summary.Entries = append(summary.Entries, item)
	}
	summary.Total = len(summary.Entries)
	return summary, nil
}

func collectEntries(
	ctx context.Context,
	fs vfs.FileSystem,
	dir, relPrefix string,
	recursive, includeHidden bool,
	out map[string]vfs.Entry,
) error {
	entries, err := fs.List(ctx, dir)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		if isInternalTempName(ent.Name) {
			continue
		}
		if !includeHidden && strings.HasPrefix(ent.Name, ".") {
			continue
		}
		if ent.IsSymlink {
			continue
		}
		rel := ent.Name
		if relPrefix != "" {
			rel = relPrefix + "/" + ent.Name
		}
		out[rel] = ent
		if ent.IsDir && recursive {
			if err := collectEntries(ctx, fs, ent.Path, rel, true, includeHidden, out); err != nil {
				return err
			}
		}
	}
	return nil
}

// BuildSyncPlan converts diff entries and a chosen SyncDirection into concrete Queue EnqueueRequests.
func BuildSyncPlan(
	leftEndpoint, leftDir, rightEndpoint, rightDir string,
	direction SyncDirection,
	entries []DiffEntry,
) []transfer.EnqueueRequest {
	var plan []transfer.EnqueueRequest

	parentOf := func(root, rel string) string {
		idx := strings.LastIndex(rel, "/")
		if idx < 0 {
			return root
		}
		return strings.TrimRight(root, "/") + "/" + rel[:idx]
	}

	for _, e := range entries {
		if e.Status == DiffSame || e.IsDir || e.TypeConflict {
			continue
		}
		switch direction {
		case SyncLeftToRight:
			if e.Status == DiffLeftOnly || e.Status == DiffLeftNewer || e.Status == DiffDifferent {
				plan = append(plan, transfer.EnqueueRequest{
					Kind:           store.TaskCopy,
					SrcEndpoint:    leftEndpoint,
					DstEndpoint:    rightEndpoint,
					SrcPath:        e.LeftPath,
					DstDir:         parentOf(rightDir, e.RelPath),
					ConflictPolicy: store.ConflictOverwrite,
				})
			}
		case SyncRightToLeft:
			if e.Status == DiffRightOnly || e.Status == DiffRightNewer || e.Status == DiffDifferent {
				plan = append(plan, transfer.EnqueueRequest{
					Kind:           store.TaskCopy,
					SrcEndpoint:    rightEndpoint,
					DstEndpoint:    leftEndpoint,
					SrcPath:        e.RightPath,
					DstDir:         parentOf(leftDir, e.RelPath),
					ConflictPolicy: store.ConflictOverwrite,
				})
			}
		case SyncBidirectional:
			if e.Status == DiffLeftOnly || e.Status == DiffLeftNewer {
				plan = append(plan, transfer.EnqueueRequest{
					Kind:           store.TaskCopy,
					SrcEndpoint:    leftEndpoint,
					DstEndpoint:    rightEndpoint,
					SrcPath:        e.LeftPath,
					DstDir:         parentOf(rightDir, e.RelPath),
					ConflictPolicy: store.ConflictOverwrite,
				})
			} else if e.Status == DiffRightOnly || e.Status == DiffRightNewer {
				plan = append(plan, transfer.EnqueueRequest{
					Kind:           store.TaskCopy,
					SrcEndpoint:    rightEndpoint,
					DstEndpoint:    leftEndpoint,
					SrcPath:        e.RightPath,
					DstDir:         parentOf(leftDir, e.RelPath),
					ConflictPolicy: store.ConflictOverwrite,
				})
			}
		}
	}
	return plan
}
