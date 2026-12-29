<p align="center">
  <img src="../assets/logo.svg" width="88" height="88" alt="SuoX logo" />
</p>

<h1 align="center">双梭（SuoX）</h1>

<p align="center">
  <a href="../../README.md">English</a> · <strong>简体中文</strong> · <a href="README.zh-TW.md">繁體中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.es.md">Español</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.it.md">Italiano</a> · <a href="README.vi.md">Tiếng Việt</a>
</p>

双梭是一款双栏 SFTP/SSH 桌面客户端。两栏可分别打开本地目录或远程站点。在站点允许且网络可达时，文件可以直接在两台服务器之间传输。

- 双栏、多标签页，支持本地和远程文件管理、目录对比、实时 Markdown/日志查看、远程文件编辑。
- 原生 **Agent / MCP** 集成（`suox mcp`），支持站点独立授权、路径前缀白名单、乐观锁原子写入、GUI 交互审批弹窗与顶栏紧急停止开关。
- 支持密码、SSH 私钥和 SSH Agent，支持从 `~/.ssh/config` 导入站点。
- 支持传输队列、暂停和断点续传。跨服直传不可用时，自动回退到经本机流式中转。

## 在 Linux 上运行

从 [GitHub Releases](https://github.com/phyrevue/SuoX/releases) 下载对应的 Linux 压缩包。`linux-amd64` 适用于 x86-64，运行时需要 glibc 2.34 或以上、GTK 3 和 WebKitGTK 4.1。库的包名可查询 [Wails 的 Linux 依赖说明](https://v2.wails.io/docs/guides/linux-distro-support/)。

```sh
tar -xzf SuoX-0.2.0-linux-amd64.tar.gz
cd SuoX-0.2.0-linux-amd64
./suox
```

SuoX 将配置与传输记录存储在 `${XDG_CONFIG_HOME:-$HOME/.config}/suox`，凭据保存在系统钥匙环（`suox`），并在首次启动时自动平滑迁移旧版配置、密码与偏好设置。

### 应用内更新

打开「设置 → 软件更新 → 检查更新」，查询 GitHub 上最新的正式版。如果当前 Linux 安装可写且发布页有对应架构的运行包，可点击「下载并安装」。SuoX 会比对 `SHA256SUMS`，校验通过后替换当前程序，下次启动时生效。对于系统管理的安装，可打开 GitHub 发布页手动更新。

要供应用内更新使用，正式版标签需为 `vX.Y.Z`，并与 `wails.json` 的 `productVersion` 一致。发布页应附上 `SuoX-X.Y.Z-linux-amd64.tar.gz`（其他架构使用对应后缀）和 `SHA256SUMS`。压缩包内的可执行文件路径为 `SuoX-X.Y.Z-linux-amd64/suox`，校验文件中需要包含该压缩包的 SHA-256。

## 启用跨服直传

跨服直传需要两端提供可用的 SSH 命令执行环境和 `rsync`。在站点管理器中，默认关闭临时公钥和密码直传授权。

- 临时公钥方式通过「允许作为跨服直传临时公钥目标」授权该站点接收一次性公钥。
- 密码方式需要在接收 SSH 登录的站点保存密码，并在该站点的「密码跨服直传的发起站点」中选择一个或多个获准发起连接的站点。发起端会短暂收到目标站点的密码，因此只应选择受信任的站点。

直传会严格验证 SSH 主机密钥。`rsync` 直传的普通复制使用 `rsync` 自带的传输校验，移动任务保留全量 SHA-256 校验后再处理源文件。

「偏好设置 → 跨服务器直传」可以控制新任务是否尝试直传。大小门槛按入队时的单个文件计算，可用于同一目录中的不同文件。只有严格大于门槛的文件尝试直传，其余文件经本机中转。设为 `0` 时不限大小，仍须满足站点授权和连通性条件。

## 同站点复制

在文件栏右键「复制」或按 `Ctrl+C`，然后在同一站点打开目标目录，右键「粘贴」或按 `Ctrl+V`，也可右键目标文件夹后选择「粘贴到此文件夹」。支持多选、嵌套目录和空目录。服务器支持 SSH 命令执行和 SHA-256 校验时，SuoX 会优先在服务端复制并验证，失败时改用 SFTP。

## 下载当前快照

「偏好设置 → 下载时使用快照」默认开启，适用于从远程复制到本地的拖拽、复制到对侧栏、F5 和目录对比中的下载。文件夹内的文件分别捕获，普通下载使用当前的冲突策略。关闭开关后，新建下载恢复普通复制。

右键「下载当前快照」可单独发起一次快照下载，同名目标会自动改名。若对侧显示本地目录，文件会下载到该目录，否则会提示选择目录。打开文件栏的「多选」可以逐项勾选，或用表头复选框全选当前列表。

快照以打开文件时的长度为界，适用于不断追加的 CSV 和通过原子替换更新的 JSON。SuoX 会核对所捕获范围的 SHA-256；如果范围内的数据在读取期间被截断或改写，任务会失败，可以点击继续重新捕获。快照保留捕获时的原始字节，普通复制和移动仍使用各自的完整性校验规则。

## 实时查看（Markdown 渲染与可靠复制）

对任意本地或远程文本 / Markdown 文件按 `Space` 或右键「实时查看」：

- **文档模式与日志模式**：`.md` / `.mdx` / `.markdown` 自动以完整文档快照打开，内置离线 GFM、YAML Frontmatter、KaTeX 公式、代码高亮与相对路径图片预览；日志文件继续以增量日志追踪模式刷新。
- **可靠复制与选区保护**：支持鼠标拖选、`Ctrl+C`、右键菜单、代码块一键复制及顶部复制源码/纯文本按钮；选中文字期间自动暂停 DOM 刷新，避免选区被打断。

## Agent / MCP 接入（`suox mcp`）

双梭内置零额外依赖的 stdio MCP 服务端（`suox mcp`），通过基于 `SO_PEERCRED` 校验的本机 IPC 自动附着到当前运行的双梭 GUI 窗口：

1. 打开「设置 → Agent / MCP」，启用本机 Agent 控制，选择权限档位（只读 / 读取+传输 / 完整高危审批），并可按需配置路径前缀白名单。
2. 在「站点管理器」中，为允许 Agent 访问的远程站点勾选「允许 Agent 操作此站点」。
3. 在 MCP 客户端配置中加入（或在设置页一键复制配置）：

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

出于安全边界，双梭不向 Agent 暴露任意 SSH 命令执行（`ssh_exec`），也不自动信任未知 SSH 主机密钥。高危操作会弹出 GUI 审批窗口，随时可点击顶栏「停止 Agent」一键紧急停止并撤销会话授权。

## 从源码构建

需要 Go 1.26 或以上、Node.js 22 或以上、npm、C 编译器、`pkg-config`，以及 GTK 3 和 WebKitGTK 4.1 开发库。例如在提供 WebKitGTK 4.1 的 Debian 或 Ubuntu 版本上，可安装 `build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev`。

在源码根目录执行：

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

构建完前端后可运行测试：

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

跨服直传的本地集成测试需要 `sshd`、`sftp-server` 和 `rsync`。

## 许可证

本项目采用 [MIT 许可证](../../LICENSE)。
