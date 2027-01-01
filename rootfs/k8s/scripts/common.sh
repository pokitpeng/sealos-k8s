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
# Modified for sealos-k8s: safe port checks (ss -> lsof LISTEN fallback), socket/dir-aware path checks,
# service residue checks, warn-only firewall preflight notice (never stops/disables host firewall),
# and floor-only idempotent sysctl baseline rendering (render_sealos_sysctl_conf).

timestamp() {
  date +"%Y-%m-%d %T"
}

error() {
  flag=$(timestamp)
  echo -e "\033[31m ERROR [$flag] >> $* \033[0m"
  exit 1
}

logger() {
  flag=$(timestamp)
  echo -e "\033[36m INFO [$flag] >> $* \033[0m"
}

warn() {
  flag=$(timestamp)
  echo -e "\033[33m WARN [$flag] >> $* \033[0m"
}

debug() {
  flag=$(timestamp)
  echo -e "\033[32m DEBUG [$flag] >> $* \033[0m"
}

check_service() {
  local action=$1
  shift
  systemctl daemon-reload
  case $action in
  start)
    systemctl enable "$@"
    ;;
  stop)
    systemctl disable "$@" || true
    ;;
  *)
    error "service action error, only start/stop."
    ;;
  esac
  if [ "$action" = "stop" ]; then
    systemctl "$action" "$@" || true
  else
    systemctl "$action" "$@"
  fi
}

check_status() {
  for unit; do
    logger "Health check $unit!"
    if systemctl is-active --quiet "$unit"; then
      logger "$unit is running"
    else
      local state=""
      state="$(systemctl is-active "$unit" 2>/dev/null || true)"
      error "$unit status is error (state=${state:-unknown})"
    fi
  done
}

ubuntu_dns() {
  os="$(. /etc/os-release && echo "$ID")"
  if echo "$os" | grep "ubuntu" >/dev/null 2>&1; then
    if systemctl status systemd-resolved.service >/dev/null 2>&1; then
      systemctl stop systemd-resolved.service
      systemctl disable systemd-resolved.service
      rm -f /etc/resolv.conf
      cp /run/systemd/resolve/resolv.conf /etc/resolv.conf
    fi
    logger "setup operation_ubuntu finished"
  fi
}

version_ge() {
  test "$(echo "$@" | tr ' ' '\n' | sort -rV | head -n 1)" == "$1"
}

get_distribution() {
  lsb_dist=""
  # Every system that we officially support has /etc/os-release
  if [ -r /etc/os-release ]; then
    lsb_dist="$(. /etc/os-release && echo "$ID")"
  fi
  echo "$lsb_dist"
}

check_firewall_warn() {
  local registry_port="${1:-5000}"
  local active_fw=""
  if command_exists systemctl && systemctl is-active --quiet firewalld.service 2>/dev/null; then
    active_fw="firewalld"
  fi
  if command_exists ufw && ufw status 2>/dev/null | grep -qiE '^Status:[[:space:]]*active'; then
    if [ -n "${active_fw}" ]; then
      active_fw="${active_fw}, ufw"
    else
      active_fw="ufw"
    fi
  fi
  if [ -n "${active_fw}" ]; then
    warn "Active host firewall detected (${active_fw}). sealos-k8s will NOT automatically stop or disable it."
    warn "Please ensure required Kubernetes ports are allowed: control-plane TCP 6443, 2379-2380, 10250-10259; worker TCP 10250, 10256, NodePort 30000-32767; CNI ports (e.g. Calico TCP 179 / UDP 4789, Flannel UDP 8472, Cilium TCP 4240 / UDP 8472); offline registry TCP ${registry_port}."
  fi
}

command_exists() {
  command -v "$@" >/dev/null 2>&1
}

check_cmd_exits() {
  for cmd; do
    if command_exists "$cmd"; then
      error "The machine $cmd is not clean. Please clean $cmd the system."
    fi
  done
}

check_file_exits() {
  for f; do
    if [[ -e "$f" || -L "$f" ]]; then
      error "The machine path $f already exists and is not clean. Please clean $f and retry."
    fi
  done
}

check_service_not_active() {
  if ! command_exists systemctl; then
    return 0
  fi
  for unit; do
    local state=""
    state="$(systemctl is-active "${unit}" 2>/dev/null || true)"
    if [[ "${state}" == "active" || "${state}" == "activating" || "${state}" == "reloading" ]]; then
      error "Service ${unit} is currently ${state} on this host. Please run 'sealos reset' or clean up the existing cluster before retrying."
    fi
  done
}

check_service_not_exists() {
  for unit; do
    local unit_name="${unit%.service}.service"
    if [[ -e "/etc/systemd/system/${unit_name}" || -L "/etc/systemd/system/${unit_name}" ]]; then
      error "Systemd unit /etc/systemd/system/${unit_name} already exists on this host. Please run 'sealos reset' or clean up the existing unit before retrying."
    fi
  done
}

check_single_port_inuse() {
  local port="$1"
  local custom_msg="${2:-}"
  local portOut=""
  if command_exists ss; then
    portOut="$(ss -Htnl "sport = :${port}" 2>/dev/null || true)"
  elif command_exists lsof; then
    portOut="$(lsof -nP -iTCP:"${port}" -sTCP:LISTEN 2>/dev/null || true)"
  else
    warn "Neither 'ss' nor 'lsof' is available on this host; skipping TCP listening port ${port} occupancy check."
    return 0
  fi
  if [ -n "${portOut}" ]; then
    if [ -n "${custom_msg}" ]; then
      error "${custom_msg}"
    fi
    error "Port: ${port} occupied. Please turn off the conflicting service."
  fi
}

check_port_inuse() {
  local bin_dir=${BIN_DIR:-/usr/bin}
  if ! command_exists ss && ! command_exists lsof && [ -f ../opt/lsof ]; then
    cp -au ../opt/lsof "${bin_dir}"
  fi
  if ! command_exists ss && ! command_exists lsof; then
    warn "Neither 'ss' nor 'lsof' is available on this host; skipping Kubernetes TCP listening port occupancy check."
    return 0
  fi
  local ports=(10248 10250 10256 "$@")
  logger "Check Kubernetes ports (${ports[*]}) inuse. Please wait..."
  for port in "${ports[@]}"; do
    check_single_port_inuse "${port}"
  done
}

_sysctl_trim() {
  local s="$1"
  s="${s#"${s%%[![:space:]]*}"}"
  s="${s%"${s##*[![:space:]]}"}"
  printf '%s' "$s"
}

# Pure Bash arbitrary-precision non-negative integer comparison: returns 0 iff a > b.
_sysctl_uint_gt() {
  local a b
  a="$(_sysctl_trim "$1")"
  b="$(_sysctl_trim "$2")"

  if [[ ! "${a}" =~ ^[0-9]+$ || ! "${b}" =~ ^[0-9]+$ ]]; then
    return 1
  fi

  local stripped
  stripped="${a#"${a%%[!0]*}"}"
  a="${stripped:-0}"
  stripped="${b#"${b%%[!0]*}"}"
  b="${stripped:-0}"

  if (( ${#a} > ${#b} )); then
    return 0
  elif (( ${#a} < ${#b} )); then
    return 1
  fi

  local i da db
  for (( i = 0; i < ${#a}; i++ )); do
    da="${a:i:1}"
    db="${b:i:1}"
    if (( 10#${da} > 10#${db} )); then
      return 0
    elif (( 10#${da} < 10#${db} )); then
      return 1
    fi
  done
  return 1
}

_sysctl_is_floor_key() {
  case "$1" in
  fs.inotify.max_user_instances | fs.inotify.max_user_watches | fs.file-max | vm.max_map_count | net.core.somaxconn)
    return 0
    ;;
  *)
    return 1
    ;;
  esac
}

# Render 90-sealos-k8s.conf atomically with floor (never-downgrade) semantics for resource limits.
# Only skips a floor key when the host value is strictly greater than the target baseline,
# so re-running init-kube.sh when host_val == target_val still persists the baseline idempotently.
render_sealos_sysctl_conf() {
  local src_conf="$1"
  local dst_conf="$2"
  local proc_sys_dir="${PROC_SYS_DIR:-/proc/sys}"

  if [ ! -f "${src_conf}" ] || [ ! -r "${src_conf}" ]; then
    error "Sysctl source config is not a readable regular file: ${src_conf}"
  fi

  if [ -d "${dst_conf}" ]; then
    error "Sysctl destination path is a directory: ${dst_conf}"
  fi

  local dst_dir
  dst_dir="$(dirname "${dst_conf}")"

  (
    set -euo pipefail

    tmp_file=""
    cleanup_tmp() {
      if [ -n "${tmp_file}" ]; then
        rm -f "${tmp_file}"
        tmp_file=""
      fi
    }
    trap 'cleanup_tmp' EXIT
    trap 'cleanup_tmp; exit 130' INT
    trap 'cleanup_tmp; exit 143' TERM

    mkdir -p "${dst_dir}" || exit 1
    tmp_file="$(mktemp "${dst_dir}/.90-sealos-k8s.conf.XXXXXX")" || exit 1

    line=""
    {
      while IFS= read -r line || [ -n "${line}" ]; do
        line="${line%$'\r'}"
        trimmed="$(_sysctl_trim "${line}")"
        if [ -z "${trimmed}" ] || [[ "${trimmed}" == \#* ]] || [[ "${trimmed}" == \;* ]] || [[ "${line}" != *=* ]]; then
          printf '%s\n' "${line}" || exit 1
          continue
        fi

        raw_key="${line%%=*}"
        raw_val="${line#*=}"
        key="$(_sysctl_trim "${raw_key}")"
        target_val="$(_sysctl_trim "${raw_val}")"

        if _sysctl_is_floor_key "${key}" && [[ "${target_val}" =~ ^[0-9]+$ ]]; then
          proc_path="${proc_sys_dir}/${key//./\/}"
          host_val=""
          if [ -f "${proc_path}" ] && [ -r "${proc_path}" ]; then
            host_val="$(cat "${proc_path}" 2>/dev/null || true)"
            host_val="$(_sysctl_trim "${host_val}")"
          fi

          if [[ "${host_val}" =~ ^[0-9]+$ ]] && _sysctl_uint_gt "${host_val}" "${target_val}"; then
            printf '# %s = %s (skipped: host value %s > %s)\n' "${key}" "${target_val}" "${host_val}" "${target_val}" || exit 1
            continue
          fi
        fi

        printf '%s\n' "${line}" || exit 1
      done <"${src_conf}"
    } >"${tmp_file}" || exit 1

    chmod 0644 "${tmp_file}" || exit 1
    mv -f "${tmp_file}" "${dst_conf}" || exit 1
    tmp_file=""
  )
}
