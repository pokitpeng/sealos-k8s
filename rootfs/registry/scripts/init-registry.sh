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
# Modified for sealos-k8s: conditional registry_htpasswd installation and safe SELinux handling.

set -euo pipefail

cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
source common.sh

readonly DATA=${1:-/var/lib/registry}
readonly CONFIG=${2:-/etc/registry}
readonly BIN_DIR=${BIN_DIR:-/usr/bin}

mkdir -p "$DATA" "$CONFIG" "${BIN_DIR}"

cp -a ../etc/registry.service /etc/systemd/system/
install -m 0755 ../cri/registry "${BIN_DIR}/registry"

cp -a ../etc/registry_config.yml "$CONFIG/"
if [ -f ../etc/registry_htpasswd ]; then
  install -m 0600 ../etc/registry_htpasswd "$CONFIG/registry_htpasswd"
fi

if [ -s /etc/selinux/config ] && grep -q 'SELINUX=enforcing' /etc/selinux/config; then
  sed -i 's/SELINUX=enforcing/SELINUX=disabled/g' /etc/selinux/config
  setenforce 0 || true
fi

check_service start registry
check_status registry

logger "init registry success"
