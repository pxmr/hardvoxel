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


run_violation() {
  local cfg="$1"
  local spec="$2"
  local expected="$3"
  local meta_dir log
  printf '==> TLC with %s (expect %s violation)\n' "${cfg}" "${expected}"
  meta_dir="$(mktemp -d "${TMPDIR:-/tmp}/hardvoxel-tlc.XXXXXX")"
  log="${meta_dir}.log"
  if ./run-tlc.sh -workers "${workers}" -metadir "${meta_dir}" -config "${cfg}" "${spec}" >"${log}" 2>&1; then
    rm -rf "${meta_dir}" "${log}"
    printf 'error: %s unexpectedly passed\n' "${cfg}" >&2
    return 1
  fi
  if ! grep -q "Error: Invariant ${expected} is violated." "${log}"; then
    tail -40 "${log}" >&2
    rm -rf "${meta_dir}" "${log}"
    printf 'error: %s did not violate %s\n' "${cfg}" "${expected}" >&2
    return 1
  fi
  rm -rf "${meta_dir}" "${log}"
}

for cfg in MC.cfg MCRecreate.cfg MCMultiService.cfg MCMultiServiceRecreate.cfg MCLiveness.cfg MCLivenessRecreate.cfg MCLivenessMulti.cfg; do
  run_config "${cfg}" Hardvoxel.tla
done
run_config MCDomain.cfg Domain.tla
run_config MCSecrets.cfg Secrets.tla
run_config MCIsolation.cfg Isolation.tla
run_config MCEnvironments.cfg Environments.tla
run_config MCUpgrade.cfg Upgrade.tla
run_config MCUpgradeLive.cfg Upgrade.tla
run_config MCCore.cfg Core.tla
run_config MCCoreLive.cfg Core.tla
run_violation MCCoreGateOff.cfg Core.tla OnlyAdmissibleCore
run_violation MCCoreMinimalityOff.cfg Core.tla NoDuplicateAlternative
run_violation MCCoreCoverageOff.cfg Core.tla CoverageFeasible
