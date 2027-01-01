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
# service residue checks, and warn-only firewall preflight notice (never stops/disables host firewall).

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
