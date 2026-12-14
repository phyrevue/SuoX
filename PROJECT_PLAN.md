# SuoX Architecture & Implementation Plan

> **Positioning**: An open-source dual-pane SFTP/SSH desktop client targeting **Linux (CachyOS / Arch + niri Wayland) as its primary acceptance environment**, designed for clean future cross-platform delivery.
>
> **Core Differentiators**:
> 1. **Arbitrary Dual-Pane Combinations**: Both left and right panes support multiple tabs, each independently opening a local directory or any remote server.
> 2. **Zero-Local-Relay Server-to-Server (S2S) Direct Transfers**: When both panes show remote servers and site policies explicitly authorize it, SuoX probes reachability and executes direct server-to-server transfers via `rsync` without consuming local bandwidth—automatically falling back to an in-memory local streaming relay when prerequisites or connectivity are not met.
> 3. **Safe, Verifiable Checkpoint Resume**: Built on per-task exclusive temporary files and a confirmed contiguous write watermark (`committed_offset`), supporting pause, network recovery, and restart resume across all modes while preventing concurrent write holes and partial-file commits.

---

## 1. Tech Stack, Initial Scope, and Platform Readiness

### 1.1 Tech Stack

Verified against the primary Linux development environment (**CachyOS / niri: Go 1.27+ + Node.js 22+ + GTK 3 + WebKit2GTK 4.1**):

| Layer | Choice | Rationale |
| :--- | :--- | :--- |
| **Backend & Core Engine** | **Go 1.27+** | Pure-Go SSH/SFTP with zero C/OpenSSL dependencies, fast single-binary builds, native in-memory Ed25519 key generation and virtual SSH Agent support |
| **SSH / SFTP Libraries** | `golang.org/x/crypto/ssh`<br>`golang.org/x/crypto/ssh/agent`<br>`github.com/pkg/sftp` | Production-grade reliability; `pkg/sftp` supports pipelined concurrent reads/writes and explicit offset control |
| **Desktop Shell** | **Wails v2** (`-tags webkit2_41`) | Official GTK 3 + WebKit2GTK 4.1 support; strong Go ↔ TypeScript bindings; dramatically lower memory footprint than Electron |
| **Frontend UI** | **React + TypeScript + Tailwind CSS** | Fast dual-pane drag-and-drop, virtualized large directory lists, collapsible transfer drawer, and multi-theme support |
| **Local Persistence** | **SQLite** (pure-Go `modernc.org/sqlite`) | Persists site policies, transfer queue, `committed_offset` watermarks, and commit state machine without CGO overhead |
| **Credential Storage** | Linux Secret Service (`go-keyring`) + **Encrypted Local Vault Fallback** | Uses system keyring first; automatically falls back to an Argon2id + AES-256-GCM local encrypted vault on minimal Wayland setups (such as niri) without a keyring daemon |
| **Protocol Scope** | **Focused on SFTP / SSH**, extensible via VFS | Deep SFTP/SSH reliability behind a unified `VFS` interface with room for future FTP/WebDAV/S3 adapters |

### 1.2 Primary Target and Cross-Platform Delivery Conditions

* **Primary Acceptance Platform (Phase 1 / Phase 2)**: **Linux — CachyOS / Arch Linux + niri (Wayland)**, built with `-tags webkit2_41`.
* **Windows Readiness (Phase 3+)**:
  * Windows Credential Manager integration and fallback testing.
  * Drive-letter / backslash path handling and Windows reserved/illegal filename validation.
  * WebView2 runtime detection and installer packaging (NSIS / MSIX).
* **macOS Readiness (Phase 3+)**:
  * macOS Keychain credential integration and WKWebView rendering validation.
  * Shortcut mapping (`Cmd` instead of `Ctrl`) and native menu bar conventions.
  * Universal Binary (`arm64`/`amd64`) `.app` / `.dmg` code signing and notarization.

---

## 2. Project Directory Layout

The core engine is strictly decoupled from Wails UI so `internal/core` can be reused by future CLI or TUI frontends:

```text
SuoX/
├── PROJECT_PLAN.md                # This document
├── go.mod / go.sum
├── wails.json                     # Wails v2 build config & version source of truth
├── main.go                        # Wails entry point
├── app.go                         # Frontend-bound RPC methods & event emitter
├── internal/
│   └── core/
│       ├── vfs/                   # Unified Virtual File System abstraction
│       │   ├── vfs.go             # FileSystem / Entry interfaces
│       │   ├── local.go           # Local filesystem implementation
│       │   └── sftp.go            # SFTP implementation with pipelined concurrent I/O
│       ├── ssh/                   # SSH connection management
│       │   ├── pool.go            # Multi-host connection pool, keepalive, auto-reconnect
│       │   ├── client.go          # Password / Keyboard-Interactive / Key / Agent auth
│       │   ├── config_import.go   # ~/.ssh/config parser & importer
│       │   └── known_hosts.go     # Host key verification & interactive confirmation
│       ├── auth/                  # Credentials & S2S security helpers
│       │   ├── keyring.go         # Secret Service + AES-256-GCM fallback vault
│       │   ├── ephemeral_key.go   # In-memory Ed25519 key & remote authorized_keys lifecycle
│       │   └── virtual_agent.go   # Least-privilege in-process virtual SSH Agent
│       ├── transfer/              # Smart transfer & checkpoint resume engine
│       │   ├── router.go          # Route decision engine (Local / SFTP / SameHost / S2S / Relay)
│       │   ├── probe.go           # Bidirectional A↔B reachability, Exec/Pubkey & rsync probing
│       │   ├── sftp_transfer.go   # Pipelined SFTP transfer + watermark tracking + verified commit
│       │   ├── same_host.go       # Same-host atomic rename fast path & server-side copy
│       │   ├── s2s_direct.go      # Direct S2S rsync runner + progress parser
│       │   ├── relay.go           # In-memory local streaming relay fallback
│       │   ├── resume.go          # Contiguous watermark, verification & crash-safe move state machine
│       │   └── queue.go           # Concurrent scheduler, pause/cancel/retry & SQLite persistence
│       └── store/                 # SQLite persistence layer
│           ├── db.go              # Database init & migrations
│           ├── sites.go           # Site & group CRUD
│           └── tasks.go           # Persistent transfer queue for restart resume
└── frontend/                      # React + TypeScript + Tailwind CSS
    └── src/
        ├── App.tsx
        ├── state/                 # Transfer store & UI state
        ├── components/
        │   ├── FilePane.tsx       # Tabs, smart breadcrumbs, toolbar, virtualized list
        │   ├── TransferDrawer.tsx # Bottom transfer queue drawer with route badges
        │   ├── SiteManagerModal.tsx
        │   ├── Dialogs.tsx        # Input, delete, host key, vault & command palette dialogs
        │   ├── LiveViewModal.tsx  # Floating read-only live file follower
        │   └── SettingsPopover.tsx
        └── i18n/                  # Multilingual UI dictionaries
```

---

## 3. Core Module Implementation Details

### 3.1 Unified VFS Abstraction (`internal/core/vfs`)

UI code and file operations program against a single interface, hiding local vs. remote differences while keeping clean extension points for future protocols:

```go
type EndpointKind string

const (
    EndpointLocal EndpointKind = "local"
    EndpointSFTP  EndpointKind = "sftp"
    // Reserved: EndpointFTP, EndpointWebDAV, EndpointS3
)

type Entry struct {
    Name        string      `json:"name"`
    Path        string      `json:"path"`
    IsDir       bool        `json:"isDir"`
    IsSymlink   bool        `json:"isSymlink"`
    LinkTarget  string      `json:"linkTarget,omitempty"`
    Size        int64       `json:"size"`
    Mode        uint32      `json:"mode"`
    ModTimeUnix int64       `json:"modTimeUnix"`
}

type FileSystem interface {
    ID() string // Unique ID, e.g. "local" or "sftp:<siteID>"
    Kind() EndpointKind
    List(ctx context.Context, dir string) ([]Entry, error)
    Stat(ctx context.Context, path string) (Entry, error)
    MkdirAll(ctx context.Context, path string) error
    Remove(ctx context.Context, path string, recursive bool) error
    Rename(ctx context.Context, oldPath, newPath string) error               // Pure rename (never cross-device copy)
    AtomicReplace(ctx context.Context, oldPath, newPath string) error        // Atomic overwrite via posix-rename@openssh.com; returns ErrUnsupported if unavailable
    OpenRead(ctx context.Context, path string, offset int64) (io.ReadCloser, error)
    OpenWrite(ctx context.Context, path string, offset int64, perm os.FileMode) (io.WriteCloser, error)
    Truncate(ctx context.Context, path string, size int64) error             // Truncate to confirmed committed_offset before resuming
    SampleHash(ctx context.Context, path string, size int64) (string, error) // Head/mid/tail 64 KiB sampled SHA-256
    FullHash(ctx context.Context, path string) (string, error)               // Full SHA-256 (local/remote exec sha256sum first; SFTP readback fallback)
}
```

### 3.2 SSH Session Pool & Connection Management (`internal/core/ssh`)

* **Authentication**:
  * Registers both `ssh.Password(pwd)` and `ssh.KeyboardInteractive(...)` (many Linux PAM setups require keyboard-interactive even for standard password login).
  * Also supports SSH private keys (with passphrase), system `SSH_AUTH_SOCK`, and `ProxyJump`.
* **Keepalive, Connection Reuse, and S2S Task Isolation**:
  * Each site maintains a shared primary `*ssh.Client` for SFTP browsing, lightweight Exec calls (probing/hashing), and regular transfers (`UseConcurrentReads(true)`, `UseConcurrentWrites(true)`, `MaxConcurrentRequestsPerFile(64)`, `MaxPacket(32768)`).
  * **Dedicated per-task S2S connection**: Because `golang.org/x/crypto/ssh/agent.ForwardToAgent` registers a single `auth-agent@openssh.com` handler per `*ssh.Client`, concurrent S2S tasks cannot safely share one connection with isolated virtual agents. Each S2S task therefore dials its own task-scoped `*ssh.Client` for the initiating host and closes it immediately on completion.
  * Shared sessions send `keepalive@openssh.com` every 25 s; 3 consecutive failures trigger reconnect and notify the queue to resume suspended tasks.
* **Host Key Verification**:
  * Reads and maintains `~/.ssh/known_hosts`. First connections display the SHA-256 fingerprint for explicit confirmation; host key mismatches hard-block with a MITM warning.

### 3.3 Smart Transfer Router & Zero-Local-Relay S2S (`internal/core/transfer`)

#### Routing Decision Tree (Per-Direction Eligibility Evaluation)

```text
Drag / Copy / Move (Source -> Target)
├── Local  ↔ Local  ──▶ Local syscalls (same-mount move uses pure rename; cross-mount or copy uses staged verified commit)
├── Local  ↔ Remote ──▶ Pipelined SFTP (exclusive .tuu-part.<taskID> + contiguous watermark resume + verified commit)
└── Remote ↔ Remote
    ├── Same host & same user
    │   ├── Move fast path ──▶ Pure rename only (SFTP Rename / PosixRename; never plain GNU mv)
    │   └── Copy or fast-path failure (including OpenSSH mapping EXDEV to generic SSH_FX_FAILURE)
    │       ──▶ Verify source/target state per §3.4.3, then enter server-side copy or 2-phase move pipeline
    └── Two different servers (Server A -> Server B)
        ├── Step 1: Shared prerequisites (guaranteeing zero local relay for both transfer & verification)
        │   ├── Both A and B support SSH Exec
        │   ├── Both A and B have rsync installed
        │   └── Both A and B support remote full SHA-256 (sha256sum / shasum -a 256 / openssl dgst -sha256)
        │   ──▶ If any is missing ──▶ Fall back to local Relay
        ├── Step 2: Evaluate each direction independently (if Push fails, evaluate Pull)
        │   ├── Direction 1 — Push (A connects to B):
        │   │   ├── B has allow_s2s_ephemeral_key enabled
        │   │   ├── B supports PubkeyAuthentication and writable authorized_keys
        │   │   └── A → B SSH port probe succeeds (3s timeout)
        │   │   ──▶ Select Push (ephemeral key on B; dedicated SSH client + virtual Agent on A)
        │   ├── Direction 2 — Pull (B connects to A, checked if Push is unavailable):
        │   │   ├── A has allow_s2s_ephemeral_key enabled
        │   │   ├── A supports PubkeyAuthentication and writable authorized_keys
        │   │   └── B → A SSH port probe succeeds (3s timeout)
        │   │   ──▶ Select Pull (ephemeral key on A; dedicated SSH client + virtual Agent on B)
        │   └── Neither direction eligible ──▶ Fall back to in-memory local streaming Relay
        └── Step 3: Execute rsync into task-exclusive staging path, then verify & commit via unified state machine
```

#### S2S Ephemeral-Key Authorization & Isolation

1. **Explicit Per-Site Opt-In (Off by Default)**:
   * Each site exposes `allow_s2s_ephemeral_key` (default `false`). Unauthorized sites never have their `authorized_keys` modified.
   * When Push is not authorized on B, SuoX still checks whether Pull is authorized on A.
2. **Time-Limited, Command-Restricted Ephemeral Ed25519 Key**:
   * Generated purely in local memory (private key never touches local or remote disk).
   * Appended to the target's `~/.ssh/authorized_keys` with OpenSSH server-enforced restrictions:
     ```text
     restrict,expiry-time="<YYYYMMDDHHMMSS>",command="..." ssh-ed25519 <PUBKEY> suox-ephemeral-<taskID>-<expUnix>
     ```
     * `restrict`: disables port forwarding, X11, agent forwarding, and PTY allocation.
     * `expiry-time` (OpenSSH 7.7+): enforces automatic server-side expiration even if the client crashes or loses network connectivity mid-transfer.
     * `command="..."`: restricts `$SSH_ORIGINAL_COMMAND` strictly to controlled `rsync --server` invocations, blocking arbitrary shell commands.
3. **Dedicated Task SSH Client + Isolated Virtual SSH Agent**:
   * Each S2S task dials an isolated `*ssh.Client` on the initiating side, attaches a single-key in-memory virtual SSH Agent, and writes a strict OpenSSH-format temporary `UserKnownHostsFile` paired with `StrictHostKeyChecking=yes`.
4. **Cleanup & Residual Sweeping**:
   * On completion or cancellation, `defer` removes the tagged `suox-ephemeral-<taskID>` entry, deletes the temporary `known_hosts`, and closes the dedicated SSH connection.
   * On subsequent reconnects to a site, expired `suox-ephemeral-*` (and legacy `tuu-sftp-ephemeral-*`) lines are automatically swept.

#### `rsync` Staging, Publishing, and Cross-Mode Switching

* **Strict POSIX Shell Quoting**: Every remote path argument is single-quote escaped (`'` → `'\''`) to prevent shell injection on spaces, quotes, `$()`, or `&`.
* **Task-Exclusive Staging Directory**: `rsync` writes into `<DST_DIR>/.tuu-stage.<taskID>/` (with `--partial-dir='.tuu-partial.<taskID>'`), never directly overwriting the live destination path before verification:
  ```sh
  echo "$$"; exec rsync -a --partial --partial-dir='.tuu-partial.<taskID>' --info=progress2 \
    -e "ssh -p <B_PORT> -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile='<TMP_KH>'" \
    -- '<SRC_PATH>' '<B_USER>@<B_HOST>:<DST_DIR>/.tuu-stage.<taskID>/<REL_TARGET>'
  ```
* **Remote PID Tracking & Progress Parsing**: Reads the first line to capture the remote PID so cancellation cleanly terminates it via `kill -TERM <PID>`, and parses `--info=progress2` `\r` lines for live progress updates.
* **Per-File Atomic Commit & Cross-Mode Switching**: Directory S2S reuses one task connection and ephemeral key across files while committing each file individually. Same-mode resumes reuse partial state; switching engines (S2S ↔ Relay) skips already-`done` files and cleanly re-transfers only the currently incomplete file from offset 0.

---

### 3.4 Checkpoint Resume, Integrity Verification, and Crash-Safe Move (`internal/core/transfer/resume.go`)

All transfer tasks persist in SQLite (`transfer_tasks` / `transfer_items`) and converge on one unified publish and crash-recovery state machine.

#### 1. Task-Exclusive Temporary Files + Contiguous Write Watermark (`committed_offset`)

> [!WARNING]
> **Never infer the resume offset from a remote `.tuu-part` file's length when `pkg/sftp` uses `UseConcurrentWrites`!**
> Out-of-order concurrent chunks can extend the file size before earlier blocks finish writing, leaving sparse zero-holes behind.

* **Exclusive Temp File**: SFTP and Relay writes target `<name>.tuu-part.<taskID>` without touching the live destination prior to verification.
* **Contiguous Watermark Tracking**: An in-memory range tracker advances `committed_offset` only when every chunk in `[0, watermark)` has been acknowledged, persisting periodically to SQLite.
* **Resume Truncation**: On resume, if `stat.Size < committed_offset`, reset to `0`; otherwise call `Truncate(committed_offset)` to strip any out-of-order tail written beyond the watermark before continuing.

#### 2. Pre-Resume Source Check, Tiered Verification, and Atomic Overwrite

* **Source Version Snapshot**: Records `source_size`, `source_mtime`, and `source_sample_hash` (head/mid/tail 64 KiB SHA-256) at task creation (plus `source_full_hash` for moves). If the source changed before resuming, the task pauses with `source_changed`.
* **Verification Tiers Persisted Before `committing`**:
  * **Move tasks (source deletion)**: Always enforce `verify_mode = full_sha256` (remote exec SHA-256 when available, or sequential SFTP readback when SFTP-only).
  * **Copy tasks**: Use full SHA-256 when local/remote exec hashing is available; SFTP-only copies default to `sample_sha256` (with an optional per-site full readback SHA-256 toggle).
* **Overwrite Commit**:
  1. Prefer atomic `PosixRename` (`posix-rename@openssh.com`).
  2. When unsupported, fall back to **Backup-Swap**: record `backup_path = <target>.tuu-bak.<taskID>`, rename old target to backup, rename staged file to target, roll back on failure, and delete backup only after persisting `target_committed`.

#### 3. Crash-Safe Commit & Source-Deletion State Machine

```text
pending ─▶ transferring ─▶ verifying ─▶ committing ─▶ target_committed ─▶ quarantining_source ─▶ deleting_source ─▶ done
                                            │                 │                    │                    │
                                   (persist intent &    (copy transitions    (persist quarantine   (re-verify full
                                    verify_mode/digest)  directly to done)    path, then rename)    SHA-256, then delete)
```

* **Same-Host Move Fast Path**: Calls pure SFTP `Rename` / `PosixRename` only (never plain GNU `mv`). On generic `SSH_FX_FAILURE` (including OpenSSH `EXDEV`), stats both source and target to confirm the source still exists and the target satisfies the conflict policy before falling back to the 2-phase move pipeline.
* **Crash Window Recovery**:
  * **`committing` recovery**: If the staged file remains, re-verify and finish renaming (or restore `.tuu-bak.<taskID>` on failure/cancel). If the staged file is gone and the live target exists, re-verify the live target against the persisted `(verify_mode, source_size, expected_digest)`, advance state to `target_committed` / `done` first, and only then delete `.tuu-bak.<taskID>`.
  * **TOCTOU-Safe Source Deletion (`quarantining_source` / `deleting_source`)**: Before deleting the source file, rename it to `<src>.tuu-del.<taskID>`, re-compute its full SHA-256 against `expected_digest`, and delete only on an exact match. If the hash mismatches (source was replaced concurrently), never delete it—restore it if possible and raise `completed_source_changed`. Conservative move mode retains the source (`completed_source_retained`) for high-concurrency shared directories.

---

## 4. UI & Wayland / niri Design Notes

### 4.1 Workspace Layout
* **Minimal Top Bar**: Brand title, Site Manager, Quick Connect (`Ctrl+K`), Directory Compare (`Ctrl+D`), Sync Browse, active edit watchers indicator, Vim toggle, and Preferences.
* **Symmetric Dual Panes (Resizable Split)**: Multi-tab local/remote panes with connection status dot, click-to-edit smart breadcrumbs, filter box, customizable columns, and virtualized file lists for 5,000+ entries.
* **Collapsible Transfer Queue Drawer**: Per-task route badges (`⚡ S2S Push`, `⚡ S2S Pull`, `⚡ Same-Host`, `🔄 Local Relay`, `↑↓ SFTP`), progress, speed, ETA, and pause/resume/cancel controls.

### 4.2 Keyboard-First Workflow
* `Tab`: Switch active pane
* `Ctrl+T` / `Ctrl+W`: New / close tab
* `Ctrl+K`: Quick Connect & Command Palette
* `Ctrl+L`: Edit path bar
* `F2`: Rename · `F4`: Local edit with auto-sync · `F5`: Copy · `F6`: Move · `F7`: New folder · `Delete`: Delete
* `Enter` / `Backspace`: Open directory / parent directory
* Optional Vim navigation (`j` / `k` / `h` / `l` / `G`)

### 4.3 Wayland / niri Compatibility
* Built with `-tags webkit2_41` for modern Linux WebKit2GTK 4.1 runtimes.
* Clears GTK3's integer-scaled max-size window geometry hint so tiling/fractional-scaling Wayland compositors (such as niri) resize freely.
* Disables WebKitGTK 2.54's experimental Skia partial-damage compositing flags (`UseDamagingInformationForCompositing` / `UnifyDamagedRegions`) to prevent input caret and incremental repaint artifacts under fractional scaling.

---

## 5. Development Milestones & Acceptance Criteria

### Phase 1: Dual-Pane Foundation & Reliable SFTP Checkpoint Resume
* Wails v2 (`-tags webkit2_41`) + React/TS/Tailwind scaffold verified on Linux + niri.
* SQLite site management, Secret Service + AES-256-GCM fallback vault, `~/.ssh/config` import.
* Dual-pane multi-tab browsing, pipelined SFTP transfers, `committed_offset` truncation resume, tiered verification, `PosixRename` / Backup-Swap overwrite, and crash-safe move state machine.

### Phase 2: Zero-Local-Relay S2S Direct Transfers
* Same-host rename fast path with safe `SSH_FX_FAILURE` verification fallback.
* Per-site `allow_s2s_ephemeral_key`, bidirectional Push/Pull capability probing, restricted time-limited Ed25519 keys, task-isolated SSH clients and virtual SSH Agents.
* Staged per-file `rsync` publishing, automatic Relay fallback, and clean cross-mode resume.

### Phase 3: UX Polish, Protocol Extensions, and Cross-Platform Delivery
* Remote local-editor workflow with save-watcher auto-upload and floating Live View log follower.
* Dual-pane directory comparison & sync, command palette, Vim navigation, multi-theme and multilingual UI.
* Future VFS adapters (FTP / WebDAV) and Windows / macOS packaging per §1.2.

---

## 6. Key Edge Cases & Risk Mitigations

1. **Shell Injection & Special Filenames**: Every remote path, username, and host passed to SSH Exec is strictly POSIX single-quoted.
2. **Concurrent Write Holes**: Resume offsets always derive from SQLite `committed_offset` with pre-resume truncation, never remote `.tuu-part` file size.
3. **Ephemeral Key Expiration & Cleanup**: Written only when explicitly authorized, always carrying `restrict,expiry-time=...,command=...`, with automatic expired-line sweeping on reconnect.
4. **Symlink Loops & Cross-Device Moves**: Directory scans do not follow directory symlinks by default; same-host `EXDEV` moves transition safely to the 2-phase commit pipeline.
5. **Minimal Wayland Environments Without a Keyring**: Automatically detects Secret Service availability at startup and guides users to the encrypted local vault without crashing.
