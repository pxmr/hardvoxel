#!/usr/bin/env bash
# Model-check all Hardvoxel formal configurations.
set -euo pipefail

cd "$(dirname "$0")"

workers="${TLC_WORKERS:-4}"

run_config() {
  local cfg="$1"
  local spec="$2"
  local meta_dir
  printf '==> TLC with %s\n' "${cfg}"
  meta_dir="$(mktemp -d "${TMPDIR:-/tmp}/hardvoxel-tlc.XXXXXX")"
  if ! ./run-tlc.sh -workers "${workers}" -metadir "${meta_dir}" -config "${cfg}" "${spec}"; then
    rm -rf "${meta_dir}"
    return 1
  fi
  rm -rf "${meta_dir}"
}

for cfg in MC.cfg MCRecreate.cfg MCMultiService.cfg MCMultiServiceRecreate.cfg MCLiveness.cfg MCLivenessRecreate.cfg MCLivenessMulti.cfg; do
  run_config "${cfg}" Hardvoxel.tla
done
run_config MCDomain.cfg Domain.tla
run_config MCSecrets.cfg Secrets.tla
run_config MCIsolation.cfg Isolation.tla
run_config MCEnvironments.cfg Environments.tla
run_config MCPreviews.cfg Previews.tla
run_config MCPreviewsLive.cfg Previews.tla
run_config MCUpgrade.cfg Upgrade.tla
run_config MCUpgradeLive.cfg Upgrade.tla
