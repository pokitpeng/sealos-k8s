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
# Modified for sealos-k8s: cgroup v2 check and safe quoting.

cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
source common.sh
storage=${1:-/var/lib/registry}

check_port_inuse
if command_exists docker; then
  error "docker already exist, uninstall docker and retry"
fi
check_cmd_exits docker
check_file_exits /var/run/docker.sock
check_file_exits "$storage"

if [ ! -f /sys/fs/cgroup/cgroup.controllers ]; then
  warn "cgroup v2 is not enabled on this host (/sys/fs/cgroup/cgroup.controllers missing); Kubernetes v1.35+ requires cgroup v2."
fi

if ! command_exists apparmor_parser && [ -f ../etc/config.toml ]; then
  sed -i 's/disable_apparmor = false/disable_apparmor = true/g' ../etc/config.toml
  warn "Replace disable_apparmor = false to disable_apparmor = true"
fi
logger "check root,port,cri success"
