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
# Modified for sealos-k8s: clean 90-sealos-k8s.conf and legacy sealos-k8s.conf under SYSCTL_D_DIR, preserve host conntrack, and idempotent systemd cleanup.

cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
source common.sh
readonly BIN_DIR=${BIN_DIR:-/usr/bin}
readonly SYSCTL_D_DIR=${SYSCTL_D_DIR:-/etc/sysctl.d}
systemctl stop kubelet || true
systemctl disable kubelet || true
systemctl daemon-reload

rm -f "${BIN_DIR}/kubelet-pre-start.sh"
rm -f "${BIN_DIR}/kubelet-post-stop.sh"
rm -f "${BIN_DIR}/kubeadm"
rm -f "${BIN_DIR}/kubectl"
rm -f "${BIN_DIR}/kubelet"

rm -f "${SYSCTL_D_DIR}/90-sealos-k8s.conf"
rm -f "${SYSCTL_D_DIR}/sealos-k8s.conf"
if [ -f /etc/sysctl.conf ]; then
  sed -i '/ # sealos/d' /etc/sysctl.conf
fi
sealos_b='### sealos begin ###'
sealos_e='### sealos end ###'
if [ -f /etc/security/limits.conf ] && grep -E "($sealos_b|$sealos_e)" /etc/security/limits.conf >/dev/null 2>&1; then
  slb=$(grep -nE "($sealos_b|$sealos_e)" /etc/security/limits.conf | head -n 1 | awk -F: '{print $1}')
  sle=$(grep -nE "($sealos_b|$sealos_e)" /etc/security/limits.conf | tail -n 1 | awk -F: '{print $1}')
  sed -i "${slb},${sle}d" /etc/security/limits.conf
fi
rm -f /etc/systemd/system/kubelet.service
rm -rf /etc/systemd/system/kubelet.service.d
rm -rf /var/lib/kubelet/
logger "clean kubelet success"
