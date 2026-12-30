# ZSoftly BetterPulse Migrate

[English](README.md)

ZSoftly BetterPulse Migrate (ZBPM) inspecte et exporte l’historique des
métriques Prometheus et des journaux Loki à partir de copies restaurées.
La commande `zbpm` fonctionne localement sans service Prometheus, Loki ou
BetterPulse actif.

## Installer

Téléchargez l’archive pour votre système et votre processeur depuis
[GitHub Releases](https://github.com/zsoftly/zbpm/releases). Comparez sa somme
SHA-256 à l’entrée correspondante dans `checksums.txt`. Extrayez `zbpm` sous
Linux ou macOS, ou `zbpm.exe` sous Windows, puis placez l’exécutable dans un
répertoire de votre `PATH`.

```sh
zbpm --version
zbpm --help
```

### Installer à partir du code source

Dans ce dépôt, exécutez `go install ./cmd/zbpm` avec Go 1.26.10 ou une version
ultérieure. Ajoutez au besoin le répertoire des exécutables Go à votre `PATH`.
Par défaut, Go utilise le sous-répertoire `bin` du chemin indiqué par
`go env GOPATH`. Si vous définissez `GOBIN`, Go utilise ce répertoire.

## Exporter une archive

Utilisez des répertoires distincts pour les sources restaurées et les fichiers de sortie. Gardez les sources en lecture seule. Remplacez `/restore/prometheus` et `/restore/loki` par les chemins de vos copies. Choisissez de nouveaux noms de fichiers de sortie à chaque exécution. ZBPM refuse d’écraser les fichiers existants.

```sh
mkdir -p ./exports
```

### Métriques Prometheus

Indiquez un répertoire contenant des blocs TSDB compactés avec `--root`. Lancez d’abord `discover` pour produire un inventaire JSON et vérifier les blocs disponibles et leurs bornes temporelles.

```sh
zbpm prometheus discover --root /restore/prometheus \
  --manifest ./exports/prometheus-inventory.json

zbpm prometheus export --root /restore/prometheus \
  --manifest ./exports/prometheus-manifest.json \
  --output ./exports/prometheus.ndjson
```

L’export préserve les horodatages, les étiquettes, les bits des échantillons et les métadonnées des segments de données. Conservez le fichier NDJSON avec son manifeste d’export. Si la commande s’arrête avant d’écrire le manifeste, considérez le fichier NDJSON comme incomplet. Cette commande exporte les blocs compactés et refuse les sources dont le WAL, le WBL, le bloc de tête ou les exemplaires restent à traiter.

### Journaux Loki

Avec `--source`, indiquez une archive Loki v13 restaurée sur le système de fichiers avec ses index TSDB et ses fichiers de chunks. Remplacez `tenant-id` par l’identifiant du locataire pour un index à locataire unique.

```sh
zbpm loki discover --source /restore/loki --tenant tenant-id

zbpm loki export --source /restore/loki --tenant tenant-id \
  --output ./exports/loki.ndjson
```

La découverte affiche un résumé des index sur la sortie standard. L’export décode les chunks, écrit un fichier NDJSON et affiche un résumé JSON sur la sortie standard. Il préserve les étiquettes, les horodatages à la nanoseconde, les métadonnées structurées et les octets d’origine des journaux. L’export encode les corps des messages en Base64 pour conserver les octets non UTF-8. Utilisez `--max-chunks` si la limite par défaut de 10 000 références est trop basse pour votre archive. Chaque chunk encodé est limité à 64 Mio.

## Portée et licence

Cette version couvre la découverte et l’export hors ligne. L’import vers BetterPulse et le retour arrière restent à faire. La conversion des tableaux de bord et des alertes Grafana est suivie séparément dans BetterPulse.

Le code source est sous licence [AGPLv3](LICENSE). ZBPM lie le lecteur natif
d’instantanés de Loki pour décoder les chunks hors ligne.

## Préparer les archives de distribution

Exécutez `make check` pour les vérifications locales et
`make package VERSION=v0.1.0` pour produire les archives sans les publier. Les
archives couvrent Linux, macOS et Windows sur AMD64 et ARM64. Elles contiennent
l’exécutable, la licence et les fichiers README. Vérifiez les archives avec
`(cd dist && shasum -a 256 -c checksums.txt)`.

Le flux de publication déclenché par une étiquette publie les archives sur
[GitHub Releases](https://github.com/zsoftly/zbpm/releases) et une image Linux
AMD64 et ARM64 dans `ghcr.io/zsoftly/zbpm`. La distribution inclut une archive
du code source avec les dépendances Go dans le répertoire `vendor/`. Les
exécutables et l’image contiennent les avis de licence des dépendances.
