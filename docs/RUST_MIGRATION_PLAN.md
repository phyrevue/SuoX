# SuoX Rust Migration Plan

> Status: proposal, not started. Baseline version: v0.1.17 (Go + Wails v2).
> Goals, in no particular order: performance, memory, ecosystem (Tauri v2), long-term maintainability.

## 1. What the rewrite changes, and what it does not

- **Changes:** the backend process (SSH/SFTP, transfer engine, storage, credentials, updater) and the desktop shell (Wails v2 → Tauri v2).
- **Does not change:** the renderer. Tauri v2 on Linux also uses **WebKitGTK 4.1**, so animation smoothness, caret glitches and rendering cost are frontend problems that the Rust port neither fixes nor causes. Frontend motion and performance work runs as a separate track (section 7) and carries over unchanged.
- **Memory:** total memory is likely dominated by `WebKitWebProcess`, not the Go process. Measure before promising numbers (Phase 0).

## 2. Target stack

| Area | Go today | Rust target | Risk |
|---|---|---|---|
| Shell | Wails v2.13 | Tauri v2 (commands + events; `ipc::Channel` for transfer progress) | Low |
| SSH / SFTP | `x/crypto/ssh`, `pkg/sftp` (pipelined, explicit offsets) | `russh` + `russh-sftp` on tokio | **High:** pipelined concurrent reads/writes, agent and known_hosts support must be proven in Phase 1 |
| SQLite | `modernc.org/sqlite` | `rusqlite` (bundled) on a dedicated blocking thread | Medium: schema must stay compatible (`PRAGMA user_version` is 5 today) |
| Credentials | `go-keyring` (service `suox`) + `vault.enc` | `keyring` crate + `argon2` + `aes-gcm` | Medium: `vault.enc` must decrypt byte-for-byte (Argon2id t=3, m=64 MiB, p=4, 32-byte key; AES-GCM) |
| File watching | fsnotify | `notify` | Low |
| Archives / hashing | `archive/tar`, `crypto/sha256` | `tar`, `sha2` | Low |
| Remote shell scripts (bundle, batch hash, S2S, archive) | Go string constants | Same strings, ported verbatim with their real-`sh` tests | Low |
| WebKit damage workaround | cgo in `window_linux_webkit41.go` | `with_webview` → `webkit2gtk::WebView`; FFI for `webkit_settings_set_feature_enabled` if the binding lacks it | Medium |
| Updater | custom (GitHub release + `SHA256SUMS`) | keep the custom contract first; consider `tauri-plugin-updater` later | Medium (see §5) |

## 3. Workspace layout

```text
suox/
├── Cargo.toml              # workspace
├── crates/
│   ├── suox-core/          # no Tauri dependency (mirrors internal/core)
│   │   ├── vfs/ ssh/ transfer/ store/ auth/ sync/ edit/ update/ archive/
│   └── suox-app/           # Tauri commands, events, window setup
└── frontend/               # unchanged React app; only api/bridge.ts switches to @tauri-apps/api
```

`suox-core` stays UI-agnostic so a CLI/TUI can reuse it, as `internal/core` does today.

## 4. Phases and exit criteria

### Phase 0: baseline and contract (on the Go version)
- Record the baseline on the primary environment (CachyOS + niri): idle and busy RSS of the app process **and** `WebKitWebProcess`, cold start time, binary/tarball size, throughput (1 GiB file, 10k small files, resume after a dropped link, S2S).
- Freeze the IPC contract: the 38 bound methods, 4 events (`transfer:progress`, `edit:event`, `site:disconnected`, `site:reconnected`) and `frontend/src/types/models.ts`. Keep `api/bridge.ts` as the only file that talks to the backend.
- **Exit:** baseline numbers written down; the bridge is the only shell-specific frontend code.

### Phase 1: spikes (go / no-go)
- Tauri v2 shell serving the current frontend with a stub backend.
- `russh-sftp` benchmark against the Go numbers for the same workloads; agent auth; strict host-key checking.
- WebKit damage workaround reachable from Rust; caret glitch absent under niri fractional scaling.
- **Exit:** SFTP throughput within ~10% of Go (or better) and no blocking gaps. **If it fails, stop and re-evaluate** (for example `ssh2`/libssh2, or keeping Go for the engine).

### Phase 2: port `suox-core` bottom-up
Order: `store` → `auth` → `ssh` pool → `vfs` (local + SFTP) → `transfer` (engine, queue, bundle, snapshot, S2S: the largest part) → `sync` → `edit` → `archive` → `update`.
- The ~9k lines of Go tests are the specification: port each package's tests with it.
- Keep the remote shell scripts and on-disk/remote temp names (`.tuu-part.`, `.tuu-bundle.`, `.tuu-copy.`, `/tmp/.tuu-pw-*`, `/tmp/.tuu-kh-*`) identical, so tasks and leftovers from Go builds are still resumed and cleaned up.
- **Exit:** all ported tests green, including the live `sshd` S2S tests in CI.

### Phase 3: parity and migration
- Run the Rust build against copies of real config directories; verify sites, history, paused tasks (`committed_offset`), keyring entries and the vault all load.
- Side-by-side manual pass of every UI workflow.
- **Exit:** a parity checklist with no open items.

### Phase 4: release
- Ship as 0.2.0 through the **existing** updater contract (§5), then remove the Go code.

## 5. Compatibility contract (must not break)

- Config dir `${XDG_CONFIG_HOME:-$HOME/.config}/suox`, SQLite schema and `user_version` migrations, keyring service `suox`, `vault.enc` format.
- **Updater bridge:** Go builds already in the field only install `SuoX-X.Y.Z-linux-<arch>.tar.gz` containing `SuoX-X.Y.Z-linux-<arch>/suox`, verified against `SHA256SUMS`. The first Rust release must ship in exactly that shape, or existing users cannot update in-app. A switch to `tauri-plugin-updater` (different signing and manifest) can only happen in a later release.

## 6. Risks

| Risk | Mitigation |
|---|---|
| `russh-sftp` slower or missing features | Phase 1 gate; fallback options listed there |
| Subtle behaviour loss in the transfer engine (resume watermark, move verification, conflict policies) | Port tests first; parity checklist; keep the Go build releasable until Phase 4 |
| Rewrite stalls with two codebases | Feature freeze on Go except fixes once Phase 2 starts |
| Memory gains smaller than hoped | Phase 0 measurement; frontend work in §7 targets WebKit memory directly |

## 7. Frontend track: motion and performance (independent of the rewrite)

Done:
- Motion tokens (`--motion-*`, easing) with `prefers-reduced-motion`, plus an in-app **Reduce animations** setting (Settings → Appearance) that sets `html[data-motion="reduce"]`.
- `<Presence>` / `usePresenceState` (`frontend/src/utils/motion.tsx`): enter **and exit** animations for dialogs, menus, the toast and the Live View window; exiting elements are `inert`.
- Transfer drawer expand/collapse animation; progress bars use `transform: scaleX()` instead of `width`.
- `FlipGroup`: pane tabs slide into place when reordered or closed, and new tabs fade in.
- Skeleton rows while a directory with no cached entries loads (hidden for the first 150 ms).
- Locale dictionaries load on demand: the main chunk went from 647 KB to 463 KB (gzip 182 KB → 129 KB); the active locale is loaded before the first render.

Next:
- Verify everything on WebKitGTK under niri (checks so far ran in headless Chromium). Keep to opacity/transform animations where possible: partial-damage compositing is disabled on Linux, so every animated frame repaints the whole view.
- Candidates after that: transfer-complete feedback in the queue, pane focus transitions, sorted-list reorder animation (needs care with virtual scrolling).
