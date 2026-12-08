#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

TARGET_REF="HEAD"
REF_EXPLICIT=0
SKIP_TESTS=0
OFFLINE_MODULES=0
KEEP_WORKTREE=0

usage() {
  cat <<'EOF'
Usage: scripts/package-release.sh [options]

Builds and verifies a Linux release archive + SHA256SUMS from a clean detached
git worktree so uncommitted local files never contaminate release artifacts.

Options:
  --ref <git-ref>        Commit/tag/branch to package (default: HEAD).
  --skip-tests           Skip frontend/Go test suite inside the clean worktree.
  --offline-modules      Copy frontend/node_modules from main workspace instead of 'npm ci'.
  -h, --help             Show this help message.
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --ref)
      TARGET_REF="${2:-}"
      REF_EXPLICIT=1
      shift
      ;;
    --skip-tests) SKIP_TESTS=1 ;;
    --offline-modules) OFFLINE_MODULES=1 ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "ERROR: unknown option '$1'" >&2
      usage >&2
      exit 1
      ;;
  esac
  shift
done

cd "$ROOT_DIR"

if [[ "$REF_EXPLICIT" -eq 0 && -n "$(git status --porcelain)" ]]; then
  echo "ERROR: working tree has uncommitted changes." >&2
  echo "Commit your changes first (or explicitly pass --ref <commit/tag> to package a committed snapshot)." >&2
  exit 1
fi

COMMIT_SHA="$(git rev-parse --verify "${TARGET_REF}^{commit}")"
GOOS="$(go env GOOS)"
GOARCH="$(go env GOARCH)"

if [[ "$GOOS" != "linux" || ( "$GOARCH" != "amd64" && "$GOARCH" != "arm64" ) ]]; then
  echo "ERROR: unsupported release target ${GOOS}/${GOARCH} (expected linux/amd64 or linux/arm64)" >&2
  exit 1
fi

WORKTREE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/suox-release-worktree.XXXXXX")"
cleanup() {
  if [[ "$KEEP_WORKTREE" -eq 0 ]]; then
    git -C "$ROOT_DIR" worktree remove --force "$WORKTREE_DIR" >/dev/null 2>&1 || rm -rf "$WORKTREE_DIR"
  fi
}
trap cleanup EXIT

echo "==> Creating clean detached worktree for ${COMMIT_SHA:0:12}"
git worktree add --detach "$WORKTREE_DIR" "$COMMIT_SHA"

VERSION="$("$WORKTREE_DIR/scripts/version.sh" get)"
TAG="v${VERSION}"
PKG_BASENAME="SuoX-${VERSION}-${GOOS}-${GOARCH}"
ARCHIVE_NAME="${PKG_BASENAME}.tar.gz"
OUT_DIR="$ROOT_DIR/build/release/${TAG}"

echo "==> Validating version and privacy inside clean worktree ($TAG)"
"$WORKTREE_DIR/scripts/prepublish-check.sh" --privacy-only

echo "==> Installing frontend dependencies"
if [[ "$OFFLINE_MODULES" -eq 1 && -d "$ROOT_DIR/frontend/node_modules" ]]; then
  cp -a "$ROOT_DIR/frontend/node_modules" "$WORKTREE_DIR/frontend/node_modules"
else
  npm --prefix "$WORKTREE_DIR/frontend" ci --prefer-offline
fi

echo "==> Building frontend"
npm --prefix "$WORKTREE_DIR/frontend" run build

if [[ "$SKIP_TESTS" -eq 0 ]]; then
  echo "==> Running frontend and Go test suites"
  npm --prefix "$WORKTREE_DIR/frontend" test
  (cd "$WORKTREE_DIR" && go test -tags webkit2_41 ./...)
fi

STAGE_ROOT="$WORKTREE_DIR/build/stage"
STAGE_DIR="$STAGE_ROOT/$PKG_BASENAME"
mkdir -p "$STAGE_DIR" "$OUT_DIR"

echo "==> Building SuoX production binary ($PKG_BASENAME)"
(
  cd "$WORKTREE_DIR"
  go build -trimpath -tags 'desktop,production,webkit2_41' -o "$STAGE_DIR/suox" .
)
chmod 0755 "$STAGE_DIR/suox"
cp "$WORKTREE_DIR/LICENSE" "$WORKTREE_DIR/README.md" "$STAGE_DIR/"
"$WORKTREE_DIR/scripts/gen-third-party-licenses.sh" "$STAGE_DIR/THIRD-PARTY-LICENSES.txt"

echo "==> Creating archive $OUT_DIR/$ARCHIVE_NAME"
tar \
  --owner=0 --group=0 --numeric-owner --sort=name \
  -C "$STAGE_ROOT" \
  -czf "$OUT_DIR/$ARCHIVE_NAME" \
  "$PKG_BASENAME"

(
  cd "$OUT_DIR"
  sha256sum "$ARCHIVE_NAME" > SHA256SUMS
)

printf '%s %s %s-%s\n' "$COMMIT_SHA" "$VERSION" "$GOOS" "$GOARCH" > "$OUT_DIR/.built-commit"

echo "==> Verifying release archive against in-app updater contract"
(
  cd "$OUT_DIR"
  sha256sum -c SHA256SUMS
)

# Verify SHA256SUMS format (exactly one line matching <64hex>  <archive_name>, no path prefix).
SUM_LINES="$(wc -l < "$OUT_DIR/SHA256SUMS")"
if [[ "$SUM_LINES" -ne 1 ]] || ! grep -Eq "^[0-9a-f]{64}  ${ARCHIVE_NAME}$" "$OUT_DIR/SHA256SUMS"; then
  echo "ERROR: SHA256SUMS format does not match internal/core/update requirements" >&2
  cat "$OUT_DIR/SHA256SUMS" >&2
  exit 1
fi

# Verify exact tar member path (must be SuoX-X.Y.Z-linux-arch/suox with no ./ prefix and no duplicate).
EXEC_ENTRY="${PKG_BASENAME}/suox"
ENTRY_COUNT="$(tar -tzf "$OUT_DIR/$ARCHIVE_NAME" | grep -Fx "$EXEC_ENTRY" | wc -l)"
if [[ "$ENTRY_COUNT" -ne 1 ]]; then
  echo "ERROR: expected exactly 1 entry '$EXEC_ENTRY' in $ARCHIVE_NAME, found $ENTRY_COUNT" >&2
  exit 1
fi

# Verify ELF architecture matches GOARCH (mirrors internal/core/update/install_linux.go).
node -e '
  const fs = require("fs");
  const [binPath, arch] = process.argv.slice(1);
  const buf = fs.readFileSync(binPath);
  if (buf.length < 24 || buf[0] !== 0x7f || buf[1] !== 0x45 || buf[2] !== 0x4c || buf[3] !== 0x46) {
    throw new Error("built binary is not a valid ELF file");
  }
  if (buf[4] !== 2) {
    throw new Error("built binary is not 64-bit ELF");
  }
  const eType = buf.readUInt16LE(16);
  const eMachine = buf.readUInt16LE(18);
  const expectedMachine = arch === "arm64" ? 183 : 62; // EM_AARCH64=183, EM_X86_64=62
  if (eType !== 2 && eType !== 3) {
    throw new Error(`unexpected ELF type ${eType}`);
  }
  if (eMachine !== expectedMachine) {
    throw new Error(`ELF machine ${eMachine} does not match ${arch} (${expectedMachine})`);
  }
  console.log(`ELF check passed: 64-bit Linux ${arch} executable`);
' "$STAGE_DIR/suox" "$GOARCH"

echo
echo "Release artifacts ready:"
echo "  Commit:   $COMMIT_SHA"
echo "  Archive:  $OUT_DIR/$ARCHIVE_NAME"
echo "  Checksum: $OUT_DIR/SHA256SUMS"
cat "$OUT_DIR/SHA256SUMS"
