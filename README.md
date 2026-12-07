# 双梭（SuoX）

双梭是一款双栏 SFTP/SSH 桌面客户端。两栏可分别打开本地目录或远程站点。在站点允许且网络可达时，文件可以直接在两台服务器之间传输。

- 双栏、多标签页，支持本地和远程文件管理、目录对比、远程文件编辑。
- 支持密码、SSH 私钥和 SSH Agent，支持从 `~/.ssh/config` 导入站点。
- 支持传输队列、暂停和断点续传。跨服直传不可用时，自动回退到经本机流式中转。

## 在 Linux 上运行

从 [GitHub Releases](https://github.com/phyrevue/SuoX/releases) 下载对应的 Linux 压缩包。`linux-amd64` 适用于 x86-64，运行时需要 glibc 2.34 或以上、GTK 3 和 WebKitGTK 4.1。库的包名可查询 [Wails 的 Linux 依赖说明](https://v2.wails.io/docs/guides/linux-distro-support/)。

```sh
tar -xzf SuoX-0.1.0-linux-amd64.tar.gz
cd SuoX-0.1.0-linux-amd64
./suox
```

从 TUU-SFTP 升级时，SuoX 继续使用 `${XDG_CONFIG_HOME:-$HOME/.config}/tuu-sftp` 和原有的系统钥匙环条目，已有站点、密码和传输记录可直接沿用。

## 启用跨服直传

跨服直传需要两端提供可用的 SSH 命令执行环境和 `rsync`。在站点管理器中，默认关闭临时公钥和密码直传授权。

- 临时公钥方式通过「允许作为跨服直传临时公钥目标」授权该站点接收一次性公钥。
- 密码方式需要在接收 SSH 登录的站点保存密码，并在该站点的「密码跨服直传的发起站点」中选择获准发起连接的站点。发起端会短暂收到目标站点的密码，因此只应选择受信任的站点。

直传会严格验证 SSH 主机密钥。`rsync` 直传的普通复制使用 `rsync` 自带的传输校验，移动任务保留全量 SHA-256 校验后再处理源文件。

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

本项目采用 [MIT 许可证](LICENSE)。
