<p align="center">
  <img src="../assets/logo.svg" width="88" height="88" alt="SuoX logo" />
</p>

<h1 align="center">SuoX</h1>

<p align="center">
  <a href="../../README.md">English</a> · <a href="README.zh-CN.md">简体中文</a> · <a href="README.zh-TW.md">繁體中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.fr.md">Français</a> · <strong>Deutsch</strong> · <a href="README.es.md">Español</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.it.md">Italiano</a> · <a href="README.vi.md">Tiếng Việt</a>
</p>

SuoX ist ein zweispaltiger SFTP/SSH-Desktop-Client. Beide Bereiche können unabhängig voneinander lokale Verzeichnisse oder entfernte Server öffnen. Wenn Richtlinien und Netzwerk es erlauben, werden Dateien direkt von Server zu Server übertragen.

- Zweispaltige Oberfläche mit Tabs, lokaler/entfernter Dateiverwaltung, Verzeichnisvergleich, Live-Ansicht für Logs und Remote-Dateibearbeitung.
- Unterstützt Passwörter, SSH-Privatschlüssel, SSH-Agent und Import aus `~/.ssh/config`.
- Übertragungswarteschlange mit Pause und Fortsetzen; automatisches Zurückfallen auf lokales Relay, wenn direkte S2S-Übertragung nicht verfügbar ist.

## Unter Linux ausführen

Laden Sie das passende Linux-Archiv von [GitHub Releases](https://github.com/phyrevue/SuoX/releases) herunter. `linux-amd64` benötigt glibc 2.34+, GTK 3 und WebKitGTK 4.1 (Paketnamen siehe [Wails Linux-Abhängigkeiten](https://v2.wails.io/docs/guides/linux-distro-support/)).

```sh
tar -xzf SuoX-0.1.16-linux-amd64.tar.gz
cd SuoX-0.1.16-linux-amd64
./suox
```

SuoX speichert Konfiguration und Übertragungsverlauf in `${XDG_CONFIG_HOME:-$HOME/.config}/suox` sowie Zugangsdaten im System-Schlüsselbund (`suox`) und migriert ältere Profile, Passwörter und Einstellungen beim ersten Start automatisch.

### In-App-Updates

Öffnen Sie **Einstellungen → Updates → Nach Updates suchen**. Bei beschreibbarer Linux-Installation prüft **Herunterladen und installieren** `SHA256SUMS` und ersetzt das Programm atomar für den nächsten Start.

## Direkte Server-zu-Server-Übertragung (S2S)

Direkte S2S-Übertragungen benötigen SSH-Befehlsausführung und `rsync` auf beiden Servern und sind im Server-Manager standardmäßig deaktiviert:

- **Temporärer Schlüssel**: Aktivieren Sie die Freigabe am Zielserver; es wird nur ein zeitlich und auf Befehle begrenzter Ed25519-Schlüssel temporär hinterlegt und sofort wieder entfernt.
- **Passwort**: Passwort am Zielserver speichern und einen vertrauenswürdigen Startserver festlegen.

SSH-Hostschlüssel werden strikt geprüft; Verschieben erzwingt vollständiges SHA-256 vor dem Löschen der Quelle. Schwellenwerte (MiB, `0` = beliebig) lassen sich unter **Einstellungen → Übertragungen** einstellen.

## Kopie auf demselben Server & Snapshot-Downloads

- **Kopie auf demselben Server**: Per `Ctrl+C` / `Ctrl+V` (oder Kontextmenü) wird bei verfügbarem SSH + SHA-256 direkt serverseitig kopiert und geprüft.
- **Snapshot-Downloads**: Standardmäßig aktiv für Remote→Lokal-Downloads; friert die Dateilänge beim Öffnen ein und prüft den Bereich per SHA-256 — ideal für laufende Logs oder atomar ersetzte JSON-Dateien.

## Aus dem Quellcode bauen

Erfordert Go 1.26+, Node.js 22+, npm, C-Compiler, `pkg-config` sowie GTK 3- und WebKitGTK 4.1-Entwicklungspakete (`build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` unter Debian/Ubuntu).

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

Tests ausführen:

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

## Lizenz

Veröffentlicht unter der [MIT-Lizenz](../../LICENSE).
