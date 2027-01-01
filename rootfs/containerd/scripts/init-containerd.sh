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
# Modified for sealos-k8s: isolated sealos-containerd 2.x static binaries + runc + certs.d Basic Auth.

set -euo pipefail

cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
source common.sh

registry_domain=${1:-${registryDomain:-sealos.hub}}
registry_port=${2:-${registryPort:-5000}}
readonly CRI_BIN_DIR=${SEALOS_SYS_CRI_BIN_DIR:-/opt/sealos-cri/bin}
readonly CRI_CONFIG=${SEALOS_SYS_CRI_CONFIG:-/etc/sealos-containerd/config.toml}
readonly CRI_CONFIG_DIR=$(dirname "${CRI_CONFIG}")
readonly CRI_SOCK_RAW=${SEALOS_SYS_CRI_ENDPOINT:-/run/sealos-containerd/containerd.sock}
readonly CRI_SOCK=${CRI_SOCK_RAW#unix://}
readonly CRI_SERVICE="sealos-containerd.service"

if [ ! -f /sys/fs/cgroup/cgroup.controllers ]; then
  warn "Host does not appear to be running cgroup v2 (/sys/fs/cgroup/cgroup.controllers not found); Kubernetes v1.35+ requires cgroup v2."
fi

# Optional legacy libseccomp support (not required for containerd-static + static runc)
if [ -f ../cri/libseccomp.tar.gz ]; then
  mkdir -p /opt/sealos-cri
  tar -zxf ../cri/libseccomp.tar.gz -C /opt/sealos-cri
  echo "/opt/sealos-cri/lib" >/etc/ld.so.conf.d/sealos-containerd.conf
  ldconfig
fi

mkdir -p "${CRI_CONFIG_DIR}/certs.d" "${CRI_BIN_DIR}" /etc/systemd/system
cp ../etc/containerd.service "/etc/systemd/system/${CRI_SERVICE}"

tmp_extract_dir=""
tmp_hosts=""
cleanup() {
  if [ -n "${tmp_extract_dir}" ] && [ -d "${tmp_extract_dir}" ]; then
    rm -rf "${tmp_extract_dir}"
  fi
  if [ -n "${tmp_hosts}" ] && [ -f "${tmp_hosts}" ]; then
    rm -f "${tmp_hosts}"
  fi
}
trap cleanup EXIT

install_tar_binaries() {
  local archive="$1"
  local strip_components="$2"
  tmp_extract_dir="$(mktemp -d -t sealos-containerd-extract.XXXXXX)"
  tar -zxf "${archive}" --strip-components="${strip_components}" -C "${tmp_extract_dir}"
  while IFS= read -r -d '' bin_file; do
    install -m 0755 "${bin_file}" "${CRI_BIN_DIR}/$(basename "${bin_file}")"
  done < <(find "${tmp_extract_dir}" -type f -print0)
  rm -rf "${tmp_extract_dir}"
  tmp_extract_dir=""
}

# Install containerd 2.x binaries atomically into isolated /opt/sealos-cri/bin without touching /usr/bin
if [ -f ../cri/containerd-static.tar.gz ]; then
  install_tar_binaries ../cri/containerd-static.tar.gz 1
elif [ -f ../cri/cri-containerd.tar.gz ]; then
  install_tar_binaries ../cri/cri-containerd.tar.gz 2
else
  error "No containerd archive found under ../cri/ (expected containerd-static.tar.gz)"
fi

# Install static runc binary into isolated /opt/sealos-cri/bin
if [ -f ../cri/runc ]; then
  install -m 0755 ../cri/runc "${CRI_BIN_DIR}/runc"
fi

# Install crictl into isolated /opt/sealos-cri/bin so CRI checks work immediately after sealos-containerd starts
if [ -f ../cri/crictl ]; then
  install -m 0755 ../cri/crictl "${CRI_BIN_DIR}/crictl"
elif [ -f ../bin/crictl ]; then
  install -m 0755 ../bin/crictl "${CRI_BIN_DIR}/crictl"
fi

cp ../etc/config.toml "${CRI_CONFIG}"

# Configure certs.d hosts.toml for private offline registry (with optional Basic Auth)
certs_dir="${CRI_CONFIG_DIR}/certs.d/${registry_domain}:${registry_port}"
hosts_file="${certs_dir}/hosts.toml"
mkdir -p "${certs_dir}"

if [ -f ../etc/hosts.toml ]; then
  install -m 0600 ../etc/hosts.toml "${hosts_file}"
else
  (
    umask 077
    cat >"${hosts_file}" <<EOF
server = "http://${registry_domain}:${registry_port}"

[host."http://${registry_domain}:${registry_port}"]
  capabilities = ["pull", "resolve", "push"]
EOF
  )
fi

# Ensure Basic Auth header is present/updated when credentials are supplied via env
# without leaking plaintext credentials or base64 tokens to logs or process args.
if [ -n "${registryUsername:-}" ] && [ -n "${registryPassword:-}" ]; then
  basic_auth="$(printf '%s:%s' "${registryUsername}" "${registryPassword}" | base64 | tr -d '\n')"
  if grep -qE 'authorization[[:space:]]*=' "${hosts_file}" 2>/dev/null; then
    tmp_hosts="$(mktemp "${certs_dir}/hosts.toml.XXXXXX")"
    chmod 0600 "${tmp_hosts}"
    while IFS= read -r line || [ -n "${line}" ]; do
      if [[ "${line}" =~ ^([[:space:]]*)authorization[[:space:]]*= ]]; then
        printf '%sauthorization = "Basic %s"\n' "${BASH_REMATCH[1]}" "${basic_auth}"
      else
        printf '%s\n' "${line}"
      fi
    done <"${hosts_file}" >"${tmp_hosts}"
    mv -f "${tmp_hosts}" "${hosts_file}"
    tmp_hosts=""
  else
    if [ -s "${hosts_file}" ] && [ -n "$(tail -c 1 "${hosts_file}")" ]; then
      printf '\n' >>"${hosts_file}"
    fi
    cat >>"${hosts_file}" <<EOF
  [host."http://${registry_domain}:${registry_port}".header]
    authorization = "Basic ${basic_auth}"
EOF
  fi
  unset basic_auth
fi

# Derive final permissions and log message from actual hosts.toml content
if grep -qE 'authorization[[:space:]]*=' "${hosts_file}" 2>/dev/null; then
  chmod 0600 "${hosts_file}"
  logger "configured sealos-containerd certs.d hosts.toml with registry authentication for ${registry_domain}:${registry_port}"
else
  chmod 0644 "${hosts_file}"
  logger "configured sealos-containerd certs.d hosts.toml without authentication for ${registry_domain}:${registry_port}"
fi

systemctl enable "${CRI_SERVICE}"
systemctl daemon-reload
systemctl restart "${CRI_SERVICE}"
check_status "${CRI_SERVICE}"

for _ in $(seq 1 20); do
  if [ -S "${CRI_SOCK}" ]; then
    break
  fi
  sleep 0.5
done
if [ ! -S "${CRI_SOCK}" ]; then
  warn "sealos-containerd socket ${CRI_SOCK} not ready after 10s"
fi

logger "init sealos-containerd success"
