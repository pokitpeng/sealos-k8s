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
# Modified for sealos-k8s: non-destructive isolated cleanup for sealos-containerd only.

cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
source common.sh

storage=${1:-${criData:-/var/lib/sealos-containerd}}
readonly CRI_CONFIG=${SEALOS_SYS_CRI_CONFIG:-/etc/sealos-containerd/config.toml}
readonly CRI_CONFIG_DIR=$(dirname "${CRI_CONFIG}")
readonly CRI_SOCK_RAW=${SEALOS_SYS_CRI_ENDPOINT:-/run/sealos-containerd/containerd.sock}
readonly CRI_SOCK=${CRI_SOCK_RAW#unix://}
readonly CRI_STATE_DIR=$(dirname "${CRI_SOCK}")

# Strictly clean ONLY isolated sealos-containerd resources; never touch host
# containerd.service, Docker, /etc/containerd, /var/lib/containerd, /run/containerd,
# /usr/bin/*, or /etc/crictl.yaml.
systemctl stop sealos-containerd.service || true
systemctl disable sealos-containerd.service || true
rm -f /etc/systemd/system/sealos-containerd.service
systemctl daemon-reload

case "${CRI_CONFIG_DIR}" in
  ""|"/"|"/etc"|"/etc/containerd")
    warn "Skip removing unsafe CRI config dir: ${CRI_CONFIG_DIR}"
    ;;
  *)
    rm -rf "${CRI_CONFIG_DIR}"
    ;;
esac
rm -rf /etc/sealos-containerd

case "${storage}" in
  ""|"/"|"/var"|"/var/lib"|"/var/lib/containerd"|"/var/lib/docker")
    warn "Skip removing unsafe CRI storage dir: ${storage}"
    ;;
  *)
    rm -rf "${storage}"
    ;;
esac

case "${CRI_STATE_DIR}" in
  ""|"/"|"/run"|"/var/run"|"/run/containerd"|"/var/run/containerd")
    warn "Skip removing unsafe CRI state dir: ${CRI_STATE_DIR}"
    ;;
  *)
    rm -rf "${CRI_STATE_DIR}"
    ;;
esac
rm -rf /run/sealos-containerd

rm -rf /opt/sealos-cri

if [ -f /etc/ld.so.conf.d/sealos-containerd.conf ]; then
  rm -f /etc/ld.so.conf.d/sealos-containerd.conf
  ldconfig || true
fi

logger "clean sealos-containerd success"
