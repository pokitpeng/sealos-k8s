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
# Modified for sealos-k8s: non-intrusive coexistence preflight checks (isolated sealos-containerd,
# residue/port conflict checks, warn-only firewall notice, and cgroup v2 check).

cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
source common.sh

storage=${1:-${registryData:-/var/lib/registry}}
registry_port=${2:-${registryPort:-5000}}
cri_sock_raw=${SEALOS_SYS_CRI_ENDPOINT:-/run/sealos-containerd/containerd.sock}
cri_sock=${cri_sock_raw#unix://}

# Host Docker / system containerd coexistence is supported by default; do not block them.
if command_exists docker || [ -S /var/run/docker.sock ] || systemctl is-active --quiet containerd.service 2>/dev/null; then
  logger "Host Docker or system containerd detected; sealos-k8s will deploy isolated sealos-containerd without modifying host runtime."
fi

# 1. Precisely block isolated sealos-containerd or residual Kubernetes state
check_service_not_active sealos-containerd.service
check_service_not_exists sealos-containerd.service
check_file_exits "${cri_sock}"
check_service_not_active kubelet.service
check_file_exits /etc/kubernetes/admin.conf /etc/kubernetes/kubelet.conf

if [ "${SEALOS_SYS_IS_REGISTRY:-true}" = "true" ]; then
  check_file_exits "${storage}"
fi

# 2. Check key Kubernetes & registry ports (role-aware when invoked by sealos bootstrap)
extra_ports=()
if [ "${SEALOS_SYS_IS_MASTER:-true}" = "true" ]; then
  extra_ports+=(6443 2379 2380 10251 10252 10257 10259)
fi
check_port_inuse "${extra_ports[@]}"

if [ "${SEALOS_SYS_IS_REGISTRY:-true}" = "true" ] && [ -n "${registry_port}" ]; then
  check_single_port_inuse "${registry_port}" "Offline registry port ${registry_port} is occupied. Stop the conflicting service or pass --env registryPort=<port> to use another port."
fi

# 3. Firewall preflight notice only (never stop/disable firewalld or ufw)
check_firewall_warn "${registry_port}"

if [ ! -f /sys/fs/cgroup/cgroup.controllers ]; then
  warn "cgroup v2 is not enabled on this host (/sys/fs/cgroup/cgroup.controllers missing); Kubernetes v1.35+ requires cgroup v2."
fi

if ! command_exists apparmor_parser && [ -f ../etc/config.toml ]; then
  sed -i 's/disable_apparmor = false/disable_apparmor = true/g' ../etc/config.toml
  warn "Replace disable_apparmor = false to disable_apparmor = true"
fi
logger "check isolated runtime, ports, and prerequisites success"
