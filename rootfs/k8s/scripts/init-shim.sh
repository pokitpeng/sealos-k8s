#!/bin/bash
# Copyright © 2022 sealos.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# Modified for sealos-k8s: secure config permissions, isolated crictl.yaml (never overwrite /etc/crictl.yaml),
# and wait for shim socket readiness.

set -euo pipefail

cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
source common.sh
normalize_shim_abs_path() {
  local p="$1"
  if [[ "${p}" == *$'\n'* || "${p}" == *$'\r'* ]]; then
    return 1
  fi
  p="${p#"${p%%[![:space:]]*}"}"
  p="${p%"${p##*[![:space:]]}"}"
  if [ -z "${p}" ] || [[ "${p}" != /* ]] || [[ "/${p}/" == *"/../"* ]]; then
    return 1
  fi
  while [[ "${p}" == *"//"* ]]; do
    p="${p//\/\//\/}"
  done
  while [[ "${p}" == *"/./"* ]]; do
    p="${p//\/.\//\/}"
  done
  if [[ "${p}" == */. ]]; then
    p="${p%/.}"
    [ -z "${p}" ] && p="/"
  fi
  while [ "${#p}" -gt 1 ] && [[ "${p}" == */ ]]; do
    p="${p%/}"
  done
  printf '%s\n' "${p}"
}

readonly BIN_DIR=${BIN_DIR:-/usr/bin}
CRI_CONFIG="$(normalize_shim_abs_path "${SEALOS_SYS_CRI_CONFIG:-/etc/sealos-containerd/config.toml}")" || error "Invalid SEALOS_SYS_CRI_CONFIG path"
CRI_CONFIG_DIR="$(dirname "${CRI_CONFIG}")"
readonly CRI_CONFIG CRI_CONFIG_DIR
readonly SHIM_SOCK_RAW=${SEALOS_SYS_IMAGE_ENDPOINT:-/var/run/image-cri-shim.sock}
readonly SHIM_SOCK=${SHIM_SOCK_RAW#unix://}

cp -f ../etc/image-cri-shim.service /etc/systemd/system/
install -m 0600 ../etc/image-cri-shim.yaml /etc/image-cri-shim.yaml
install -m 0755 ../cri/image-cri-shim "${BIN_DIR}/image-cri-shim"

# Place crictl.yaml strictly inside the isolated config directory so host /etc/crictl.yaml is never overwritten.
if [ -f ../etc/crictl.yaml ]; then
  mkdir -p "${CRI_CONFIG_DIR}"
  cp -f ../etc/crictl.yaml "${CRI_CONFIG_DIR}/crictl.yaml"
fi

systemctl enable image-cri-shim.service
systemctl daemon-reload
systemctl restart image-cri-shim.service
check_status image-cri-shim

for _ in $(seq 1 20); do
  if [ -S "${SHIM_SOCK}" ]; then
    break
  fi
  sleep 0.5
done
if [ ! -S "${SHIM_SOCK}" ]; then
  warn "image-cri-shim socket ${SHIM_SOCK} not ready after 10s"
fi

logger "init shim success"
