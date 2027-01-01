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
# Modified for sealos-k8s: idempotent floor-rendered 90-sealos-k8s.conf drop-in (with legacy sealos-k8s.conf cleanup),
# non-destructive firewall handling, isolated /opt/sealos-cri/bin/crictl usage, and K8s v1.34+ compatibility.

set -euo pipefail

cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
readonly BIN_DIR=${BIN_DIR:-/usr/bin}
readonly SYSCTL_D_DIR=${SYSCTL_D_DIR:-/etc/sysctl.d}
readonly CRI_BIN_DIR=${SEALOS_SYS_CRI_BIN_DIR:-/opt/sealos-cri/bin}
readonly CRI_SOCK_RAW=${SEALOS_SYS_CRI_ENDPOINT:-/run/sealos-containerd/containerd.sock}
readonly CRI_ENDPOINT="unix://${CRI_SOCK_RAW#unix://}"
readonly SHIM_SOCK_RAW=${SEALOS_SYS_IMAGE_ENDPOINT:-/var/run/image-cri-shim.sock}
readonly IMAGE_ENDPOINT="unix://${SHIM_SOCK_RAW#unix://}"

# localhost for hosts
grep -qE '127\.0\.0\.1[[:space:]].*localhost' /etc/hosts || echo "127.0.0.1 localhost" >>/etc/hosts
grep -qE '::1[[:space:]].*localhost' /etc/hosts || echo "::1 localhost" >>/etc/hosts

install -m 0755 ../scripts/kubelet-pre-start.sh "${BIN_DIR}/kubelet-pre-start.sh"
install -m 0755 ../scripts/kubelet-post-stop.sh "${BIN_DIR}/kubelet-post-stop.sh"

source common.sh

# Write sysctl drop-in (idempotent, floor-only for resource limits, and compatible with distros without /etc/sysctl.conf)
mkdir -p "${SYSCTL_D_DIR}"
rm -f "${SYSCTL_D_DIR}/sealos-k8s.conf"
render_sealos_sysctl_conf ../etc/sysctl.d/90-sealos-k8s.conf "${SYSCTL_D_DIR}/90-sealos-k8s.conf"
for sysctl_conf in ../etc/sysctl.d/*.conf; do
  if [ -f "${sysctl_conf}" ] && [ "$(basename "${sysctl_conf}")" != "90-sealos-k8s.conf" ]; then
    install -m 0644 "${sysctl_conf}" "${SYSCTL_D_DIR}/$(basename "${sysctl_conf}")"
  fi
done
bash "${BIN_DIR}/kubelet-pre-start.sh"

sealos_b='### sealos begin ###'
sealos_e='### sealos end ###'
if ! grep -E "($sealos_b|$sealos_e)" /etc/security/limits.conf >/dev/null 2>&1; then
  {
    echo "$sealos_b"
    grep -vE '^(#|$)' ../etc/limits.d/*.conf | awk '{print $1,$2,$3,$4}'
    echo "$sealos_e"
  } >>/etc/security/limits.conf
fi

for bin_file in ../bin/*; do
  if [ -f "${bin_file}" ]; then
    bin_name="$(basename "${bin_file}")"
    # Never install crictl into host BIN_DIR (/usr/bin); it is installed isolated in CRI_BIN_DIR.
    if [ "${bin_name}" = "crictl" ]; then
      continue
    fi
    install -m 0755 "${bin_file}" "${BIN_DIR}/${bin_name}"
  fi
done

# Pull pause image after image-cri-shim is running using the isolated crictl & endpoints
if [ -n "${registryDomain:-}" ] && [ -n "${registryPort:-}" ] && [ -n "${sandboxImage:-}" ]; then
  crictl_bin="${CRI_BIN_DIR}/crictl"
  if [ ! -x "${crictl_bin}" ]; then
    crictl_bin="crictl"
  fi
  logger "pull pause image ${registryDomain}:${registryPort}/${sandboxImage}"
  "${crictl_bin}" --runtime-endpoint "${CRI_ENDPOINT}" --image-endpoint "${IMAGE_ENDPOINT}" pull "${registryDomain}:${registryPort}/${sandboxImage}"
fi

mkdir -p /etc/systemd/system
cp ../etc/kubelet.service /etc/systemd/system/
cp -a ../etc/systemd/system /etc/systemd && systemctl daemon-reload
mkdir -p /var/lib/kubelet
systemctl enable kubelet
logger "init kubelet success"
