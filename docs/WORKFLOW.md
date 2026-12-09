# SuoX Development & Release Workflow

This document defines the daily development, branch synchronization, pre-publish verification, release packaging, and GitHub Release workflow for SuoX, ensuring every public release strictly satisfies the in-app updater contract in `internal/core/update`.

## 1. Git Remotes, Branches, and Worktrees

- **Public remote**: Named `public`, pointing to `https://github.com/phyrevue/SuoX.git`.
- **Main branch (`main`)**: Tracks `public/main` directly and accepts only verified, clean commits ready for public release.
- **Historical archive branch (`legacy/tuu-sftp`)**: Kept locally only for referencing commits prior to renaming; **never set an upstream and never push to `public`**.
- **Short-lived working branches**: Always branch from the latest `main`:
  - Features: `feat/<topic>`
  - Bug fixes: `fix/<topic>`
  - Docs / maintenance: `chore/<topic>`
- **Clean checkout (Worktree)**:
  - The release packager `scripts/package-release.sh` automatically creates a temporary detached `git worktree` from the target commit for building and testing, then removes it on exit so uncommitted local files never contaminate release artifacts.
  - To keep a persistent read-only checkout of `public/main`, run `make worktree-public` (checked out to the ignored path `.worktrees/public`).

```sh
# Start a new change
git fetch public --tags
git switch main
git pull --ff-only public main
git switch -c fix/<issue-name>
```

## 2. Daily Changes and Verification

1. **Reproduce before fixing**: Establish a reliable reproduction or automated regression test before modifying the target module.
2. **Transfer & snapshot checklist**:
   - Source files remain intact (regular copies never modify the source; move tasks must pass full SHA-256 verification on the destination before touching the source).
   - Temporary files are cleaned up (`.tuu-part.*` chunks, temporary `known_hosts`, temporary ephemeral keys, and local staging files leave no residue across success, failure, and cancel paths).
   - Retries, pause/resume, fallback from direct S2S transfer to local relay, and remote DNS-to-IP fallback all behave properly.
   - SSH host key verification remains strictly enforced with no bypasses or downgrades.
3. **Run pre-publish checks before committing**:

```sh
make check
```

This runs, in order:
- `scripts/version.sh check`: validates SemVer format and version consistency across tracked files.
- `scripts/prepublish-check.sh`: scans for private keys, tokens, hardcoded local user home paths, and sensitive files (`.db`, `.env`, `vault.enc`, `known_hosts`, etc.).
- `npm --prefix frontend run build && npm --prefix frontend test`
- `go test -tags webkit2_41 ./...`

> Local S2S integration tests require `sshd`, `sftp-server`, and `rsync` installed on the machine.

## 3. Version Synchronization

The runtime version is read by `app_update.go` via `//go:embed wails.json`, making `wails.json` the single source of truth. Always synchronize versions using the script rather than editing files manually:

- `wails.json` (`info.productVersion`)
- `frontend/package.json` (`version`)
- `frontend/package-lock.json` (root `version` and `packages[""].version`)
- `README.md` and `docs/i18n/README.*.md` (`SuoX-X.Y.Z-linux-amd64` examples)

```sh
make version-set VERSION=0.1.11
git diff
```

Versions must strictly match `X.Y.Z` (no leading zeros, no `-rc`/`-beta` suffixes), matching the stable version parser in `internal/core/update/update.go`.

## 4. Standard Release Process (Local Build + `gh` Draft Release)

### Step 1: Merge into `main` and Bump Version

```sh
git switch main
git merge --ff-only <your-branch>   # or squash/rebase then fast-forward
make version-set VERSION=0.1.11
make check
git add -A
git commit -m "Release v0.1.11: <summary>"
```

### Step 2: Build and Verify Release Package from a Clean Worktree

```sh
make release-package
```

Inside a temporary detached worktree for `HEAD`, the script:
1. Runs version consistency and privacy scans.
2. Runs `npm --prefix frontend ci`, `npm run build`, `npm test`, and `go test -tags webkit2_41 ./...`.
3. Builds the production binary with `go build -trimpath -tags 'desktop,production,webkit2_41'`.
4. Generates `THIRD-PARTY-LICENSES.txt` and packages `SuoX-X.Y.Z-linux-<arch>.tar.gz` plus `SHA256SUMS` under `build/release/vX.Y.Z/`.
5. Verifies `SHA256SUMS`, exact tar member path, and 64-bit ELF architecture against the in-app updater contract, and writes a local `.built-commit` marker (never uploaded to GitHub).

### Step 3: Push Branch, Tag, and Create Draft Release

Dry-run first to inspect the exact commands:

```sh
make release-draft-dry
```

Once verified, push and create the draft release (optionally passing custom Markdown release notes via `NOTES=`):

```sh
make release-draft
# Or with custom release notes:
make release-draft NOTES=/tmp/release-notes.md
```

The script enforces that:
- The working tree is clean on `main`.
- The artifacts in `build/release/vX.Y.Z/` were built from the current `HEAD` commit and pass `sha256sum -c`.
- An annotated tag `vX.Y.Z` is created on `HEAD`.
- `main` and `vX.Y.Z` are pushed to `public`.
- `gh release create --draft` uploads `SuoX-X.Y.Z-linux-<arch>.tar.gz` and `SHA256SUMS` **without auto-publishing**.

### Step 4: Review Assets and Publish

1. Inspect the draft release notes, tag commit, archive filename, and `SHA256SUMS`:
   ```sh
   gh release view v0.1.11 --repo phyrevue/SuoX --web
   ```
2. Publish once verified:
   ```sh
   gh release edit v0.1.11 --repo phyrevue/SuoX --draft=false
   ```

### Step 5: Verify In-App Update from a Previous Release

Launch a writable binary of the **previous stable release** (do not overwrite it with `make install-local` before testing):
1. Open **Preferences → Updates → Check for Updates** and verify `vX.Y.Z` is detected.
2. Click **Download and Install** and confirm `SHA256SUMS` verification and atomic replacement succeed.
3. Restart `suox` and verify the version is now `X.Y.Z` with all sites, keyring credentials, and transfer history intact.

## 5. In-App Updater Contract

`internal/core/update` strictly validates GitHub Release assets. Any mismatch causes older clients to reject the update:

| Item | Requirement |
|---|---|
| Release state | Published stable release (not draft, not prerelease) |
| Tag format | `vX.Y.Z`, where `X.Y.Z` matches `info.productVersion` in `wails.json` |
| Archive filename | `SuoX-X.Y.Z-linux-amd64.tar.gz` (`linux-arm64` for arm64) |
| Archive entry path | Exactly one executable entry at `SuoX-X.Y.Z-linux-<arch>/suox` (no `./` prefix) |
| Checksum file | Named `SHA256SUMS`, containing `<64-char-lowercase-sha256>  SuoX-X.Y.Z-linux-<arch>.tar.gz` (no directory prefix, no duplicates) |
| Binary format | 64-bit Linux ELF executable matching the target architecture |

## 6. CI and Local Installation

- **GitHub Actions CI** (`.github/workflows/ci.yml`): On every push to `main` and pull request, runs version checks, privacy scanning, frontend build & tests, Go unit & S2S integration tests, Linux production build, and third-party license generation checks.
- **Local install**: To update your local binary atomically after development:
  ```sh
  make install-local
  ```
  Installs to `$HOME/.local/bin/suox` by default (override via `INSTALL_BIN=/path/to/suox`).
