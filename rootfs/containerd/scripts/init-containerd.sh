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
# Modified for sealos-k8s: containerd 2.x static binaries + runc + certs.d Basic Auth.

set -euo pipefail

cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
source common.sh

registry_domain=${1:-${registryDomain:-sealos.hub}}
registry_port=${2:-${registryPort:-5000}}
readonly BIN_DIR=${BIN_DIR:-/usr/bin}

if [ ! -f /sys/fs/cgroup/cgroup.controllers ]; then
  warn "Host does not appear to be running cgroup v2 (/sys/fs/cgroup/cgroup.controllers not found); Kubernetes v1.35+ requires cgroup v2."
fi

# Optional legacy libseccomp support (not required for containerd-static + static runc)
if [ -f ../cri/libseccomp.tar.gz ]; then
  mkdir -p /opt/containerd
  tar -zxf ../cri/libseccomp.tar.gz -C /opt/containerd
  echo "/opt/containerd/lib" >/etc/ld.so.conf.d/containerd.conf
  ldconfig
fi

mkdir -p /etc/containerd/certs.d "${BIN_DIR}"
cp ../etc/containerd.service /etc/systemd/system/

# Install containerd 2.x binaries (official containerd-static tarball layout: bin/*)
if [ -f ../cri/containerd-static.tar.gz ]; then
  tar -zxf ../cri/containerd-static.tar.gz --strip-components=1 -C "${BIN_DIR}"
  while IFS= read -r entry; do
    bin_name="${entry##*/}"
    if [ -n "${bin_name}" ] && [ -f "${BIN_DIR}/${bin_name}" ]; then
      chmod a+x "${BIN_DIR}/${bin_name}"
    fi
  done < <(tar -tzf ../cri/containerd-static.tar.gz)
elif [ -f ../cri/cri-containerd.tar.gz ]; then
  tar -zxf ../cri/cri-containerd.tar.gz --strip-components=2 -C "${BIN_DIR}"
  while IFS= read -r entry; do
    bin_name="${entry##*/}"
    if [ -n "${bin_name}" ] && [ -f "${BIN_DIR}/${bin_name}" ]; then
      chmod a+x "${BIN_DIR}/${bin_name}"
    fi
  done < <(tar -tzf ../cri/cri-containerd.tar.gz)
else
  error "No containerd archive found under ../cri/ (expected containerd-static.tar.gz)"
fi

# Install static runc binary
if [ -f ../cri/runc ]; then
  install -m 0755 ../cri/runc "${BIN_DIR}/runc"
fi

# Install crictl early if bundled so CRI checks work immediately after containerd starts
if [ -f ../bin/crictl ]; then
  install -m 0755 ../bin/crictl "${BIN_DIR}/crictl"
elif [ -f ../cri/crictl ]; then
  install -m 0755 ../cri/crictl "${BIN_DIR}/crictl"
fi

cp ../etc/config.toml /etc/containerd/config.toml

# Configure certs.d hosts.toml for private offline registry (with optional Basic Auth)
certs_dir="/etc/containerd/certs.d/${registry_domain}:${registry_port}"
hosts_file="${certs_dir}/hosts.toml"
mkdir -p "${certs_dir}"

if [ -f ../etc/hosts.toml ]; then
  cp ../etc/hosts.toml "${hosts_file}"
else
  cat >"${hosts_file}" <<EOF
server = "http://${registry_domain}:${registry_port}"

[host."http://${registry_domain}:${registry_port}"]
  capabilities = ["pull", "resolve", "push"]
  skip_verify = true
EOF
fi

# Ensure Basic Auth header is present when credentials are supplied via env
# without leaking plaintext credentials or base64 tokens to logs.
if [ -n "${registryUsername:-}" ] && [ -n "${registryPassword:-}" ]; then
  if ! grep -q 'authorization[[:space:]]*=' "${hosts_file}" 2>/dev/null; then
    basic_auth="$(printf '%s:%s' "${registryUsername}" "${registryPassword}" | base64 | tr -d '\n')"
    cat >>"${hosts_file}" <<EOF
  [host."http://${registry_domain}:${registry_port}".header]
    authorization = "Basic ${basic_auth}"
EOF
    unset basic_auth
  fi
  chmod 0600 "${hosts_file}"
  logger "configured containerd certs.d hosts.toml with registry authentication for ${registry_domain}:${registry_port}"
else
  chmod 0644 "${hosts_file}"
  logger "configured containerd certs.d hosts.toml without authentication for ${registry_domain}:${registry_port}"
fi

systemctl enable containerd.service
systemctl daemon-reload
systemctl restart containerd.service
check_status containerd
logger "init containerd success"
