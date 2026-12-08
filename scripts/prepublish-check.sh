#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

PRIVACY_ONLY=0
RUN_NPM_CI=0
SKIP_TESTS=0

usage() {
  cat <<'EOF'
Usage: scripts/prepublish-check.sh [options]

Options:
  --privacy-only   Only run version consistency and privacy/secret leak checks.
  --ci             Run 'npm --prefix frontend ci' before building and testing.
  --skip-tests     Skip frontend/Go test execution (still runs version and privacy checks).
  -h, --help       Show this help message.
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --privacy-only) PRIVACY_ONLY=1 ;;
    --ci) RUN_NPM_CI=1 ;;
    --skip-tests) SKIP_TESTS=1 ;;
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

echo "==> 1/3 Checking version consistency"
"$ROOT_DIR/scripts/version.sh" check

echo "==> 2/3 Scanning repository for private paths, credentials, and sensitive files"
mapfile -t FILES < <(git ls-files --cached --others --exclude-standard)

BAD=0
for f in "${FILES[@]}"; do
  [[ ! -e "$f" ]] && continue
  case "$f" in
    *.db|*.db-wal|*.db-shm|*.pem|*.key|vault.enc|.env|.env.*|*/.env|*/.env.*|known_hosts|*/known_hosts|id_rsa|*/id_rsa|id_ed25519|*/id_ed25519)
      echo "ERROR: sensitive file present in repository: $f" >&2
      BAD=1
      ;;
  esac
done

# Content scan (skip binary files and this script's own regex definitions).
SCAN_TARGETS=()
for f in "${FILES[@]}"; do
  [[ ! -f "$f" ]] && continue
  [[ "$f" == "scripts/prepublish-check.sh" ]] && continue
  SCAN_TARGETS+=("$f")
done

scan_regex() {
  local pattern="$1"
  local message="$2"
  local rc=0
  grep -nIH -E -e "$pattern" -- "${SCAN_TARGETS[@]}" || rc=$?
  if [[ "$rc" -eq 0 ]]; then
    echo "ERROR: $message" >&2
    BAD=1
  elif [[ "$rc" -gt 1 ]]; then
    echo "ERROR: grep failed with exit code $rc while checking: $message" >&2
    exit "$rc"
  fi
}

if [[ ${#SCAN_TARGETS[@]} -gt 0 ]]; then
  scan_regex '-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----' 'private key material detected above'
  scan_regex '(ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16})' 'secret/token pattern detected above'
  scan_regex '(^|[^[:alnum:]_./-])/(home|Users)/[[:alnum:]_.-]+' 'hardcoded local home directory path detected above'
fi

if [[ "$BAD" -ne 0 ]]; then
  echo "Pre-publish privacy check FAILED." >&2
  exit 1
fi
echo "Privacy & secret scan passed (${#FILES[@]} files checked)."

if [[ "$PRIVACY_ONLY" -eq 1 || "$SKIP_TESTS" -eq 1 ]]; then
  exit 0
fi

echo "==> 3/3 Running frontend build/tests and Go tests"
if [[ "$RUN_NPM_CI" -eq 1 || ! -d "$ROOT_DIR/frontend/node_modules" ]]; then
  npm --prefix "$ROOT_DIR/frontend" ci
fi
npm --prefix "$ROOT_DIR/frontend" run build
npm --prefix "$ROOT_DIR/frontend" test
go test -tags webkit2_41 ./...

echo "All pre-publish checks passed."
