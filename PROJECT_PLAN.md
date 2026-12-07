# 双梭（SuoX）项目规划与实现细节文档

> **项目定位**：一款以 **Linux（CachyOS / Arch + niri Wayland）为首发验收环境**、兼顾后续跨平台交付的开源双栏 SFTP/SSH 客户端。
>
> **核心差异化能力**：
> 1. **双栏任意组合**：左/右栏各自支持多标签页，可自由打开本地目录或任意远程服务器。
> 2. **跨服务器零本地中转（S2S 直传）**：当两栏均为远程服务器且站点已显式授权时，自动探测连通性并通过 `rsync` 触发服务器间直传，不消耗本机带宽；不满足直传前提或网络不通时自动降级为本地内存流式中转。
> 3. **安全可校验的断点续传**：基于任务独占临时文件与已确认连续写入水位线（`committed_offset`），全模式支持暂停、断网恢复与重启软件续传，严防并发写入空洞与半残文件提交。

---

## 1. 技术栈、首发范围与交付条件

### 1.1 技术栈（已核对本机依赖）

基于已验证的本机开发与运行环境（**CachyOS / niri：Go 1.27.4 + Node.js 26.13.1 + GTK 3 + WebKit2GTK 4.1**），确定以下技术栈：

| 层级 | 选型 | 理由 |
| :--- | :--- | :--- |
| **后端与核心引擎** | **Go 1.27+** | 纯 Go 实现 SSH/SFTP，零 C/OpenSSL 依赖，单二进制编译快；原生支持虚拟 SSH Agent 与内存生成 Ed25519 密钥 |
| **SSH / SFTP 库** | `golang.org/x/crypto/ssh`<br>`golang.org/x/crypto/ssh/agent`<br>`github.com/pkg/sftp` | 工业级成熟度；`pkg/sftp` 支持并发读写管道（Pipelining）与自定义偏移控制 |
| **桌面壳框架** | **Wails v2**（`-tags webkit2_41`） | 官方支持 GTK 3 + WebKit2GTK 4.1；自动生成 Go ↔ TypeScript 强类型绑定；内存占用远低于 Electron |
| **前端 UI** | **React + TypeScript + Tailwind CSS** | 高效构建双栏拖拽、虚拟滚动大目录列表、传输队列抽屉与深色主题 |
| **本地持久化** | **SQLite**（纯 Go `modernc.org/sqlite`） | 存储站点策略、传输队列、已确认连续写入水位线与提交状态机，无 CGO 负担 |
| **敏感凭据存储** | Linux Secret Service（`go-keyring`）+ **主密码加密文件降级** | 优先接入系统钥匙环；若极简 niri 环境未装 keyring 守护进程，自动降级为 Argon2id + AES-256-GCM 本地加密库 |
| **协议范围** | **专精 SFTP / SSH**，其他协议简单兼容 | 通过统一 `VFS` 接口把 SFTP/SSH 做到极致，同时预留 FTP/WebDAV/S3 适配器扩展位 |

### 1.2 首发验收平台与后续跨平台交付条件

* **首发验收平台（Phase 1 / Phase 2）**：**Linux — CachyOS / Arch Linux + niri（Wayland）**，构建命令使用 `wails build -tags webkit2_41`。
* **后续 Windows 交付条件（Phase 3+）**：
  * 补齐 Windows Credential Manager 凭据适配与降级测试；
  * 适配盘符/反斜杠路径处理及 Windows 非法文件名字符校验；
  * 补齐 WebView2 运行时检测与安装包（NSIS / MSIX）打包验证。
* **后续 macOS 交付条件（Phase 3+）**：
  * 补齐 macOS Keychain 凭据适配与 WKWebView 渲染验证；
  * 适配快捷键映射（`Cmd` 替代 `Ctrl`）与原生菜单栏习惯；
  * 补齐 Universal Binary（arm64/amd64）`.app` / `.dmg` 签名与公证流程。

---

## 2. 项目目录结构

核心引擎与 Wails UI 严格解耦，保证 `internal/core` 未来可直接复用于 CLI 或 TUI 壳子：

```text
TUU-SFTP/
├── PROJECT_PLAN.md                # 本文档
├── go.mod / go.sum
├── wails.json                     # Wails v2 构建配置
├── main.go                        # Wails 应用入口（含 Wayland 兼容启动参数）
├── app.go                         # 暴露给前端的 RPC 方法与事件广播器
├── internal/
│   └── core/
│       ├── vfs/                   # 统一虚拟文件系统抽象
│       │   ├── vfs.go             # FileSystem / Entry / FileReaderWriter 接口定义
│       │   ├── local.go           # 本地文件系统实现
│       │   └── sftp.go            # SFTP 文件系统实现（含并发管道读写）
│       ├── ssh/                   # SSH 连接管理层
│       │   ├── pool.go            # 多主机连接池、Keepalive、断线自动重连
│       │   ├── client.go          # 密码 / Keyboard-Interactive / 公私钥认证
│       │   ├── config_import.go   # ~/.ssh/config 解析导入
│       │   └── known_hosts.go     # 主机指纹校验与交互确认
│       ├── auth/                  # 认证与安全辅助
│       │   ├── keyring.go         # Secret Service + AES-256-GCM 降级凭据库
│       │   ├── ephemeral_key.go   # 内存一次性 Ed25519 密钥与远端 authorized_keys 生命周期管理
│       │   └── virtual_agent.go   # 进程内最小权限虚拟 SSH Agent（仅暴露单把临时私钥）
│       ├── transfer/              # 智能传输与断点续传引擎
│       │   ├── router.go          # 传输路由决策器（Local / SFTP / SameHost / S2S / Relay）
│       │   ├── probe.go           # A↔B 双向连通性、Exec/Pubkey 能力与 rsync 探测
│       │   ├── sftp_transfer.go   # 本地 ↔ 远程并发管道传输 + 水位线追踪 + 校验提交
│       │   ├── same_host.go       # 同主机原子重命名快路径 & Exec (cp -a) 传输
│       │   ├── s2s_direct.go      # 跨服务器 rsync 直传执行器 + 进度解析
│       │   ├── relay.go           # 降级本地内存流式中转（不落盘，复用统一校验提交）
│       │   ├── resume.go          # 连续写入水位线、完整性校验、目录拆解与二阶段移动状态机
│       │   └── queue.go           # 并发任务调度器、暂停/取消/重试与 SQLite 持久化
│       └── store/                 # SQLite 持久化层
│           ├── db.go              # 数据库初始化与迁移
│           ├── sites.go           # 站点与分组 CRUD
│           └── tasks.go           # 传输队列持久化（支持重启软件续传）
└── frontend/                      # React + TypeScript + Tailwind CSS
    └── src/
        ├── App.tsx
        ├── stores/                # 双栏状态、标签页、拖拽上下文、队列状态
        ├── components/
        │   ├── DualPane.tsx       # 左右双栏布局容器
        │   ├── FilePane.tsx       # 单栏：标签条、面包屑、工具栏、虚拟列表
        │   ├── TransferDrawer.tsx # 底部传输队列抽屉（含直传/中转模式徽标）
        │   ├── SiteManager.tsx    # 站点管理弹窗（支持导入 ~/.ssh/config）
        │   ├── HostKeyDialog.tsx  # 首次连接/指纹变更确认弹窗
        │   └── CommandPalette.tsx # Ctrl+K 快捷命令与站点跳转面板
        └── wailsjs/               # Wails 自动生成的 TS 绑定代码
```

---

## 3. 核心模块实现细节

### 3.1 统一 VFS 抽象层（`internal/core/vfs`）

UI 层和基础文件操作全部面向接口编程，屏蔽“本地”与“远程”差异，也为后续兼容 FTP / WebDAV / S3 留好边界：

```go
type EndpointKind string

const (
    EndpointLocal EndpointKind = "local"
    EndpointSFTP  EndpointKind = "sftp"
    // 预留：EndpointFTP, EndpointWebDAV, EndpointS3
)

type Entry struct {
    Name        string      `json:"name"`
    Path        string      `json:"path"`
    IsDir       bool        `json:"isDir"`
    IsSymlink   bool        `json:"isSymlink"`
    LinkTarget  string      `json:"linkTarget,omitempty"`
    Size        int64       `json:"size"`
    Mode        uint32      `json:"mode"`
    ModTimeUnix int64       `json:"modTimeUnix"`
}

type FileSystem interface {
    ID() string // 唯一标识，如 "local" 或 "sftp:<siteID>"
    Kind() EndpointKind
    List(ctx context.Context, dir string) ([]Entry, error)
    Stat(ctx context.Context, path string) (Entry, error)
    MkdirAll(ctx context.Context, path string) error
    Remove(ctx context.Context, path string, recursive bool) error
    Rename(ctx context.Context, oldPath, newPath string) error               // 纯重命名（目标存在时标准 SFTP 会报错，绝不跨设备复制）
    AtomicReplace(ctx context.Context, oldPath, newPath string) error        // 原子覆盖重命名（优先 posix-rename@openssh.com；不支持时返回 ErrUnsupported）
    OpenRead(ctx context.Context, path string, offset int64) (io.ReadCloser, error)
    OpenWrite(ctx context.Context, path string, offset int64, perm os.FileMode) (io.WriteCloser, error)
    Truncate(ctx context.Context, path string, size int64) error             // 恢复续传前截断至已确认连续水位线
    SampleHash(ctx context.Context, path string, size int64) (string, error) // 首/中/尾多段 64KB 采样 SHA-256
    FullHash(ctx context.Context, path string) (string, error)               // 全量 SHA-256（优先本地/远端 Exec sha256sum；SFTP-only 时顺序读回计算）
}
```

### 3.2 SSH 会话池与连接管理（`internal/core/ssh`）

* **认证方式（优先完善密码登录）**：
  * `ssh.Password(pwd)` + `ssh.KeyboardInteractive(...)`（很多 Linux 发行版 PAM 配置走 keyboard-interactive 而非纯 password，两者必须同时挂上）。
  * 同时支持 SSH 私钥文件（含 passphrase）、本地系统 `SSH_AUTH_SOCK` 和 `ProxyJump` 跳板机。
* **连接保活、复用与直传连接隔离**：
  * 每个站点在连接池中维护一个共享主 `*ssh.Client`，用于常规 SFTP 浏览、轻量 Exec（探测/哈希）与单机常规传输（默认 SFTP 并发参数 `UseConcurrentReads(true)`、`UseConcurrentWrites(true)`、`MaxConcurrentRequestsPerFile(64)`、`MaxPacket(32768)`）。
  * **S2S 直传专属独立连接**：由于 `golang.org/x/crypto/ssh/agent.ForwardToAgent` 在 `*ssh.Client` 连接级注册唯一的 `auth-agent@openssh.com` 处理器，无法在同一共享连接上为多个并发直传任务分别隔离不同的虚拟 Agent；因此**每个 S2S 直传任务必须为主动发起方按需建立独立的任务专属 `*ssh.Client`**，任务结束立即关闭。
  * 共享连接每 25 秒发送一次 `keepalive@openssh.com` 请求；连续失败 3 次触发自动重连，并在重连成功后通知队列恢复挂起任务。
* **主机指纹安全**：
  * 读取/维护 `~/.ssh/known_hosts`（或独立 `known_hosts` 文件）。首次连接弹窗展示 SHA-256 指纹由用户确认；若指纹变更则红字阻断并警告防中间人攻击。

### 3.3 智能传输路由器与跨服零本地中转（`internal/core/transfer`）

#### 路由决策树（逐方向独立评估直传资格）

```text
触发拖拽 / 复制 / 移动 (Source -> Target)
├── Local  ↔ Local  ──▶ 本地系统调用（同挂载点移动走纯 rename；跨挂载点或复制走暂存校验提交）
├── Local  ↔ Remote ──▶ SFTP 并发管道传输（独占 .tuu-part.<taskID> + 连续水位线续传 + 校验提交）
└── Remote ↔ Remote
    ├── 同主机且同用户
    │   ├── 移动快路径 ──▶ 纯重命名快路径（仅 SFTP Rename / PosixRename，绝不调用普通 GNU mv）
    │   └── 复制或快路径失败（含 OpenSSH 将 EXDEV 映射为通用 SSH_FX_FAILURE）
    │       ──▶ 按 §3.4.3 核验源/目标实态，确认源仍在且目标状态明确后，交回应用二阶段流程
    └── 两台不同服务器 (Server A -> Server B)
        ├── Step 1: 公共硬前提检查（保障“传输 + 校验”全程零本地中转）
        │   ├── A 与 B 均支持 SSH Exec
        │   ├── A 与 B 均已安装 rsync
        │   └── A 与 B 均具备远端全量 SHA-256 哈希能力（sha256sum / shasum -a 256 / openssl dgst -sha256）
        │   ──▶ 以上任一不满足 ──▶ 直接降级 Relay（避免校验阶段 SFTP 读回消耗本机带宽）
        ├── Step 2: 逐方向评估直传资格（Push 不满足或失败时，继续评估 Pull）
        │   ├── 评估方向 1 — Push（A 主动连 B）：
        │   │   ├── B 已开启站点开关 allow_s2s_ephemeral_key
        │   │   ├── B 支持 PubkeyAuthentication 且 authorized_keys 可写
        │   │   └── A → B SSH 端口连通探测通过（超时 3s）
        │   │   ──▶ 全部满足则选 Push（临时公钥写 B；为 A 建立任务独立 SSH 连接挂载虚拟 Agent）
        │   ├── 评估方向 2 — Pull（B 主动连 A，Push 不可用时继续判断）：
        │   │   ├── A 已开启站点开关 allow_s2s_ephemeral_key
        │   │   ├── A 支持 PubkeyAuthentication 且 authorized_keys 可写
        │   │   └── B → A SSH 端口连通探测通过（超时 3s）
        │   │   ──▶ 全部满足则选 Pull（临时公钥写 A；为 B 建立任务独立 SSH 连接挂载虚拟 Agent）
        │   └── 两方向均不满足 ──▶ 降级本地内存流式中转 (Relay，不落盘)
        └── Step 3: 任务独立 SSH 连接 + 虚拟 Agent 执行 rsync 写入应用暂存路径，由应用统一校验并提交
```

#### 重点：针对“主要使用密码登录”的跨服直传授权与隔离边界

> [!IMPORTANT]
> **明确移除 `SSH_ASKPASS` 方案**：把服务器 B 的登录密码交给服务器 A 上的进程存在明显的横向凭据泄露风险，因此**不纳入默认实现**。当 Push 与 Pull 两个方向均无法满足临时公钥直传前提时，统一降级走本地内存流式中转。

当两端服务器主要使用密码登录时，跨服直传采用**按站点显式授权 + 限时受限一次性公钥 + 任务独立连接虚拟 SSH Agent**：

1. **按站点显式开启授权（默认关闭）**
   * 每个站点配置中提供独立开关 `allow_s2s_ephemeral_key`（默认 `false`），用户开启或首次触发直传时弹出明确知情确认，告知“将在被连接主机 `~/.ssh/authorized_keys` 临时写入一条限时受限公钥并在传输结束后自动移除”。
   * Push 方向被连接端（B）未授权时，不直接放弃，而是继续评估 Pull 方向被连接端（A）是否已授权；未授权的站点绝不修改其 `authorized_keys`。
2. **限时且受限的一次性 Ed25519 公钥（服务端强制失效）**
   * Go 后端在**本地内存**生成临时 Ed25519 密钥对（私钥绝不落盘到本机或任一远程服务器）。
   * 通过被连接端的已有 SSH 会话，确认 `~/.ssh`（`0700`）与 `authorized_keys`（`0600`）可写后，追加一条由 OpenSSH 服务端原生强约束的公钥：
     ```text
     restrict,expiry-time="<YYYYMMDDHHMMSS>",command="..." ssh-ed25519 <PUBKEY> tuu-sftp-ephemeral-<taskID>-<expUnix>
     ```
     * `restrict`：禁用端口转发、X11、Agent 转发与 PTY。
     * `expiry-time`（OpenSSH 7.7+ 原生支持）：设定短有效期（如默认 30 分钟，大文件长传输可在活跃期间滚动续期/按需配置），**即便传输途中突发断网或进程强杀导致无法立即删除该行，到期后 `sshd` 也会自动拒绝认证**。
     * `command="..."`：将公钥用途严格限定为校验 `$SSH_ORIGINAL_COMMAND` 仅放行受控 `rsync --server`（或 `rrsync` 路径受限命令），拒绝任意 Shell 执行。
3. **任务独立 SSH 连接 + 隔离虚拟 SSH Agent**
   * 为避免 `agent.ForwardToAgent` 在共享 `*ssh.Client` 上的通道处理器冲突（同站点并发两个直传任务会互相覆盖或串用密钥），**每个直传任务为主动发起方单独拨号建立一条独立 `*ssh.Client`**。
   * 在该任务专属连接上注册仅包含本任务单把临时私钥的隔离内存 Agent，并附带严格符合 OpenSSH `known_hosts` 格式的临时 `UserKnownHostsFile`（写入已验证的对端主机名、端口与完整主机公钥：`host keytype base64-pubkey`，非 22 端口为 `[host]:port keytype base64-pubkey`，配合 `StrictHostKeyChecking=yes`）；任务结束立即销毁虚拟 Agent 并关闭该专属连接。
4. **清理与恢复机制**
   * 正常完成或用户取消时，`defer` 立即删除含 `tuu-sftp-ephemeral-<taskID>` 标记的行、临时 `known_hosts` 并关闭任务专属 SSH 连接。
   * 若因断网/崩溃未能即时清理：先由 `expiry-time` 保证凭据到期失效；后续客户端重新连上该站点时，自动扫描并清理所有已过期的 `tuu-sftp-ephemeral-*` 残留行。

#### 跨服直传 `rsync` 暂存路径、发布管线与跨模式切换规则

* **所有远端路径参数必须严格做 POSIX Shell 单引号安全转义**（`'` → `'\''`），杜绝文件名含空格、引号、`$()`、`&` 等字符导致命令注入。
* **`rsync` 仅负责写入应用自己的任务独占暂存路径，绝不直接覆盖正式目标路径**：
  * 实测验证：`rsync --partial --partial-dir=...` 在命令退出码为 `0` 时会立刻替换传给它的目标路径并清理 `--partial-dir`；若直接传正式 `<DST_PATH>`，应用将来不及在发布前做 §3.4 的完整性校验与状态机落盘。
  * 因此，应用先在目标目录创建任务独占暂存目录 `<DST_DIR>/.tuu-stage.<taskID>/`，让 `rsync` 输出到该暂存路径下（同时保留 `--partial-dir` 以支持 `rsync` 中断续传，且移除与 `--partial-dir` 冲突的 `--append-verify`）：
    ```bash
    # 在主动方执行（以正向 Push 为例；暂存与断点目录均按 taskID 独占）
    echo "$$"; exec rsync -a --partial --partial-dir='.tuu-partial.<taskID>' --info=progress2 \
      -e "ssh -p <B_PORT> -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile='<TMP_KH>'" \
      -- '<SRC_PATH>' '<B_USER>@<B_HOST>:<DST_DIR>/.tuu-stage.<taskID>/<REL_TARGET>'
    ```
  * 解析首行输出获取远端 PID，取消任务时通过独立 Exec Channel 精准发送 `kill -TERM <PID>` 终止进程，防止孤儿进程残留；正则解析 `--info=progress2` 的 `\r` 行实时推送进度给前端。
  * **目录直传按文件粒度执行并逐文件发布**（同一目录任务复用其独占的独立 SSH 连接、虚拟 Agent 与一次性临时公钥，无需逐文件重连或重写公钥）：按子文件清单逐个执行 `rsync` 写入 `.tuu-stage.<taskID>/<REL_TARGET>` → 返回退出码 `0` 后立即对该文件执行 §3.4 的「远端全量 SHA-256 校验 → 持久化 `committing` 意图 → 原子覆盖重命名（或备份交换）至正式 `<DST_PATH>` → 落盘 `target_committed` / `done`（移动任务则执行源版本校验与删源）」→ 全部完成后清理 `.tuu-stage.<taskID>/` 与 `.tuu-partial.<taskID>/`。
* **无 `rsync` 时的策略（不再使用 `tar | ssh` 直接解包）**：
  * `tar` 直接解包会绕过逐文件暂存与校验后原子提交的规范，中断后易残留半截文件。
  * 因此只要任一端缺少 `rsync`，统一**按文件粒度自动降级为本地内存流式中转（Relay）**，完整复用 §3.4 的独占临时文件 + 连续水位线续传 + 校验提交机制。
* **跨模式切换时的半成品复用与重传规则（兑现“只重传当前文件”）**：
  * **同模式续传**（S2S `rsync` → S2S `rsync`；或 Relay → Relay）：复用当前未完成文件的暂存半成品继续续传（`rsync` 复用 `.tuu-stage.<taskID>/` 与 `.tuu-partial.<taskID>/`，Relay 复用 `.tuu-part.<taskID>` + `committed_offset`）。
  * **跨模式切换**（如 S2S `rsync` 中断后因网络阻断或站点策略变化切换为本地中转 Relay，或反之）：**严禁跨模式复用另一引擎的半成品**。由于按文件粒度直传并在单文件完成后即刻提交，同目录中已提交为 `done` 的文件全部跳过；若未来引入多文件合批直传优化，在清理旧暂存目录前也必须先扫描 `.tuu-stage.<taskID>/` 对已完整到达并通过全量校验的文件执行提交记 `done`，最终仅清理并从 `offset = 0` 重传当前未完成的单个文件。

---

### 3.4 全模式断点续传、完整性校验与移动提交规范（`internal/core/transfer/resume.go`）

所有传输任务均在本地 SQLite（`transfer_tasks` / `transfer_items`）中持久化，支持**暂停、断网重连、关闭软件重启后继续续传**，且 SFTP / Relay / S2S `rsync` 三种路径最终统一收口到同一套发布与崩溃恢复状态机。

#### 1. 任务独占临时文件 + 已确认连续写入水位线（解决并发写空洞问题）

> [!WARNING]
> **`pkg/sftp` 开启 `UseConcurrentWrites` 时，绝不能用远端 `.tuu-part` 的文件长度作为续传偏移！**
> 并发写入允许后面的数据块先写入成功，导致文件 `size` 已经增长但中间仍存在未写入的稀疏空洞（zero-hole）；若按文件长度续传且只查字节数，会造成静默文件损坏。

实现规范如下：
1. **任务独占临时文件**：SFTP 上传/下载与本地中转均写入 `<目标文件名>.tuu-part.<taskID>`（S2S `rsync` 写入 `.tuu-stage.<taskID>/`），避免不同任务竞争同一临时文件；验证通过前绝不触碰目标正式路径。
2. **维护已确认连续写入水位线（`committed_offset`）**：
   * 写入端在内存中维护有序分片完成区间表（Range Tracker / Bitmap），仅当 `[0, watermark)` 范围内的**所有分片均已收到写成功确认（ACK）**，才将 `committed_offset` 推进至 `watermark`，并按节流间隔（如每 500ms 或每 4MB）原子持久化到 SQLite。
   * **恢复续传时，只信任 SQLite 中持久化的 `committed_offset`**：
     * 对比远端 `.tuu-part.<taskID>` 的实际 `stat.Size`：若 `stat.Size < committed_offset`（外部被删/截断），重置 `committed_offset = 0` 重传；
     * 若 `stat.Size >= committed_offset`，先调用 `Truncate(committed_offset)` 裁掉上次乱序并发写入在水位线之后的尾部碎片，再严格从 `committed_offset` 继续并发写入。

#### 2. 续传前校验、提交前完整性校验与原子覆盖约定

* **续传前源文件快照校验（防源文件已变更）**：
  * 任务创建时记录源文件版本快照：`source_size`、`source_mtime`、`source_sample_hash`（首/中/尾各 64KB 采样 SHA-256），移动任务额外记录 `source_full_hash`（可在流式读源阶段边读边算并落盘，避免重复读源）。
  * 恢复续传前重新采样比对；若源文件已变动，暂停并提示用户选择「重新从头传输」或「跳过」，绝不盲目拼接。
* **提交前完整性校验（按任务类型持久化校验等级与期望值）**：
  * 进入 `committing` 状态前，必须在 SQLite `transfer_items` 中持久化该文件的 **`verify_mode`（`full_sha256` 或 `sample_sha256`）**、**`expected_digest`（对应模式的期望摘要值）** 以及 `source_size`，确保崩溃恢复时始终有与原校验等级一致的核对依据。
  * **移动任务（Move，涉及自动删源）— 强制 `verify_mode = full_sha256`**：
    * 抽样校验可能漏掉未采样区间的中间损坏，**绝对不允许仅凭抽样校验就自动删除源文件**。
    * 支持本地读取或远端 SSH Exec（`sha256sum` / `shasum -a 256` / `openssl dgst -sha256`）时走远端全量计算；**纯 SFTP-only 环境下，必须通过 SFTP 顺序读回目标暂存文件计算全量 SHA-256**，与 `expected_digest` 100% 匹配后才允许提交并进入删源阶段（UI 明确显示“全量校验中”）。
  * **普通复制任务（Copy，不删源）— 分级校验与明确保证边界**：
    * 本机或远端支持远端全量哈希时，默认使用 `verify_mode = full_sha256`；
    * 纯 SFTP-only 下默认使用 `verify_mode = sample_sha256`（`committed_offset == source_size` + 目标 `stat.Size == source_size` + 首/中/尾各 64KB 抽样 SHA-256），并在设置与文档中**明确其保证范围**：可拦截断流、截断、并发水位线错位与首中尾空洞，但不覆盖未采样区间的远端静默比特翻转；同时提供“SFTP-only 复制也启用顺序读回全量校验”选项供高可靠场景开启。
* **目标已存在时的覆盖提交约定（处理缺少 `PosixRename` 的服务器）**：
  * 冲突策略为「覆盖」且目标正式路径已存在时：
    1. **优先原子覆盖**：调用 `pkg/sftp` 的 `PosixRename`（OpenSSH `posix-rename@openssh.com` 扩展）一步原子替换目标正式文件。
    2. **服务器不支持 `PosixRename` 时的安全降级（Backup-Swap）**：
       * 持久化标记 `backup_path = <目标名>.tuu-bak.<taskID>`；
       * 将旧目标文件 `Rename` 为 `.tuu-bak.<taskID>` → 将暂存文件 `Rename` 为正式目标名；
       * 若第二步失败，立即将 `.tuu-bak.<taskID>` 还原回正式目标名；
       * 若第二步成功并持久化 `target_committed` 后，再删除 `.tuu-bak.<taskID>`（崩溃恢复时依据 `.tuu-bak.<taskID>` 与数据库状态完成回滚或清理），并在任务日志中注明已走非原子备份交换提交。

#### 3. 目录递归传输与移动（Move）操作的抗崩溃提交状态机

* **同主机移动快路径与通用失败降级规则（禁用普通 GNU `mv`，不依赖特定 `EXDEV` 错误码）**：
  * 普通 GNU `mv` 遇到跨文件系统时会自动静默回退为“复制并删除源文件”，会绕过应用的校验与提交状态机；且实测 OpenSSH `sftp-server` 会将内核 `EXDEV` 映射为通用 SFTP 状态码 **`SSH_FX_FAILURE`**。
  * 因此同主机移动快路径**仅允许调用纯重命名操作**（SFTP `Rename` / `PosixRename`）。当快路径返回失败时，按以下确定规则处理：
    1. 若为明确不可恢复错误（`SSH_FX_PERMISSION_DENIED` 权限不足、`SSH_FX_NO_SUCH_FILE` 源或目标父目录不存在）→ 直接报错失败，不降级复制；
    2. 若返回通用 `SSH_FX_FAILURE` 或操作不支持 → 分别 `Stat` 核验源路径与目标路径实态：
       * 若源已消失或目标状态异常不明 → 中止并报错交人工确认，绝不盲目覆盖或重试复制；
       * 仅当确认**源路径仍在、目标父目录存在、且目标路径状态符合冲突策略**（目标不存在，或冲突策略明确允许覆盖）时，才正式转入下方应用二阶段移动流程（支持 Exec 时可额外通过 `stat -c %d` 辅助记录跨设备日志）。
* **完整状态机（覆盖所有崩溃窗口）**：
  ```text
  pending ─▶ transferring ─▶ verifying ─▶ committing ─▶ target_committed ─▶ quarantining_source ─▶ deleting_source ─▶ done
                                              │                 │                    │                    │
                                    (先落盘提交意图与         (仅复制任务         (先落盘隔离路径，      (隔离文件全量
                                     verify_mode/digest)      直接转 done)         再隔离重命名)         SHA-256 复核后删)
  ```
* **逐个崩溃窗口的幂等恢复规则**：
  1. **提交前中断（`pending` / `transferring` / `verifying`）**：
     * 目标正式路径尚未被修改，源文件完全未动；恢复时按 §3.4.1 续传、校验并推进至 `committing`。
  2. **崩溃窗口 A — 重命名/备份交换中途崩溃（重启时 DB 停在 `committing`）**：
     * 因为在调用 `PosixRename` / Backup-Swap **之前**已先落盘 `committing` 意图、`backup_path` 以及 `(verify_mode, source_size, expected_digest)`，重启恢复时按磁盘实态判断：
       * **场景 A1（暂存文件仍在，正式路径尚未发布；含“旧目标已移至 `.tuu-bak.<taskID>` 但新目标尚未重命名到正式路径”的中断）**：重新按 `verify_mode` 校验暂存文件并执行重命名至正式目标路径；若恢复失败或用户取消，则立即将 `.tuu-bak.<taskID>` 还原回正式目标路径，绝不丢失原有目标文件；
       * **场景 A2（暂存文件已消失且正式目标路径存在）**：**严格按该任务记录的 `(verify_mode, source_size, expected_digest)` 对正式目标文件重新核对**（全量复制与移动核对全量 SHA-256；SFTP-only 快速复制核对 `source_size` 与对应抽样 SHA-256）：
         * 核对一致 → **先持久化推进状态至 `target_committed`（复制任务先持久化 `done`），再清理可能残留的 `.tuu-bak.<taskID>`**（统一遵循「先落盘、后清理备份」）；
         * 核对不一致 → 标记 `failed` 交由人工确认（保留 `.tuu-bak.<taskID>` 供恢复），绝不误判提交成功。
  3. **崩溃窗口 B 与删源前 TOCTOU 竞态防控（`target_committed` / `quarantining_source` / `deleting_source`）**：
     * **明确并发前提**：SFTP 与 POSIX 均不提供原子的 `unlink_if_hash_matches(path, hash)` 原语，因此**自动删源前提是源路径在移动期间无外部并发写入或替换**；在无法保证源路径独占的高并发共享目录或用户开启“保守移动模式（不自动删源）”时，保留源文件并标记 `completed_source_retained` 提示用户手动确认清理。
     * **恢复与删源流程（同时检查原路径与隔离路径，删前一律全量 SHA-256 复核）**：
       * 第一步：核验正式目标文件存在且满足 `verify_mode = full_sha256` 全量校验（同时清理可能残留的 `.tuu-bak.<taskID>`）。
       * 第二步：同时 `Stat` 检查 **原路径 `srcPath`** 与 **隔离路径 `quarantine_path`（`<源名>.tuu-del.<taskID>`）**：
         * **情况 1（`quarantine_path` 存在）**（例如崩溃发生在隔离重命名后、写 `deleting_source` 前）：
           1. **对 `quarantine_path` 执行全量 SHA-256 复核**，与任务记录的 `expected_digest` 比对；
           2. 匹配原文件版本 → 落盘 `deleting_source` → 删除 `quarantine_path` → 落盘 `done`；
           3. 不匹配（说明在隔离重命名前源路径已被新文件替换）→ **绝不删除！**在 `srcPath` 为空时将 `quarantine_path` 还原回 `srcPath`（若 `srcPath` 已有新文件则保留 `quarantine_path` 并展示路径），标记 `completed_source_changed` 告警。
         * **情况 2（`quarantine_path` 不存在，且 `srcPath` 也不存在）**（上次崩溃发生在删除隔离文件成功后、写 `done` 前）：
           * 因目标正式文件已在第一步核验完整，且原路径与隔离路径均已清空，安全推进状态为 `done`。
         * **情况 3（`quarantine_path` 不存在，但 `srcPath` 仍在）**：
           1. **先落盘持久化 `quarantine_path` 与状态 `quarantining_source`**（意图先行）；
           2. 将 `srcPath` 纯重命名（不覆盖）为 `quarantine_path`（若无法隔离则保留源文件并标记 `completed_source_retained` 提示用户处理）；
           3. 转入**情况 1**：对 `quarantine_path` 执行**全量 SHA-256 复核**，通过后落盘 `deleting_source` → 删除 `quarantine_path` → 落盘 `done`。
* **目录拆解与冲突策略**：
  * 拖拽文件夹时先扫描生成子文件清单写入 `transfer_items`，每个子文件独立运行上述状态机；恢复时已标记 `done` 的文件直接跳过；目录移动时仅当该目录下所有子文件均安全 `done`（且无 `completed_source_changed` 或新增未跟踪文件）后，才清理空源目录。

---

## 4. UI 与交互设计细节（面向 niri / Wayland 优化）

### 4.1 界面布局
* **极简顶部栏**：快速连接输入框、站点管理器按钮、`Ctrl+K` 命令搜索入口、设置按钮。
* **核心双栏区（50% / 50% 可拖拽调节比例）**：
  * 左右两栏完全对等，每栏支持 **多标签页**（每个标签可独立是“本地”或任意“远程主机”）。
  * 栏内顶部：站点状态灯（绿/黄/红）+ 可点击/可编辑面包屑路径栏 + 刷新/新建目录/显示隐藏文件/过滤框。
  * 栏内主体：虚拟滚动文件表（万级文件不卡顿），列含名称、大小、权限（`rwxr-xr-x`）、修改时间。
* **底部可折叠传输队列抽屉**：
  * 每个任务卡片清晰展示：**传输模式徽标**（`⚡ 直传 A→B` / `⚡ 反向直传 B←A` / `⚡ 同机秒移` / `🔄 本地中转` / `↑↓ SFTP`）、进度条、实时速率、ETA、暂停/继续/取消按钮。
  * 内置可展开的「传输日志」标签，方便排错查看实际探测与连接信息。

### 4.2 拖拽与键盘流交互
* **跨栏拖拽预览**：将左栏文件拖到右栏悬停时，悬浮提示直接预览目标路径及预计路由方式（例如：`复制到 Server-B:/data（预计服务器直传）`）。
* **全键盘快捷键**（契合 niri 平铺工作流）：
  * `Tab`：切换左 / 右焦点栏
  * `Ctrl+T` / `Ctrl+W`：新建 / 关闭当前栏标签页
  * `Ctrl+K`：打开快速站点连接与命令面板
  * `Ctrl+L`：聚焦地址栏输入路径
  * `F2`：重命名；`F5`：复制到对侧栏；`F6`：移动到对侧栏；`F7`：新建文件夹；`Delete`：删除
  * `Enter` / `Backspace`：进入目录 / 返回上级
  * 可选开启 Vim 导航模式（`j`/`k` 上下、`h`/`l` 返回/进入）

### 4.3 Wayland / niri 适配要点
* 构建时显式启用 `-tags webkit2_41` 适配 CachyOS 最新 WebKit2GTK。
* 启动入口自动检测 Wayland 环境变量，必要时提供配置开关处理 WebKitGTK DMABUF 渲染兼容问题（如 `WEBKIT_DISABLE_DMABUF_RENDERER=1` 选项），防止部分显卡在 niri 下白屏或闪烁。
* 默认提供高对比度暗黑主题，与平铺窗口边框自然融合，不依赖系统标题栏装饰也能完整操作。

---

## 5. 分阶段开发里程碑与验收标准

### Phase 1：基础双栏与可靠 SFTP 断点续传 MVP（首发平台：CachyOS / niri）
* **交付内容**：
  * Wails v2（`-tags webkit2_41`）+ React/TS/Tailwind 工程骨架，在 CachyOS + niri 下编译运行通过。
  * SQLite 站点管理（含 S2S 授权策略字段）+ 凭据存储（Secret Service + AES-256-GCM 降级）+ `~/.ssh/config` 导入。
  * 双栏多标签文件浏览（Local + SFTP）及基础文件操作（新建/纯重命名/删除/权限查看/拖拽）。
  * 本地 ↔ 远程 SFTP 并发管道传输、任务独占临时文件（`.tuu-part.<taskID>`）、`committed_offset` 连续水位线持久化、`Truncate` 恢复、分层完整性校验（含 SFTP-only 移动全量顺序读回校验）、`PosixRename` / Backup-Swap 覆盖提交与完整抗崩溃移动状态机。
* **验收标准**：
  * 能流畅浏览含 5,000+ 文件的远程目录；
  * **并发写入中断恢复用例**：开启 `UseConcurrentWrites` 上传大文件，在写入中途强制断连/杀进程（制造乱序写入尾部超出水位线），重启后按 `committed_offset` 截断并续传，最终提交文件全量 SHA-256 与源文件 100% 一致；
  * **快速复制 `committing` 恢复用例**：SFTP-only 快速复制（`verify_mode = sample_sha256`）在重命名后、写 `done` 前崩溃，重启按持久化的 `(verify_mode, source_size, expected_digest)` 核对正式目标并正确收敛；
  * **同机跨设备通用失败降级用例**：在 OpenSSH SFTP 跨文件系统移动返回通用 `SSH_FX_FAILURE` 时，验证核验源/目标实态后正确降级走二阶段流程（且权限错误等不可恢复失败不降级）；
  * **移动全崩溃窗口与删源竞态验收**：
    1. 目标重命名**前**中断 → 恢复后完成提交并删源，不丢源；
    2. 目标重命名**后**、SQLite 写入 `target_committed` **前**强制中断 → 重启依据 `committing` 意图核验目标全量哈希，先落盘 `target_committed` 再清理备份并继续删源；
    3. 隔离重命名**后**、SQLite 写入 `deleting_source` **前**强制中断 → 重启同时检查原路径与 `quarantine_path`，发现隔离文件仍在时执行全量 SHA-256 复核后再删除，绝不提前标记 `done`；
    4. 删源**后**、SQLite 写入 `done` **前**强制中断 → 重启核验目标完整且原路径与隔离路径均已不存在，直接收敛为 `done`；
    5. **校验通过后、发出隔离重命名前**替换源路径为新文件（测试钩子注入）→ 隔离后全量 SHA-256 复核拦截到版本变化，还原/保留新文件并告警，绝不静默删错新文件；
  * **SFTP-only 移动与覆盖恢复验收**：SFTP-only 移动通过顺序读回全量校验后再删源；不支持 `PosixRename` 时覆盖已有目标走 Backup-Swap，并专项覆盖「旧目标已移到 `.tuu-bak.<taskID>`、新目标尚未发布到正式路径时中断」的恢复与回滚用例。

### Phase 2：核心杀手锏 — 双栏远程零本地中转（S2S 直传）
* **交付内容**：
  * 同主机移动纯重命名快路径（仅 SFTP `Rename` / `PosixRename`，按通用失败核验规则安全降级，禁用普通 GNU `mv`）。
  * 站点级 `allow_s2s_ephemeral_key` 显式授权开关与逐方向能力探测（校验双端 Exec、`rsync` 与远端全量 SHA-256 哈希能力；Push 不可用时继续评估 Pull）。
  * 限时受限一次性 Ed25519 公钥（`restrict,expiry-time=...,command=...`）+ **任务专属独立 SSH 连接与隔离虚拟 SSH Agent** + 临时 `known_hosts` 校验 + 恢复连接自动清理残留行。
  * 按文件粒度（复用单次目录任务的独立连接与临时公钥）执行 `rsync` 写入 `.tuu-stage.<taskID>/`（配合 `--partial-dir='.tuu-partial.<taskID>'`），逐文件由应用完成远端全量校验、原子提交与状态机推进。
  * 两方向均不满足直传前提（含任一端缺少远端全量哈希工具）时的本地内存流式中转降级，以及跨模式切换时的半成品清理/单文件重传机制。
* **验收标准**：
  * **全流程零本地中转验收（含校验与提交阶段）**：两台仅配了密码登录且具备远端全量哈希能力、已开启 S2S 授权的远程服务器分居左右栏，拖拽大文件时统计**从传输启动、远端全量 SHA-256 校验，到正式目标原子提交完成的全程本机网络流量**，确认全程接近 0（仅控制信令与文本摘要），速率跑满服务器间带宽；
  * **仅 Pull 可用验收**：当 Push 方向不可用（如 B 未授权或 A→B 端口阻断），但 A 已授权且 B→A 畅通时，路由器自动切换为 Pull 直传并顺利完成；
  * **同站点双直传任务并发验收**：同站点（同一源/目标对）同时发起两个 S2S 直传任务，各自使用独立 SSH 连接与隔离虚拟 Agent，互不干扰、无处理器冲突且各自临时公钥独立清理；
  * **临时公钥安全与断网验收**：正常完成/取消时立即清理被连接机临时公钥；模拟传输中途断网/强杀时，验证临时公钥带 `expiry-time` 到期后服务端自动拒绝认证，且恢复连接后客户端自动清理过期标记行；
  * **降级与目录跨模式切换验收**：SFTP-only、未授权站点、缺少 `rsync`、缺少远端全量哈希工具或双向互通阻断时自动走本地中转；目录直传中途降级为本地中转时，此前已逐文件提交为 `done` 的文件全部跳过，仅清理并重传当前未完成的单个文件；
  * **跨主机移动崩溃窗口与删源竞态验收**：覆盖跨机移动在提交前、重命名后写 `target_committed` 前、删源后写 `done` 前以及校验后删源前源路径被新文件替换四个场景。

### Phase 3：体验打磨、协议扩展与跨平台交付
* **交付内容**：
  * 远程文件直接调用本地编辑器（监听保存自动回传）。
  * 双栏目录对比与单向/双向同步视图。
  * 快捷命令面板（`Ctrl+K`）、自定义快捷键、Vim 模式与多套主题。
  * 简单兼容扩展：在 `vfs` 层接入基础 FTP / WebDAV 适配器。
  * 按 §1.2 交付条件完成 **Windows** 与 **macOS** 平台适配与打包验收。

---

## 6. 关键边界条件与风险防控

1. **Shell 注入与特殊文件名**：所有通过 SSH Exec 拼接的路径、用户名、主机名一律严格 POSIX 单引号转义，绝不直接字符串拼接。
2. **并发写入空洞防线**：严禁以目标临时文件长度推导续传起点，始终以 SQLite 持久化的 `committed_offset` 截断续传，并在原子提交前执行完整性校验。
3. **临时公钥有效期与残留治理**：仅在站点显式开启授权时写入 `authorized_keys`，强制携带 `restrict,expiry-time=...,command=...`；异常断网靠服务端到期自动失效兜底，恢复连接后自动扫描清理过期 `# tuu-sftp-ephemeral-*` 标记行。
4. **软链接循环与跨设备移动**：递归扫描目录时默认不跟随指向目录的符号链接（防死循环）；同机移动遇 `EXDEV` 自动切入二阶段提交状态机。
5. **远端磁盘空间不足**：传输前可选通过 SFTP `statvfs` 扩展或 `df` 预检目标可用空间，空间不足提前报错而非写满磁盘。
6. **极简 Wayland 桌面无 Keyring**：niri 用户常未安装 `gnome-keyring` / `kwallet`，凭据模块启动时自动探测 Secret Service 可用性，不可用时无缝引导设置本地主密码加密存储，避免启动崩溃。
