# SuoX

[English](../../README.md) · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Français](README.fr.md) · [Deutsch](README.de.md) · [Español](README.es.md) · [Português](README.pt.md) · [Русский](README.ru.md) · **Italiano** · [Tiếng Việt](README.vi.md)

SuoX è un client desktop SFTP/SSH a doppio pannello. Ciascun pannello può aprire in modo indipendente una cartella locale o un sito remoto. Quando le politiche e la rete lo consentono, i file vengono trasferiti direttamente da server a server.

- Doppio pannello multi-scheda con gestione locale/remota, confronto directory, vista live dei log e modifica remota.
- Supporta password, chiavi private SSH, SSH Agent e importazione da `~/.ssh/config`.
- Coda trasferimenti con pausa e ripresa da checkpoint, con fallback automatico al relay locale se il trasferimento diretto S2S non è disponibile.

## Esecuzione su Linux

Scarica l'archivio Linux corrispondente da [GitHub Releases](https://github.com/phyrevue/SuoX/releases). `linux-amd64` richiede glibc 2.34+, GTK 3 e WebKitGTK 4.1 (consulta la [guida dipendenze Linux di Wails](https://v2.wails.io/docs/guides/linux-distro-support/)).

```sh
tar -xzf SuoX-0.1.11-linux-amd64.tar.gz
cd SuoX-0.1.11-linux-amd64
./suox
```

Aggiornando da TUU-SFTP, SuoX continua a utilizzare `${XDG_CONFIG_HOME:-$HOME/.config}/tuu-sftp` e le credenziali già salvate nel portachiavi di sistema.

### Aggiornamenti in-app

Apri **Preferenze → Aggiornamenti → Verifica aggiornamenti**. Se l'installazione Linux è scrivibile, **Scarica e installa** verifica `SHA256SUMS` e sostituisce atomicamente l'eseguibile per il prossimo avvio.

## Abilitare i trasferimenti diretti server-to-server (S2S)

I trasferimenti S2S richiedono esecuzione comandi SSH e `rsync` su entrambi i server e sono disattivati di default in Gestione siti:

- **Chiave effimera**: abilita temporaneamente una chiave Ed25519 limitata per comando sul server di destinazione e la rimuove subito dopo.
- **Password**: salva la password sulla destinazione e seleziona un sito iniziatore fidato.

Le chiavi host SSH sono verificate rigorosamente; gli spostamenti richiedono SHA-256 completo prima di rimuovere l'origine. La soglia minima in MiB (`0` = illimitato) si regola in **Preferenze → Trasferimenti**.

## Copia sullo stesso sito e download snapshot

- **Copia sullo stesso sito**: usa `Ctrl+C` / `Ctrl+V` o il menu contestuale; con SSH + SHA-256 disponibili la copia e la verifica avvengono lato server.
- **Snapshot**: attivi per default nei download remoto → locale, fissano la dimensione all'apertura e verificano l'intervallo con SHA-256, ideali per log in crescita o JSON sostituiti atomicamente.

## Compilazione dai sorgenti

Richiede Go 1.26+, Node.js 22+, npm, compilatore C, `pkg-config` e librerie di sviluppo GTK 3 e WebKitGTK 4.1 (`build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` su Debian/Ubuntu).

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

Esecuzione test:

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

## Licenza

Distribuito con [Licenza MIT](../../LICENSE).
