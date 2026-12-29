package mcp

import (
	"fmt"

	"suox/internal/core/agent"
)

// ToolAnnotations follows the MCP tool annotations specification.
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

// ToolDefinition describes one MCP tool exposed by `suox mcp`.
type ToolDefinition struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema map[string]any   `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

func schemaObject(props map[string]any, required ...string) map[string]any {
	obj := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		obj["required"] = required
	}
	return obj
}

func propString(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func propEnum(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": values}
}

func propInt(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func propBool(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func propStringArray(desc string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": desc,
		"items":       map[string]any{"type": "string"},
	}
}

// ToolCatalog returns the complete v0.2.0 MCP tool catalog supported by SuoX.
// Intentionally excludes shell execution (ssh_exec) and automatic SSH host-key trusting.
func ToolCatalog() []ToolDefinition {
	readAnn := &ToolAnnotations{ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: false}
	uiAnn := &ToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: false}
	writeAnn := &ToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: false, OpenWorldHint: false}
	destructiveAnn := &ToolAnnotations{ReadOnlyHint: false, DestructiveHint: true, IdempotentHint: false, OpenWorldHint: false}

	return []ToolDefinition{
		// --- Workspace & Window Tools ---
		{
			Name:        "list_windows",
			Description: "List active SuoX GUI windows registered with the local Control Owner, ordered by focus.",
			InputSchema: schemaObject(map[string]any{}),
			Annotations: readAnn,
		},
		{
			Name:        "get_workspace_state",
			Description: "Return the current workspace snapshot (active pane, left/right tabs, paths, selections, open LiveView, and revision number) of the target GUI window.",
			InputSchema: schemaObject(map[string]any{
				"window_id": propString("Optional target window ID; defaults to the most recently focused window."),
			}),
			Annotations: readAnn,
		},
		{
			Name:        "navigate_pane",
			Description: "Navigate a SuoX pane tab to a target directory path.",
			InputSchema: schemaObject(map[string]any{
				"window_id":     propString("Optional target window ID."),
				"base_revision": propInt("Optional workspace snapshot revision for optimistic concurrency check."),
				"side":          propEnum("Target pane side.", "left", "right"),
				"tab_id":        propString("Optional specific tab ID; defaults to active tab on the side."),
				"endpoint_id":   propString("Optional endpoint ID ('local' or 'sftp:<siteId>')."),
				"path":          propString("Absolute directory path to navigate to."),
			}, "side", "path"),
			Annotations: uiAnn,
		},
		{
			Name:        "open_tab",
			Description: "Open a new tab in the left or right pane on a local or SFTP endpoint.",
			InputSchema: schemaObject(map[string]any{
				"window_id":     propString("Optional target window ID."),
				"base_revision": propInt("Optional workspace revision for optimistic concurrency check."),
				"side":          propEnum("Target pane side.", "left", "right"),
				"endpoint_id":   propString("Endpoint ID ('local' or 'sftp:<siteId>')."),
				"site_id":       propString("Alternative to endpoint_id for remote sites."),
				"path":          propString("Initial directory path for the new tab."),
			}, "side"),
			Annotations: uiAnn,
		},
		{
			Name:        "close_tab",
			Description: "Close a specific tab in a SuoX pane.",
			InputSchema: schemaObject(map[string]any{
				"window_id":     propString("Optional target window ID."),
				"base_revision": propInt("Optional workspace revision."),
				"side":          propEnum("Pane side containing the tab.", "left", "right"),
				"tab_id":        propString("Tab ID to close."),
			}, "side", "tab_id"),
			Annotations: uiAnn,
		},
		{
			Name:        "select_paths",
			Description: "Set the selected file paths in a SuoX pane.",
			InputSchema: schemaObject(map[string]any{
				"window_id":     propString("Optional target window ID."),
				"base_revision": propInt("Optional workspace revision."),
				"side":          propEnum("Target pane side.", "left", "right"),
				"paths":         propStringArray("Absolute paths to select in the pane."),
			}, "side", "paths"),
			Annotations: uiAnn,
		},
		{
			Name:        "open_live_view",
			Description: "Open a file (e.g., Markdown report or training log) in SuoX's LiveView floating window.",
			InputSchema: schemaObject(map[string]any{
				"window_id":     propString("Optional target window ID."),
				"base_revision": propInt("Optional workspace revision."),
				"endpoint_id":   propString("Endpoint ID ('local' or 'sftp:<siteId>')."),
				"path":          propString("Absolute path to the file to view."),
			}, "endpoint_id", "path"),
			Annotations: uiAnn,
		},
		{
			Name:        "close_live_view",
			Description: "Close the currently open LiveView floating window in the target GUI window.",
			InputSchema: schemaObject(map[string]any{
				"window_id":     propString("Optional target window ID."),
				"base_revision": propInt("Optional workspace revision."),
			}),
			Annotations: uiAnn,
		},
		{
			Name:        "focus_pane",
			Description: "Switch keyboard focus to the left or right pane.",
			InputSchema: schemaObject(map[string]any{
				"window_id":     propString("Optional target window ID."),
				"base_revision": propInt("Optional workspace revision."),
				"side":          propEnum("Pane side to focus.", "left", "right"),
			}, "side"),
			Annotations: uiAnn,
		},

		// --- Site & Connection Tools ---
		{
			Name:        "list_sites",
			Description: "List configured SSH/SFTP sites that have explicitly opted in to Agent access (secrets redacted), along with connection state and whether local filesystem access is allowed.",
			InputSchema: schemaObject(map[string]any{}),
			Annotations: readAnn,
		},
		{
			Name:        "connect_site",
			Description: "Connect to an opt-in SSH/SFTP site. Never auto-trusts unknown or changed SSH host keys (returns host_key_untrusted so the user can verify in GUI).",
			InputSchema: schemaObject(map[string]any{
				"site_id": propString("Site ID from list_sites."),
			}, "site_id"),
			Annotations: &ToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: true},
		},
		{
			Name:        "disconnect_site",
			Description: "Disconnect an active SSH/SFTP site session.",
			InputSchema: schemaObject(map[string]any{
				"site_id": propString("Site ID to disconnect."),
			}, "site_id"),
			Annotations: uiAnn,
		},

		// --- Filesystem Inspection & Atomic Edit Tools ---
		{
			Name:        "list_dir",
			Description: "List directory entries on 'local' or 'sftp:<siteId>' with pagination, filtering, and path allowlist enforcement.",
			InputSchema: schemaObject(map[string]any{
				"endpoint_id":    propString("Endpoint ID ('local' or 'sftp:<siteId>'). Defaults to 'local'."),
				"path":           propString("Absolute directory path to list."),
				"cursor":         propString("Pagination cursor returned as nextCursor from a previous list_dir call."),
				"limit":          propInt("Maximum entries per page (default 200, max 500)."),
				"include_hidden": propBool("Whether to include dotfiles (default false)."),
				"filter":         propString("Optional case-insensitive substring filter on entry names."),
			}, "path"),
			Annotations: readAnn,
		},
		{
			Name:        "stat",
			Description: "Inspect file or directory metadata and compute a content revision token for small regular files.",
			InputSchema: schemaObject(map[string]any{
				"endpoint_id": propString("Endpoint ID ('local' or 'sftp:<siteId>'). Defaults to 'local'."),
				"path":        propString("Absolute path to inspect."),
			}, "path"),
			Annotations: readAnn,
		},
		{
			Name:        "read_file",
			Description: "Read a bounded UTF-8 text slice from a local or remote file in 'document' (offset-based) or 'tail' (end-of-file) mode. Returns a revision token when the full document is read.",
			InputSchema: schemaObject(map[string]any{
				"endpoint_id": propString("Endpoint ID ('local' or 'sftp:<siteId>'). Defaults to 'local'."),
				"path":        propString("Absolute path to the file."),
				"mode":        propEnum("Read mode: 'document' (default) or 'tail'.", "document", "tail"),
				"offset":      propInt("Byte offset to start reading from (default 0; for tail mode, 0 reads the trailing max_bytes)."),
				"max_bytes":   propInt("Maximum bytes to read (default 131072, hard cap 1048576)."),
			}, "path"),
			Annotations: readAnn,
		},
		{
			Name:        "write_file",
			Description: fmt.Sprintf("Atomically create or overwrite a file (up to %d MiB) using optimistic concurrency. Pass expected_revision='none' for create-only, or the revision from read_file/stat to safely overwrite without silent clobbering.", agent.MaxWriteFileBytes/(1024*1024)),
			InputSchema: schemaObject(map[string]any{
				"endpoint_id":       propString("Endpoint ID ('local' or 'sftp:<siteId>'). Defaults to 'local'."),
				"path":              propString("Absolute target file path."),
				"content":           propString("UTF-8 text content to write (ignored if content_base64 is provided)."),
				"content_base64":    propString("Optional base64-encoded bytes to write instead of content."),
				"expected_revision": propString("Required concurrency token: 'none' to create a new file only, or the revision string from read_file/stat to overwrite."),
			}, "path", "expected_revision"),
			Annotations: destructiveAnn,
		},
		{
			Name:        "mkdir",
			Description: "Create a directory (and missing parents) within allowed path prefixes.",
			InputSchema: schemaObject(map[string]any{
				"endpoint_id": propString("Endpoint ID ('local' or 'sftp:<siteId>'). Defaults to 'local'."),
				"path":        propString("Absolute directory path to create."),
			}, "path"),
			Annotations: writeAnn,
		},
		{
			Name:        "rename",
			Description: "Rename or move a file/directory within the same endpoint without overwriting an existing destination.",
			InputSchema: schemaObject(map[string]any{
				"endpoint_id": propString("Endpoint ID ('local' or 'sftp:<siteId>'). Defaults to 'local'."),
				"old_path":    propString("Existing absolute source path."),
				"new_path":    propString("New absolute destination path (must not already exist)."),
			}, "old_path", "new_path"),
			Annotations: writeAnn,
		},
		{
			Name:        "remove",
			Description: "Delete a file or directory on an allowed endpoint. High-risk operation requiring approval under full_approval tier.",
			InputSchema: schemaObject(map[string]any{
				"endpoint_id": propString("Endpoint ID ('local' or 'sftp:<siteId>'). Defaults to 'local'."),
				"path":        propString("Absolute path to delete (root '/' is always rejected)."),
				"recursive":   propBool("Whether to recursively remove non-empty directories (default false)."),
			}, "path"),
			Annotations: destructiveAnn,
		},

		// --- Transfer, Archive & Sync Tools ---
		{
			Name:        "predict_transfer_route",
			Description: "Predict which transfer route SuoX will use between two endpoints (local, sftp, same_host_copy, s2s_push, s2s_pull, or relay).",
			InputSchema: schemaObject(map[string]any{
				"src_endpoint": propString("Source endpoint ID ('local' or 'sftp:<siteId>')."),
				"dst_endpoint": propString("Destination endpoint ID ('local' or 'sftp:<siteId>')."),
			}, "src_endpoint", "dst_endpoint"),
			Annotations: readAnn,
		},
		{
			Name:        "transfer_files",
			Description: "Enqueue copy or move transfers between local and/or remote SFTP endpoints (including S2S direct transfers). Supports dry_run preview and bounded wait_seconds.",
			InputSchema: schemaObject(map[string]any{
				"kind":              propEnum("Transfer kind: 'copy' (default) or 'move'.", "copy", "move"),
				"src_endpoint":      propString("Source endpoint ID ('local' or 'sftp:<siteId>')."),
				"src_paths":         propStringArray("One or more absolute source file/directory paths."),
				"dst_endpoint":      propString("Destination endpoint ID ('local' or 'sftp:<siteId>')."),
				"dst_dir":           propString("Absolute destination directory path."),
				"conflict_policy":   propEnum("How to handle destination conflicts.", "resume", "overwrite", "skip", "rename"),
				"snapshot_download": propBool("Use snapshot download mode when pulling actively changing files."),
				"dry_run":           propBool("If true, preview route and parameters without enqueuing tasks."),
				"wait_seconds":      propInt("Optional bounded wait (up to 30s) when enqueuing a single path."),
			}, "src_paths", "dst_dir"),
			Annotations: destructiveAnn,
		},
		{
			Name:        "compress",
			Description: "Compress one or more entries in a directory into an archive (.zip, .tar.gz, etc.).",
			InputSchema: schemaObject(map[string]any{
				"endpoint_id":  propString("Endpoint ID ('local' or 'sftp:<siteId>')."),
				"dir_path":     propString("Absolute directory path containing the entries."),
				"names":        propStringArray("Entry names inside dir_path to include in the archive."),
				"archive_name": propString("Output archive filename."),
				"format":       propEnum("Archive format.", "tar.gz", "zip", "tar.xz", "tar.zst", "tar"),
			}, "dir_path", "names", "archive_name"),
			Annotations: writeAnn,
		},
		{
			Name:        "extract",
			Description: "Extract an archive file on a local or remote endpoint.",
			InputSchema: schemaObject(map[string]any{
				"endpoint_id":  propString("Endpoint ID ('local' or 'sftp:<siteId>')."),
				"archive_path": propString("Absolute path to the archive file."),
				"into_subdir":  propBool("If true, extract into a new subdirectory named after the archive."),
			}, "archive_path"),
			Annotations: writeAnn,
		},
		{
			Name:        "compare_directories",
			Description: "Compare two directories across local or remote endpoints and return a structured diff summary.",
			InputSchema: schemaObject(map[string]any{
				"left_endpoint":  propString("Left endpoint ID ('local' or 'sftp:<siteId>')."),
				"left_dir":       propString("Absolute left directory path."),
				"right_endpoint": propString("Right endpoint ID ('local' or 'sftp:<siteId>')."),
				"right_dir":      propString("Absolute right directory path."),
				"recursive":      propBool("Whether to compare subdirectories recursively."),
				"include_hidden": propBool("Whether to include dotfiles."),
				"compare_hash":   propBool("Whether to compare content hashes for same-size files."),
			}, "left_dir", "right_dir"),
			Annotations: readAnn,
		},
		{
			Name:        "execute_sync_plan",
			Description: "Execute a directory synchronization plan produced by compare_directories. High-risk operation requiring approval under full_approval tier.",
			InputSchema: schemaObject(map[string]any{
				"left_endpoint":  propString("Left endpoint ID ('local' or 'sftp:<siteId>')."),
				"left_dir":       propString("Absolute left directory path."),
				"right_endpoint": propString("Right endpoint ID ('local' or 'sftp:<siteId>')."),
				"right_dir":      propString("Absolute right directory path."),
				"direction":      propEnum("Sync direction.", "left_to_right", "right_to_left", "bidirectional"),
				"entries": map[string]any{
					"type":        "array",
					"description": "Selected diff entries returned from compare_directories.",
					"items":       map[string]any{"type": "object"},
				},
			}, "left_dir", "right_dir", "direction", "entries"),
			Annotations: destructiveAnn,
		},

		// --- Transfer Queue Control Tools ---
		{
			Name:        "list_tasks",
			Description: "List transfer tasks in SuoX's persistent queue along with running status.",
			InputSchema: schemaObject(map[string]any{}),
			Annotations: readAnn,
		},
		{
			Name:        "get_task",
			Description: "Get detailed status and per-item state for a specific transfer task.",
			InputSchema: schemaObject(map[string]any{
				"task_id": propString("Transfer task ID."),
			}, "task_id"),
			Annotations: readAnn,
		},
		{
			Name:        "wait_task",
			Description: "Wait up to 30 seconds for a transfer task to reach a terminal or paused state.",
			InputSchema: schemaObject(map[string]any{
				"task_id":      propString("Transfer task ID."),
				"wait_seconds": propInt("Maximum seconds to wait (1 to 30, default 10)."),
			}, "task_id"),
			Annotations: readAnn,
		},
		{
			Name:        "pause_task",
			Description: "Pause a running or pending transfer task.",
			InputSchema: schemaObject(map[string]any{
				"task_id": propString("Transfer task ID."),
			}, "task_id"),
			Annotations: writeAnn,
		},
		{
			Name:        "resume_task",
			Description: "Resume a paused or failed transfer task.",
			InputSchema: schemaObject(map[string]any{
				"task_id": propString("Transfer task ID."),
			}, "task_id"),
			Annotations: writeAnn,
		},
		{
			Name:        "cancel_task",
			Description: "Cancel an active or queued transfer task.",
			InputSchema: schemaObject(map[string]any{
				"task_id": propString("Transfer task ID."),
			}, "task_id"),
			Annotations: destructiveAnn,
		},
	}
}
