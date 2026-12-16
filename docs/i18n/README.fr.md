<p align="center">
  <img src="../assets/logo.svg" width="88" height="88" alt="SuoX logo" />
</p>

<h1 align="center">SuoX</h1>

<p align="center">
  <a href="../../README.md">English</a> · <a href="README.zh-CN.md">简体中文</a> · <a href="README.zh-TW.md">繁體中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a> · <strong>Français</strong> · <a href="README.de.md">Deutsch</a> · <a href="README.es.md">Español</a> · <a href="README.pt.md">Português</a> · <a href="README.ru.md">Русский</a> · <a href="README.it.md">Italiano</a> · <a href="README.vi.md">Tiếng Việt</a>
</p>

SuoX est un client de bureau SFTP/SSH à double panneau. Chaque panneau peut ouvrir un répertoire local ou un site distant. Lorsque les politiques du site et le réseau le permettent, les fichiers sont transférés directement de serveur à serveur.

- Double panneau multi-onglets avec gestion locale/distante, comparaison de répertoires, suivi de journaux en direct et édition distante.
- Prend en charge mots de passe, clés privées SSH, SSH Agent et import depuis `~/.ssh/config`.
- File de transfert avec pause et reprise sur point de contrôle, avec repli automatique vers le relais local si le transfert direct S2S est indisponible.

## Exécution sous Linux

Téléchargez l'archive Linux correspondante sur [GitHub Releases](https://github.com/phyrevue/SuoX/releases). `linux-amd64` cible x86-64 et nécessite glibc 2.34+, GTK 3 et WebKitGTK 4.1 (voir le [guide des dépendances Linux Wails](https://v2.wails.io/docs/guides/linux-distro-support/)).

```sh
tar -xzf SuoX-0.1.16-linux-amd64.tar.gz
cd SuoX-0.1.16-linux-amd64
./suox
```

SuoX stocke sa configuration et son historique dans `${XDG_CONFIG_HOME:-$HOME/.config}/suox` ainsi que ses identifiants dans le trousseau système (`suox`), en migrant automatiquement les anciens profils, mots de passe et préférences au premier lancement.

### Mises à jour intégrées

Ouvrez **Préférences → Mises à jour → Vérifier les mises à jour**. Si l'installation Linux est accessible en écriture, cliquez sur **Télécharger et installer** : SuoX vérifie `SHA256SUMS` puis remplace le binaire de manière atomique pour le prochain démarrage.

## Activer les transferts directs serveur à serveur (S2S)

Les transferts S2S nécessitent l'exécution de commandes SSH et `rsync` sur les deux hôtes. Les autorisations S2S par clé éphémère et par mot de passe sont désactivées par défaut dans le Gestionnaire de sites.

- **Clé éphémère** : activez l'autorisation de cible S2S sur le serveur destinataire (clé Ed25519 temporaire limitée à une commande, retirée aussitôt après).
- **Mot de passe** : enregistrez le mot de passe sur la cible et choisissez un site initiateur de confiance.

Les clés d'hôte SSH sont strictement vérifiées. Les déplacements imposent un hachage SHA-256 complet avant toute suppression de la source. Le seuil minimal en MiB (`0` = illimité) se règle dans **Préférences → Transferts**.

## Copie sur le même site et téléchargements par instantané

- **Copie sur le même site** : utilisez `Ctrl+C` / `Ctrl+V` (ou le menu contextuel). Lorsque SSH et SHA-256 sont disponibles, SuoX copie et vérifie côté serveur avant de se replier sur SFTP si besoin.
- **Instantanés** : activés par défaut pour les téléchargements distant → local, ils capturent la taille à l'ouverture et vérifient la plage avec SHA-256, idéal pour les journaux en cours d'écriture ou les fichiers JSON remplacés atomiquement.

## Compiler depuis les sources

Nécessite Go 1.26+, Node.js 22+, npm, un compilateur C, `pkg-config`, ainsi que les bibliothèques de développement GTK 3 et WebKitGTK 4.1 (`build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev` sous Debian/Ubuntu).

```sh
npm --prefix frontend ci
npm --prefix frontend run build
go build -trimpath -tags 'desktop,production,webkit2_41' -o build/bin/suox .
./build/bin/suox
```

Tests :

```sh
npm --prefix frontend test
go test -tags webkit2_41 ./...
```

## Licence

Distribué sous [licence MIT](../../LICENSE).
