#!/usr/bin/env bash

set -euo pipefail

readonly binary_name="zbpm"
project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly project_root
readonly version="${VERSION:-}"
dist_dir="${DIST_DIR:-${project_root}/dist}"
notices_dir="${NOTICES_DIR:-}"
readonly source_archive="${SOURCE_ARCHIVE:-}"

if [[ "${dist_dir}" != /* ]]; then
  dist_dir="${project_root}/${dist_dir}"
fi
readonly dist_dir

if [[ -n "${notices_dir}" && "${notices_dir}" != /* ]]; then
  notices_dir="${project_root}/${notices_dir}"
fi
readonly notices_dir

if [[ ! "${version}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "VERSION must be a stable vX.Y.Z release version" >&2
  exit 1
fi

if [[ -e "${dist_dir}" && ! -d "${dist_dir}" ]]; then
  echo "DIST_DIR must be a directory: ${dist_dir}" >&2
  exit 1
fi

if [[ -d "${dist_dir}" ]] && [[ -n "$(find "${dist_dir}" -mindepth 1 -maxdepth 1 -print -quit)" ]]; then
  echo "refusing to package into non-empty DIST_DIR: ${dist_dir}" >&2
  exit 1
fi

if [[ -n "${notices_dir}" && ! -d "${notices_dir}" ]]; then
  echo "NOTICES_DIR must be an existing directory: ${notices_dir}" >&2
  exit 1
fi

if [[ -n "${source_archive}" && ! -s "${source_archive}" ]]; then
  echo "SOURCE_ARCHIVE must be an existing, non-empty archive: ${source_archive}" >&2
  exit 1
fi

mkdir -p "${dist_dir}"
stage_dir="$(mktemp -d "${TMPDIR:-/tmp}/zbpm-package.XXXXXX")"
trap 'rm -rf "${stage_dir}"' EXIT

package_one() {
  local goos="$1"
  local goarch="$2"
  local extension="tar.gz"
  local binary_file="${binary_name}"
  local artifact_base="${binary_name}_${version#v}_${goos}_${goarch}"
  local package_dir="${stage_dir}/${artifact_base}"
  local artifact="${dist_dir}/${artifact_base}.tar.gz"

  if [[ "${goos}" == "windows" ]]; then
    extension="zip"
    binary_file="${binary_name}.exe"
    artifact="${dist_dir}/${artifact_base}.zip"
  fi

  if [[ -e "${artifact}" ]]; then
    echo "refusing to overwrite existing artifact: ${artifact}" >&2
    exit 1
  fi

  mkdir -p "${package_dir}"
  (
    cd "${project_root}"
    CGO_ENABLED=0 GOOS="${goos}" GOARCH="${goarch}" go build \
      -mod=readonly -trimpath -buildvcs=false \
      -ldflags="-s -w -X main.version=${version}" \
      -o "${package_dir}/${binary_file}" ./cmd/zbpm
  )
  chmod 0755 "${package_dir}/${binary_file}"
  cp "${project_root}/LICENSE" "${project_root}/README.md" "${project_root}/README.fr-CA.md" "${package_dir}/"
  if [[ -n "${notices_dir}" ]]; then
    mkdir "${package_dir}/NOTICES"
    cp -R "${notices_dir}/." "${package_dir}/NOTICES/"
  fi

  if [[ "${extension}" == "tar.gz" ]]; then
    tar -C "${stage_dir}" -czf "${artifact}" "${artifact_base}"
  else
    (
      cd "${stage_dir}"
      zip -q -r "${artifact}" "${artifact_base}"
    )
  fi
  rm -rf "${package_dir}"
}

for goos in linux darwin windows; do
  for goarch in amd64 arm64; do
    package_one "${goos}" "${goarch}"
  done
done

if [[ -n "${source_archive}" ]]; then
  cp "${source_archive}" "${dist_dir}/${binary_name}_${version#v}_source.tar.gz"
fi

(
  cd "${dist_dir}"
  shasum -a 256 ./*.tar.gz ./*.zip >checksums.txt
)
