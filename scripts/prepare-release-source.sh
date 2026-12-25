#!/usr/bin/env bash

set -euo pipefail

project_root="$(git -C "$(dirname "${BASH_SOURCE[0]}")/.." rev-parse --show-toplevel)"
readonly project_root
readonly version="${VERSION:-}"

if [[ $# -ne 1 ]]; then
  echo "usage: VERSION=vX.Y.Z $0 OUTPUT_DIRECTORY" >&2
  exit 1
fi

output_dir="$1"
if [[ "${output_dir}" != /* ]]; then
  output_dir="${PWD}/${output_dir}"
fi
readonly output_dir

if [[ ! "${version}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "VERSION must be a stable vX.Y.Z release version" >&2
  exit 1
fi

if [[ -e "${output_dir}" ]]; then
  echo "refusing to overwrite existing output directory: ${output_dir}" >&2
  exit 1
fi

head_commit="$(git -C "${project_root}" rev-parse HEAD)"
mkdir -p "${output_dir}"
stage_dir="$(mktemp -d "${TMPDIR:-/tmp}/zbpm-release-source.XXXXXX")"
trap 'rm -rf "${stage_dir}"' EXIT

readonly archive_root="zbpm_${version#v}_source"
readonly source_root="${stage_dir}/${archive_root}"
readonly notices_root="${output_dir}/licenses"

mkdir -p "${source_root}" "${notices_root}"
git -C "${project_root}" archive --format=tar "${head_commit}" | tar -xf - -C "${source_root}"

required_go_version="$(awk '$1 == "go" { print "go" $2; exit }' "${source_root}/go.mod")"
if [[ -z "${required_go_version}" || "$(go env GOVERSION)" != "${required_go_version}" ]]; then
  echo "Go ${required_go_version:-version from go.mod} is required" >&2
  exit 1
fi

(
  cd "${source_root}"
  GOWORK=off go mod verify
  GOWORK=off go mod vendor
)

copy_notice() {
  local source_path="$1"
  local relative_path="${source_path#"${source_root}"/vendor/}"
  local destination="${notices_root}/vendor/${relative_path}"

  mkdir -p "$(dirname "${destination}")"
  cp "${source_path}" "${destination}"
}

while IFS= read -r -d '' notice; do
  copy_notice "${notice}"
done < <(
  find "${source_root}/vendor" -type f \( \
    -iname 'AUTHORS*' -o -iname 'CONTRIBUTOR*' -o -iname 'COPYLEFT*' -o \
    -iname 'COPYING*' -o -iname 'COPYRIGHT*' -o -iname 'LEGAL*' -o \
    -iname 'LICENSE*' -o -iname 'NOTICE*' -o -iname 'PATENTS*' -o \
    -iname 'THIRD_PARTY*' -o -iname 'UNLICENSE*' \
    \) -print0
)

mkdir -p "${notices_root}/vendor" "${notices_root}/go"
cp "${source_root}/vendor/modules.txt" "${notices_root}/vendor/modules.txt"
cp "${source_root}/licenses/THIRD_PARTY_NOTICES.md" "${notices_root}/THIRD_PARTY_NOTICES.md"
cp "$(go env GOROOT)/LICENSE" "$(go env GOROOT)/PATENTS" "${notices_root}/go/"

readonly apache_license_source="${source_root}/vendor/github.com/prometheus/prometheus/LICENSE"
if [[ ! -f "${apache_license_source}" ]] || ! grep -q 'TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION' "${apache_license_source}"; then
  echo "a full Apache-2.0 license is missing from the exact vendor tree" >&2
  exit 1
fi
cp "${apache_license_source}" "${notices_root}/Apache-2.0.txt"

if grep -Fq '# github.com/grafana/loki/v3 ' "${source_root}/vendor/modules.txt"; then
  readonly loki_license="${notices_root}/vendor/github.com/grafana/loki/v3/LICENSE"
  if [[ ! -f "${loki_license}" ]] || ! grep -qi 'GNU AFFERO GENERAL PUBLIC LICENSE' "${loki_license}"; then
    echo "native Loki AGPL license is missing" >&2
    exit 1
  fi
fi

cp -R "${notices_root}/." "${source_root}/licenses/"
tar -C "${stage_dir}" -czf "${output_dir}/${archive_root}.tar.gz" "${archive_root}"
