#!/usr/bin/env bash
# Run TLC with a pinned, checksum-verified tla2tools.jar.
#
# The jar is cached under $XDG_CACHE_HOME/hardvoxel/tlaplus (or
# ~/.cache/hardvoxel/tlaplus). Set TLA_CACHE_DIR to override the cache.
set -euo pipefail

tla_version="1.8.0"
tla_sha256="660e7b331afbf57249801377f8352d12d953c838bf94e1dedd6b4c42bc6766c8"
tla_url="https://github.com/tlaplus/tlaplus/releases/download/v${tla_version}/tla2tools.jar"
cache_dir="${TLA_CACHE_DIR:-${XDG_CACHE_HOME:-${HOME}/.cache}/hardvoxel/tlaplus}"
jar="${cache_dir}/tla2tools-${tla_version}.jar"

die() {
  printf 'run-tlc: %s\n' "$*" >&2
  exit 1
}

command -v java >/dev/null 2>&1 || die "java not found; install Java 17 or newer"
command -v curl >/dev/null 2>&1 || die "curl not found"
command -v sha256sum >/dev/null 2>&1 || die "sha256sum not found"

mkdir -p "${cache_dir}"

if [[ ! -f "${jar}" ]]; then
  tmp="$(mktemp "${cache_dir}/.tla2tools.XXXXXX")"
  trap 'rm -f "${tmp}"' EXIT
  curl -fsSL --retry 3 --retry-delay 2 "${tla_url}" -o "${tmp}"
  printf '%s  %s\n' "${tla_sha256}" "${tmp}" | sha256sum -c - >/dev/null \
    || die "checksum mismatch for ${tla_url}"
  chmod 0644 "${tmp}"
  mv "${tmp}" "${jar}"
  trap - EXIT
fi

printf '%s  %s\n' "${tla_sha256}" "${jar}" | sha256sum -c - >/dev/null \
  || die "cached ${jar} failed checksum verification; remove it and retry"

exec java -XX:+UseParallelGC -cp "${jar}" tlc2.TLC "$@"
