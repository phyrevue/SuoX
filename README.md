<p align="center">
  <img src="docs/assets/logo.svg" width="88" height="88" alt="SuoX logo" />
</p>

<h1 align="center">SuoX</h1>

<p align="center">
  <strong>English</strong> · <a href="docs/i18n/README.zh-CN.md">简体中文</a> · <a href="docs/i18n/README.zh-TW.md">繁體中文</a> · <a href="docs/i18n/README.ja.md">日本語</a> · <a href="docs/i18n/README.ko.md">한국어</a> · <a href="docs/i18n/README.fr.md">Français</a> · <a href="docs/i18n/README.de.md">Deutsch</a> · <a href="docs/i18n/README.es.md">Español</a> · <a href="docs/i18n/README.pt.md">Português</a> · <a href="docs/i18n/README.ru.md">Русский</a> · <a href="docs/i18n/README.it.md">Italiano</a> · <a href="docs/i18n/README.vi.md">Tiếng Việt</a>
</p>

SuoX is a dual-pane SFTP/SSH desktop client. Each pane can open a local directory or a remote site independently. When site policies allow and the servers can reach each other, files can transfer directly server-to-server.

- Dual-pane, multi-tab workspace with local and remote file management, directory comparison, live Markdown/log viewing, and remote file editing.
- Native **Agent / MCP** integration (`suox mcp`) with per-site opt-in, path prefix allowlists, optimistic-concurrency atomic writes, interactive GUI approvals, and a top-bar Kill Switch.
- Supports passwords, SSH private keys, SSH Agent, and importing sites from `~/.ssh/config`.
- Transfer queue with pause and checkpoint resume. Automatically falls back to local streaming relay when direct server-to-server transfer is unavailable.

## Running on Linux

Download the matching Linux tarball from [GitHub Releases](https://github.com/phyrevue/SuoX/releases). `linux-amd64` targets x86-64 and requires glibc 2.34+, GTK 3, and WebKitGTK 4.1 at runtime. Package names by distro are listed in the [Wails Linux dependencies guide](https://v2.wails.io/docs/guides/linux-distro-support/).

```sh
tar -xzf SuoX-0.2.0-linux-amd64.tar.gz
cd SuoX-0.2.0-linux-amd64
./suox
```

SuoX stores configuration and transfer history in `${XDG_CONFIG_HOME:-$HOME/.config}/suox` and credentials in the system keyring (`suox`), automatically migrating legacy profiles, passwords, and preferences on first launch.

### In-App Updates

Open **Preferences → Updates → Check for Updates** to query the latest stable release on GitHub. If your Linux installation is writable and a matching architecture tarball is published, click **Download and Install**. SuoX verifies `SHA256SUMS` before atomically replacing the executable for the next launch. For system-managed installations, open the GitHub Releases page to update manually.

For in-app updates, release tags must be `vX.Y.Z` matching `productVersion` in `wails.json`, and release assets must include `SuoX-X.Y.Z-linux-amd64.tar.gz` (or matching architecture suffix) and `SHA256SUMS`. The archive must contain `SuoX-X.Y.Z-linux-amd64/suox` and its SHA-256 must appear in `SHA256SUMS`.

## Enabling Direct Server-to-Server Transfers

Direct S2S transfers require SSH command execution and `rsync` on both ends. Ephemeral-key and password-based S2S authorizations are disabled by default in Site Manager.

- **Ephemeral key**: Enable **Allow as S2S ephemeral-key target** on the destination site to temporarily authorize a one-time command-restricted Ed25519 key.
- **Password**: Save the password on the receiving site and select one or more trusted initiating sites under **Initiating sites for password-based direct transfers**. Each initiator briefly receives the target account's password, so only authorize sites you trust.

Host keys are strictly verified. Ordinary `rsync` copies use rsync's built-in transfer verification, while move tasks enforce full SHA-256 verification before touching the source.

Under **Preferences → Transfers → Direct Server-to-Server Transfers**, you can configure whether new tasks attempt direct transfers and set a minimum file size threshold (MiB). Files strictly larger than the threshold try S2S; smaller files use the local relay. Setting `0` allows any size.

## Same-Site Copy

Right-click **Copy** (or press `Ctrl+C`) in a file pane, navigate to the destination folder on the same site, and right-click **Paste** (`Ctrl+V`) or **Paste into This Folder**. Supports multi-select, nested directories, and empty directories. When the remote server supports SSH execution and SHA-256, SuoX copies and verifies server-side first, falling back to SFTP if needed.

## Snapshot Downloads

**Preferences → Transfers → Use snapshots for downloads** is enabled by default for remote-to-local drag-and-drop, copy to opposite pane, `F5`, and directory compare downloads. Files inside folders are captured individually using the active conflict policy.

Right-click **Download Current Snapshot** to trigger a one-off snapshot download with automatic renaming on collision. Each snapshot bounds reads to the file length at open time and verifies the captured range with SHA-256—ideal for growing logs or atomically replaced JSON files.

## LiveView Markdown & Reliable Copy

Press `Space` or choose **Live View** on any local or remote text/Markdown file:

- **Document mode & Tail mode**: Markdown files (`.md` / `.mdx` / `.markdown`) automatically open in full-document snapshot mode with offline GFM, YAML Frontmatter, KaTeX math, syntax highlighting, and relative image previews; log files continue streaming incrementally in tail mode.
- **Reliable copy & selection protection**: Select text freely and copy via `Ctrl+C`, right-click menu, per-code-block copy, or toolbar copy (Markdown source / plain text). Live refreshes automatically pause while text is selected so your highlight is never disrupted.

## Agent / MCP Integration (`suox mcp`)

SuoX ships a built-in stdio MCP server (`suox mcp`) that attaches over `SO_PEERCRED`-authenticated local IPC to your running SuoX GUI window—no separate daemon or port needed.

1. Launch SuoX, open **Preferences → Agent / MCP**, enable local Agent control, choose a permission tier (`read_only`, `read_transfer`, or `full_approval`), and optionally configure path prefix allowlists.
2. In **Site Manager**, explicitly enable **Allow Agent access to this site** for any remote site you want Agents to access.
3. Add SuoX to your MCP client configuration (or click **Copy config** in Preferences):

```json
{
  "mcpServers": {
    "suox": {
      "command": "suox",
      "args": ["mcp"]
    }
  }
}
```

By design, `suox mcp` never exposes arbitrary SSH shell execution (`ssh_exec`) and never auto-trusts unknown SSH host keys. High-risk actions trigger an interactive approval dialog in SuoX, and the top-bar **Stop Agent** kill switch immediately disables access, revokes session grants, and cancels Agent-initiated transfers.

## Building from Source

Requires Go 1.26+, Node.js 22+, npm, a C compiler, `pkg-config`, and GTK 3 + WebKitGTK 4.1 development libraries (e.g. `build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` on Debian/Ubuntu).

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

Run tests after building the frontend:

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

Local S2S integration tests require `sshd`, `sftp-server`, and `rsync`.

## License

Licensed under the [MIT License](LICENSE).
