# ZSoftly BetterPulse Migrate

[Français (Canada)](README.fr-CA.md)

ZSoftly BetterPulse Migrate (ZBPM) inspects and exports historical Prometheus
metrics and Loki logs from restored copies. The `zbpm` command runs locally
without a running Prometheus, Loki, or BetterPulse service.

## Install

Download the archive for your operating system and CPU from
[GitHub Releases](https://github.com/zsoftly/zbpm/releases). Compare its SHA-256
hash with the corresponding entry in `checksums.txt`. Extract `zbpm` on Linux
or macOS, or `zbpm.exe` on Windows, and put it in a directory on your `PATH`.

```sh
zbpm --version
zbpm --help
```

### Install from source

In this repository, run `go install ./cmd/zbpm` with Go 1.26.10 or later. Add
your Go binary directory to `PATH` if needed. It defaults to `bin` under the
directory reported by `go env GOPATH`, or uses `GOBIN` if you set it.

## Export an archive

Use separate directories for the restored sources and the output. Keep the sources read-only. Replace `/restore/prometheus` and `/restore/loki` with the paths to your copies. Choose new output filenames for each run. ZBPM refuses to overwrite existing files.

```sh
mkdir -p ./exports
```

### Prometheus metrics

Point `--root` at a directory containing compacted TSDB blocks. Start with `discover` to write a JSON inventory and check the available blocks and time bounds.

```sh
zbpm prometheus discover --root /restore/prometheus \
  --manifest ./exports/prometheus-inventory.json

zbpm prometheus export --root /restore/prometheus \
  --manifest ./exports/prometheus-manifest.json \
  --output ./exports/prometheus.ndjson
```

The export preserves timestamps, labels, sample bits, and chunk metadata. Keep the NDJSON and its export manifest together. If a run stops before it produces the manifest, treat its NDJSON as incomplete. This command exports compacted blocks and refuses a source with unresolved WAL, WBL, head, or exemplar data.

### Loki logs

Point `--source` at a restored Loki v13 filesystem archive with its shipped TSDB indexes and chunk files. Replace `tenant-id` with the tenant for a single-tenant index.

```sh
zbpm loki discover --source /restore/loki --tenant tenant-id

zbpm loki export --source /restore/loki --tenant tenant-id \
  --output ./exports/loki.ndjson
```

Discovery prints an index summary to stdout. Export decodes the chunks, writes NDJSON, and prints a JSON summary to stdout. The export preserves labels, nanosecond timestamps, structured metadata, and the original log bytes. Log bodies use Base64 so non-UTF-8 bytes survive the export. Use `--max-chunks` if the default limit of 10,000 chunk references is too low for your archive. Each encoded chunk is limited to 64 MiB.

## Scope and license

This version covers offline discovery and export. Import into BetterPulse and rollback are pending. Grafana dashboard and alert conversion is tracked separately in BetterPulse.

Source code is licensed under [AGPLv3](LICENSE). ZBPM links Loki’s native snapshot
reader to decode shipped chunks offline.

## Build release packages

Run `make check` for the local checks and `make package VERSION=v0.1.0` to build
release archives without publishing them. The archives cover Linux, macOS, and
Windows on AMD64 and ARM64. They include the executable, the license, and the
READMEs. Verify them with `(cd dist && shasum -a 256 -c checksums.txt)`.

The tagged release workflow publishes the archives to
[GitHub Releases](https://github.com/zsoftly/zbpm/releases) and publishes a Linux
AMD64 and ARM64 image to `ghcr.io/zsoftly/zbpm`. The release includes a source
archive with the vendored dependencies. The binaries and image include the
third-party license notices.
