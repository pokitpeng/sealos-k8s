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
# with graceful isolated crictl cleanup, precise isolated shim + descendant tree
# termination (with (pid, starttime) PID-reuse verification before SIGKILL),
# reverse-order isolated mountpoint unmounting, rm failure preservation of manifest,
# strict path normalization, traversal rejection, and protected directory blacklist.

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
    "/run/docker" \
    "/var/run/docker" \
    "/run/docker.sock" \
    "/var/run/docker.sock" \
    "/etc/kubernetes" \
    "/var/lib/etcd" \
    "/var/lib/kubelet" \
    "/var/lib/registry"
  do
    if [ "${p}" = "${protected}" ] || [[ "${p}" == "${protected}/"* ]]; then
      return 0
    fi
  done

  # If a host runtime directory itself is a symlink (e.g. /var/lib/containerd -> /data/containerd
  # on GPU hosts), also protect its resolved target tree so indirect symlinks or
  # direct references to the backing host runtime path are always rejected.
  if command -v realpath >/dev/null 2>&1; then
    local host_link=""
    local host_target=""
    for host_link in \
      "/var/lib/docker" \
      "/var/lib/containerd" \
      "/etc/docker" \
      "/etc/containerd" \
      "/run/containerd" \
      "/run/docker"
    do
      if [ -L "${host_link}" ]; then
        host_target="$(realpath -m -- "${host_link}" 2>/dev/null || true)"
        if [ -n "${host_target}" ] && [ "${host_target}" != "/" ]; then
          if [ "${p}" = "${host_target}" ] || [[ "${p}" == "${host_target}/"* ]]; then
            return 0
          fi
        fi
      fi
    done
  fi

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

# Return codes:
#   0 = removed cleanly (or dry-run)
#   1 = failed path safety check (unsafe)
#   2 = rm -rf failed or target still exists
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
  local rm_rc=0
  rm -rf -- "${norm}" || rm_rc=$?
  if [ "${rm_rc}" -ne 0 ] || [ -e "${norm}" ] || [ -L "${norm}" ]; then
    warn "Failed to remove ${label}: ${norm} (rm exit=${rm_rc}; directory or mountpoint may still be busy)"
    return 2
  fi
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
  local rm_rc=0
  rm -f -- "${norm_file}" || rm_rc=$?
  if [ "${rm_rc}" -ne 0 ] || [ -e "${norm_file}" ] || [ -L "${norm_file}" ]; then
    warn "Failed to remove ${label}: ${norm_file} (rm exit=${rm_rc})"
    return 2
  fi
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
  local rc=0
  safe_remove_dir "CRI bin dir" "${norm_bin_dir}" || rc=$?
  if [ "${rc}" -ne 0 ]; then
    return "${rc}"
  fi

  # Only remove the parent directory when it is a dedicated isolated directory
  # (e.g. /opt/sealos-cri or */sealos-cri/bin) and also passes the safety check.
  local parent_dir=""
  parent_dir="$(dirname "${norm_bin_dir}")"
  local norm_parent=""
  if norm_parent="$(is_safe_clean_path "${parent_dir}")"; then
    if is_dedicated_cri_parent_dir "${norm_bin_dir}" "${norm_parent}"; then
      local prc=0
      safe_remove_dir "CRI dedicated parent dir" "${norm_parent}" || prc=$?
      if [ "${prc}" -eq 2 ]; then
        return 2
      fi
    fi
  fi
  return 0
}

run_with_timeout() {
  local seconds="$1"
  shift
  if command -v timeout >/dev/null 2>&1; then
    timeout "${seconds}" "$@"
  else
    "$@"
  fi
}

# 1. Gracefully stop/remove isolated containers & pod sandboxes using ONLY the
#    isolated ${cri_bin_dir}/crictl (never falling back to host $PATH crictl)
#    and an explicitly validated isolated socket endpoint.
cleanup_isolated_containers_via_crictl() {
  local raw_bin_dir="$1"
  local raw_sock="$2"

  if [ -z "${raw_bin_dir}" ] || [ -z "${raw_sock}" ]; then
    return 0
  fi

  local norm_bin_dir=""
  if ! norm_bin_dir="$(is_safe_clean_path "${raw_bin_dir}")"; then
    warn "Skip isolated crictl cleanup: unsafe CRI bin dir '${raw_bin_dir}'"
    return 0
  fi

  local norm_sock=""
  if ! norm_sock="$(is_safe_clean_path "${raw_sock}")"; then
    warn "Skip isolated crictl cleanup: unsafe CRI socket '${raw_sock}'"
    return 0
  fi

  local crictl_bin="${norm_bin_dir}/crictl"
  if ! crictl_bin="$(is_safe_clean_path "${crictl_bin}")"; then
    warn "Skip isolated crictl cleanup: unsafe crictl path '${norm_bin_dir}/crictl'"
    return 0
  fi

  if [ ! -S "${norm_sock}" ]; then
    return 0
  fi

  if [ ! -x "${crictl_bin}" ] || [ -d "${crictl_bin}" ]; then
    return 0
  fi

  local endpoint="unix://${norm_sock}"
  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ]; then
    logger "[dry-run] would stop/remove isolated containers and pod sandboxes via ${crictl_bin} (${endpoint})"
    return 0
  fi

  logger "Gracefully cleaning isolated containers and pod sandboxes via ${crictl_bin} (${endpoint})"

  local cids_out=""
  local rc=0
  cids_out="$(run_with_timeout 20 "${crictl_bin}" --runtime-endpoint "${endpoint}" --image-endpoint "${endpoint}" ps -aq 2>/dev/null)" || rc=$?
  if [ "${rc}" -ne 0 ]; then
    warn "Isolated crictl ps -aq failed (exit=${rc}) for ${endpoint}; continuing cleanup."
  else
    local cids=()
    local cid=""
    while IFS= read -r cid; do
      cid="${cid%$'\r'}"
      cid="${cid#"${cid%%[![:space:]]*}"}"
      cid="${cid%"${cid##*[![:space:]]}"}"
      [ -n "${cid}" ] && cids+=("${cid}")
    done <<<"${cids_out}"

    if [ "${#cids[@]}" -gt 0 ]; then
      if ! run_with_timeout 20 "${crictl_bin}" --runtime-endpoint "${endpoint}" --image-endpoint "${endpoint}" stop "${cids[@]}" >/dev/null 2>&1; then
        warn "Isolated crictl stop returned non-zero for ${endpoint}; continuing cleanup."
      fi
      if ! run_with_timeout 20 "${crictl_bin}" --runtime-endpoint "${endpoint}" --image-endpoint "${endpoint}" rm -f "${cids[@]}" >/dev/null 2>&1; then
        warn "Isolated crictl rm -f returned non-zero for ${endpoint}; continuing cleanup."
      fi
    fi
  fi

  local pids_out=""
  rc=0
  pids_out="$(run_with_timeout 20 "${crictl_bin}" --runtime-endpoint "${endpoint}" --image-endpoint "${endpoint}" pods -q 2>/dev/null)" || rc=$?
  if [ "${rc}" -ne 0 ]; then
    warn "Isolated crictl pods -q failed (exit=${rc}) for ${endpoint}; continuing cleanup."
  else
    local pids=()
    local pod_id=""
    while IFS= read -r pod_id; do
      pod_id="${pod_id%$'\r'}"
      pod_id="${pod_id#"${pod_id%%[![:space:]]*}"}"
      pod_id="${pod_id%"${pod_id##*[![:space:]]}"}"
      [ -n "${pod_id}" ] && pids+=("${pod_id}")
    done <<<"${pids_out}"

    if [ "${#pids[@]}" -gt 0 ]; then
      if ! run_with_timeout 20 "${crictl_bin}" --runtime-endpoint "${endpoint}" --image-endpoint "${endpoint}" stopp "${pids[@]}" >/dev/null 2>&1; then
        warn "Isolated crictl stopp returned non-zero for ${endpoint}; continuing cleanup."
      fi
      if ! run_with_timeout 20 "${crictl_bin}" --runtime-endpoint "${endpoint}" --image-endpoint "${endpoint}" rmp -f "${pids[@]}" >/dev/null 2>&1; then
        warn "Isolated crictl rmp -f returned non-zero for ${endpoint}; continuing cleanup."
      fi
    fi
  fi

  return 0
}

# 2. Precisely identify and terminate ONLY containerd-shim processes belonging
#    to this isolated sealos-containerd instance. Never use pkill/killall and
#    never touch host containerd or Docker shims.
PROC_ARGV=()
read_proc_cmdline() {
  local cmdline_file="$1"
  PROC_ARGV=()
  [ -r "${cmdline_file}" ] || return 1
  local arg=""
  {
    while IFS= read -r -d '' arg; do
      PROC_ARGV+=("${arg}")
    done <"${cmdline_file}"
  } 2>/dev/null || return 1
  if [ -n "${arg}" ]; then
    PROC_ARGV+=("${arg}")
  fi
  [ "${#PROC_ARGV[@]}" -gt 0 ]
}

arg_mentions_host_runtime() {
  local raw_arg="$1"
  local candidate="${raw_arg#*=}"
  candidate="${candidate#unix://}"
  local norm_candidate=""
  norm_candidate="$(normalize_clean_path_lexical "${candidate}" 2>/dev/null || printf '%s' "${candidate}")"

  local check_val=""
  for check_val in "${raw_arg}" "${candidate}" "${norm_candidate}"; do
    case "${check_val}" in
      /run/containerd|/run/containerd/*|*/run/containerd/*|\
      /var/run/containerd|/var/run/containerd/*|*/var/run/containerd/*|\
      /run/docker|/run/docker/*|/run/docker.sock|*/run/docker/*|*/run/docker.sock|\
      /var/run/docker|/var/run/docker/*|/var/run/docker.sock|*/var/run/docker/*|*/var/run/docker.sock|\
      /var/lib/docker|/var/lib/docker/*|*/var/lib/docker/*|\
      /var/lib/containerd|/var/lib/containerd/*|*/var/lib/containerd/*)
        return 0
        ;;
    esac
  done
  return 1
}

shim_argv_matches_isolated_instance() {
  local norm_bin_dir="$1"
  local norm_sock="$2"
  local norm_state_dir="$3"
  shift 3

  [ "$#" -gt 0 ] || return 1
  if [ -z "${norm_sock}" ] && [ -z "${norm_state_dir}" ]; then
    return 1
  fi

  local argv=("$@")
  local arg0="${argv[0]}"
  [ -n "${arg0}" ] || return 1

  local base0="${arg0##*/}"
  local is_shim_exec=0
  if [[ "${base0}" == containerd-shim* ]]; then
    is_shim_exec=1
  elif [ -n "${norm_bin_dir}" ] && [[ "${arg0}" == "${norm_bin_dir}/"* ]] && [[ "${base0}" == *shim* ]]; then
    is_shim_exec=1
  fi
  [ "${is_shim_exec}" -eq 1 ] || return 1

  # Reject immediately if any argv entry references host containerd or Docker paths.
  local item=""
  for item in "${argv[@]}"; do
    if arg_mentions_host_runtime "${item}"; then
      return 1
    fi
  done

  # Also allow matching resolved realpaths (e.g. /var/run -> /run) when safe.
  local sock_targets=()
  if [ -n "${norm_sock}" ]; then
    sock_targets+=("${norm_sock}")
    if command -v realpath >/dev/null 2>&1; then
      local res_sock=""
      res_sock="$(realpath -m -- "${norm_sock}" 2>/dev/null || true)"
      if [ -n "${res_sock}" ] && [ "${res_sock}" != "${norm_sock}" ] && is_safe_clean_path "${res_sock}" >/dev/null 2>&1; then
        sock_targets+=("${res_sock}")
      fi
    fi
  fi

  local state_targets=()
  if [ -n "${norm_state_dir}" ]; then
    state_targets+=("${norm_state_dir}")
    if command -v realpath >/dev/null 2>&1; then
      local res_state=""
      res_state="$(realpath -m -- "${norm_state_dir}" 2>/dev/null || true)"
      if [ -n "${res_state}" ] && [ "${res_state}" != "${norm_state_dir}" ] && is_safe_clean_path "${res_state}" >/dev/null 2>&1; then
        state_targets+=("${res_state}")
      fi
    fi
  fi

  local matched_isolated=0
  local i=1
  local argc="${#argv[@]}"
  while [ "${i}" -lt "${argc}" ]; do
    local tok="${argv[i]}"
    local addr_val=""
    local bundle_val=""

    case "${tok}" in
      -address|--address)
        if [ $((i + 1)) -lt "${argc}" ]; then
          addr_val="${argv[i + 1]}"
          i=$((i + 1))
        fi
        ;;
      -address=*)
        addr_val="${tok#-address=}"
        ;;
      --address=*)
        addr_val="${tok#--address=}"
        ;;
      -bundle|--bundle)
        if [ $((i + 1)) -lt "${argc}" ]; then
          bundle_val="${argv[i + 1]}"
          i=$((i + 1))
        fi
        ;;
      -bundle=*)
        bundle_val="${tok#-bundle=}"
        ;;
      --bundle=*)
        bundle_val="${tok#--bundle=}"
        ;;
    esac

    if [ -n "${addr_val}" ]; then
      local addr_path="${addr_val#unix://}"
      local norm_addr=""
      if norm_addr="$(normalize_clean_path_lexical "${addr_path}" 2>/dev/null)"; then
        if is_protected_clean_path "${norm_addr}"; then
          return 1
        fi
        local addr_candidates=("${norm_addr}")
        if command -v realpath >/dev/null 2>&1; then
          local res_addr=""
          res_addr="$(realpath -m -- "${norm_addr}" 2>/dev/null || true)"
          if [ -n "${res_addr}" ] && [[ "${res_addr}" == /* ]]; then
            if is_protected_clean_path "${res_addr}"; then
              return 1
            elif [ "${res_addr}" != "${norm_addr}" ]; then
              addr_candidates+=("${res_addr}")
            fi
          fi
        fi
        if [ "${#sock_targets[@]}" -gt 0 ]; then
          local ac=""
          local st=""
          for ac in "${addr_candidates[@]+"${addr_candidates[@]}"}"; do
            for st in "${sock_targets[@]}"; do
              if [ "${ac}" = "${st}" ]; then
                matched_isolated=1
                break 2
              fi
            done
          done
        fi
      fi
    fi

    if [ -n "${bundle_val}" ]; then
      local norm_bundle=""
      if norm_bundle="$(normalize_clean_path_lexical "${bundle_val}" 2>/dev/null)"; then
        if is_protected_clean_path "${norm_bundle}"; then
          return 1
        fi
        local bundle_candidates=("${norm_bundle}")
        if command -v realpath >/dev/null 2>&1; then
          local res_bundle=""
          res_bundle="$(realpath -m -- "${norm_bundle}" 2>/dev/null || true)"
          if [ -n "${res_bundle}" ] && [[ "${res_bundle}" == /* ]]; then
            if is_protected_clean_path "${res_bundle}"; then
              return 1
            elif [ "${res_bundle}" != "${norm_bundle}" ]; then
              bundle_candidates+=("${res_bundle}")
            fi
          fi
        fi
        if [ "${#state_targets[@]}" -gt 0 ]; then
          local bc=""
          local sd=""
          for bc in "${bundle_candidates[@]+"${bundle_candidates[@]}"}"; do
            for sd in "${state_targets[@]}"; do
              if [[ "${bc}" == "${sd}/"* ]]; then
                matched_isolated=1
                break 2
              fi
            done
          done
        fi
      fi
    fi

    i=$((i + 1))
  done

  [ "${matched_isolated}" -eq 1 ]
}

find_isolated_shim_pids() {
  local raw_bin_dir="$1"
  local raw_sock="$2"
  local raw_state_dir="$3"
  local proc_root="${SEALOS_PROC_ROOT:-/proc}"

  local norm_bin_dir=""
  if [ -n "${raw_bin_dir}" ]; then
    norm_bin_dir="$(is_safe_clean_path "${raw_bin_dir}" 2>/dev/null || true)"
  fi

  local norm_sock=""
  if [ -n "${raw_sock}" ]; then
    norm_sock="$(is_safe_clean_path "${raw_sock}" 2>/dev/null || true)"
  fi

  local norm_state_dir=""
  if [ -n "${raw_state_dir}" ]; then
    norm_state_dir="$(is_safe_clean_path "${raw_state_dir}" 2>/dev/null || true)"
  fi

  if [ -z "${norm_sock}" ] && [ -z "${norm_state_dir}" ]; then
    return 0
  fi

  local self_pid="$$"
  local bash_pid="${BASHPID:-$$}"
  local cmdline_file=""
  local pid_dir=""
  local pid=""

  for cmdline_file in "${proc_root}"/[0-9]*/cmdline; do
    [ -r "${cmdline_file}" ] || continue
    pid_dir="${cmdline_file%/cmdline}"
    pid="${pid_dir##*/}"
    [[ "${pid}" =~ ^[0-9]+$ ]] || continue
    if [ "${pid}" = "${self_pid}" ] || [ "${pid}" = "${bash_pid}" ]; then
      continue
    fi
    if ! read_proc_cmdline "${cmdline_file}"; then
      continue
    fi
    if shim_argv_matches_isolated_instance "${norm_bin_dir}" "${norm_sock}" "${norm_state_dir}" "${PROC_ARGV[@]}"; then
      printf '%s\n' "${pid}"
    fi
  done
}

PROC_STAT_STATE=""
PROC_STAT_PPID=""
PROC_STAT_STARTTIME=""
read_proc_stat_info() {
  local stat_file="$1"
  PROC_STAT_STATE=""
  PROC_STAT_PPID=""
  PROC_STAT_STARTTIME=""
  [ -r "${stat_file}" ] || return 1
  local content=""
  {
    IFS= read -r -d '' content <"${stat_file}"
  } 2>/dev/null || true
  [ -n "${content}" ] || return 1
  [[ "${content}" == *"("*")"* ]] || return 1
  # Field 2 is "(comm)" which may contain spaces, parentheses, or newlines.
  # Strip through the last ")" so field 3 (state), field 4 (ppid), and
  # field 22 (starttime) map to 0-based indices 0, 1, and 19.
  local after_comm="${content##*)}"
  after_comm="${after_comm#"${after_comm%%[![:space:]]*}"}"
  local fields=()
  IFS=$' \t\n' read -r -a fields <<<"${after_comm}" || return 1
  [ "${#fields[@]}" -ge 20 ] || return 1
  local state="${fields[0]}"
  local ppid="${fields[1]}"
  local starttime="${fields[19]}"
  [[ "${ppid}" =~ ^[0-9]+$ ]] || return 1
  [[ "${starttime}" =~ ^[0-9]+$ ]] || return 1
  PROC_STAT_STATE="${state}"
  PROC_STAT_PPID="${ppid}"
  PROC_STAT_STARTTIME="${starttime}"
  return 0
}

proc_cmdline_is_safe_non_host() {
  local cmdline_file="$1"
  if ! read_proc_cmdline "${cmdline_file}"; then
    return 1
  fi
  local item=""
  for item in "${PROC_ARGV[@]}"; do
    if arg_mentions_host_runtime "${item}"; then
      return 1
    fi
  done
  return 0
}

is_pid_live() {
  local proc_root="$1"
  local pid="$2"
  if ! kill -0 "${pid}" 2>/dev/null; then
    return 1
  fi
  if read_proc_stat_info "${proc_root}/${pid}/stat" && [ "${PROC_STAT_STATE}" = "Z" ]; then
    return 1
  fi
  return 0
}

ISOLATED_DESC_PIDS=()
ISOLATED_DESC_STARTTIMES=()
collect_isolated_shim_descendants() {
  local proc_root="$1"
  shift
  ISOLATED_DESC_PIDS=()
  ISOLATED_DESC_STARTTIMES=()
  [ "$#" -gt 0 ] || return 0

  local -A excluded_pids=()
  excluded_pids["1"]=1
  excluded_pids["$$"]=1
  excluded_pids["${BASHPID:-$$}"]=1

  local walk_root=""
  for walk_root in "${proc_root}" "/proc"; do
    [ -d "${walk_root}" ] || continue
    local seed=""
    for seed in "${BASHPID:-$$}" "$$"; do
      local cur="${seed}"
      local hops=0
      while [ -n "${cur}" ] && [ "${hops}" -lt 256 ]; do
        excluded_pids["${cur}"]=1
        if [ "${cur}" = "1" ] || [ "${cur}" = "0" ]; then
          break
        fi
        if ! read_proc_stat_info "${walk_root}/${cur}/stat"; then
          break
        fi
        local next_ppid="${PROC_STAT_PPID}"
        if [ -z "${next_ppid}" ] || [ "${next_ppid}" = "${cur}" ] || [ "${next_ppid}" = "0" ]; then
          break
        fi
        if [ -n "${excluded_pids[${next_ppid}]:-}" ]; then
          break
        fi
        cur="${next_ppid}"
        hops=$((hops + 1))
      done
    done
    [ "${walk_root}" = "/proc" ] && break
  done

  local -A is_shim=()
  local queue=()
  local spid=""
  for spid in "$@"; do
    [[ "${spid}" =~ ^[0-9]+$ ]] || continue
    if [ -n "${excluded_pids[${spid}]:-}" ]; then
      continue
    fi
    if [ -z "${is_shim[${spid}]:-}" ]; then
      is_shim["${spid}"]=1
      queue+=("${spid}")
    fi
  done
  [ "${#queue[@]}" -gt 0 ] || return 0

  local -A proc_children=()
  local -A proc_start=()
  local -A proc_state=()
  local stat_file=""
  local pid_dir=""
  local pid=""
  for stat_file in "${proc_root}"/[0-9]*/stat; do
    [ -r "${stat_file}" ] || continue
    pid_dir="${stat_file%/stat}"
    pid="${pid_dir##*/}"
    [[ "${pid}" =~ ^[0-9]+$ ]] || continue
    if ! read_proc_stat_info "${stat_file}"; then
      continue
    fi
    proc_start["${pid}"]="${PROC_STAT_STARTTIME}"
    proc_state["${pid}"]="${PROC_STAT_STATE}"
    if [ -n "${proc_children[${PROC_STAT_PPID}]:-}" ]; then
      proc_children["${PROC_STAT_PPID}"]+=" ${pid}"
    else
      proc_children["${PROC_STAT_PPID}"]="${pid}"
    fi
  done

  local -A seen_desc=()
  local q_idx=0
  while [ "${q_idx}" -lt "${#queue[@]}" ]; do
    local parent="${queue[q_idx]}"
    q_idx=$((q_idx + 1))
    local children_str="${proc_children[${parent}]:-}"
    [ -n "${children_str}" ] || continue
    local children_arr=()
    IFS=' ' read -r -a children_arr <<<"${children_str}"
    local child=""
    for child in "${children_arr[@]+"${children_arr[@]}"}"; do
      [ -n "${child}" ] || continue
      if [ -n "${seen_desc[${child}]:-}" ] || [ -n "${is_shim[${child}]:-}" ]; then
        continue
      fi
      seen_desc["${child}"]=1
      if [ -n "${excluded_pids[${child}]:-}" ]; then
        continue
      fi
      if [ "${proc_state[${child}]:-}" = "Z" ]; then
        continue
      fi
      if ! proc_cmdline_is_safe_non_host "${proc_root}/${child}/cmdline"; then
        warn "Skip isolated shim descendant PID ${child}: cmdline unreadable or references host runtime."
        continue
      fi
      ISOLATED_DESC_PIDS+=("${child}")
      ISOLATED_DESC_STARTTIMES+=("${proc_start[${child}]}")
      queue+=("${child}")
    done
  done
}

verify_descendant_before_sigkill() {
  local proc_root="$1"
  local pid="$2"
  local expected_starttime="$3"

  if ! is_pid_live "${proc_root}" "${pid}"; then
    return 1
  fi
  if ! read_proc_stat_info "${proc_root}/${pid}/stat"; then
    warn "Skip SIGKILL for descendant PID ${pid}: failed to read /proc stat."
    return 1
  fi
  if [ "${PROC_STAT_STATE}" = "Z" ]; then
    return 1
  fi
  if [ -z "${expected_starttime}" ] || [ "${PROC_STAT_STARTTIME}" != "${expected_starttime}" ]; then
    warn "Skip SIGKILL for descendant PID ${pid}: starttime changed (${expected_starttime:-unset} -> ${PROC_STAT_STARTTIME}), possible PID reuse."
    return 1
  fi
  if ! proc_cmdline_is_safe_non_host "${proc_root}/${pid}/cmdline"; then
    warn "Skip SIGKILL for descendant PID ${pid}: cmdline unreadable or references host runtime."
    return 1
  fi
  return 0
}

verify_shim_before_sigkill() {
  local proc_root="$1"
  local pid="$2"
  local expected_starttime="$3"
  local norm_bin_dir="$4"
  local norm_sock="$5"
  local norm_state_dir="$6"

  if ! is_pid_live "${proc_root}" "${pid}"; then
    return 1
  fi
  if [ -n "${expected_starttime}" ]; then
    if ! read_proc_stat_info "${proc_root}/${pid}/stat"; then
      warn "Skip SIGKILL for PID ${pid}: failed to read /proc stat."
      return 1
    fi
    if [ "${PROC_STAT_STATE}" = "Z" ]; then
      return 1
    fi
    if [ "${PROC_STAT_STARTTIME}" != "${expected_starttime}" ]; then
      warn "Skip SIGKILL for PID ${pid}: starttime changed (${expected_starttime} -> ${PROC_STAT_STARTTIME}), possible PID reuse."
      return 1
    fi
  fi
  local cmdline_file="${proc_root}/${pid}/cmdline"
  if ! read_proc_cmdline "${cmdline_file}" || ! shim_argv_matches_isolated_instance "${norm_bin_dir}" "${norm_sock}" "${norm_state_dir}" "${PROC_ARGV[@]}"; then
    warn "Skip SIGKILL for PID ${pid}: process exited or cmdline no longer matches isolated containerd-shim."
    return 1
  fi
  return 0
}

cleanup_isolated_shims() {
  local raw_bin_dir="$1"
  local raw_sock="$2"
  local raw_state_dir="$3"
  local proc_root="${SEALOS_PROC_ROOT:-/proc}"

  local norm_bin_dir=""
  if [ -n "${raw_bin_dir}" ]; then
    norm_bin_dir="$(is_safe_clean_path "${raw_bin_dir}" 2>/dev/null || true)"
  fi
  local norm_sock=""
  if [ -n "${raw_sock}" ]; then
    norm_sock="$(is_safe_clean_path "${raw_sock}" 2>/dev/null || true)"
  fi
  local norm_state_dir=""
  if [ -n "${raw_state_dir}" ]; then
    norm_state_dir="$(is_safe_clean_path "${raw_state_dir}" 2>/dev/null || true)"
  fi

  if [ -z "${norm_sock}" ] && [ -z "${norm_state_dir}" ]; then
    warn "Skip isolated containerd-shim cleanup: neither CRI socket nor state dir passed safety checks."
    return 0
  fi

  local shim_pids=()
  local pid=""
  while IFS= read -r pid; do
    [ -n "${pid}" ] && shim_pids+=("${pid}")
  done < <(find_isolated_shim_pids "${raw_bin_dir}" "${raw_sock}" "${raw_state_dir}")

  if [ "${#shim_pids[@]}" -eq 0 ]; then
    return 0
  fi

  local -A shim_start=()
  for pid in "${shim_pids[@]}"; do
    if read_proc_stat_info "${proc_root}/${pid}/stat"; then
      shim_start["${pid}"]="${PROC_STAT_STARTTIME}"
    fi
  done

  collect_isolated_shim_descendants "${proc_root}" "${shim_pids[@]}"
  local desc_pids=("${ISOLATED_DESC_PIDS[@]+"${ISOLATED_DESC_PIDS[@]}"}")
  local -A desc_start=()
  local idx=0
  while [ "${idx}" -lt "${#ISOLATED_DESC_PIDS[@]}" ]; do
    desc_start["${ISOLATED_DESC_PIDS[idx]}"]="${ISOLATED_DESC_STARTTIMES[idx]}"
    idx=$((idx + 1))
  done

  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ]; then
    logger "[dry-run] would terminate isolated containerd-shim PIDs: ${shim_pids[*]}"
    if [ "${#desc_pids[@]}" -gt 0 ]; then
      logger "[dry-run] would terminate isolated containerd-shim descendant PIDs: ${desc_pids[*]}"
    fi
    return 0
  fi

  local rev_desc_pids=()
  if [ "${#desc_pids[@]}" -gt 0 ]; then
    local r_idx=$(( ${#desc_pids[@]} - 1 ))
    while [ "${r_idx}" -ge 0 ]; do
      rev_desc_pids+=("${desc_pids[r_idx]}")
      r_idx=$((r_idx - 1))
    done
  fi

  logger "Terminating isolated containerd-shim PIDs (${norm_sock:-${norm_state_dir}}): ${shim_pids[*]}"
  if [ "${#desc_pids[@]}" -gt 0 ]; then
    logger "Terminating isolated containerd-shim descendant PIDs (${norm_sock:-${norm_state_dir}}): ${desc_pids[*]}"
  fi

  for pid in "${rev_desc_pids[@]+"${rev_desc_pids[@]}"}"; do
    kill -TERM "${pid}" 2>/dev/null || true
  done
  for pid in "${shim_pids[@]}"; do
    kill -TERM "${pid}" 2>/dev/null || true
  done

  local attempt=0
  local still_alive=0
  for attempt in $(seq 1 15); do
    still_alive=0
    for pid in "${rev_desc_pids[@]+"${rev_desc_pids[@]}"}" "${shim_pids[@]}"; do
      if is_pid_live "${proc_root}" "${pid}"; then
        still_alive=1
        break
      fi
    done
    if [ "${still_alive}" -eq 0 ]; then
      return 0
    fi
    sleep 0.2
  done

  # Re-verify each surviving process IN PLACE right before sending SIGKILL
  # (checks (pid, starttime) against PID reuse and host-runtime exclusion).
  local killed_pids=()
  for pid in "${rev_desc_pids[@]+"${rev_desc_pids[@]}"}"; do
    if ! is_pid_live "${proc_root}" "${pid}"; then
      continue
    fi
    if verify_descendant_before_sigkill "${proc_root}" "${pid}" "${desc_start[${pid}]:-}"; then
      warn "Isolated containerd-shim descendant PID ${pid} did not exit after SIGTERM; sending SIGKILL."
      kill -KILL "${pid}" 2>/dev/null || true
      killed_pids+=("${pid}")
    fi
  done

  for pid in "${shim_pids[@]}"; do
    if ! is_pid_live "${proc_root}" "${pid}"; then
      continue
    fi
    if verify_shim_before_sigkill "${proc_root}" "${pid}" "${shim_start[${pid}]:-}" "${norm_bin_dir}" "${norm_sock}" "${norm_state_dir}"; then
      warn "Isolated containerd-shim PID ${pid} did not exit after SIGTERM; sending SIGKILL."
      kill -KILL "${pid}" 2>/dev/null || true
      killed_pids+=("${pid}")
    fi
  done

  if [ "${#killed_pids[@]}" -gt 0 ]; then
    for attempt in $(seq 1 5); do
      still_alive=0
      for pid in "${killed_pids[@]}"; do
        if is_pid_live "${proc_root}" "${pid}"; then
          still_alive=1
          break
        fi
      done
      [ "${still_alive}" -eq 0 ] && break
      sleep 0.2
    done
  fi

  return 0
}

# 3. Precisely list and unmount ONLY residual mountpoints under an isolated
#    directory, decoding /proc/mounts octal escapes and unmounting deepest first.
DECODED_MOUNT_PATH=""
decode_proc_mount_path() {
  local raw="$1"
  DECODED_MOUNT_PATH=""
  if [[ "${raw}" != *\\* ]]; then
    if [[ "${raw}" == *$'\n'* || "${raw}" == *$'\r'* ]]; then
      return 1
    fi
    DECODED_MOUNT_PATH="${raw}"
    return 0
  fi

  local out=""
  local rem="${raw}"
  while [[ "${rem}" == *\\* ]]; do
    local before="${rem%%\\*}"
    local after="${rem#*\\}"
    out+="${before}"
    if [[ "${after}" =~ ^([0-7]{3})(.*)$ ]]; then
      local oct="${BASH_REMATCH[1]}"
      case "${oct}" in
        000|012|015)
          return 1
          ;;
      esac
      local decoded_char=""
      printf -v decoded_char '%b' "\\0${oct}"
      out+="${decoded_char}"
      rem="${BASH_REMATCH[2]}"
    else
      out+="\\"
      rem="${after}"
    fi
  done
  out+="${rem}"
  if [[ "${out}" == *$'\n'* || "${out}" == *$'\r'* ]]; then
    return 1
  fi
  DECODED_MOUNT_PATH="${out}"
  return 0
}

list_mounts_under_dir() {
  local raw_dir="$1"
  local required_child_prefix="${2:-}"
  local mounts_file="${SEALOS_PROC_MOUNTS:-/proc/mounts}"

  local norm_dir=""
  if ! norm_dir="$(is_safe_clean_path "${raw_dir}")"; then
    return 1
  fi

  [ -r "${mounts_file}" ] || return 0

  local prefixes=("${norm_dir}")
  if command -v realpath >/dev/null 2>&1; then
    local resolved_dir=""
    resolved_dir="$(realpath -m -- "${norm_dir}" 2>/dev/null || true)"
    if [ -n "${resolved_dir}" ] && [ "${resolved_dir}" != "${norm_dir}" ] && is_safe_clean_path "${resolved_dir}" >/dev/null 2>&1; then
      prefixes+=("${resolved_dir}")
    fi
  fi

  local matched_lines=()
  local dev=""
  local raw_mnt=""
  local rest=""
  while IFS=$' \t' read -r dev raw_mnt rest; do
    [ -n "${raw_mnt}" ] || continue
    if ! decode_proc_mount_path "${raw_mnt}"; then
      continue
    fi
    local mnt="${DECODED_MOUNT_PATH}"
    while [ "${#mnt}" -gt 1 ] && [[ "${mnt}" == */ ]]; do
      mnt="${mnt%/}"
    done
    if is_protected_clean_path "${mnt}"; then
      continue
    fi

    local matched=0
    local pfx=""
    for pfx in "${prefixes[@]}"; do
      if [ -n "${required_child_prefix}" ]; then
        if [[ "${mnt}" == "${pfx}/${required_child_prefix}"* ]]; then
          matched=1
          break
        fi
      else
        if [ "${mnt}" = "${pfx}" ] || [[ "${mnt}" == "${pfx}/"* ]]; then
          matched=1
          break
        fi
      fi
    done

    if [ "${matched}" -eq 1 ]; then
      matched_lines+=("${#mnt}"$'\t'"${mnt}")
    fi
  done <"${mounts_file}"

  if [ "${#matched_lines[@]}" -eq 0 ]; then
    return 0
  fi

  local entry=""
  printf '%s\n' "${matched_lines[@]}" | LC_ALL=C sort -t $'\t' -k1,1nr -k2,2r | while IFS= read -r entry; do
    printf '%s\n' "${entry#*$'\t'}"
  done
}

umount_under_dir() {
  local label="$1"
  local raw_dir="$2"
  local required_child_prefix="${3:-}"

  local norm_dir=""
  if ! norm_dir="$(is_safe_clean_path "${raw_dir}")"; then
    warn "Skip unmounting under unsafe ${label}: ${raw_dir}"
    return 1
  fi

  local mounts=()
  local mnt=""
  while IFS= read -r mnt; do
    [ -n "${mnt}" ] && mounts+=("${mnt}")
  done < <(list_mounts_under_dir "${norm_dir}" "${required_child_prefix}")

  if [ "${#mounts[@]}" -eq 0 ]; then
    return 0
  fi

  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ]; then
    for mnt in "${mounts[@]}"; do
      logger "[dry-run] would unmount ${label} mountpoint: ${mnt}"
    done
    return 0
  fi

  local had_err=0
  for mnt in "${mounts[@]}"; do
    logger "Unmounting residual ${label} mountpoint: ${mnt}"
    if ! umount -- "${mnt}" 2>/dev/null; then
      warn "Standard umount failed for ${mnt}; trying lazy unmount (umount -l)."
      if ! umount -l -- "${mnt}" 2>/dev/null; then
        warn "Failed to unmount ${label} mountpoint (umount and umount -l both failed): ${mnt}"
        had_err=1
      fi
    fi
  done

  return "${had_err}"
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

cleanup_kube_ipvs0() {
  if ! command -v ip >/dev/null 2>&1; then
    return 0
  fi
  if ! ip link show dev kube-ipvs0 >/dev/null 2>&1; then
    return 0
  fi
  if [ "${SEALOS_CLEAN_DRY_RUN:-0}" = "1" ]; then
    logger "[dry-run] would remove residual kube-ipvs0 interface"
    return 0
  fi
  logger "Removing residual kube-ipvs0 interface"
  ip link del kube-ipvs0 2>/dev/null || true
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
  local had_remove_error=0
  local rc=0

  logger "Loaded node-local CRI install manifest (${manifest_path}, schema=${MF_SCHEMA_VERSION}, installed_at=${MF_INSTALLED_AT:-unknown})"

  # Detect and warn on any path drift between external env/args and node-local manifest.
  warn_if_path_drift "criData/storage" "${ext_storage}" "${MF_CRI_DATA_DIR}"
  warn_if_path_drift "SEALOS_SYS_CRI_CONFIG" "${ext_config}" "${MF_CRI_CONFIG_FILE}"
  warn_if_path_drift "SEALOS_SYS_CRI_ENDPOINT" "${ext_sock}" "${MF_CRI_SOCK}"
  warn_if_path_drift "SEALOS_SYS_CRI_BIN_DIR" "${ext_bin_dir}" "${MF_CRI_BIN_DIR}"

  # 1. Gracefully stop/remove isolated containers & pod sandboxes BEFORE stopping
  #    sealos-containerd.service, using ONLY isolated ${MF_CRI_BIN_DIR}/crictl.
  cleanup_isolated_containers_via_crictl "${MF_CRI_BIN_DIR}" "${MF_CRI_SOCK}"

  # 2. Stop/disable isolated systemd service
  local cri_service="${MF_CRI_SERVICE:-sealos-containerd.service}"
  cleanup_systemd_service "${cri_service}" "${systemd_unit_dir}" || had_unsafe=1

  # 3. Precisely terminate residual containerd-shim processes belonging ONLY to
  #    this isolated instance (KillMode=process leaves shims alive after stop).
  #    Only match -bundle against CRI_STATE_DIR when CRI_STATE_DIR is OWNED=1.
  local shim_state_dir=""
  if [ "${MF_CRI_STATE_DIR_OWNED}" = "1" ]; then
    shim_state_dir="${MF_CRI_STATE_DIR}"
  fi
  cleanup_isolated_shims "${MF_CRI_BIN_DIR}" "${MF_CRI_SOCK}" "${shim_state_dir}"
  cleanup_kube_ipvs0

  # 4. Clean CRI config dir (OWNED=1 -> rm -rf; OWNED=0 -> precise recorded files + rmdir if empty)
  local norm_cfg_dir=""
  if [ -n "${MF_CRI_CONFIG_DIR}" ]; then
    if ! norm_cfg_dir="$(is_safe_clean_path "${MF_CRI_CONFIG_DIR}")"; then
      warn "Skip removing unsafe CRI config dir from manifest: ${MF_CRI_CONFIG_DIR}"
      had_unsafe=1
    elif [ "${MF_CRI_CONFIG_DIR_OWNED}" = "1" ]; then
      rc=0
      safe_remove_dir "CRI config dir" "${norm_cfg_dir}" || rc=$?
      if [ "${rc}" -eq 1 ]; then
        had_unsafe=1
      elif [ "${rc}" -ne 0 ]; then
        had_remove_error=1
      fi
    else
      logger "CRI config dir ${norm_cfg_dir} is shared (OWNED=0); removing only recorded sealos-containerd config files"
      if [ -n "${MF_CRI_CONFIG_FILE}" ]; then
        local norm_cfg_file=""
        if norm_cfg_file="$(is_safe_clean_path "${MF_CRI_CONFIG_FILE}")" && [ "$(dirname "${norm_cfg_file}")" = "${norm_cfg_dir}" ]; then
          rc=0
          safe_remove_file_under_dir "CRI config file" "${norm_cfg_dir}" "${norm_cfg_file}" || rc=$?
          if [ "${rc}" -eq 1 ]; then
            had_unsafe=1
          elif [ "${rc}" -ne 0 ]; then
            had_remove_error=1
          fi
        else
          warn "Skip removing unsafe or out-of-dir CRI config file: ${MF_CRI_CONFIG_FILE}"
          had_unsafe=1
        fi
      fi

      local crictl_file="${MF_CRI_CRICTL_FILE:-${norm_cfg_dir}/crictl.yaml}"
      local norm_crictl_file=""
      if norm_crictl_file="$(is_safe_clean_path "${crictl_file}")" && [ "$(dirname "${norm_crictl_file}")" = "${norm_cfg_dir}" ] && [ "$(basename "${norm_crictl_file}")" = "crictl.yaml" ]; then
        rc=0
        safe_remove_file_under_dir "CRI crictl config file" "${norm_cfg_dir}" "${norm_crictl_file}" || rc=$?
        if [ "${rc}" -eq 1 ]; then
          had_unsafe=1
        elif [ "${rc}" -ne 0 ]; then
          had_remove_error=1
        fi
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
          rc=0
          safe_remove_file_under_dir "CRI registry hosts file" "${norm_cfg_dir}" "${norm_hosts_file}" || rc=$?
          if [ "${rc}" -eq 1 ]; then
            had_unsafe=1
          elif [ "${rc}" -ne 0 ]; then
            had_remove_error=1
          fi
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

  # 5. Unmount residual isolated mounts & clean CRI state dir BEFORE CRI data dir
  #    (overlayfs task rootfs mounts under state dir reference snapshotter layers under data dir).
  #    OWNED=1 -> unmount all mounts under dir + rm -rf;
  #    OWNED=0 -> unmount ONLY containerd-owned io.containerd.* subpaths + remove recorded sockets + rmdir if empty.
  local norm_state_dir=""
  if [ -n "${MF_CRI_STATE_DIR}" ]; then
    if ! norm_state_dir="$(is_safe_clean_path "${MF_CRI_STATE_DIR}")"; then
      warn "Skip removing unsafe CRI state dir from manifest: ${MF_CRI_STATE_DIR}"
      had_unsafe=1
    elif [ "${MF_CRI_STATE_DIR_OWNED}" = "1" ]; then
      if umount_under_dir "CRI state dir" "${norm_state_dir}"; then
        rc=0
        safe_remove_dir "CRI state dir" "${norm_state_dir}" || rc=$?
        if [ "${rc}" -eq 1 ]; then
          had_unsafe=1
        elif [ "${rc}" -ne 0 ]; then
          had_remove_error=1
        fi
      else
        had_remove_error=1
        warn "Skip removing CRI state dir because mountpoint(s) under it failed to unmount: ${norm_state_dir}"
      fi
    else
      logger "CRI state dir ${norm_state_dir} is shared (OWNED=0); unmounting only io.containerd.* subpaths and removing recorded socket files"
      umount_under_dir "CRI state dir (io.containerd.*)" "${norm_state_dir}" "io.containerd." || had_remove_error=1
      if [ -n "${MF_CRI_SOCK}" ]; then
        local norm_sock=""
        if norm_sock="$(is_safe_clean_path "${MF_CRI_SOCK}")" && [ "$(dirname "${norm_sock}")" = "${norm_state_dir}" ]; then
          rc=0
          safe_remove_file_under_dir "CRI socket" "${norm_state_dir}" "${norm_sock}" || rc=$?
          if [ "${rc}" -eq 1 ]; then
            had_unsafe=1
          elif [ "${rc}" -ne 0 ]; then
            had_remove_error=1
          fi
          if [ -e "${norm_sock}.ttrpc" ] || [ -L "${norm_sock}.ttrpc" ]; then
            rc=0
            safe_remove_file_under_dir "CRI ttrpc socket" "${norm_state_dir}" "${norm_sock}.ttrpc" || rc=$?
            if [ "${rc}" -eq 1 ]; then
              had_unsafe=1
            elif [ "${rc}" -ne 0 ]; then
              had_remove_error=1
            fi
          fi
        else
          warn "Skip removing unsafe or out-of-dir CRI socket: ${MF_CRI_SOCK}"
          had_unsafe=1
        fi
      fi
      if [ -n "${MF_CRI_DEBUG_SOCK}" ]; then
        local norm_debug_sock=""
        if norm_debug_sock="$(is_safe_clean_path "${MF_CRI_DEBUG_SOCK}")" && [ "$(dirname "${norm_debug_sock}")" = "${norm_state_dir}" ]; then
          rc=0
          safe_remove_file_under_dir "CRI debug socket" "${norm_state_dir}" "${norm_debug_sock}" || rc=$?
          if [ "${rc}" -eq 1 ]; then
            had_unsafe=1
          elif [ "${rc}" -ne 0 ]; then
            had_remove_error=1
          fi
        else
          warn "Skip removing unsafe or out-of-dir CRI debug socket: ${MF_CRI_DEBUG_SOCK}"
          had_unsafe=1
        fi
      fi
      safe_rmdir_if_empty "CRI state dir" "${norm_state_dir}" || true
    fi
  fi

  # 6. Unmount residual isolated mounts & clean CRI data dir
  #    (OWNED=1 -> unmount + rm -rf; OWNED=0 -> preserve existing contents, rmdir only if empty)
  local norm_data_dir=""
  if [ -n "${MF_CRI_DATA_DIR}" ]; then
    if ! norm_data_dir="$(is_safe_clean_path "${MF_CRI_DATA_DIR}")"; then
      warn "Skip removing unsafe CRI storage dir from manifest: ${MF_CRI_DATA_DIR}"
      had_unsafe=1
    elif [ "${MF_CRI_DATA_DIR_OWNED}" = "1" ]; then
      if umount_under_dir "CRI storage dir" "${norm_data_dir}"; then
        rc=0
        safe_remove_dir "CRI storage dir" "${norm_data_dir}" || rc=$?
        if [ "${rc}" -eq 1 ]; then
          had_unsafe=1
        elif [ "${rc}" -ne 0 ]; then
          had_remove_error=1
        fi
      else
        had_remove_error=1
        warn "Skip removing CRI storage dir because mountpoint(s) under it failed to unmount: ${norm_data_dir}"
      fi
    else
      warn "Preserving non-owned CRI storage dir (pre-existing contents detected at install time): ${norm_data_dir}"
      safe_rmdir_if_empty "CRI storage dir" "${norm_data_dir}" || true
    fi
  fi

  # 7. Clean CRI bin dir & optional dedicated parent dir
  local norm_bin_dir=""
  if [ -n "${MF_CRI_BIN_DIR}" ]; then
    if ! norm_bin_dir="$(is_safe_clean_path "${MF_CRI_BIN_DIR}")"; then
      warn "Skip removing unsafe CRI bin dir from manifest: ${MF_CRI_BIN_DIR}"
      had_unsafe=1
    elif [ "${MF_CRI_BIN_DIR_OWNED}" = "1" ]; then
      rc=0
      safe_remove_dir "CRI bin dir" "${norm_bin_dir}" || rc=$?
      if [ "${rc}" -eq 1 ]; then
        had_unsafe=1
      elif [ "${rc}" -ne 0 ]; then
        had_remove_error=1
      fi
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
          rc=0
          safe_remove_file_under_dir "CRI binary file" "${norm_bin_dir}" "${norm_bin_dir}/${bin_name}" || rc=$?
          if [ "${rc}" -eq 1 ]; then
            had_unsafe=1
          elif [ "${rc}" -ne 0 ]; then
            had_remove_error=1
          fi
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
      rc=0
      safe_remove_dir "CRI dedicated parent dir" "${norm_parent}" || rc=$?
      if [ "${rc}" -eq 1 ]; then
        had_unsafe=1
      elif [ "${rc}" -ne 0 ]; then
        had_remove_error=1
      fi
    else
      safe_rmdir_if_empty "CRI dedicated parent dir" "${norm_parent}" || true
    fi
  fi

  # 8. Clean optional ld.so.conf entry recorded in manifest
  if [ -n "${MF_CRI_LD_CONF}" ]; then
    cleanup_ld_conf_file "${MF_CRI_LD_CONF}" "${ld_conf_dir}" || had_unsafe=1
  fi

  # 9. Remove manifest file (and empty parent dir) ONLY when cleanup finishes
  #    with zero unsafe entries and zero mount/directory removal errors.
  if [ "${had_unsafe}" -eq 0 ] && [ "${had_remove_error}" -eq 0 ]; then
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
    if [ "${had_remove_error}" -ne 0 ]; then
      warn "Install manifest ${manifest_path} was preserved because one or more mounts or directories failed to remove cleanly; retry cleanup after releasing busy resources."
    fi
    if [ "${had_unsafe}" -ne 0 ]; then
      warn "Install manifest ${manifest_path} was preserved because one or more entries failed safety validation."
    fi
  fi

  if [ "${had_remove_error}" -ne 0 ]; then
    return 1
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
  local had_remove_error=0
  local rc=0

  warn "Node install manifest ${manifest_path} not found; falling back to legacy environment-based cleanup with protected-path guards."

  # Strictly clean ONLY isolated sealos-containerd resources; never touch host
  # containerd.service, Docker, /etc/containerd, /var/lib/containerd, /run/containerd,
  # /usr/bin/*, or /etc/crictl.yaml.
  cleanup_isolated_containers_via_crictl "${cri_bin_dir}" "${cri_sock}"
  cleanup_systemd_service "sealos-containerd.service" "${systemd_unit_dir}" || true

  local legacy_state_dir=""
  local norm_legacy_sock=""
  if norm_legacy_sock="$(normalize_clean_path "${cri_sock}" 2>/dev/null)"; then
    legacy_state_dir="$(dirname "${norm_legacy_sock}")"
  fi
  cleanup_isolated_shims "${cri_bin_dir}" "${cri_sock}" "${legacy_state_dir}"
  cleanup_kube_ipvs0

  rc=0
  safe_remove_parent_dir_of_file "CRI config dir" "${cri_config}" || rc=$?
  [ "${rc}" -eq 2 ] && had_remove_error=1

  if [ -n "${legacy_state_dir}" ] && is_safe_clean_path "${legacy_state_dir}" >/dev/null 2>&1; then
    if umount_under_dir "CRI state dir" "${legacy_state_dir}"; then
      rc=0
      safe_remove_parent_dir_of_file "CRI state dir" "${cri_sock}" || rc=$?
      [ "${rc}" -eq 2 ] && had_remove_error=1
    else
      had_remove_error=1
      warn "Skip removing CRI state dir because mountpoint(s) under it failed to unmount: ${legacy_state_dir}"
    fi
  else
    rc=0
    safe_remove_parent_dir_of_file "CRI state dir" "${cri_sock}" || rc=$?
    [ "${rc}" -eq 2 ] && had_remove_error=1
  fi

  if is_safe_clean_path "${storage}" >/dev/null 2>&1; then
    if umount_under_dir "CRI storage dir" "${storage}"; then
      rc=0
      safe_remove_dir "CRI storage dir" "${storage}" || rc=$?
      [ "${rc}" -eq 2 ] && had_remove_error=1
    else
      had_remove_error=1
      warn "Skip removing CRI storage dir because mountpoint(s) under it failed to unmount: ${storage}"
    fi
  else
    rc=0
    safe_remove_dir "CRI storage dir" "${storage}" || rc=$?
    [ "${rc}" -eq 2 ] && had_remove_error=1
  fi

  rc=0
  clean_cri_bin_dir "${cri_bin_dir}" || rc=$?
  [ "${rc}" -eq 2 ] && had_remove_error=1

  cleanup_ld_conf_file "${ld_conf_dir}/sealos-containerd.conf" "${ld_conf_dir}" || true

  if [ "${had_remove_error}" -ne 0 ]; then
    return 1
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

  local clean_rc=0
  if [ "${mf_rc}" -eq 0 ]; then
    clean_from_manifest "${manifest_path}" "${storage}" "${cri_config}" "${cri_sock}" "${cri_bin_dir}" "${systemd_unit_dir}" "${ld_conf_dir}" || clean_rc=$?
  elif [ "${mf_rc}" -eq 2 ]; then
    clean_legacy_fallback "${manifest_path}" "${storage}" "${cri_config}" "${cri_sock}" "${cri_bin_dir}" "${systemd_unit_dir}" "${ld_conf_dir}" || clean_rc=$?
  else
    warn "Refusing destructive directory cleanup because install manifest ${manifest_path} is corrupted or unsupported."
    return 1
  fi

  if [ "${clean_rc}" -ne 0 ]; then
    warn "clean sealos-containerd completed with errors (exit=${clean_rc}); inspect warnings above and retry."
    return "${clean_rc}"
  fi

  logger "clean sealos-containerd success"
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
  main "$@"
fi
