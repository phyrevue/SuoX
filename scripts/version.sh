#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SEMVER_RE='^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$'

usage() {
  cat <<'EOF'
Usage:
  scripts/version.sh get
  scripts/version.sh check
  scripts/version.sh set <X.Y.Z>

Synchronizes and validates SuoX version numbers across:
  - wails.json (info.productVersion, runtime source of truth)
  - frontend/package.json (version)
  - frontend/package-lock.json (version & packages[""].version)
  - README.md (SuoX-X.Y.Z-linux-amd64 examples)
EOF
}

validate_semver() {
  local ver="$1"
  if [[ ! "$ver" =~ $SEMVER_RE ]]; then
    echo "ERROR: invalid version '$ver' (expected X.Y.Z without leading zeros, matching internal/core/update)" >&2
    exit 1
  fi
}

cmd_get() {
  node -e '
    const fs = require("fs");
    const cfg = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
    const ver = cfg?.info?.productVersion || "";
    if (!ver) process.exit(1);
    console.log(ver);
  ' "$ROOT_DIR/wails.json"
}

cmd_check() {
  local wails_ver
  wails_ver="$(cmd_get)"
  validate_semver "$wails_ver"

  node -e '
    const fs = require("fs");
    const [root, expected] = process.argv.slice(1);
    const errors = [];

    const pkg = JSON.parse(fs.readFileSync(`${root}/frontend/package.json`, "utf8"));
    if (pkg.version !== expected) {
      errors.push(`frontend/package.json version is "${pkg.version}", expected "${expected}"`);
    }

    const lock = JSON.parse(fs.readFileSync(`${root}/frontend/package-lock.json`, "utf8"));
    if (lock.version !== expected) {
      errors.push(`frontend/package-lock.json root version is "${lock.version}", expected "${expected}"`);
    }
    if (lock.packages?.[""]?.version !== expected) {
      errors.push(`frontend/package-lock.json packages[""].version is "${lock.packages?.[""]?.version}", expected "${expected}"`);
    }

    const readmeFiles = ["README.md"];
    const i18nDir = `${root}/docs/i18n`;
    if (fs.existsSync(i18nDir)) {
      for (const name of fs.readdirSync(i18nDir).sort()) {
        if (/^README\..+\.md$/.test(name)) {
          readmeFiles.push(`docs/i18n/${name}`);
        }
      }
    }
    const tarRef = `SuoX-${expected}-linux-amd64.tar.gz`;
    const dirRef = `cd SuoX-${expected}-linux-amd64`;
    for (const rel of readmeFiles) {
      const readme = fs.readFileSync(`${root}/${rel}`, "utf8");
      if (!readme.includes(tarRef)) {
        errors.push(`${rel} is missing "${tarRef}"`);
      }
      if (!readme.includes(dirRef)) {
        errors.push(`${rel} is missing "${dirRef}"`);
      }
      const matches = readme.match(/SuoX-[0-9]+\.[0-9]+\.[0-9]+-linux-amd64/g) || [];
      for (const m of matches) {
        if (m !== `SuoX-${expected}-linux-amd64`) {
          errors.push(`${rel} contains mismatched version reference "${m}"`);
        }
      }
    }

    if (errors.length > 0) {
      for (const err of errors) console.error(`ERROR: ${err}`);
      process.exit(1);
    }
    console.log(`Version check passed: ${expected}`);
  ' "$ROOT_DIR" "$wails_ver"
}

cmd_set() {
  local new_ver="${1:-}"
  if [[ -z "$new_ver" ]]; then
    usage >&2
    exit 1
  fi
  validate_semver "$new_ver"

  node -e '
    const fs = require("fs");
    const [root, ver] = process.argv.slice(1);

    const wailsPath = `${root}/wails.json`;
    const wails = JSON.parse(fs.readFileSync(wailsPath, "utf8"));
    wails.info.productVersion = ver;
    fs.writeFileSync(wailsPath, JSON.stringify(wails, null, 2) + "\n");

    const pkgPath = `${root}/frontend/package.json`;
    const pkg = JSON.parse(fs.readFileSync(pkgPath, "utf8"));
    pkg.version = ver;
    fs.writeFileSync(pkgPath, JSON.stringify(pkg, null, 2) + "\n");

    // Update only the root and packages[""] version fields in package-lock.json
    // so formatting of the rest of the lockfile stays untouched.
    const lockPath = `${root}/frontend/package-lock.json`;
    const lockLines = fs.readFileSync(lockPath, "utf8").split("\n");
    let rootUpdated = false;
    let pkgRootUpdated = false;
    let inRootPkg = false;
    for (let i = 0; i < lockLines.length; i++) {
      if (!rootUpdated && /^  "version": "[^"]+",$/.test(lockLines[i])) {
        lockLines[i] = `  "version": "${ver}",`;
        rootUpdated = true;
        continue;
      }
      if (/^    "": \{$/.test(lockLines[i])) {
        inRootPkg = true;
        continue;
      }
      if (inRootPkg && /^    \},?$/.test(lockLines[i])) {
        inRootPkg = false;
        continue;
      }
      if (inRootPkg && !pkgRootUpdated && /^      "version": "[^"]+",$/.test(lockLines[i])) {
        lockLines[i] = `      "version": "${ver}",`;
        pkgRootUpdated = true;
      }
    }
    if (!rootUpdated || !pkgRootUpdated) {
      throw new Error("failed to locate version fields in frontend/package-lock.json");
    }
    fs.writeFileSync(lockPath, lockLines.join("\n"));

    const readmeFiles = [`${root}/README.md`];
    const i18nDir = `${root}/docs/i18n`;
    if (fs.existsSync(i18nDir)) {
      for (const name of fs.readdirSync(i18nDir).sort()) {
        if (/^README\..+\.md$/.test(name)) {
          readmeFiles.push(`${i18nDir}/${name}`);
        }
      }
    }
    for (const readmePath of readmeFiles) {
      const readme = fs.readFileSync(readmePath, "utf8");
      const updatedReadme = readme.replace(/SuoX-[0-9]+\.[0-9]+\.[0-9]+-linux-amd64/g, `SuoX-${ver}-linux-amd64`);
      fs.writeFileSync(readmePath, updatedReadme);
    }
  ' "$ROOT_DIR" "$new_ver"

  cmd_check
}

case "${1:-}" in
  get)
    cmd_get
    ;;
  check)
    cmd_check
    ;;
  set)
    cmd_set "${2:-}"
    ;;
  -h|--help|"")
    usage
    ;;
  *)
    echo "ERROR: unknown subcommand '$1'" >&2
    usage >&2
    exit 1
    ;;
esac
