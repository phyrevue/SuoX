#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

REMOTE="public"
REPO="phyrevue/SuoX"
DRY_RUN=0
NOTES_FILE=""

usage() {
  cat <<'EOF'
Usage: scripts/release-publish.sh [options]

Pushes main + annotated tag vX.Y.Z to GitHub and creates a DRAFT Release with
the verified Linux tarball and SHA256SUMS. Never auto-publishes the draft.

Options:
  --dry-run              Verify everything and print commands without pushing or creating a release.
  --notes-file <path>    Markdown file for GitHub Release notes (default: --generate-notes).
  --remote <name>        Git remote name (default: public).
  --repo <owner/name>    GitHub repository (default: phyrevue/SuoX).
  -h, --help             Show this help message.
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run) DRY_RUN=1 ;;
    --notes-file)
      NOTES_FILE="${2:-}"
      shift
      ;;
    --remote)
      REMOTE="${2:-}"
      shift
      ;;
    --repo)
      REPO="${2:-}"
      shift
      ;;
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

BRANCH="$(git rev-parse --abbrev-ref HEAD)"
if [[ "$BRANCH" != "main" ]]; then
  echo "ERROR: releases must be published from 'main' (current branch: '$BRANCH')" >&2
  exit 1
fi

if [[ -n "$(git status --porcelain)" ]]; then
  echo "ERROR: working tree is not clean. Commit or stash changes before releasing." >&2
  exit 1
fi

if ! git remote get-url "$REMOTE" >/dev/null 2>&1; then
  echo "ERROR: git remote '$REMOTE' is not configured." >&2
  exit 1
fi

"$ROOT_DIR/scripts/version.sh" check
VERSION="$("$ROOT_DIR/scripts/version.sh" get)"
TAG="v${VERSION}"
HEAD_SHA="$(git rev-parse HEAD)"
GOOS="$(go env GOOS)"
GOARCH="$(go env GOARCH)"
ARCHIVE_NAME="SuoX-${VERSION}-${GOOS}-${GOARCH}.tar.gz"
OUT_DIR="$ROOT_DIR/build/release/${TAG}"
ARCHIVE_PATH="$OUT_DIR/$ARCHIVE_NAME"
CHECKSUM_PATH="$OUT_DIR/SHA256SUMS"
META_PATH="$OUT_DIR/.built-commit"

for required in "$ARCHIVE_PATH" "$CHECKSUM_PATH" "$META_PATH"; do
  if [[ ! -f "$required" ]]; then
    echo "ERROR: missing release artifact '$required'. Run 'make release-package' first." >&2
    exit 1
  fi
done

read -r BUILT_SHA BUILT_VER BUILT_PLAT < "$META_PATH"
if [[ "$BUILT_SHA" != "$HEAD_SHA" || "$BUILT_VER" != "$VERSION" || "$BUILT_PLAT" != "${GOOS}-${GOARCH}" ]]; then
  echo "ERROR: release artifacts do not match current HEAD!" >&2
  echo "  Expected: $HEAD_SHA $VERSION ${GOOS}-${GOARCH}" >&2
  echo "  Found:    $BUILT_SHA $BUILT_VER $BUILT_PLAT" >&2
  echo "Re-run 'make release-package' from the current commit." >&2
  exit 1
fi

(
  cd "$OUT_DIR"
  sha256sum -c SHA256SUMS
)

if [[ -n "$NOTES_FILE" && ! -f "$NOTES_FILE" ]]; then
  echo "ERROR: notes file not found: $NOTES_FILE" >&2
  exit 1
fi

if git rev-parse -q --verify "refs/tags/${TAG}" >/dev/null; then
  TAG_COMMIT="$(git rev-parse "refs/tags/${TAG}^{commit}")"
  if [[ "$TAG_COMMIT" != "$HEAD_SHA" ]]; then
    echo "ERROR: local tag '$TAG' already exists and points to $TAG_COMMIT (expected $HEAD_SHA)" >&2
    exit 1
  fi
  echo "Local tag $TAG already points to HEAD ($HEAD_SHA)."
  NEED_TAG=0
else
  NEED_TAG=1
fi

run_cmd() {
  if [[ "$DRY_RUN" -eq 1 ]]; then
    printf '[dry-run]'
    printf ' %q' "$@"
    printf '\n'
  else
    "$@"
  fi
}

if [[ "$DRY_RUN" -eq 0 ]]; then
  gh auth status >/dev/null
  if gh release view "$TAG" --repo "$REPO" >/dev/null 2>&1; then
    echo "ERROR: GitHub release '$TAG' already exists on $REPO." >&2
    exit 1
  fi
fi

if [[ "$NEED_TAG" -eq 1 ]]; then
  run_cmd git tag -a "$TAG" -m "SuoX $TAG"
fi

run_cmd git push "$REMOTE" main
run_cmd git push "$REMOTE" "refs/tags/${TAG}"

GH_ARGS=(
  gh release create "$TAG"
  --repo "$REPO"
  --draft
  --verify-tag
  --title "SuoX $TAG"
)
if [[ -n "$NOTES_FILE" ]]; then
  GH_ARGS+=(--notes-file "$NOTES_FILE")
else
  GH_ARGS+=(--generate-notes)
fi
GH_ARGS+=("$ARCHIVE_PATH" "$CHECKSUM_PATH")

run_cmd "${GH_ARGS[@]}"

cat <<EOF

Draft release prepared for ${TAG}.
Next steps:
  1. Review the draft release notes and verify both attachments (${ARCHIVE_NAME} and SHA256SUMS):
     gh release view ${TAG} --repo ${REPO} --web
  2. Publish the release once verified:
     gh release edit ${TAG} --repo ${REPO} --draft=false
  3. Verify in-app update from an older SuoX binary (Settings -> Software Update -> Check -> Download & Install).
EOF
