<p align="center">
  <img src="../assets/logo.svg" width="88" height="88" alt="SuoX logo" />
</p>

<h1 align="center">SuoX</h1>

<p align="center">
  <a href="../../README.md">English</a> · <a href="README.zh-CN.md">简体中文</a> · <a href="README.zh-TW.md">繁體中文</a> · <strong>日本語</strong> · <a href="README.ko.md">한국어</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.es.md">Español</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.it.md">Italiano</a> · <a href="README.vi.md">Tiếng Việt</a>
</p>

SuoX は 2 ペイン構成の SFTP/SSH デスクトップクライアントです。左右のペインでローカルディレクトリやリモートサイトを個別に開け、サイト設定とネットワーク条件が満たされればサーバー間で直接ファイル転送できます。

- 2 ペイン・マルチタブ対応で、ローカル／リモートファイル管理、ディレクトリ比較、リアルタイムログ表示、リモートファイル編集をサポート。
- パスワード、SSH 秘密鍵、SSH Agent、および `~/.ssh/config` からのサイトインポートに対応。
- 一時停止・レジューム対応の転送キュー。サーバー間直接転送が利用できない場合は自動的にローカル中継へフォールバックします。

## Linux での実行

[GitHub Releases](https://github.com/phyrevue/SuoX/releases) から該当アーキテクチャのアーカイブをダウンロードしてください。`linux-amd64` は x86-64 向けで、実行時に glibc 2.34+、GTK 3、WebKitGTK 4.1 が必要です（ディストリビューション別パッケージ名は [Wails Linux 依存関係ガイド](https://v2.wails.io/docs/guides/linux-distro-support/) を参照）。

```sh
tar -xzf SuoX-0.1.14-linux-amd64.tar.gz
cd SuoX-0.1.14-linux-amd64
./suox
```

SuoX は設定と転送履歴を `${XDG_CONFIG_HOME:-$HOME/.config}/suox`、認証情報をシステムキーリング（`suox`）に保存し、初回起動時に旧バージョンの設定・パスワード・環境設定を自動で引き継ぎます。

### アプリ内アップデート

**環境設定 → 更新 → アップデートを確認** から GitHub の最新安定版を確認できます。書き込み可能なインストールであれば **ダウンロードしてインストール** で `SHA256SUMS` を検証のうえ実行ファイルを原子的に置換し、次回起動時に反映されます。

## サーバー間直接転送（S2S）の有効化

サーバー間直接転送には両端で SSH コマンド実行環境と `rsync` が必要です。サイトマネージャーでは初期状態で無効になっています。

- **一時鍵方式**：転送先サイトで「S2S 一時鍵ターゲットとして許可」を有効にすると、コマンド制限付きの一時 Ed25519 鍵のみを追加し完了後すぐに削除します。
- **パスワード方式**：受信側サイトにパスワードを保存し、信頼できる開始元サイトを指定します。

SSH ホスト鍵は厳格に検証されます。移動タスクでは転送元の削除前に完全な SHA-256 検証を行います。**環境設定 → 転送 → サーバー間直接転送** でしきい値（MiB、`0` で無制限）を設定できます。

## 同一サイト内コピーとスナップショットダウンロード

- **同一サイトコピー**：`Ctrl+C` / `Ctrl+V`（または右クリックメニュー）で複数選択や入れ子フォルダをコピーでき、SSH 実行と SHA-256 が利用可能なサーバーではサーバー側で直接コピー・検証します。
- **スナップショットダウンロード**：リモートからローカルへのダウンロード時は、ファイルを開いた時点の長さを固定して SHA-256 で検証するスナップショット方式がデフォルトで有効です。追記中のログや置換される JSON でも安全に取得できます。

## ソースからのビルド

Go 1.26+、Node.js 22+、npm、C コンパイラ、`pkg-config`、GTK 3 および WebKitGTK 4.1 開発ライブラリ（Debian/Ubuntu では `build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev`）が必要です。

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

テスト実行：

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

## ライセンス

本プロジェクトは [MIT ライセンス](../../LICENSE) の下で公開されています。
