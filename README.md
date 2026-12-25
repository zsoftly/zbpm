# ZBPM

ZSoftly BetterPulse Migrate runs locally against restored Prometheus TSDB
sources and Loki shipped chunks to inspect and export historical telemetry.

## Available actions

```sh
zbpm prometheus discover --root /restore/prometheus --manifest prometheus-manifest.json
zbpm prometheus export --root /restore/prometheus --manifest prometheus-manifest.json --output prometheus.ndjson
zbpm loki discover --source /restore/loki --tenant tenant-id
zbpm loki export --source /restore/loki --tenant tenant-id --output loki.ndjson
```

`discover` reads only restored source data. Prometheus discovery writes a new
local manifest; it never changes the source. `export` creates new local NDJSON
and manifest files, refuses to overwrite output, and withholds incomplete
Prometheus or Loki exports.
Prometheus exports preserve stored labels, timestamps, sample bits, and chunk
metadata. Loki exports preserve labels, nanosecond timestamps, and raw line bytes.
For Prometheus export, the manifest is the completion marker: after an abrupt
stop, treat an NDJSON file without its manifest as uncommitted and discard it.

Grafana conversion and destination publishing remain BetterPulse-owned future
milestones; rollback is a later ZBPM milestone. Do not distribute builds until
the bundled dependency and licensing notices have been reviewed.
