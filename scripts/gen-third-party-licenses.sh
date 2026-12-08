#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_FILE="${1:-$ROOT_DIR/build/release/THIRD-PARTY-LICENSES.txt}"

mkdir -p "$(dirname "$OUT_FILE")"

GO_STD_LICENSE=""
for candidate in \
  "$(go env GOROOT)/LICENSE" \
  "/usr/share/licenses/go/LICENSE" \
  "/usr/share/doc/golang-go/copyright"; do
  if [[ -f "$candidate" ]]; then
    GO_STD_LICENSE="$candidate"
    break
  fi
done
if [[ -z "$GO_STD_LICENSE" ]]; then
  echo "ERROR: Go standard library LICENSE not found (checked GOROOT and system license paths)" >&2
  exit 1
fi

TMP_FILE="$(mktemp)"
trap 'rm -f "$TMP_FILE"' EXIT

{
  echo "License notices for third-party components included in the SuoX executable."
  echo
  echo "========================================================================"
  echo "Go standard library"
  echo "========================================================================"
  echo
  echo "--- LICENSE ---"
  cat "$GO_STD_LICENSE"
  echo
} > "$TMP_FILE"

# Collect all non-main Go modules actually linked into the Linux desktop production binary.
mapfile -t GO_MODULES < <(
  cd "$ROOT_DIR"
  go list -deps -tags 'desktop,production,webkit2_41' \
    -f '{{if .Module}}{{if not .Module.Main}}{{.Module.Path}}|{{.Module.Version}}|{{.Module.Dir}}{{end}}{{end}}' . \
    | sort -u
)

for entry in "${GO_MODULES[@]}"; do
  [[ -z "$entry" ]] && continue
  IFS='|' read -r mod_path mod_ver mod_dir <<< "$entry"
  if [[ -z "$mod_dir" || ! -d "$mod_dir" ]]; then
    echo "ERROR: Go module directory missing for $mod_path $mod_ver (run 'go mod download')" >&2
    exit 1
  fi
  mapfile -t license_files < <(
    find "$mod_dir" -maxdepth 1 -type f \
      \( -iname 'LICENSE*' -o -iname 'LICENCE*' -o -iname 'COPYING*' -o -iname 'NOTICE*' \) \
      | sort
  )
  if [[ ${#license_files[@]} -eq 0 ]]; then
    echo "ERROR: no license file found in $mod_dir ($mod_path $mod_ver)" >&2
    exit 1
  fi
  {
    echo "========================================================================"
    echo "$mod_path $mod_ver"
    echo "========================================================================"
    for lf in "${license_files[@]}"; do
      echo
      echo "--- $(basename "$lf") ---"
      cat "$lf"
      echo
    done
  } >> "$TMP_FILE"
done

# Collect runtime frontend packages bundled into frontend/dist (dependencies + tailwindcss).
node -e '
  const fs = require("fs");
  const path = require("path");
  const [root, outFile] = process.argv.slice(1);
  const nodeModules = path.join(root, "frontend", "node_modules");
  const pkgJson = JSON.parse(fs.readFileSync(path.join(root, "frontend", "package.json"), "utf8"));

  const queue = Object.keys(pkgJson.dependencies || {});
  if (pkgJson.devDependencies?.tailwindcss) {
    queue.push("tailwindcss");
  }

  const visited = new Set();
  const ordered = [];
  while (queue.length > 0) {
    const name = queue.shift();
    if (visited.has(name)) continue;
    visited.add(name);
    const dir = path.join(nodeModules, name);
    const metaPath = path.join(dir, "package.json");
    if (!fs.existsSync(metaPath)) {
      throw new Error(`missing frontend package ${name} in frontend/node_modules (run npm ci)`);
    }
    const meta = JSON.parse(fs.readFileSync(metaPath, "utf8"));
    ordered.push({ name: meta.name || name, version: meta.version || "", dir });
    for (const dep of Object.keys(meta.dependencies || {})) {
      if (!visited.has(dep)) queue.push(dep);
    }
  }

  let out = "";
  for (const item of ordered) {
    const entries = fs.readdirSync(item.dir)
      .filter((f) => /^(LICENSE|LICENCE|COPYING|NOTICE)(\.|$)/i.test(f))
      .sort();
    if (entries.length === 0) {
      throw new Error(`no license file found for frontend package ${item.name} in ${item.dir}`);
    }
    out += "========================================================================\n";
    out += `${item.name} ${item.version}\n`;
    out += "========================================================================\n";
    for (const f of entries) {
      out += `\n--- ${f} ---\n`;
      out += fs.readFileSync(path.join(item.dir, f), "utf8").trimEnd() + "\n\n";
    }
  }
  fs.appendFileSync(outFile, out);
' "$ROOT_DIR" "$TMP_FILE"

mv "$TMP_FILE" "$OUT_FILE"
echo "Generated $OUT_FILE"
