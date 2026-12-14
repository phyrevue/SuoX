<p align="center">
  <img src="../assets/logo.svg" width="88" height="88" alt="SuoX logo" />
</p>

<h1 align="center">SuoX</h1>

<p align="center">
  <a href="../../README.md">English</a> · <a href="README.zh-CN.md">简体中文</a> · <a href="README.zh-TW.md">繁體中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <strong>Español</strong> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.it.md">Italiano</a> · <a href="README.vi.md">Tiếng Việt</a>
</p>

SuoX es un cliente de escritorio SFTP/SSH de doble panel. Cada panel puede abrir un directorio local o un sitio remoto. Cuando la política del sitio y la red lo permiten, los archivos se transfieren directamente entre servidores.

- Doble panel con pestañas, gestión local/remota, comparación de directorios, vista en vivo de registros y edición remota.
- Compatible con contraseñas, claves privadas SSH, SSH Agent e importación desde `~/.ssh/config`.
- Cola de transferencias con pausa y reanudación, con respaldo automático a retransmisión local cuando la transferencia directa S2S no está disponible.

## Ejecutar en Linux

Descarga el paquete correspondiente desde [GitHub Releases](https://github.com/phyrevue/SuoX/releases). `linux-amd64` requiere glibc 2.34+, GTK 3 y WebKitGTK 4.1 (consulta la [guía de dependencias Linux de Wails](https://v2.wails.io/docs/guides/linux-distro-support/)).

```sh
tar -xzf SuoX-0.1.15-linux-amd64.tar.gz
cd SuoX-0.1.15-linux-amd64
./suox
```

SuoX guarda la configuración y el historial en `${XDG_CONFIG_HOME:-$HOME/.config}/suox` y las credenciales en el llavero del sistema (`suox`), migrando automáticamente perfiles, contraseñas y preferencias anteriores en el primer inicio.

### Actualizaciones integradas

Abre **Preferencias → Actualizaciones → Buscar actualizaciones**. Si la instalación Linux tiene permisos de escritura, **Descargar e instalar** verifica `SHA256SUMS` y reemplaza el binario atómicamente para el próximo inicio.

## Habilitar transferencias directas servidor a servidor (S2S)

Las transferencias S2S requieren ejecución de comandos SSH y `rsync` en ambos extremos y están desactivadas por defecto en el Gestor de sitios:

- **Clave efímera**: habilita el destino S2S para agregar temporalmente una clave Ed25519 restringida a un comando y eliminarla de inmediato al finalizar.
- **Contraseña**: guarda la contraseña en el destino y elige un sitio iniciador de confianza.

Las claves de host SSH se verifican estrictamente y los movimientos exigen verificación SHA-256 completa antes de eliminar el origen. El umbral mínimo en MiB (`0` = sin límite) se configura en **Preferencias → Transferencias**.

## Copia en el mismo sitio y descargas por instantánea

- **Copia en el mismo sitio**: usa `Ctrl+C` / `Ctrl+V` o el menú contextual; si el servidor soporta SSH y SHA-256, copia y verifica directamente en el servidor.
- **Descargas por instantánea**: activas por defecto de remoto a local, fijan el tamaño al abrir el archivo y verifican el rango con SHA-256, ideal para logs activos o JSON reemplazados atómicamente.

## Compilar desde el código fuente

Requiere Go 1.26+, Node.js 22+, npm, compilador C, `pkg-config` y librerías de desarrollo de GTK 3 y WebKitGTK 4.1 (`build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` en Debian/Ubuntu).

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

Ejecutar pruebas:

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

## Licencia

Publicado bajo la [Licencia MIT](../../LICENSE).
