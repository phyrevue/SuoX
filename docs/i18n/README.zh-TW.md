<p align="center">
  <img src="../assets/logo.svg" width="88" height="88" alt="SuoX logo" />
</p>

<h1 align="center">雙梭（SuoX）</h1>

<p align="center">
  <a href="../../README.md">English</a> · <a href="README.zh-CN.md">简体中文</a> · <strong>繁體中文</strong> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.es.md">Español</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.it.md">Italiano</a> · <a href="README.vi.md">Tiếng Việt</a>
</p>

雙梭是一款雙欄 SFTP/SSH 桌面用戶端。兩欄可分別開啟本機目錄或遠端站台；在站台允許且網路可達時，檔案可直接於兩台伺服器之間傳輸。

- 雙欄、多分頁工作區，支援本機與遠端檔案管理、目錄比對、即時檢視與遠端檔案編輯。
- 支援密碼、SSH 私鑰與 SSH Agent，並支援從 `~/.ssh/config` 匯入站台。
- 支援傳輸佇列、暫停與斷點續傳；跨伺服器直傳不可用時自動回退為本機串流中轉。

## 在 Linux 上執行

從 [GitHub Releases](https://github.com/phyrevue/SuoX/releases) 下載對應架構的 Linux 壓縮包。`linux-amd64` 適用於 x86-64，執行時需要 glibc 2.34 以上、GTK 3 與 WebKitGTK 4.1。各發行版套件名稱可參考 [Wails 的 Linux 相依性說明](https://v2.wails.io/docs/guides/linux-distro-support/)。

```sh
tar -xzf SuoX-0.1.19-linux-amd64.tar.gz
cd SuoX-0.1.19-linux-amd64
./suox
```

雙梭將設定與傳輸紀錄儲存於 `${XDG_CONFIG_HOME:-$HOME/.config}/suox`，憑證保存於系統鑰匙圈（`suox`），並於首次啟動時自動平滑遷移舊版設定、密碼與偏好設定。

### 應用程式內更新

開啟「偏好設定 → 軟體更新 → 檢查更新」即可查詢 GitHub 最新正式版。若目前 Linux 安裝位置可寫且發佈頁提供對應架構的壓縮包，可點擊「下載並安裝」；雙梭會校驗 `SHA256SUMS` 並在通過後以原子替換更新執行檔，下次啟動即生效。

供應用程式內更新使用時，正式版標籤須為 `vX.Y.Z` 且與 `wails.json` 的 `productVersion` 一致，並附上 `SuoX-X.Y.Z-linux-amd64.tar.gz`（或其他架構後綴）與 `SHA256SUMS`。

## 啟用跨伺服器直傳

跨伺服器直傳需要兩端皆具備可用的 SSH 命令執行環境與 `rsync`。站台管理員中預設關閉臨時公鑰與密碼直傳授權：

- **臨時公鑰**：開啟「允許作為跨服直傳臨時公鑰目標」，傳輸期間僅暫時寫入受限的一次性 Ed25519 公鑰並在結束後立即移除。
- **密碼方式**：在接收端儲存密碼，並於「密碼跨服直傳的發起站台」選擇受信任的發起站台。

直傳全程嚴格驗證 SSH 主機金鑰；普通複製使用 `rsync` 校驗，移動任務則在全量 SHA-256 校驗通過後才處理來源檔案。可在「偏好設定 → 傳輸與策略 → 跨伺服器直傳」調整是否啟用與大小門檻（MiB，設為 `0` 代表不限大小）。

## 同站台複製

在檔案欄右鍵「複製」（`Ctrl+C`），於同一站台目標目錄右鍵「貼上」（`Ctrl+V`）或「貼上至此資料夾」。伺服器支援 SSH 命令與 SHA-256 時會優先於伺服器端直接複製並校驗，否則自動回退為 SFTP。

## 下載目前快照

「偏好設定 → 傳輸與策略 → 下載時使用快照」預設開啟，適用於遠端至本機的拖曳、複製至對側欄、`F5` 與目錄比對下載。右鍵「下載目前快照」可單獨發起一次快照下載，於開啟檔案當下鎖定範圍並進行 SHA-256 校驗，特別適合持續追加的日誌與原子替換的 JSON 檔案。

## 從原始碼建置

需要 Go 1.26 以上、Node.js 22 以上、npm、C 編譯器、`pkg-config`，以及 GTK 3 與 WebKitGTK 4.1 開發函式庫（Debian/Ubuntu 可安裝 `build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev`）。

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

建置前端後可執行測試：

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

跨服直傳整合測試需要本機具備 `sshd`、`sftp-server` 與 `rsync`。

## 授權條款

本專案採用 [MIT 授權條款](../../LICENSE)。
