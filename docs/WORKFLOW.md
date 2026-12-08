# SuoX 开发与发布工作流规范

本文档约定双梭（SuoX）的日常开发、分支同步、预发布检查、构建打包与 GitHub Release 流程，确保每次公开发布与 `internal/core/update` 的应用内更新机制严格兼容。

## 1. Git 远端、分支与 Worktree 规范

- **公开远端**：统一命名为 `public`，指向 `https://github.com/phyrevue/SuoX.git`。
- **主分支 `main`**：直接跟踪 `public/main`，只接受已通过检查、可公开发布的干净提交。
- **历史归档分支 `legacy/tuu-sftp`**：仅保存在本地用于回溯改名前的旧提交，**不设置上游，永不推送到 `public`**。
- **日常开发分支**：每次改动从最新的 `main` 切出短生命周期分支：
  - 功能开发：`feat/<topic>`
  - 问题修复：`fix/<topic>`
  - 文档或工程维护：`chore/<topic>`
- **干净检出（Worktree）**：
  - 发布打包脚本 `scripts/package-release.sh` 会自动基于目标提交创建临时 detached `git worktree` 进行构建与测试，打包结束后自动清理，避免工作区里未提交或本地临时文件混入运行包。
  - 若需要长期保留一份只读的公开分支对照目录，可执行 `make worktree-public`（默认检出到已忽略的 `.worktrees/public`）。

```sh
# 开始一项新改动
git fetch public --tags
git switch main
git pull --ff-only public main
git switch -c fix/<issue-name>
```

## 2. 日常修改与复测

1. **先复现，再修改**：先写出稳定复现步骤或自动化回归测试，再改动对应模块。
2. **传输与快照类改动必查清单**：
   - 源文件是否完整保留（普通复制不改源文件；移动任务必须在目标全量 SHA-256 校验通过后再处理源文件）。
   - 临时文件是否清理（`.tuu-part.*` 分片、临时 `known_hosts`、临时公钥与本机 staging 文件在成功/失败/取消路径下均无残留）。
   - 失败重试、暂停续传、跨服直传失败回退到本机中转、远端 DNS 回退 IP 是否正常。
   - SSH 主机密钥校验是否仍然严格生效，未引入弱化或绕过。
3. **提交前统一跑预检**：

```sh
make check
```

该命令依次执行：
- `scripts/version.sh check`：检查版本号格式与多文件一致性。
- `scripts/prepublish-check.sh`：扫描私钥、令牌、本地用户目录路径与敏感文件（`.db`、`.env`、`vault.enc`、`known_hosts` 等）。
- `npm --prefix frontend run build && npm --prefix frontend test`
- `go test -tags webkit2_41 ./...`

> 跨服直传集成测试依赖本机的 `sshd`、`sftp-server` 和 `rsync`。

## 3. 版本号同步规范

运行时版本号由 `app_update.go` 通过 `//go:embed wails.json` 读取，因此 `wails.json` 是运行时唯一真源。发布新版本时统一使用脚本同步以下 4 处，不要手工零散修改：

- `wails.json`（`info.productVersion`）
- `frontend/package.json`（`version`）
- `frontend/package-lock.json`（根 `version` 与 `packages[""].version`）
- `README.md`（Linux 安装命令中的 `SuoX-X.Y.Z-linux-amd64` 示例）

```sh
make version-set VERSION=0.1.5
git diff
```

版本号必须严格满足 `X.Y.Z`（无前导零，不含 `-rc`/`-beta` 后缀），与 `internal/core/update/update.go` 的正式版解析规则一致。

## 4. 标准发布流程（本地构建 + `gh` 草稿发布）

### 第 1 步：合入 `main` 并完成版本提交

```sh
git switch main
git merge --ff-only <your-branch>   # 或 squash/rebase 后快进合入
make version-set VERSION=0.1.5
make check
git add -A
git commit -m "Release v0.1.5: <简要说明>"
```

### 第 2 步：从干净 Worktree 构建并自检运行包

```sh
make release-package
```

脚本会在独立的临时 detached worktree 中基于当前 `HEAD` 提交执行：
1. 版本与隐私扫描；
2. `npm --prefix frontend ci`、`npm run build`、`npm test` 与 `go test -tags webkit2_41 ./...`；
3. `go build -trimpath -tags 'desktop,production,webkit2_41'` 构建生产二进制；
4. 生成 `THIRD-PARTY-LICENSES.txt`，并打包 `SuoX-X.Y.Z-linux-<arch>.tar.gz` 与 `SHA256SUMS` 到 `build/release/vX.Y.Z/`；
5. 自动按应用内更新契约校验 `SHA256SUMS`、tar 内可执行文件路径、64 位 ELF 架构，并在本地记录 `.built-commit`（不会上传到 GitHub）。

### 第 3 步：推送分支、标签并创建 Release 草稿

先演练检查将执行的命令：

```sh
make release-draft-dry
```

确认无误后推送并创建草稿（可选用 `NOTES=path/to/notes.md` 指定发布说明）：

```sh
make release-draft
# 或带自定义发布说明：
make release-draft NOTES=/tmp/release-notes.md
```

脚本会强制校验：
- 当前位于干净的 `main` 分支；
- `build/release/vX.Y.Z/` 里的运行包是由当前 `HEAD` 提交构建的，且通过 `sha256sum -c`；
- 在 `HEAD` 上创建带注释的 `vX.Y.Z` 标签；
- 推送 `main` 与 `vX.Y.Z` 到 `public`；
- 通过 `gh release create --draft` 上传 `SuoX-X.Y.Z-linux-<arch>.tar.gz` 和 `SHA256SUMS`，**不会自动公开发布**。

### 第 4 步：核对附件并公开发布

1. 打开草稿页核对版本说明、标签指向提交、压缩包名称与 `SHA256SUMS`：
   ```sh
   gh release view v0.1.5 --repo phyrevue/SuoX --web
   ```
2. 确认无误后公开发布：
   ```sh
   gh release edit v0.1.5 --repo phyrevue/SuoX --draft=false
   ```

### 第 5 步：用旧版验证应用内更新

使用**上一个正式版本**的可写 `suox` 二进制启动（不要先用 `make install-local` 覆盖掉用于验收的旧版）：
1. 打开「设置 → 软件更新 → 检查更新」，确认识别到 `vX.Y.Z`。
2. 点击「下载并安装」，确认校验 `SHA256SUMS` 并原子替换成功。
3. 重启 `suox`，确认版本已升级为 `X.Y.Z`，且原有站点、钥匙环密码与传输记录正常。

## 5. 应用内更新硬性契约

`internal/core/update` 对 GitHub Release 资产做了严格校验，任何一项不匹配都会导致旧版拒绝升级：

| 项目 | 硬性要求 |
|---|---|
| Release 状态 | 必须为已发布的正式版（非 draft、非 prerelease） |
| Tag 格式 | `vX.Y.Z`，且 `X.Y.Z` 与 `wails.json` 中 `info.productVersion` 完全一致 |
| 运行包文件名 | `SuoX-X.Y.Z-linux-amd64.tar.gz`（arm64 对应 `linux-arm64`） |
| 压缩包内路径 | 必须精确存在唯一文件条目 `SuoX-X.Y.Z-linux-<arch>/suox`（无 `./` 前缀） |
| 校验文件 | 文件名必须为 `SHA256SUMS`，内容为 `<64位小写sha256>  SuoX-X.Y.Z-linux-<arch>.tar.gz`（无目录前缀、无重复行） |
| 二进制格式 | 64 位 Linux ELF 可执行文件，架构与目标一致 |

## 6. CI 与本机安装

- **GitHub Actions CI**（`.github/workflows/ci.yml`）：在推送到 `main` 或发起 PR 时自动运行版本检查、隐私扫描、前端构建与测试、Go 单元测试与 S2S 集成测试、Linux 生产构建及第三方许可证生成检查。
- **本机安装**：日常开发完成后若要更新本机命令入口，可执行：
  ```sh
  make install-local
  ```
  默认以原子替换方式安装到 `$HOME/.local/bin/suox`（可通过 `INSTALL_BIN=/path/to/suox` 覆盖）。
