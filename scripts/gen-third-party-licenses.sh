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
  const frontendDir = path.join(root, "frontend");
  const pkgJson = JSON.parse(fs.readFileSync(path.join(frontendDir, "package.json"), "utf8"));

  const resolvePkgDir = (name, fromDir) => {
    let cur = fromDir;
    while (true) {
      const candidate = path.join(cur, "node_modules", name);
      if (fs.existsSync(path.join(candidate, "package.json"))) return candidate;
      const parent = path.dirname(cur);
      if (parent === cur) break;
      cur = parent;
    }
    return null;
  };

  const queue = Object.keys(pkgJson.dependencies || {}).map((name) => ({ name, fromDir: frontendDir }));
  if (pkgJson.devDependencies?.tailwindcss) {
    queue.push({ name: "tailwindcss", fromDir: frontendDir });
  }

  const visited = new Set();
  const ordered = [];
  while (queue.length > 0) {
    const { name, fromDir } = queue.shift();
    const dir = resolvePkgDir(name, fromDir);
    if (!dir) {
      throw new Error(`missing frontend package ${name} from ${fromDir} (run npm ci)`);
    }
    const meta = JSON.parse(fs.readFileSync(path.join(dir, "package.json"), "utf8"));
    const pkgName = meta.name || name;
    const pkgVer = meta.version || "";
    const key = `${pkgName}@${pkgVer}`;
    if (visited.has(key)) continue;
    visited.add(key);
    ordered.push({ name: pkgName, version: pkgVer, dir, meta });
    for (const dep of Object.keys(meta.dependencies || {})) {
      queue.push({ name: dep, fromDir: dir });
    }
  }
  ordered.sort((a, b) => `${a.name}@${a.version}`.localeCompare(`${b.name}@${b.version}`));

  const formatAuthor = (author) => {
    if (!author) return "";
    if (typeof author === "string") return author;
    if (typeof author === "object") {
      return [author.name, author.email ? `<${author.email}>` : "", author.url ? `(${author.url})` : ""]
        .filter(Boolean)
        .join(" ");
    }
    return "";
  };

  const formatLicenseMeta = (meta) => {
    if (typeof meta.license === "string" && meta.license.trim()) return meta.license.trim();
    if (meta.license && typeof meta.license === "object" && meta.license.type) return String(meta.license.type);
    if (Array.isArray(meta.licenses) && meta.licenses.length > 0) {
      return meta.licenses
        .map((l) => (typeof l === "string" ? l : l?.type || l?.url || ""))
        .filter(Boolean)
        .join(", ");
    }
    return "";
  };

  let out = "";
  for (const item of ordered) {
    const entries = fs.readdirSync(item.dir)
      .filter((f) => /^(LICENSE|LICENCE|COPYING|NOTICE)(\.|$)/i.test(f))
      .sort();
    out += "========================================================================\n";
    out += `${item.name} ${item.version}\n`;
    out += "========================================================================\n";
    if (entries.length > 0) {
      for (const f of entries) {
        out += `\n--- ${f} ---\n`;
        out += fs.readFileSync(path.join(item.dir, f), "utf8").trimEnd() + "\n\n";
      }
      continue;
    }

    const declaredLicense = formatLicenseMeta(item.meta);
    if (!declaredLicense) {
      throw new Error(`no license file or package.json license metadata found for frontend package ${item.name} in ${item.dir}`);
    }
    out += "\n--- package.json license metadata ---\n";
    out += `License: ${declaredLicense}\n`;
    const author = formatAuthor(item.meta.author);
    if (author) out += `Author: ${author}\n`;
    const repo = typeof item.meta.repository === "string" ? item.meta.repository : item.meta.repository?.url;
    if (repo) out += `Repository: ${repo}\n`;
    if (item.meta.homepage) out += `Homepage: ${item.meta.homepage}\n`;
    out += "\n";
  }
  fs.appendFileSync(outFile, out);
' "$ROOT_DIR" "$TMP_FILE"

mv "$TMP_FILE" "$OUT_FILE"
echo "Generated $OUT_FILE"
