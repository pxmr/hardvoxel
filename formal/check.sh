#!/usr/bin/env bash
# Model-check all Hardvoxel formal configurations.
set -euo pipefail

cd "$(dirname "$0")"

workers="${TLC_WORKERS:-4}"

for cfg in MC.cfg MCRecreate.cfg MCMultiService.cfg MCMultiServiceRecreate.cfg MCLiveness.cfg; do
  printf '==> TLC with %s\n' "${cfg}"
  meta_dir="$(mktemp -d "${TMPDIR:-/tmp}/hardvoxel-tlc.XXXXXX")"
  trap 'rm -rf "${meta_dir}"' EXIT
  ./run-tlc.sh -workers "${workers}" -metadir "${meta_dir}" -config "${cfg}" Hardvoxel.tla
  rm -rf "${meta_dir}"
  trap - EXIT
done
