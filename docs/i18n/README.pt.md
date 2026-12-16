<p align="center">
  <img src="../assets/logo.svg" width="88" height="88" alt="SuoX logo" />
</p>

<h1 align="center">SuoX</h1>

<p align="center">
  <a href="../../README.md">English</a> · <a href="README.zh-CN.md">简体中文</a> · <a href="README.zh-TW.md">繁體中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <a href="README.fr.md">Français</a> · <a href="README.de.md">Deutsch</a> · <a href="README.es.md">Español</a> · <strong>Português</strong> · <a href="README.ru.md">Русский</a> · <a href="README.it.md">Italiano</a> · <a href="README.vi.md">Tiếng Việt</a>
</p>

SuoX é um cliente desktop SFTP/SSH de painel duplo. Cada painel pode abrir um diretório local ou um site remoto. Quando autorizado e com rede acessível, os arquivos são transferidos diretamente entre servidores.

- Painel duplo com múltiplas abas, gerenciamento local/remoto, comparação de diretórios, visualização ao vivo de logs e edição remota.
- Suporta senhas, chaves privadas SSH, SSH Agent e importação de `~/.ssh/config`.
- Fila de transferências com pausa e retomada, com fallback automático para relay local quando a transferência direta S2S não estiver disponível.

## Executando no Linux

Baixe o pacote Linux correspondente em [GitHub Releases](https://github.com/phyrevue/SuoX/releases). `linux-amd64` requer glibc 2.34+, GTK 3 e WebKitGTK 4.1 (consulte o [guia de dependências Linux do Wails](https://v2.wails.io/docs/guides/linux-distro-support/)).

```sh
tar -xzf SuoX-0.1.16-linux-amd64.tar.gz
cd SuoX-0.1.16-linux-amd64
./suox
```

O SuoX armazena a configuração e o histórico em `${XDG_CONFIG_HOME:-$HOME/.config}/suox` e as credenciais no chaveiro do sistema (`suox`), migrando automaticamente perfis, senhas e preferências anteriores na primeira execução.

### Atualizações no aplicativo

Abra **Preferências → Atualizações → Verificar atualizações**. Se a instalação Linux tiver permissão de escrita, **Baixar e instalar** valida `SHA256SUMS` e substitui o binário atomicamente para a próxima execução.

## Habilitando transferências diretas servidor-a-servidor (S2S)

Transferências S2S exigem execução de comandos SSH e `rsync` em ambas as pontas e vêm desativadas por padrão no Gerenciador de sites:

- **Chave efêmera**: habilita temporariamente uma chave Ed25519 restrita a comando no destino e a remove logo após.
- **Senha**: salve a senha no servidor de destino e selecione um site iniciador confiável.

Chaves de host SSH são rigorosamente verificadas e movimentações exigem SHA-256 completo antes de remover a origem. O limite mínimo em MiB (`0` = sem limite) fica em **Preferências → Transferências**.

## Cópia no mesmo site e downloads por snapshot

- **Cópia no mesmo site**: use `Ctrl+C` / `Ctrl+V` ou o menu de contexto; quando SSH + SHA-256 estão disponíveis, a cópia e a verificação ocorrem no próprio servidor.
- **Snapshots**: ativados por padrão para downloads remoto → local, capturam o tamanho no momento da abertura e verificam o intervalo com SHA-256, ideais para logs em crescimento ou JSON substituídos atomicamente.

## Compilando a partir do código-fonte

Requer Go 1.26+, Node.js 22+, npm, compilador C, `pkg-config` e bibliotecas de desenvolvimento GTK 3 e WebKitGTK 4.1 (`build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` no Debian/Ubuntu).

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

Executar testes:

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

## Licença

Licenciado sob a [Licença MIT](../../LICENSE).
