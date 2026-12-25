# ZBPM

ZSoftly BetterPulse Migrate s’exécute localement sur des sources TSDB
Prometheus restaurées et des chunks Loki expédiés afin d’inspecter et exporter
la télémétrie historique.

## Actions offertes

```sh
zbpm prometheus discover --root /restore/prometheus --manifest prometheus-manifest.json
zbpm prometheus export --root /restore/prometheus --manifest prometheus-manifest.json --output prometheus.ndjson
zbpm loki discover --source /restore/loki --tenant tenant-id
zbpm loki export --source /restore/loki --tenant tenant-id --output loki.ndjson
```

`discover` lit seulement les données sources restaurées. La découverte
Prometheus écrit un nouveau manifeste local sans modifier la source. `export`
crée de nouveaux fichiers NDJSON et manifestes locaux, refuse d’écraser une
sortie existante et bloque les exportations Prometheus ou Loki incomplètes.
Les exportations Prometheus préservent les libellés, horodatages, bits des
échantillons et métadonnées de chunks. Les exportations Loki préservent les
libellés, horodatages à la nanoseconde et octets bruts des lignes. Pour une
exportation Prometheus, le manifeste est le marqueur de complétion : après un
arrêt abrupt, traitez un fichier NDJSON sans manifeste comme non validé et
supprimez-le.

La conversion Grafana et la publication vers une destination demeurent des
jalons futurs gérés par BetterPulse; le retour arrière est un jalon ultérieur
de ZBPM. Ne distribuez pas de versions compilées avant la révision des
dépendances et des avis de licence.
