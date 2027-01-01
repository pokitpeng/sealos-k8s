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
# Modified for sealos-k8s: node-local install manifest as primary source of truth,
# non-destructive ownership-aware isolated cleanup for sealos-containerd only,
# with strict path normalization, traversal rejection, and protected directory blacklist.

has_unsafe_shell_metachars() {
  local raw="$1"
  case "${raw}" in
    *$'\n'*|*$'\r'*|*'$('*|*'`'*|*';'*|*'|'*|*'&'*|*'<'*|*'>'*)
      return 0
      ;;
  esac
  return 1
}

normalize_clean_path_lexical() {
  local raw="$1"
  if [[ "${raw}" == *$'\n'* || "${raw}" == *$'\r'* ]]; then
    return 1
  fi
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

is_valid_bin_basename() {
  local name="$1"
  [ -n "${name}" ] || return 1
  [ "${name}" != "." ] && [ "${name}" != ".." ] || return 1
  [[ "${name}" =~ ^[a-zA-Z0-9._+-]+$ ]]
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
    "/etc/systemd" \
    "/etc/ld.so.conf.d" \
    "/opt/cni" \
    "/etc/cni" \
    "/var/lib/cni" \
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
  if has_unsafe_shell_metachars "${raw}"; then
    return 1
  fi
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

is_dedicated_cri_parent_dir() {
  local norm_bin_dir="$1"
  local norm_parent="$2"
  local expected_parent=""
  expected_parent="$(dirname "${norm_bin_dir}")"
  if [ "${norm_parent}" != "${expected_parent}" ]; then
    return 1
  fi
  local base_bin=""
  local base_parent=""
  base_bin="$(basename "${norm_bin_dir}")"
  base_parent="$(basename "${norm_parent}")"
  if [ "${norm_parent}" = "/opt/sealos-cri" ] || { [ "${base_bin}" = "bin" ] && [[ "${base_parent}" == *sealos-cri* || "${base_parent}" == *sealos-containerd* ]]; }; then
    return 0
  fi
  return 1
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

safe_rmdir_if_empty() {
  local label="$1"
  local raw="$2"
  local norm=""
  if ! norm="$(is_safe_clean_path "${raw}")"; then
    warn "Skip rmdir unsafe ${label}: ${raw}"
    return 1
  fi
  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ]; then
    logger "[dry-run] would rmdir if empty ${label}: ${norm}"
    return 0
  fi
  if [ -d "${norm}" ] && [ ! -L "${norm}" ]; then
    rmdir -- "${norm}" 2>/dev/null || true
  fi
  return 0
}

safe_remove_file_under_dir() {
  local label="$1"
  local raw_dir="$2"
  local raw_file="$3"
  local norm_dir=""
  local norm_file=""
  if ! norm_dir="$(is_safe_clean_path "${raw_dir}")"; then
    warn "Skip removing ${label} under unsafe dir: ${raw_dir}"
    return 1
  fi
  if ! norm_file="$(is_safe_clean_path "${raw_file}")"; then
    warn "Skip removing unsafe ${label}: ${raw_file}"
    return 1
  fi
  if [[ "${norm_file}" != "${norm_dir}/"* ]]; then
    warn "Skip removing ${label} outside expected dir (${norm_dir}): ${norm_file}"
    return 1
  fi
  if command -v realpath >/dev/null 2>&1; then
    local resolved_dir=""
    local resolved_file_parent=""
    resolved_dir="$(realpath -m -- "${norm_dir}" 2>/dev/null || true)"
    resolved_file_parent="$(realpath -m -- "$(dirname "${norm_file}")" 2>/dev/null || true)"
    if [ -z "${resolved_dir}" ] || [ -z "${resolved_file_parent}" ]; then
      warn "Skip removing ${label} (realpath check failed): ${norm_file}"
      return 1
    fi
    if [ "${resolved_file_parent}" != "${resolved_dir}" ] && [[ "${resolved_file_parent}" != "${resolved_dir}/"* ]]; then
      warn "Skip removing ${label} (symlink escapes ${norm_dir}): ${norm_file}"
      return 1
    fi
  fi
  if [ -d "${norm_file}" ] && [ ! -L "${norm_file}" ]; then
    warn "Skip removing ${label} (target is a directory, expected file): ${norm_file}"
    return 1
  fi
  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ]; then
    logger "[dry-run] would remove ${label}: ${norm_file}"
    return 0
  fi
  rm -f -- "${norm_file}"
  return 0
}

safe_remove_parent_dir_of_file() {
  local label="$1"
  local raw_file="$2"
  local norm_file=""
  if has_unsafe_shell_metachars "${raw_file}" || ! norm_file="$(normalize_clean_path "${raw_file}")"; then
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
    if is_dedicated_cri_parent_dir "${norm_bin_dir}" "${norm_parent}"; then
      safe_remove_dir "CRI dedicated parent dir" "${norm_parent}" || true
    fi
  fi
  return 0
}

# Parsed manifest fields (populated strictly via whitelisted pure-bash read; never source/eval)
reset_manifest_vars() {
  MF_SCHEMA_VERSION=""
  MF_INSTALLED_AT=""
  MF_CRI_SERVICE=""
  MF_CRI_BIN_DIR=""
  MF_CRI_BIN_DIR_OWNED="0"
  MF_CRI_BIN_FILES=""
  MF_CRI_BIN_FILES_LIST=""
  MF_CRI_PARENT_DIR=""
  MF_CRI_PARENT_DIR_OWNED="0"
  MF_CRI_CONFIG_DIR=""
  MF_CRI_CONFIG_DIR_OWNED="0"
  MF_CRI_CONFIG_FILE=""
  MF_CRI_CRICTL_FILE=""
  MF_CRI_CERTS_DIR=""
  MF_CRI_HOSTS_FILE=""
  MF_CRI_DATA_DIR=""
  MF_CRI_DATA_DIR_OWNED="0"
  MF_CRI_STATE_DIR=""
  MF_CRI_STATE_DIR_OWNED="0"
  MF_CRI_SOCK=""
  MF_CRI_DEBUG_SOCK=""
  MF_CRI_LD_CONF=""
}

# Returns:
#   0 = valid SCHEMA_VERSION=1 manifest loaded
#   1 = manifest exists but is unreadable, symlink/non-regular, or invalid/corrupted schema
#   2 = manifest does not exist (legacy cluster fallback)
load_install_manifest() {
  local manifest_path="$1"
  reset_manifest_vars

  if [ ! -e "${manifest_path}" ] && [ ! -L "${manifest_path}" ]; then
    return 2
  fi
  if [ -L "${manifest_path}" ] || [ ! -f "${manifest_path}" ] || [ ! -r "${manifest_path}" ]; then
    warn "Install manifest ${manifest_path} is not a readable regular file; refusing to parse."
    return 1
  fi

  local line=""
  local key=""
  local val=""
  while IFS= read -r line || [ -n "${line}" ]; do
    line="${line%$'\r'}"
    [ -z "${line}" ] && continue
    [[ "${line}" == \#* ]] && continue
    if [[ "${line}" != *=* ]]; then
      warn "Malformed line in install manifest ${manifest_path}; refusing to parse."
      return 1
    fi
    key="${line%%=*}"
    val="${line#*=}"
    if [ -z "${key}" ]; then
      warn "Malformed line with empty key in install manifest ${manifest_path}; refusing to parse."
      return 1
    fi
    if [[ "${key}" == *_OWNED ]] && [ "${val}" != "0" ] && [ "${val}" != "1" ]; then
      warn "Invalid ownership flag '${key}=${val}' in install manifest ${manifest_path} (expected 0 or 1); refusing to parse."
      return 1
    fi
    case "${key}" in
      SCHEMA_VERSION) MF_SCHEMA_VERSION="${val}" ;;
      INSTALLED_AT) MF_INSTALLED_AT="${val}" ;;
      CRI_SERVICE) MF_CRI_SERVICE="${val}" ;;
      CRI_BIN_DIR) MF_CRI_BIN_DIR="${val}" ;;
      CRI_BIN_DIR_OWNED) MF_CRI_BIN_DIR_OWNED="${val}" ;;
      CRI_BIN_FILES) MF_CRI_BIN_FILES="${val}" ;;
      CRI_BIN_FILE)
        if [ -n "${val}" ]; then
          if [ -n "${MF_CRI_BIN_FILES_LIST}" ]; then
            MF_CRI_BIN_FILES_LIST="${MF_CRI_BIN_FILES_LIST},${val}"
          else
            MF_CRI_BIN_FILES_LIST="${val}"
          fi
        fi
        ;;
      CRI_PARENT_DIR) MF_CRI_PARENT_DIR="${val}" ;;
      CRI_PARENT_DIR_OWNED) MF_CRI_PARENT_DIR_OWNED="${val}" ;;
      CRI_CONFIG_DIR) MF_CRI_CONFIG_DIR="${val}" ;;
      CRI_CONFIG_DIR_OWNED) MF_CRI_CONFIG_DIR_OWNED="${val}" ;;
      CRI_CONFIG_FILE) MF_CRI_CONFIG_FILE="${val}" ;;
      CRI_CRICTL_FILE) MF_CRI_CRICTL_FILE="${val}" ;;
      CRI_CERTS_DIR) MF_CRI_CERTS_DIR="${val}" ;;
      CRI_HOSTS_FILE) MF_CRI_HOSTS_FILE="${val}" ;;
      CRI_DATA_DIR) MF_CRI_DATA_DIR="${val}" ;;
      CRI_DATA_DIR_OWNED) MF_CRI_DATA_DIR_OWNED="${val}" ;;
      CRI_STATE_DIR) MF_CRI_STATE_DIR="${val}" ;;
      CRI_STATE_DIR_OWNED) MF_CRI_STATE_DIR_OWNED="${val}" ;;
      CRI_SOCK) MF_CRI_SOCK="${val}" ;;
      CRI_DEBUG_SOCK) MF_CRI_DEBUG_SOCK="${val}" ;;
      CRI_LD_CONF) MF_CRI_LD_CONF="${val}" ;;
      *)
        warn "Ignoring unknown key '${key}' in install manifest ${manifest_path}"
        ;;
    esac
  done <"${manifest_path}"

  if [ "${MF_SCHEMA_VERSION}" != "1" ]; then
    warn "Install manifest ${manifest_path} has invalid or unsupported SCHEMA_VERSION='${MF_SCHEMA_VERSION}' (expected '1')."
    return 1
  fi
  if [ -z "${MF_CRI_BIN_DIR}" ] && [ -z "${MF_CRI_CONFIG_DIR}" ] && [ -z "${MF_CRI_DATA_DIR}" ] && [ -z "${MF_CRI_STATE_DIR}" ]; then
    warn "Install manifest ${manifest_path} contains no CRI directory entries; refusing to treat as valid."
    return 1
  fi
  return 0
}

warn_if_path_drift() {
  local label="$1"
  local ext_raw="$2"
  local manifest_val="$3"
  local ext_norm=""
  if ! ext_norm="$(normalize_clean_path_lexical "${ext_raw}" 2>/dev/null)"; then
    ext_norm="${ext_raw}"
  fi
  if [ -n "${manifest_val}" ] && [ "${ext_norm}" != "${manifest_val}" ]; then
    warn "Path drift detected for ${label}: external='${ext_raw}' differs from node manifest='${manifest_val}'; using node manifest as source of truth and ignoring external path."
  fi
}

cleanup_systemd_service() {
  local cri_service="$1"
  local systemd_unit_dir="$2"

  if [ "${cri_service}" != "sealos-containerd.service" ]; then
    warn "Skip stopping/removing unexpected systemd service name: ${cri_service}"
    return 1
  fi
  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ]; then
    logger "[dry-run] would stop/disable ${cri_service} and remove ${systemd_unit_dir}/${cri_service}"
    return 0
  fi
  systemctl stop "${cri_service}" || true
  systemctl disable "${cri_service}" || true
  rm -f -- "${systemd_unit_dir}/${cri_service}"
  systemctl daemon-reload || true
  return 0
}

cleanup_ld_conf_file() {
  local raw_ld_conf="$1"
  local expected_ld_dir="$2"
  if [ -z "${raw_ld_conf}" ]; then
    return 0
  fi
  if has_unsafe_shell_metachars "${raw_ld_conf}"; then
    warn "Skip removing unsafe CRI ld.so.conf: ${raw_ld_conf}"
    return 1
  fi
  local norm_ld=""
  if ! norm_ld="$(normalize_clean_path_lexical "${raw_ld_conf}")"; then
    warn "Skip removing invalid CRI ld.so.conf: ${raw_ld_conf}"
    return 1
  fi
  if [ "$(basename "${norm_ld}")" != "sealos-containerd.conf" ] || [ "$(dirname "${norm_ld}")" != "${expected_ld_dir}" ]; then
    warn "Skip removing unexpected CRI ld.so.conf path: ${norm_ld} (expected ${expected_ld_dir}/sealos-containerd.conf)"
    return 1
  fi
  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ]; then
    if [ -f "${norm_ld}" ] && [ ! -L "${norm_ld}" ]; then
      logger "[dry-run] would remove CRI ld.so.conf: ${norm_ld}"
    fi
    return 0
  fi
  if [ -f "${norm_ld}" ] && [ ! -L "${norm_ld}" ]; then
    rm -f -- "${norm_ld}"
    ldconfig || true
  fi
  return 0
}

clean_from_manifest() {
  local manifest_path="$1"
  local ext_storage="$2"
  local ext_config="$3"
  local ext_sock="$4"
  local ext_bin_dir="$5"
  local systemd_unit_dir="$6"
  local ld_conf_dir="$7"
  local had_unsafe=0

  logger "Loaded node-local CRI install manifest (${manifest_path}, schema=${MF_SCHEMA_VERSION}, installed_at=${MF_INSTALLED_AT:-unknown})"

  # Detect and warn on any path drift between external env/args and node-local manifest.
  warn_if_path_drift "criData/storage" "${ext_storage}" "${MF_CRI_DATA_DIR}"
  warn_if_path_drift "SEALOS_SYS_CRI_CONFIG" "${ext_config}" "${MF_CRI_CONFIG_FILE}"
  warn_if_path_drift "SEALOS_SYS_CRI_ENDPOINT" "${ext_sock}" "${MF_CRI_SOCK}"
  warn_if_path_drift "SEALOS_SYS_CRI_BIN_DIR" "${ext_bin_dir}" "${MF_CRI_BIN_DIR}"

  # 1. Stop/disable isolated systemd service
  local cri_service="${MF_CRI_SERVICE:-sealos-containerd.service}"
  cleanup_systemd_service "${cri_service}" "${systemd_unit_dir}" || had_unsafe=1

  # 2. Clean CRI config dir (OWNED=1 -> rm -rf; OWNED=0 -> precise recorded files + rmdir if empty)
  local norm_cfg_dir=""
  if [ -n "${MF_CRI_CONFIG_DIR}" ]; then
    if ! norm_cfg_dir="$(is_safe_clean_path "${MF_CRI_CONFIG_DIR}")"; then
      warn "Skip removing unsafe CRI config dir from manifest: ${MF_CRI_CONFIG_DIR}"
      had_unsafe=1
    elif [ "${MF_CRI_CONFIG_DIR_OWNED}" = "1" ]; then
      safe_remove_dir "CRI config dir" "${norm_cfg_dir}" || had_unsafe=1
    else
      logger "CRI config dir ${norm_cfg_dir} is shared (OWNED=0); removing only recorded sealos-containerd config files"
      if [ -n "${MF_CRI_CONFIG_FILE}" ]; then
        local norm_cfg_file=""
        if norm_cfg_file="$(is_safe_clean_path "${MF_CRI_CONFIG_FILE}")" && [ "$(dirname "${norm_cfg_file}")" = "${norm_cfg_dir}" ]; then
          safe_remove_file_under_dir "CRI config file" "${norm_cfg_dir}" "${norm_cfg_file}" || had_unsafe=1
        else
          warn "Skip removing unsafe or out-of-dir CRI config file: ${MF_CRI_CONFIG_FILE}"
          had_unsafe=1
        fi
      fi

      local crictl_file="${MF_CRI_CRICTL_FILE:-${norm_cfg_dir}/crictl.yaml}"
      local norm_crictl_file=""
      if norm_crictl_file="$(is_safe_clean_path "${crictl_file}")" && [ "$(dirname "${norm_crictl_file}")" = "${norm_cfg_dir}" ] && [ "$(basename "${norm_crictl_file}")" = "crictl.yaml" ]; then
        safe_remove_file_under_dir "CRI crictl config file" "${norm_cfg_dir}" "${norm_crictl_file}" || had_unsafe=1
      else
        warn "Skip removing unsafe or unexpected CRI crictl file: ${crictl_file}"
        had_unsafe=1
      fi

      local expected_certs_dir="${norm_cfg_dir}/certs.d"
      if [ -n "${MF_CRI_HOSTS_FILE}" ]; then
        local norm_hosts_file=""
        local hosts_parent=""
        if norm_hosts_file="$(is_safe_clean_path "${MF_CRI_HOSTS_FILE}")"; then
          hosts_parent="$(dirname "${norm_hosts_file}")"
        fi
        if [ -n "${norm_hosts_file}" ] && \
           [ "$(basename "${norm_hosts_file}")" = "hosts.toml" ] && \
           [ "$(dirname "${hosts_parent}")" = "${expected_certs_dir}" ]; then
          safe_remove_file_under_dir "CRI registry hosts file" "${norm_cfg_dir}" "${norm_hosts_file}" || had_unsafe=1
          safe_rmdir_if_empty "CRI registry host certs dir" "${hosts_parent}" || true
        else
          warn "Skip removing unsafe or unexpected CRI hosts file: ${MF_CRI_HOSTS_FILE}"
          had_unsafe=1
        fi
      fi

      if [ -n "${MF_CRI_CERTS_DIR}" ]; then
        local norm_certs_dir=""
        if norm_certs_dir="$(is_safe_clean_path "${MF_CRI_CERTS_DIR}")" && [ "${norm_certs_dir}" = "${expected_certs_dir}" ]; then
          safe_rmdir_if_empty "CRI certs dir" "${norm_certs_dir}" || true
        else
          warn "Skip rmdir unexpected CRI certs dir: ${MF_CRI_CERTS_DIR}"
          had_unsafe=1
        fi
      fi

      safe_rmdir_if_empty "CRI config dir" "${norm_cfg_dir}" || true
    fi
  fi

  # 3. Clean CRI data dir (OWNED=1 -> rm -rf; OWNED=0 -> preserve existing contents, rmdir only if empty)
  local norm_data_dir=""
  if [ -n "${MF_CRI_DATA_DIR}" ]; then
    if ! norm_data_dir="$(is_safe_clean_path "${MF_CRI_DATA_DIR}")"; then
      warn "Skip removing unsafe CRI storage dir from manifest: ${MF_CRI_DATA_DIR}"
      had_unsafe=1
    elif [ "${MF_CRI_DATA_DIR_OWNED}" = "1" ]; then
      safe_remove_dir "CRI storage dir" "${norm_data_dir}" || had_unsafe=1
    else
      warn "Preserving non-owned CRI storage dir (pre-existing contents detected at install time): ${norm_data_dir}"
      safe_rmdir_if_empty "CRI storage dir" "${norm_data_dir}" || true
    fi
  fi

  # 4. Clean CRI state dir (OWNED=1 -> rm -rf; OWNED=0 -> remove only recorded sockets + rmdir if empty)
  local norm_state_dir=""
  if [ -n "${MF_CRI_STATE_DIR}" ]; then
    if ! norm_state_dir="$(is_safe_clean_path "${MF_CRI_STATE_DIR}")"; then
      warn "Skip removing unsafe CRI state dir from manifest: ${MF_CRI_STATE_DIR}"
      had_unsafe=1
    elif [ "${MF_CRI_STATE_DIR_OWNED}" = "1" ]; then
      safe_remove_dir "CRI state dir" "${norm_state_dir}" || had_unsafe=1
    else
      logger "CRI state dir ${norm_state_dir} is shared (OWNED=0); removing only recorded socket files"
      if [ -n "${MF_CRI_SOCK}" ]; then
        local norm_sock=""
        if norm_sock="$(is_safe_clean_path "${MF_CRI_SOCK}")" && [ "$(dirname "${norm_sock}")" = "${norm_state_dir}" ]; then
          safe_remove_file_under_dir "CRI socket" "${norm_state_dir}" "${norm_sock}" || had_unsafe=1
          if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ] || [ -e "${norm_sock}.ttrpc" ] || [ -S "${norm_sock}.ttrpc" ]; then
            safe_remove_file_under_dir "CRI ttrpc socket" "${norm_state_dir}" "${norm_sock}.ttrpc" || had_unsafe=1
          fi
        else
          warn "Skip removing unsafe or out-of-dir CRI socket: ${MF_CRI_SOCK}"
          had_unsafe=1
        fi
      fi
      if [ -n "${MF_CRI_DEBUG_SOCK}" ]; then
        local norm_debug_sock=""
        if norm_debug_sock="$(is_safe_clean_path "${MF_CRI_DEBUG_SOCK}")" && [ "$(dirname "${norm_debug_sock}")" = "${norm_state_dir}" ]; then
          safe_remove_file_under_dir "CRI debug socket" "${norm_state_dir}" "${norm_debug_sock}" || had_unsafe=1
        else
          warn "Skip removing unsafe or out-of-dir CRI debug socket: ${MF_CRI_DEBUG_SOCK}"
          had_unsafe=1
        fi
      fi
      safe_rmdir_if_empty "CRI state dir" "${norm_state_dir}" || true
    fi
  fi

  # 5. Clean CRI bin dir & optional dedicated parent dir
  local norm_bin_dir=""
  if [ -n "${MF_CRI_BIN_DIR}" ]; then
    if ! norm_bin_dir="$(is_safe_clean_path "${MF_CRI_BIN_DIR}")"; then
      warn "Skip removing unsafe CRI bin dir from manifest: ${MF_CRI_BIN_DIR}"
      had_unsafe=1
    elif [ "${MF_CRI_BIN_DIR_OWNED}" = "1" ]; then
      safe_remove_dir "CRI bin dir" "${norm_bin_dir}" || had_unsafe=1
    else
      logger "CRI bin dir ${norm_bin_dir} is shared (OWNED=0); removing only recorded binaries"
      local all_bin_files="${MF_CRI_BIN_FILES}"
      if [ -n "${MF_CRI_BIN_FILES_LIST}" ]; then
        if [ -n "${all_bin_files}" ]; then
          all_bin_files="${all_bin_files},${MF_CRI_BIN_FILES_LIST}"
        else
          all_bin_files="${MF_CRI_BIN_FILES_LIST}"
        fi
      fi
      if [ -n "${all_bin_files}" ]; then
        local csv_files="${all_bin_files//;/,}"
        local bin_arr=()
        IFS=',' read -r -a bin_arr <<<"${csv_files}"
        local bin_name=""
        for bin_name in "${bin_arr[@]+"${bin_arr[@]}"}"; do
          [ -z "${bin_name}" ] && continue
          if ! is_valid_bin_basename "${bin_name}"; then
            warn "Skip removing unsafe CRI binary entry from manifest: ${bin_name}"
            had_unsafe=1
            continue
          fi
          safe_remove_file_under_dir "CRI binary file" "${norm_bin_dir}" "${norm_bin_dir}/${bin_name}" || had_unsafe=1
        done
      fi
      safe_rmdir_if_empty "CRI bin dir" "${norm_bin_dir}" || true
    fi
  fi

  if [ -n "${MF_CRI_PARENT_DIR}" ]; then
    local norm_parent=""
    if [ -z "${norm_bin_dir}" ] || ! norm_parent="$(is_safe_clean_path "${MF_CRI_PARENT_DIR}")" || ! is_dedicated_cri_parent_dir "${norm_bin_dir}" "${norm_parent}"; then
      warn "Skip removing unsafe or non-dedicated CRI parent dir from manifest: ${MF_CRI_PARENT_DIR}"
      had_unsafe=1
    elif [ "${MF_CRI_PARENT_DIR_OWNED}" = "1" ] && [ "${MF_CRI_BIN_DIR_OWNED}" = "1" ]; then
      safe_remove_dir "CRI dedicated parent dir" "${norm_parent}" || had_unsafe=1
    else
      safe_rmdir_if_empty "CRI dedicated parent dir" "${norm_parent}" || true
    fi
  fi

  # 6. Clean optional ld.so.conf entry recorded in manifest
  if [ -n "${MF_CRI_LD_CONF}" ]; then
    cleanup_ld_conf_file "${MF_CRI_LD_CONF}" "${ld_conf_dir}" || had_unsafe=1
  fi

  # 7. Remove manifest file (and empty parent dir) once cleanup finishes cleanly
  if [ "${had_unsafe}" -eq 0 ]; then
    if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ]; then
      logger "[dry-run] would remove install manifest: ${manifest_path}"
    else
      rm -f -- "${manifest_path}"
      local manifest_parent=""
      manifest_parent="$(dirname "${manifest_path}")"
      if is_safe_clean_path "${manifest_parent}" >/dev/null 2>&1 && [ -d "${manifest_parent}" ] && [ ! -L "${manifest_parent}" ]; then
        rmdir -- "${manifest_parent}" 2>/dev/null || true
      fi
    fi
  else
    warn "Install manifest ${manifest_path} was preserved because one or more entries failed safety validation."
  fi

  return 0
}

clean_legacy_fallback() {
  local manifest_path="$1"
  local storage="$2"
  local cri_config="$3"
  local cri_sock="$4"
  local cri_bin_dir="$5"
  local systemd_unit_dir="$6"
  local ld_conf_dir="$7"

  warn "Node install manifest ${manifest_path} not found; falling back to legacy environment-based cleanup with protected-path guards."

  # Strictly clean ONLY isolated sealos-containerd resources; never touch host
  # containerd.service, Docker, /etc/containerd, /var/lib/containerd, /run/containerd,
  # /usr/bin/*, or /etc/crictl.yaml.
  cleanup_systemd_service "sealos-containerd.service" "${systemd_unit_dir}" || true

  safe_remove_parent_dir_of_file "CRI config dir" "${cri_config}" || true
  safe_remove_dir "CRI storage dir" "${storage}" || true
  safe_remove_parent_dir_of_file "CRI state dir" "${cri_sock}" || true
  clean_cri_bin_dir "${cri_bin_dir}" || true

  cleanup_ld_conf_file "${ld_conf_dir}/sealos-containerd.conf" "${ld_conf_dir}" || true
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
  cri_sock="${cri_sock#"${cri_sock%%[![:space:]]*}"}"
  cri_sock="${cri_sock%"${cri_sock##*[![:space:]]}"}"
  if [ -z "${cri_sock}" ]; then
    cri_sock="/run/sealos-containerd/containerd.sock"
  fi
  local cri_bin_dir="${SEALOS_SYS_CRI_BIN_DIR:-/opt/sealos-cri/bin}"

  local manifest_raw="${SEALOS_CRI_MANIFEST:-/var/lib/sealos-k8s/cri-install.manifest}"
  local manifest_path=""
  if ! manifest_path="$(normalize_clean_path_lexical "${manifest_raw}")"; then
    warn "Invalid SEALOS_CRI_MANIFEST path '${manifest_raw}'; refusing destructive cleanup."
    return 1
  fi

  local systemd_unit_dir=""
  if ! systemd_unit_dir="$(normalize_clean_path_lexical "${SEALOS_SYSTEMD_UNIT_DIR:-/etc/systemd/system}")"; then
    warn "Invalid SEALOS_SYSTEMD_UNIT_DIR path; refusing destructive cleanup."
    return 1
  fi

  local ld_conf_dir=""
  if ! ld_conf_dir="$(normalize_clean_path_lexical "${SEALOS_LD_CONF_DIR:-/etc/ld.so.conf.d}")"; then
    warn "Invalid SEALOS_LD_CONF_DIR path; refusing destructive cleanup."
    return 1
  fi

  local mf_rc=0
  load_install_manifest "${manifest_path}" || mf_rc=$?

  if [ "${mf_rc}" -eq 0 ]; then
    clean_from_manifest "${manifest_path}" "${storage}" "${cri_config}" "${cri_sock}" "${cri_bin_dir}" "${systemd_unit_dir}" "${ld_conf_dir}"
  elif [ "${mf_rc}" -eq 2 ]; then
    clean_legacy_fallback "${manifest_path}" "${storage}" "${cri_config}" "${cri_sock}" "${cri_bin_dir}" "${systemd_unit_dir}" "${ld_conf_dir}"
  else
    warn "Refusing destructive directory cleanup because install manifest ${manifest_path} is corrupted or unsupported."
    return 1
  fi

  logger "clean sealos-containerd success"
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
  main "$@"
fi
