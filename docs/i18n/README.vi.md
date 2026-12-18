<p align="center">
  <img src="../assets/logo.svg" width="88" height="88" alt="SuoX logo" />
</p>

<h1 align="center">SuoX</h1>

<p align="center">
  <a href="../../README.md">English</a> · <a href="README.zh-CN.md">简体中文</a> · <a href="README.zh-TW.md">繁體中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.es.md">Español</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.it.md">Italiano</a> · <strong>Tiếng Việt</strong>
</p>

SuoX là ứng dụng SFTP/SSH hai khung dành cho máy tính. Mỗi khung có thể mở độc lập thư mục cục bộ hoặc máy chủ từ xa. Khi chính sách máy chủ và mạng cho phép, tệp có thể truyền trực tiếp giữa hai máy chủ.

- Hai khung, nhiều thẻ, quản lý tệp cục bộ/từ xa, so sánh thư mục, xem nhật ký trực tiếp và chỉnh sửa tệp từ xa.
- Hỗ trợ mật khẩu, khóa riêng SSH, SSH Agent và nhập máy chủ từ `~/.ssh/config`.
- Hàng đợi truyền tệp hỗ trợ tạm dừng và tiếp tục; tự động chuyển sang trung chuyển cục bộ khi truyền trực tiếp S2S không khả dụng.

## Chạy trên Linux

Tải gói nén Linux tương ứng từ [GitHub Releases](https://github.com/phyrevue/SuoX/releases). Bản `linux-amd64` yêu cầu glibc 2.34+, GTK 3 và WebKitGTK 4.1 (xem [hướng dẫn thư viện Linux của Wails](https://v2.wails.io/docs/guides/linux-distro-support/)).

```sh
tar -xzf SuoX-0.1.18-linux-amd64.tar.gz
cd SuoX-0.1.18-linux-amd64
./suox
```

SuoX lưu cấu hình và lịch sử truyền tại `${XDG_CONFIG_HOME:-$HOME/.config}/suox` cùng thông tin đăng nhập trong keyring hệ thống (`suox`), tự động chuyển đổi hồ sơ, mật khẩu và tùy chọn cũ ngay lần khởi chạy đầu tiên.

### Cập nhật trong ứng dụng

Mở **Tùy chọn → Cập nhật → Kiểm tra cập nhật**. Nếu tệp thực thi có quyền ghi, nhấn **Tải xuống và cài đặt**: SuoX kiểm tra `SHA256SUMS` rồi thay thế tệp nguyên tử để áp dụng ở lần mở tiếp theo.

## Bật truyền trực tiếp giữa hai máy chủ (S2S)

Truyền S2S yêu cầu môi trường thực thi lệnh SSH và `rsync` ở cả hai đầu, mặc định tắt trong Quản lý máy chủ:

- **Khóa tạm**: tạm thêm khóa Ed25519 giới hạn lệnh ở máy đích và xóa ngay sau khi xong.
- **Mật khẩu**: lưu mật khẩu trên máy đích và chọn máy khởi tạo tin cậy.

Khóa máy chủ SSH luôn được xác minh nghiêm ngặt; tác vụ di chuyển luôn kiểm tra SHA-256 toàn phần trước khi xóa nguồn. Ngưỡng kích thước tối thiểu (MiB, `0` = không giới hạn) nằm trong **Tùy chọn → Truyền tệp**.

## Sao chép cùng máy chủ & Tải ảnh chụp

- **Sao chép cùng máy chủ**: dùng `Ctrl+C` / `Ctrl+V` hoặc menu chuột phải; khi máy chủ hỗ trợ SSH và SHA-256, SuoX sao chép và xác minh ngay trên máy chủ.
- **Tải ảnh chụp**: bật mặc định khi tải từ xa về cục bộ, chốt độ dài tệp tại thời điểm mở và kiểm tra SHA-256 — phù hợp cho tệp log đang ghi hoặc tệp JSON thay thế nguyên tử.

## Biên dịch từ mã nguồn

Cần Go 1.26+, Node.js 22+, npm, trình biên dịch C, `pkg-config`, cùng thư viện phát triển GTK 3 và WebKitGTK 4.1 (`build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` trên Debian/Ubuntu).

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

Chạy kiểm thử:

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

## Giấy phép

Phát hành theo [Giấy phép MIT](../../LICENSE).
