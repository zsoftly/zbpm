# Third-party notices / Avis de tiers

ZBPM is licensed under the GNU Affero General Public License, version 3.0. The
complete license is in the repository's top-level `LICENSE` file.

Each release source archive contains a `vendor/` directory and complete copies
of applicable third-party licence, notice, copyright, patent, and attribution
files in `licenses/vendor/`. Binary release packages include supplied notices
under `NOTICES/`; container releases use `/licenses`. The release preparation
process also includes
`licenses/vendor/modules.txt`, which identifies the exact Go modules and
versions, plus the Go toolchain licence and patent notices in
`licenses/go/`. To build an extracted source archive without network access,
run `GOTOOLCHAIN=local GOPROXY=off GOWORK=off go build -mod=vendor ./cmd/zbpm`.

ZBPM est concédé sous licence GNU Affero General Public License, version 3.0.
Le texte complet de la licence se trouve dans le fichier `LICENSE` à la racine
du dépôt.

Chaque archive source publiée contient un répertoire `vendor/` ainsi que les
copies complètes des licences, avis, droits d'auteur, brevets et attributions
applicables dans `licenses/vendor/`. Les paquets binaires publiés incluent les
avis fournis dans `NOTICES/`; les images de conteneur utilisent `/licenses`.
Le processus de préparation inclut aussi
`licenses/vendor/modules.txt`, qui identifie les modules Go et leurs versions
exactes, ainsi que les avis de licence et de brevets de l'outillage Go dans
`licenses/go/`. Pour compiler une archive source extraite sans réseau, lancez
`GOTOOLCHAIN=local GOPROXY=off GOWORK=off go build -mod=vendor ./cmd/zbpm`.
