<p align="center">
  <img src="../assets/logo.svg" width="88" height="88" alt="SuoX logo" />
</p>

<h1 align="center">SuoX</h1>

<p align="center">
  <a href="../../README.md">English</a> · <a href="README.zh-CN.md">简体中文</a> · <a href="README.zh-TW.md">繁體中文</a> · <a href="README.ja.md">日本語</a> · <strong>한국어</strong> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.es.md">Español</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.it.md">Italiano</a> · <a href="README.vi.md">Tiếng Việt</a>
</p>

SuoX는 듀얼 패널 SFTP/SSH 데스크톱 클라이언트입니다. 양쪽 패널에서 로컬 디렉터리나 원격 사이트를 각각 열 수 있으며, 사이트 정책과 네트워크가 허용되면 두 서버 간에 파일을 직접 전송할 수 있습니다.

- 듀얼 패널·멀티 탭 작업 공간, 로컬/원격 파일 관리, 디렉터리 비교, 실시간 로그 보기 및 원격 파일 편집 지원.
- 비밀번호, SSH 개인 키, SSH Agent 및 `~/.ssh/config` 가져오기 지원.
- 일시 중지 및 이어받기를 지원하는 전송 대기열. 서버 간 직접 전송이 불가능하면 로컬 중계로 자동 전환됩니다.

## Linux에서 실행

[GitHub Releases](https://github.com/phyrevue/SuoX/releases)에서 해당 아키텍처의 Linux 압축 파일을 다운로드하세요. `linux-amd64`는 x86-64용이며 실행 시 glibc 2.34+, GTK 3, WebKitGTK 4.1이 필요합니다(배포판별 패키지 이름은 [Wails Linux 의존성 가이드](https://v2.wails.io/docs/guides/linux-distro-support/) 참조).

```sh
tar -xzf SuoX-0.1.17-linux-amd64.tar.gz
cd SuoX-0.1.17-linux-amd64
./suox
```

SuoX는 설정과 전송 기록을 `${XDG_CONFIG_HOME:-$HOME/.config}/suox`에, 자격 증명을 시스템 키링(`suox`)에 저장하며 첫 실행 시 기존 설정, 비밀번호 및 환경설정을 자동으로 마이그레이션합니다.

### 앱 내 업데이트

**환경설정 → 업데이트 → 업데이트 확인**에서 최신 정식 버전을 확인할 수 있습니다. 쓰기 가능한 설치 경로에서는 **다운로드 및 설치**를 통해 `SHA256SUMS` 검증 후 실행 파일을 원자적으로 교체하며 다음 실행 시 적용됩니다.

## 서버 간 직접 전송(S2S) 활성화

서버 간 직접 전송에는 양쪽 서버의 SSH 명령 실행 환경과 `rsync`가 필요합니다. 사이트 관리자에서 기본값은 꺼짐입니다.

- **임시 키 방식**: 대상 사이트에서「S2S 임시 키 대상으로 허용」을 켜면 명령이 제한된 일회성 Ed25519 키만 임시 추가하고 완료 직후 제거합니다.
- **비밀번호 방식**: 수신 사이트에 비밀번호를 저장하고 신뢰할 수 있는 시작 사이트를 지정합니다.

SSH 호스트 키는 엄격하게 검증되며, 이동 작업은 원본 삭제 전에 전체 SHA-256 검증을 수행합니다. **환경설정 → 전송 → 서버 간 직접 전송**에서 크기 임계값(MiB, `0`은 제한 없음)을 조절할 수 있습니다.

## 동일 사이트 복사 및 스냅샷 다운로드

- **동일 사이트 복사**: `Ctrl+C` / `Ctrl+V` 또는 우클릭 메뉴로 다중 선택·중첩 폴더를 복사할 수 있으며, SSH 실행과 SHA-256이 가능한 서버에서는 서버 측 복사 및 검증을 우선 사용합니다.
- **스냅샷 다운로드**: 원격에서 로컬로 다운로드할 때 열기 시점의 파일 길이를 고정하고 SHA-256으로 검증하는 스냅샷 방식이 기본 활성화되어 있어, 계속 기록되는 로그나 원자적으로 교체되는 JSON 파일도 안전하게 받을 수 있습니다.

## 소스에서 빌드

Go 1.26+, Node.js 22+, npm, C 컴파일러, `pkg-config`, GTK 3 및 WebKitGTK 4.1 개발 라이브러리(Debian/Ubuntu: `build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev`)가 필요합니다.

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

테스트 실행:

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

## 라이선스

본 프로젝트는 [MIT 라이선스](../../LICENSE)를 따릅니다.
