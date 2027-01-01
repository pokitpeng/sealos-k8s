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
# Modified for sealos-k8s: non-destructive isolated cleanup for sealos-containerd only,
# with strict path normalization, traversal rejection, and protected directory blacklist.

normalize_clean_path_lexical() {
  local raw="$1"
  # Trim leading and trailing whitespace
  raw="${raw#"${raw%%[![:space:]]*}"}"
  raw="${raw%"${raw##*[![:space:]]}"}"
  # Reject empty or non-absolute paths
  if [ -z "${raw}" ] || [[ "${raw}" != /* ]]; then
    return 1
  fi
  # Reject any ".." path traversal segment explicitly
  if [[ "/${raw}/" == *"/../"* ]]; then
    return 1
  fi
  local norm="${raw}"
  while [[ "${norm}" == *"//"* ]]; do
    norm="${norm//\/\//\/}"
  done
  while [[ "${norm}" == *"/./"* ]]; do
    norm="${norm//\/.\//\/}"
  done
  if [[ "${norm}" == */. ]]; then
    norm="${norm%/.}"
    [ -z "${norm}" ] && norm="/"
  fi
  while [ "${#norm}" -gt 1 ] && [[ "${norm}" == */ ]]; do
    norm="${norm%/}"
  done
  if [ -z "${norm}" ] || [[ "${norm}" != /* ]]; then
    return 1
  fi
  printf '%s\n' "${norm}"
}

normalize_clean_path() {
  normalize_clean_path_lexical "$1"
}

is_protected_clean_path() {
  local p="$1"
  # Top-level and shared parent directories that must never be deleted directly.
  case "${p}" in
    "/"|"/etc"|"/var"|"/var/lib"|"/run"|"/var/run"|"/opt"|"/usr"|"/usr/local"|\
    "/home"|"/root"|"/tmp"|"/boot"|"/dev"|"/proc"|"/sys"|"/lib"|"/lib64"|"/srv"|"/mnt"|"/media")
      return 0
      ;;
  esac

  # Critical host and cluster directory trees (neither the directory itself nor
  # any child path under it may be deleted by clean-containerd.sh).
  local protected=""
  for protected in \
    "/usr/bin" \
    "/usr/sbin" \
    "/usr/local/bin" \
    "/usr/local/sbin" \
    "/bin" \
    "/sbin" \
    "/var/lib/docker" \
    "/var/lib/containerd" \
    "/etc/docker" \
    "/etc/containerd" \
    "/run/containerd" \
    "/var/run/containerd" \
    "/etc/kubernetes" \
    "/var/lib/etcd" \
    "/var/lib/kubelet" \
    "/var/lib/registry"
  do
    if [ "${p}" = "${protected}" ] || [[ "${p}" == "${protected}/"* ]]; then
      return 0
    fi
  done

  return 1
}

is_safe_clean_path() {
  local raw="$1"
  local lexical=""
  if ! lexical="$(normalize_clean_path_lexical "${raw}")"; then
    return 1
  fi
  if is_protected_clean_path "${lexical}"; then
    return 1
  fi

  # Also resolve symlinks (when realpath -m is available) so a symlink pointing
  # into a protected host/cluster directory (e.g. /tmp/link -> /var/lib/docker)
  # is also rejected, while lexical check above protects symlinked host paths
  # (e.g. /var/lib/containerd -> /data/containerd).
  if command -v realpath >/dev/null 2>&1; then
    local resolved=""
    resolved="$(realpath -m -- "${lexical}" 2>/dev/null || true)"
    if [ -z "${resolved}" ] || [[ "${resolved}" != /* ]]; then
      return 1
    fi
    if is_protected_clean_path "${resolved}"; then
      return 1
    fi
  fi

  printf '%s\n' "${lexical}"
  return 0
}

safe_remove_dir() {
  local label="$1"
  local raw="$2"
  local norm=""
  if ! norm="$(is_safe_clean_path "${raw}")"; then
    warn "Skip removing unsafe ${label}: ${raw}"
    return 1
  fi
  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ]; then
    logger "[dry-run] would remove ${label}: ${norm}"
    return 0
  fi
  rm -rf -- "${norm}"
  return 0
}

safe_remove_parent_dir_of_file() {
  local label="$1"
  local raw_file="$2"
  local norm_file=""
  if ! norm_file="$(normalize_clean_path "${raw_file}")"; then
    warn "Skip removing unsafe ${label} (invalid path): ${raw_file}"
    return 1
  fi
  local parent_dir=""
  parent_dir="$(dirname "${norm_file}")"
  safe_remove_dir "${label}" "${parent_dir}"
}

clean_cri_bin_dir() {
  local raw_bin_dir="$1"
  local norm_bin_dir=""
  if ! norm_bin_dir="$(is_safe_clean_path "${raw_bin_dir}")"; then
    warn "Skip removing unsafe CRI bin dir: ${raw_bin_dir}"
    return 1
  fi
  safe_remove_dir "CRI bin dir" "${norm_bin_dir}" || return 1

  # Only remove the parent directory when it is a dedicated isolated directory
  # (e.g. /opt/sealos-cri or */sealos-cri/bin) and also passes the safety check.
  local parent_dir=""
  parent_dir="$(dirname "${norm_bin_dir}")"
  local norm_parent=""
  if norm_parent="$(is_safe_clean_path "${parent_dir}")"; then
    local base_bin=""
    local base_parent=""
    base_bin="$(basename "${norm_bin_dir}")"
    base_parent="$(basename "${norm_parent}")"
    if [ "${norm_parent}" = "/opt/sealos-cri" ] || { [ "${base_bin}" = "bin" ] && [[ "${base_parent}" == *sealos-cri* || "${base_parent}" == *sealos-containerd* ]]; }; then
      safe_remove_dir "CRI dedicated parent dir" "${norm_parent}" || true
    fi
  fi
  return 0
}

main() {
  cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
  source common.sh

  local storage="${1:-${criData:-/var/lib/sealos-containerd}}"
  local cri_config="${SEALOS_SYS_CRI_CONFIG:-/etc/sealos-containerd/config.toml}"
  local cri_sock_raw="${SEALOS_SYS_CRI_ENDPOINT:-/run/sealos-containerd/containerd.sock}"
  cri_sock_raw="${cri_sock_raw#"${cri_sock_raw%%[![:space:]]*}"}"
  cri_sock_raw="${cri_sock_raw%"${cri_sock_raw##*[![:space:]]}"}"
  local cri_sock="${cri_sock_raw#unix://}"
  local cri_bin_dir="${SEALOS_SYS_CRI_BIN_DIR:-/opt/sealos-cri/bin}"

  # Strictly clean ONLY isolated sealos-containerd resources; never touch host
  # containerd.service, Docker, /etc/containerd, /var/lib/containerd, /run/containerd,
  # /usr/bin/*, or /etc/crictl.yaml.
  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" != "1" ]; then
    systemctl stop sealos-containerd.service || true
    systemctl disable sealos-containerd.service || true
    rm -f /etc/systemd/system/sealos-containerd.service
    systemctl daemon-reload
  fi

  safe_remove_parent_dir_of_file "CRI config dir" "${cri_config}" || true
  safe_remove_dir "CRI storage dir" "${storage}" || true
  safe_remove_parent_dir_of_file "CRI state dir" "${cri_sock}" || true
  clean_cri_bin_dir "${cri_bin_dir}" || true

  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" != "1" ] && [ -f /etc/ld.so.conf.d/sealos-containerd.conf ]; then
    rm -f /etc/ld.so.conf.d/sealos-containerd.conf
    ldconfig || true
  fi

  logger "clean sealos-containerd success"
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
  main "$@"
fi
