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
# Modified for sealos-k8s: isolated sealos-containerd 2.x static binaries + runc + certs.d Basic Auth,
# and node-local install manifest with directory ownership tracking for non-destructive uninstall.

set -euo pipefail

cd "$(dirname "$0")" >/dev/null 2>&1 || exit 1
source common.sh

normalize_abs_path() {
  local p="$1"
  if [[ "${p}" == *$'\n'* || "${p}" == *$'\r'* ]]; then
    return 1
  fi
  p="${p#"${p%%[![:space:]]*}"}"
  p="${p%"${p##*[![:space:]]}"}"
  if [ -z "${p}" ] || [[ "${p}" != /* ]]; then
    return 1
  fi
  if [[ "/${p}/" == *"/../"* ]]; then
    return 1
  fi
  while [[ "${p}" == *"//"* ]]; do
    p="${p//\/\//\/}"
  done
  while [[ "${p}" == *"/./"* ]]; do
    p="${p//\/.\//\/}"
  done
  if [[ "${p}" == */. ]]; then
    p="${p%/.}"
    [ -z "${p}" ] && p="/"
  fi
  while [ "${#p}" -gt 1 ] && [[ "${p}" == */ ]]; do
    p="${p%/}"
  done
  if [ -z "${p}" ] || [[ "${p}" != /* ]]; then
    return 1
  fi
  printf '%s\n' "${p}"
}

validate_no_newline() {
  local v="$1"
  if [[ "${v}" == *$'\n'* || "${v}" == *$'\r'* ]]; then
    return 1
  fi
  return 0
}

is_valid_bin_basename() {
  local name="$1"
  [ -n "${name}" ] || return 1
  [ "${name}" != "." ] && [ "${name}" != ".." ] || return 1
  [[ "${name}" =~ ^[a-zA-Z0-9._+-]+$ ]]
}

resolve_dedicated_cri_parent_dir() {
  local bin_dir="$1"
  local parent_dir=""
  parent_dir="$(dirname "${bin_dir}")"
  local base_bin=""
  local base_parent=""
  base_bin="$(basename "${bin_dir}")"
  base_parent="$(basename "${parent_dir}")"
  if [ "${parent_dir}" = "/opt/sealos-cri" ] || { [ "${base_bin}" = "bin" ] && [[ "${base_parent}" == *sealos-cri* || "${base_parent}" == *sealos-containerd* ]]; }; then
    printf '%s\n' "${parent_dir}"
  fi
}

is_dir_empty() {
  local dir="$1"
  [ -d "${dir}" ] || return 1
  local entry=""
  if ! entry="$(find "${dir}" -mindepth 1 -maxdepth 1 -print -quit 2>/dev/null)"; then
    return 1
  fi
  [ -z "${entry}" ]
}

# Previous manifest values (populated safely without source/eval for retry idempotency)
PREV_MANIFEST_VALID=0
PREV_CRI_BIN_DIR=""
PREV_CRI_BIN_DIR_OWNED=0
PREV_CRI_BIN_FILES=""
PREV_CRI_PARENT_DIR=""
PREV_CRI_PARENT_DIR_OWNED=0
PREV_CRI_CONFIG_DIR=""
PREV_CRI_CONFIG_DIR_OWNED=0
PREV_CRI_HOSTS_FILE=""
PREV_CRI_DATA_DIR=""
PREV_CRI_DATA_DIR_OWNED=0
PREV_CRI_STATE_DIR=""
PREV_CRI_STATE_DIR_OWNED=0
PREV_CRI_LD_CONF=""

load_existing_manifest() {
  local manifest_path="$1"
  [ -f "${manifest_path}" ] && [ ! -L "${manifest_path}" ] || return 0

  local schema_version=""
  local line=""
  local key=""
  local val=""
  local extra_bin_files=""

  while IFS= read -r line || [ -n "${line}" ]; do
    line="${line%$'\r'}"
    [ -z "${line}" ] && continue
    [[ "${line}" == \#* ]] && continue
    [[ "${line}" == *=* ]] || continue
    key="${line%%=*}"
    val="${line#*=}"
    case "${key}" in
      SCHEMA_VERSION) schema_version="${val}" ;;
      CRI_BIN_DIR) PREV_CRI_BIN_DIR="${val}" ;;
      CRI_BIN_DIR_OWNED) PREV_CRI_BIN_DIR_OWNED="${val}" ;;
      CRI_BIN_FILES) PREV_CRI_BIN_FILES="${val}" ;;
      CRI_BIN_FILE)
        if [ -n "${val}" ]; then
          if [ -n "${extra_bin_files}" ]; then
            extra_bin_files="${extra_bin_files},${val}"
          else
            extra_bin_files="${val}"
          fi
        fi
        ;;
      CRI_PARENT_DIR) PREV_CRI_PARENT_DIR="${val}" ;;
      CRI_PARENT_DIR_OWNED) PREV_CRI_PARENT_DIR_OWNED="${val}" ;;
      CRI_CONFIG_DIR) PREV_CRI_CONFIG_DIR="${val}" ;;
      CRI_CONFIG_DIR_OWNED) PREV_CRI_CONFIG_DIR_OWNED="${val}" ;;
      CRI_HOSTS_FILE) PREV_CRI_HOSTS_FILE="${val}" ;;
      CRI_DATA_DIR) PREV_CRI_DATA_DIR="${val}" ;;
      CRI_DATA_DIR_OWNED) PREV_CRI_DATA_DIR_OWNED="${val}" ;;
      CRI_STATE_DIR) PREV_CRI_STATE_DIR="${val}" ;;
      CRI_STATE_DIR_OWNED) PREV_CRI_STATE_DIR_OWNED="${val}" ;;
      CRI_LD_CONF) PREV_CRI_LD_CONF="${val}" ;;
      *) ;;
    esac
  done <"${manifest_path}"

  if [ "${schema_version}" != "1" ]; then
    PREV_MANIFEST_VALID=0
    return 0
  fi

  if [ -n "${extra_bin_files}" ]; then
    if [ -n "${PREV_CRI_BIN_FILES}" ]; then
      PREV_CRI_BIN_FILES="${PREV_CRI_BIN_FILES},${extra_bin_files}"
    else
      PREV_CRI_BIN_FILES="${extra_bin_files}"
    fi
  fi

  PREV_MANIFEST_VALID=1
}

determine_dir_ownership() {
  local target_dir="$1"
  local prev_dir="$2"
  local prev_owned="$3"

  if [ -z "${target_dir}" ]; then
    printf '0\n'
    return 0
  fi

  # Directory does not exist yet -> owned by this installer
  if [ ! -e "${target_dir}" ] && [ ! -L "${target_dir}" ]; then
    printf '1\n'
    return 0
  fi

  # Existing real directory that is completely empty -> owned by this installer
  if [ -d "${target_dir}" ] && [ ! -L "${target_dir}" ] && is_dir_empty "${target_dir}"; then
    printf '1\n'
    return 0
  fi

  # Non-empty existing directory -> preserve OWNED=1 only on retry/re-run matching prior manifest
  if [ "${PREV_MANIFEST_VALID}" = "1" ] && [ "${prev_owned}" = "1" ] && [ -n "${prev_dir}" ]; then
    local prev_norm=""
    if prev_norm="$(normalize_abs_path "${prev_dir}" 2>/dev/null)" && [ "${prev_norm}" = "${target_dir}" ]; then
      printf '1\n'
      return 0
    fi
  fi

  printf '0\n'
}

INSTALLED_BIN_FILES=()

record_installed_bin() {
  local bin_name="$1"
  if ! is_valid_bin_basename "${bin_name}"; then
    warn "Skipping unexpected binary filename in manifest tracking: ${bin_name}"
    return 0
  fi
  local existing=""
  for existing in "${INSTALLED_BIN_FILES[@]+"${INSTALLED_BIN_FILES[@]}"}"; do
    if [ "${existing}" = "${bin_name}" ]; then
      return 0
    fi
  done
  INSTALLED_BIN_FILES+=("${bin_name}")
}

format_installed_bin_files() {
  if [ "${#INSTALLED_BIN_FILES[@]}" -eq 0 ]; then
    printf '\n'
    return 0
  fi
  local sorted=""
  sorted="$(printf '%s\n' "${INSTALLED_BIN_FILES[@]}" | LC_ALL=C sort -u | paste -sd ',' -)"
  printf '%s\n' "${sorted}"
}

registry_domain=${1:-${registryDomain:-sealos.hub}}
registry_port=${2:-${registryPort:-5000}}
cri_data_raw=${3:-${criData:-/var/lib/sealos-containerd}}

validate_no_newline "${registry_domain}" || error "Invalid registry domain (contains newline)"
validate_no_newline "${registry_port}" || error "Invalid registry port (contains newline)"
if [[ "${registry_domain}" == */* || "${registry_domain}" == *".."* ]]; then
  error "Invalid registry domain: ${registry_domain}"
fi
if [[ "${registry_port}" == */* || "${registry_port}" == *".."* ]]; then
  error "Invalid registry port: ${registry_port}"
fi

CRI_BIN_DIR="$(normalize_abs_path "${SEALOS_SYS_CRI_BIN_DIR:-/opt/sealos-cri/bin}")" || error "Invalid SEALOS_SYS_CRI_BIN_DIR path"
CRI_PARENT_DIR="$(resolve_dedicated_cri_parent_dir "${CRI_BIN_DIR}")"
CRI_CONFIG="$(normalize_abs_path "${SEALOS_SYS_CRI_CONFIG:-/etc/sealos-containerd/config.toml}")" || error "Invalid SEALOS_SYS_CRI_CONFIG path"
CRI_CONFIG_DIR="$(dirname "${CRI_CONFIG}")"
CRI_CRICTL_FILE="$(normalize_abs_path "${CRI_CONFIG_DIR%/}/crictl.yaml")" || error "Invalid CRI crictl.yaml path"
CRI_DATA_DIR="$(normalize_abs_path "${cri_data_raw}")" || error "Invalid criData path: ${cri_data_raw}"
CRI_SOCK_RAW="${SEALOS_SYS_CRI_ENDPOINT:-/run/sealos-containerd/containerd.sock}"
validate_no_newline "${CRI_SOCK_RAW}" || error "Invalid SEALOS_SYS_CRI_ENDPOINT (contains newline)"
CRI_SOCK_RAW="${CRI_SOCK_RAW#"${CRI_SOCK_RAW%%[![:space:]]*}"}"
CRI_SOCK_RAW="${CRI_SOCK_RAW%"${CRI_SOCK_RAW##*[![:space:]]}"}"
CRI_SOCK_RAW="${CRI_SOCK_RAW#unix://}"
if [ -z "${CRI_SOCK_RAW}" ]; then
  CRI_SOCK_RAW="/run/sealos-containerd/containerd.sock"
fi
CRI_SOCK="$(normalize_abs_path "${CRI_SOCK_RAW}")" || error "Invalid SEALOS_SYS_CRI_ENDPOINT path"
CRI_STATE_DIR="$(dirname "${CRI_SOCK}")"
CRI_DEBUG_SOCK="$(normalize_abs_path "${CRI_STATE_DIR%/}/containerd-debug.sock")" || error "Invalid CRI debug socket path"
CRI_CERTS_DIR="$(normalize_abs_path "${CRI_CONFIG_DIR%/}/certs.d")" || error "Invalid CRI certs dir path"
CRI_HOSTS_DIR="$(normalize_abs_path "${CRI_CERTS_DIR%/}/${registry_domain}:${registry_port}")" || error "Invalid CRI registry certs dir path"
CRI_HOSTS_FILE="$(normalize_abs_path "${CRI_HOSTS_DIR%/}/hosts.toml")" || error "Invalid CRI hosts.toml path"
MANIFEST_FILE="$(normalize_abs_path "${SEALOS_CRI_MANIFEST:-/var/lib/sealos-k8s/cri-install.manifest}")" || error "Invalid SEALOS_CRI_MANIFEST path"
MANIFEST_DIR="$(dirname "${MANIFEST_FILE}")"
SYSTEMD_UNIT_DIR="$(normalize_abs_path "${SEALOS_SYSTEMD_UNIT_DIR:-/etc/systemd/system}")" || error "Invalid SEALOS_SYSTEMD_UNIT_DIR path"
LD_CONF_DIR="$(normalize_abs_path "${SEALOS_LD_CONF_DIR:-/etc/ld.so.conf.d}")" || error "Invalid SEALOS_LD_CONF_DIR path"
CRI_LD_CONF=""

readonly CRI_BIN_DIR CRI_PARENT_DIR CRI_CONFIG CRI_CONFIG_DIR CRI_CRICTL_FILE CRI_DATA_DIR
readonly CRI_SOCK_RAW CRI_SOCK CRI_STATE_DIR CRI_DEBUG_SOCK CRI_CERTS_DIR CRI_HOSTS_DIR CRI_HOSTS_FILE
readonly MANIFEST_FILE MANIFEST_DIR SYSTEMD_UNIT_DIR LD_CONF_DIR
readonly CRI_SERVICE="sealos-containerd.service"

warn_if_prev_path_changed() {
  local field="$1"
  local prev_raw="$2"
  local current="$3"
  [ -n "${prev_raw}" ] || return 0
  local prev_norm=""
  if ! prev_norm="$(normalize_abs_path "${prev_raw}" 2>/dev/null)"; then
    prev_norm="${prev_raw}"
  fi
  if [ "${prev_norm}" != "${current}" ]; then
    warn "${field} changed on re-run (previous='${prev_norm}', current='${current}'); previous path will no longer be tracked by the updated manifest and may require manual cleanup."
  fi
}

is_dedicated_manifest_dir() {
  local dir="$1"
  local base=""
  base="$(basename "${dir}")"
  [ "${dir}" = "/var/lib/sealos-k8s" ] || [ "${base}" = "sealos-k8s" ]
}

# Read existing manifest (if any) and determine ownership BEFORE creating or mutating any target directory.
load_existing_manifest "${MANIFEST_FILE}"

CRI_PARENT_DIR_OWNED="$(determine_dir_ownership "${CRI_PARENT_DIR}" "${PREV_CRI_PARENT_DIR}" "${PREV_CRI_PARENT_DIR_OWNED}")"
CRI_BIN_DIR_OWNED="$(determine_dir_ownership "${CRI_BIN_DIR}" "${PREV_CRI_BIN_DIR}" "${PREV_CRI_BIN_DIR_OWNED}")"
CRI_CONFIG_DIR_OWNED="$(determine_dir_ownership "${CRI_CONFIG_DIR}" "${PREV_CRI_CONFIG_DIR}" "${PREV_CRI_CONFIG_DIR_OWNED}")"
CRI_DATA_DIR_OWNED="$(determine_dir_ownership "${CRI_DATA_DIR}" "${PREV_CRI_DATA_DIR}" "${PREV_CRI_DATA_DIR_OWNED}")"
CRI_STATE_DIR_OWNED="$(determine_dir_ownership "${CRI_STATE_DIR}" "${PREV_CRI_STATE_DIR}" "${PREV_CRI_STATE_DIR_OWNED}")"
readonly CRI_PARENT_DIR_OWNED CRI_BIN_DIR_OWNED CRI_CONFIG_DIR_OWNED CRI_DATA_DIR_OWNED CRI_STATE_DIR_OWNED

# Warn when primary directories or hosts.toml path changed compared to previous manifest,
# and preserve previously recorded CRI_LD_CONF if the file still exists.
if [ "${PREV_MANIFEST_VALID}" = "1" ]; then
  warn_if_prev_path_changed "CRI_DATA_DIR" "${PREV_CRI_DATA_DIR}" "${CRI_DATA_DIR}"
  warn_if_prev_path_changed "CRI_BIN_DIR" "${PREV_CRI_BIN_DIR}" "${CRI_BIN_DIR}"
  warn_if_prev_path_changed "CRI_CONFIG_DIR" "${PREV_CRI_CONFIG_DIR}" "${CRI_CONFIG_DIR}"
  warn_if_prev_path_changed "CRI_STATE_DIR" "${PREV_CRI_STATE_DIR}" "${CRI_STATE_DIR}"
  warn_if_prev_path_changed "CRI_HOSTS_FILE" "${PREV_CRI_HOSTS_FILE}" "${CRI_HOSTS_FILE}"

  if [ -n "${PREV_CRI_LD_CONF}" ]; then
    prev_ld_conf_norm=""
    if prev_ld_conf_norm="$(normalize_abs_path "${PREV_CRI_LD_CONF}" 2>/dev/null)" && \
       [ -f "${prev_ld_conf_norm}" ] && [ ! -L "${prev_ld_conf_norm}" ]; then
      CRI_LD_CONF="${prev_ld_conf_norm}"
    fi
  fi
fi

# Carry forward previously recorded binary files when retrying against the same CRI_BIN_DIR.
if [ "${PREV_MANIFEST_VALID}" = "1" ] && [ -n "${PREV_CRI_BIN_DIR}" ] && [ -n "${PREV_CRI_BIN_FILES}" ]; then
  prev_bin_dir_norm=""
  if prev_bin_dir_norm="$(normalize_abs_path "${PREV_CRI_BIN_DIR}" 2>/dev/null)" && [ "${prev_bin_dir_norm}" = "${CRI_BIN_DIR}" ]; then
    prev_files_csv="${PREV_CRI_BIN_FILES//;/,}"
    IFS=',' read -r -a prev_bin_arr <<<"${prev_files_csv}"
    for prev_bin_item in "${prev_bin_arr[@]+"${prev_bin_arr[@]}"}"; do
      [ -n "${prev_bin_item}" ] && record_installed_bin "${prev_bin_item}"
    done
  fi
fi

tmp_extract_dir=""
tmp_hosts=""
tmp_cfg=""
tmp_manifest=""
cleanup() {
  if [ -n "${tmp_extract_dir}" ] && [ -d "${tmp_extract_dir}" ]; then
    rm -rf "${tmp_extract_dir}"
  fi
  if [ -n "${tmp_hosts}" ] && [ -f "${tmp_hosts}" ]; then
    rm -f "${tmp_hosts}"
  fi
  if [ -n "${tmp_cfg}" ] && [ -f "${tmp_cfg}" ]; then
    rm -f "${tmp_cfg}"
  fi
  if [ -n "${tmp_manifest}" ] && [ -f "${tmp_manifest}" ]; then
    rm -f "${tmp_manifest}"
  fi
}
trap cleanup EXIT

write_install_manifest() {
  local installed_at=""
  installed_at="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
  local bin_files_csv=""
  bin_files_csv="$(format_installed_bin_files)"

  local manifest_dir_created=0
  if [ ! -e "${MANIFEST_DIR}" ] && [ ! -L "${MANIFEST_DIR}" ]; then
    mkdir -p -m 0700 "${MANIFEST_DIR}"
    manifest_dir_created=1
  elif [ ! -d "${MANIFEST_DIR}" ]; then
    error "Manifest parent path exists and is not a directory: ${MANIFEST_DIR}"
  fi
  if [ "${manifest_dir_created}" = "1" ] || is_dedicated_manifest_dir "${MANIFEST_DIR}"; then
    if [ ! -L "${MANIFEST_DIR}" ]; then
      chmod 0700 "${MANIFEST_DIR}"
    fi
  fi

  tmp_manifest="$(mktemp "${MANIFEST_DIR}/.cri-install.manifest.XXXXXX")"
  chmod 0600 "${tmp_manifest}"
  {
    printf 'SCHEMA_VERSION=1\n'
    printf 'INSTALLED_AT=%s\n' "${installed_at}"
    printf 'CRI_SERVICE=%s\n' "${CRI_SERVICE}"
    printf 'CRI_BIN_DIR=%s\n' "${CRI_BIN_DIR}"
    printf 'CRI_BIN_DIR_OWNED=%s\n' "${CRI_BIN_DIR_OWNED}"
    printf 'CRI_BIN_FILES=%s\n' "${bin_files_csv}"
    printf 'CRI_PARENT_DIR=%s\n' "${CRI_PARENT_DIR}"
    printf 'CRI_PARENT_DIR_OWNED=%s\n' "${CRI_PARENT_DIR_OWNED}"
    printf 'CRI_CONFIG_DIR=%s\n' "${CRI_CONFIG_DIR}"
    printf 'CRI_CONFIG_DIR_OWNED=%s\n' "${CRI_CONFIG_DIR_OWNED}"
    printf 'CRI_CONFIG_FILE=%s\n' "${CRI_CONFIG}"
    printf 'CRI_CRICTL_FILE=%s\n' "${CRI_CRICTL_FILE}"
    printf 'CRI_CERTS_DIR=%s\n' "${CRI_CERTS_DIR}"
    printf 'CRI_HOSTS_FILE=%s\n' "${CRI_HOSTS_FILE}"
    printf 'CRI_DATA_DIR=%s\n' "${CRI_DATA_DIR}"
    printf 'CRI_DATA_DIR_OWNED=%s\n' "${CRI_DATA_DIR_OWNED}"
    printf 'CRI_STATE_DIR=%s\n' "${CRI_STATE_DIR}"
    printf 'CRI_STATE_DIR_OWNED=%s\n' "${CRI_STATE_DIR_OWNED}"
    printf 'CRI_SOCK=%s\n' "${CRI_SOCK}"
    printf 'CRI_DEBUG_SOCK=%s\n' "${CRI_DEBUG_SOCK}"
    printf 'CRI_LD_CONF=%s\n' "${CRI_LD_CONF}"
  } >"${tmp_manifest}"
  chmod 0600 "${tmp_manifest}"
  mv -f "${tmp_manifest}" "${MANIFEST_FILE}"
  tmp_manifest=""
}

# Persist directory ownership manifest BEFORE creating or writing any target directories/files,
# so partial failures and retries accurately reflect ownership.
write_install_manifest

if [ ! -f /sys/fs/cgroup/cgroup.controllers ]; then
  warn "Host does not appear to be running cgroup v2 (/sys/fs/cgroup/cgroup.controllers not found); Kubernetes v1.35+ requires cgroup v2."
fi

# Optional legacy libseccomp support (not required for containerd-static + static runc)
if [ -f ../cri/libseccomp.tar.gz ]; then
  libseccomp_root="${CRI_PARENT_DIR:-/opt/sealos-cri}"
  mkdir -p "${libseccomp_root}" "${LD_CONF_DIR}"
  tar -zxf ../cri/libseccomp.tar.gz -C "${libseccomp_root}"
  CRI_LD_CONF="${LD_CONF_DIR%/}/sealos-containerd.conf"
  printf '%s/lib\n' "${libseccomp_root}" >"${CRI_LD_CONF}"
  ldconfig
  write_install_manifest
fi

mkdir -p "${CRI_CERTS_DIR}" "${CRI_BIN_DIR}" "${CRI_DATA_DIR}" "${CRI_STATE_DIR}" "${SYSTEMD_UNIT_DIR}"
cp ../etc/containerd.service "${SYSTEMD_UNIT_DIR}/${CRI_SERVICE}"

install_tar_binaries() {
  local archive="$1"
  local strip_components="$2"
  tmp_extract_dir="$(mktemp -d -t sealos-containerd-extract.XXXXXX)"
  tar -zxf "${archive}" --strip-components="${strip_components}" -C "${tmp_extract_dir}"
  while IFS= read -r -d '' bin_file; do
    local bin_name=""
    bin_name="$(basename "${bin_file}")"
    install -m 0755 "${bin_file}" "${CRI_BIN_DIR}/${bin_name}"
    record_installed_bin "${bin_name}"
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
  record_installed_bin "runc"
fi

# Install crictl into isolated /opt/sealos-cri/bin so CRI checks work immediately after sealos-containerd starts
if [ -f ../cri/crictl ]; then
  install -m 0755 ../cri/crictl "${CRI_BIN_DIR}/crictl"
  record_installed_bin "crictl"
elif [ -f ../bin/crictl ]; then
  install -m 0755 ../bin/crictl "${CRI_BIN_DIR}/crictl"
  record_installed_bin "crictl"
fi

# Persist exact installed binary list immediately after binary installation.
write_install_manifest

align_containerd_config() {
  local cfg="$1"
  tmp_cfg="$(mktemp "${CRI_CONFIG_DIR}/config.toml.XXXXXX")"
  ROOT_DIR="${CRI_DATA_DIR}" \
  STATE_DIR="${CRI_STATE_DIR}" \
  GRPC_SOCK="${CRI_SOCK}" \
  DEBUG_SOCK="${CRI_DEBUG_SOCK}" \
  CERTS_DIR="${CRI_CERTS_DIR}" \
  awk '
  BEGIN {
    section = ""
    sq = sprintf("%c", 39)
    reg_sq = "plugins." sq "io.containerd.cri.v1.images" sq ".registry"
    reg_dq = "plugins.\"io.containerd.cri.v1.images\".registry"
  }
  {
    if ($0 ~ /^[[:space:]]*\[[^]]+\][[:space:]]*(#.*)?$/) {
      s = $0
      sub(/^[[:space:]]*\[/, "", s)
      sub(/\][[:space:]]*(#.*)?$/, "", s)
      section = s
      print
      next
    }
    if (section == "" && $0 ~ /^[[:space:]]*root[[:space:]]*=/) {
      match($0, /^[[:space:]]*/)
      indent = substr($0, RSTART, RLENGTH)
      print indent "root = \"" ENVIRON["ROOT_DIR"] "\""
      next
    }
    if (section == "" && $0 ~ /^[[:space:]]*state[[:space:]]*=/) {
      match($0, /^[[:space:]]*/)
      indent = substr($0, RSTART, RLENGTH)
      print indent "state = \"" ENVIRON["STATE_DIR"] "\""
      next
    }
    if (section == "grpc" && $0 ~ /^[[:space:]]*address[[:space:]]*=/) {
      match($0, /^[[:space:]]*/)
      indent = substr($0, RSTART, RLENGTH)
      print indent "address = \"" ENVIRON["GRPC_SOCK"] "\""
      next
    }
    if (section == "debug" && $0 ~ /^[[:space:]]*address[[:space:]]*=/) {
      match($0, /^[[:space:]]*/)
      indent = substr($0, RSTART, RLENGTH)
      print indent "address = \"" ENVIRON["DEBUG_SOCK"] "\""
      next
    }
    if ((section == reg_sq || section == reg_dq) && $0 ~ /^[[:space:]]*config_path[[:space:]]*=/) {
      match($0, /^[[:space:]]*/)
      indent = substr($0, RSTART, RLENGTH)
      print indent "config_path = " sq ENVIRON["CERTS_DIR"] sq
      next
    }
    print
  }
  ' "${cfg}" >"${tmp_cfg}"
  mv -f "${tmp_cfg}" "${cfg}"
  tmp_cfg=""
}

cp ../etc/config.toml "${CRI_CONFIG}"
align_containerd_config "${CRI_CONFIG}"

# Configure certs.d hosts.toml for private offline registry (with optional Basic Auth)
certs_dir="${CRI_HOSTS_DIR}"
hosts_file="${CRI_HOSTS_FILE}"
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

# Final atomic manifest update before starting service
write_install_manifest

systemctl daemon-reload
systemctl enable "${CRI_SERVICE}"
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
