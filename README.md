# ZBPM · ZSoftly BetterPulse Migrate

[Français (Canada)](README.fr-CA.md)

Inspect and export historical Prometheus metrics and Loki logs from restored copies. ZBPM runs as a single Go CLI on your machine and writes local files. It needs no running Prometheus, Loki, or BetterPulse service for these commands.

## Build from source

From this repository, use Go 1.26.10 or later.

```sh
go build -o zbpm ./cmd/zbpm
./zbpm --help
```

## Export an archive

Use separate directories for the restored sources and the output. Keep the sources read-only. Replace `/restore/prometheus` and `/restore/loki` with the paths to your copies. Choose new output filenames for each run. ZBPM refuses to overwrite existing files.

```sh
mkdir -p ./exports
```

### Prometheus metrics

Point `--root` at a directory containing compacted TSDB blocks. Start with `discover` to write a JSON inventory and check the available blocks and time bounds.

```sh
./zbpm prometheus discover --root /restore/prometheus \
  --manifest ./exports/prometheus-inventory.json

./zbpm prometheus export --root /restore/prometheus \
  --manifest ./exports/prometheus-manifest.json \
  --output ./exports/prometheus.ndjson
```

The export preserves timestamps, labels, sample bits, and chunk metadata. Keep the NDJSON and its export manifest together. If a run stops before it produces the manifest, treat its NDJSON as incomplete. This command exports compacted blocks and refuses a source with unresolved WAL, WBL, head, or exemplar data.

### Loki logs

Point `--source` at a restored Loki v13 filesystem archive with its shipped TSDB indexes and chunk files. Replace `tenant-id` with the tenant for a single-tenant index.

```sh
./zbpm loki discover --source /restore/loki --tenant tenant-id

./zbpm loki export --source /restore/loki --tenant tenant-id \
  --output ./exports/loki.ndjson
```

Discovery prints an index summary to stdout. Export decodes the chunks, writes NDJSON, and prints a JSON summary to stdout. The export preserves labels, nanosecond timestamps, structured metadata, and the original log bytes. Log bodies use Base64 so non-UTF-8 bytes survive the export. Use `--max-chunks` if the default limit of 10,000 chunk references is too low for your archive. Each encoded chunk is limited to 64 MiB.

## Scope and license

This version covers offline discovery and export. Import into BetterPulse and rollback are pending. Grafana dashboard and alert conversion is tracked separately in BetterPulse.

Source code is licensed under [AGPLv3](LICENSE). Binary and container releases are pending.
