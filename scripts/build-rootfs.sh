#!/usr/bin/env bash
# Copyright 2026 sealos-k8s contributors.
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

# Assemble Kubernetes + containerd 2.x + registry offline rootfs directly from
# official upstream releases (no labring-actions/cache dependency) and build
# the target-architecture cluster image via `sealos build`.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

MINOR=""
ARCH=""
CLI_DIR=""
HOST_SEALOS=""
REGISTRY_OVERRIDE=""
LVSCARE_IMAGE_OVERRIDE=""
WORK_DIR=""
PUSH="false"
DRY_RUN="false"

usage() {
  cat <<'EOF'
Usage: build-rootfs.sh --minor <v1.34|v1.35|v1.36> --arch <amd64|arm64> [options]

Options:
  --minor <v1.34|v1.35|v1.36>   Kubernetes minor version defined in versions.yaml (required)
  --arch <amd64|arm64>          Target cluster image architecture (required)
  --cli-dir <dir>               Directory containing target-arch sealctl & image-cri-shim
                                (default: <repo>/_output/bin/linux_<arch>)
  --host-sealos <path>          Path to host-arch sealos binary for `sealos build`
                                (default: <repo>/_output/bin/linux_<host_arch>/sealos or PATH)
  --registry <prefix>           Override registry prefix (default: versions.yaml registry.primary)
  --lvscare-image <ref>         Override lvscare image reference
  --work-dir <dir>              Working directory for downloads & staging (default: mktemp)
  --push                        Push built arch-specific tags after build
  --dry-run                     Resolve versions and print download/build plan without downloading/building
  -h, --help                    Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --minor)
      MINOR="${2:?missing value for --minor}"
      shift 2
      ;;
    --arch)
      ARCH="${2:?missing value for --arch}"
      shift 2
      ;;
    --cli-dir)
      CLI_DIR="${2:?missing value for --cli-dir}"
      shift 2
      ;;
    --host-sealos)
      HOST_SEALOS="${2:?missing value for --host-sealos}"
      shift 2
      ;;
    --registry)
      REGISTRY_OVERRIDE="${2:?missing value for --registry}"
      shift 2
      ;;
    --lvscare-image)
      LVSCARE_IMAGE_OVERRIDE="${2:?missing value for --lvscare-image}"
      shift 2
      ;;
    --work-dir)
      WORK_DIR="${2:?missing value for --work-dir}"
      shift 2
      ;;
    --push)
      PUSH="true"
      shift
      ;;
    --dry-run)
      DRY_RUN="true"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "ERROR: unknown argument: $1" >&2
      usage >&2
      exit 1
      ;;
  esac
done

if [[ -z "${MINOR}" || -z "${ARCH}" ]]; then
  echo "ERROR: --minor and --arch are required" >&2
  usage >&2
  exit 1
fi

case "${ARCH}" in
  amd64|arm64) ;;
  *)
    echo "ERROR: unsupported --arch '${ARCH}' (expected amd64 or arm64)" >&2
    exit 1
    ;;
esac

# Load locked versions from versions.yaml
eval "$("${SCRIPT_DIR}/resolve-versions.sh" --minor "${MINOR}" --arch "${ARCH}" --format env)"

REGISTRY_PREFIX="${REGISTRY_OVERRIDE:-${REGISTRY_PRIMARY}}"
LVSCARE_REF="${LVSCARE_IMAGE_OVERRIDE:-${LVSCARE_IMAGE}}"

render_url() {
  local tpl="$1"
  local ver="$2"
  local arch="$3"
  local bin="${4:-}"
  local ver_no_v="${ver#v}"
  tpl="${tpl//\{version\}/${ver}}"
  tpl="${tpl//\{version_no_v\}/${ver_no_v}}"
  tpl="${tpl//\{arch\}/${arch}}"
  tpl="${tpl//\{binary\}/${bin}}"
  printf '%s\n' "${tpl}"
}

to_abs_path() {
  local p="$1"
  if realpath -m / >/dev/null 2>&1; then
    realpath -m -- "${p}"
  elif [[ "${p}" == /* ]]; then
    printf '%s\n' "${p}"
  else
    printf '%s/%s\n' "$(pwd)" "${p}"
  fi
}

detect_host_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *)
      echo "ERROR: unsupported host arch: $(uname -m)" >&2
      exit 1
      ;;
  esac
}

HOST_ARCH="$(detect_host_arch)"
CLI_DIR="$(to_abs_path "${CLI_DIR:-${REPO_ROOT}/_output/bin/linux_${ARCH}}")"

if [[ -n "${WORK_DIR}" ]]; then
  WORK_DIR="$(to_abs_path "${WORK_DIR}")"
fi

if [[ -n "${HOST_SEALOS}" ]]; then
  if [[ "${HOST_SEALOS}" == */* ]]; then
    HOST_SEALOS="$(to_abs_path "${HOST_SEALOS}")"
  elif resolved_sealos="$(type -P "${HOST_SEALOS}" 2>/dev/null)"; then
    HOST_SEALOS="$(to_abs_path "${resolved_sealos}")"
  fi
fi

KUBEADM_URL="$(render_url "${K8S_URL_TEMPLATE}" "${K8S_VERSION}" "${ARCH}" "kubeadm")"
KUBELET_URL="$(render_url "${K8S_URL_TEMPLATE}" "${K8S_VERSION}" "${ARCH}" "kubelet")"
KUBECTL_URL="$(render_url "${K8S_URL_TEMPLATE}" "${K8S_VERSION}" "${ARCH}" "kubectl")"
HOST_KUBEADM_URL="$(render_url "${K8S_URL_TEMPLATE}" "${K8S_VERSION}" "${HOST_ARCH}" "kubeadm")"
CONTAINERD_URL="$(render_url "${CONTAINERD_URL_TEMPLATE}" "${CONTAINERD_VERSION}" "${ARCH}")"
RUNC_URL="$(render_url "${RUNC_URL_TEMPLATE}" "${RUNC_VERSION}" "${ARCH}")"
CRICTL_URL="$(render_url "${CRICTL_URL_TEMPLATE}" "${CRICTL_VERSION}" "${ARCH}")"
REGISTRY_URL="$(render_url "${REGISTRY_URL_TEMPLATE}" "${REGISTRY_VERSION}" "${ARCH}")"

IMAGE_TAG_ARCH="${REGISTRY_PREFIX}/kubernetes:${K8S_IMAGE_TAG}-${ARCH}"

echo "==> Build plan for Kubernetes ${K8S_VERSION} (minor=${K8S_MINOR}, arch=${ARCH})"
echo "    Registry prefix : ${REGISTRY_PREFIX}"
echo "    CLI version     : ${CLI_VERSION}"
echo "    CLI dir         : ${CLI_DIR}"
if [[ -n "${HOST_SEALOS}" ]]; then
  echo "    Host sealos     : ${HOST_SEALOS}"
fi
if [[ -n "${WORK_DIR}" ]]; then
  echo "    Work dir        : ${WORK_DIR}"
fi
echo "    lvscare image   : ${LVSCARE_REF}"
echo "    Output tag      : ${IMAGE_TAG_ARCH}"
echo "    kubeadm URL     : ${KUBEADM_URL}"
echo "    kubelet URL     : ${KUBELET_URL}"
echo "    kubectl URL     : ${KUBECTL_URL}"
echo "    containerd URL  : ${CONTAINERD_URL}"
echo "    runc URL        : ${RUNC_URL}"
echo "    crictl URL      : ${CRICTL_URL}"
echo "    registry URL    : ${REGISTRY_URL}"

if [[ "${DRY_RUN}" == "true" ]]; then
  echo "==> Dry-run mode enabled; exiting before download and build."
  exit 0
fi

if [[ -z "${HOST_SEALOS}" ]]; then
  if [[ -f "${REPO_ROOT}/_output/bin/linux_${HOST_ARCH}/sealos" && -x "${REPO_ROOT}/_output/bin/linux_${HOST_ARCH}/sealos" ]]; then
    HOST_SEALOS="$(to_abs_path "${REPO_ROOT}/_output/bin/linux_${HOST_ARCH}/sealos")"
  elif resolved_sealos="$(type -P sealos 2>/dev/null)"; then
    HOST_SEALOS="$(to_abs_path "${resolved_sealos}")"
  else
    echo "ERROR: host sealos binary not found; build cli first or pass --host-sealos" >&2
    exit 1
  fi
elif [[ "${HOST_SEALOS}" != */* ]]; then
  echo "ERROR: host sealos command not found in PATH: ${HOST_SEALOS}" >&2
  exit 1
fi

if [[ ! -f "${HOST_SEALOS}" || ! -x "${HOST_SEALOS}" ]]; then
  echo "ERROR: host sealos binary not found or not executable: ${HOST_SEALOS}" >&2
  echo "       Run scripts/build-cli.sh --arch ${HOST_ARCH} first or pass a valid --host-sealos." >&2
  exit 1
fi

for req_bin in sealctl image-cri-shim; do
  if [[ ! -f "${CLI_DIR}/${req_bin}" ]]; then
    echo "ERROR: required CLI binary not found: ${CLI_DIR}/${req_bin}" >&2
    echo "       Run scripts/build-cli.sh --arch ${ARCH} first or pass --cli-dir." >&2
    exit 1
  fi
done

CLEANUP_WORK_DIR="false"
if [[ -z "${WORK_DIR}" ]]; then
  WORK_DIR="$(to_abs_path "$(mktemp -d -t sealos-k8s-rootfs.XXXXXX)")"
  CLEANUP_WORK_DIR="true"
fi
trap 'if [[ "${CLEANUP_WORK_DIR}" == "true" && -n "${WORK_DIR}" ]]; then rm -rf "${WORK_DIR}"; fi' EXIT

DL_DIR="${WORK_DIR}/downloads"
STAGE_DIR="${WORK_DIR}/rootfs"
mkdir -p "${DL_DIR}" "${STAGE_DIR}"/{bin,cri,opt,images/shim}

download_file() {
  local url="$1"
  local dest="$2"
  echo "==> Downloading ${url}"
  curl -fsSL --retry 3 --retry-delay 3 -o "${dest}" "${url}"
}

# 1. Copy rootfs templates (containerd 2.x + registry + k8s), excluding repo docs
cp -a "${REPO_ROOT}/rootfs/containerd/." "${STAGE_DIR}/"
cp -a "${REPO_ROOT}/rootfs/registry/." "${STAGE_DIR}/"
cp -a "${REPO_ROOT}/rootfs/k8s/." "${STAGE_DIR}/"
rm -f "${STAGE_DIR}/README.md"

# 2. Merge CLI binaries for target arch
install -m 0755 "${CLI_DIR}/image-cri-shim" "${STAGE_DIR}/cri/image-cri-shim"
install -m 0755 "${CLI_DIR}/sealctl" "${STAGE_DIR}/opt/sealctl"

# 3. Download Kubernetes binaries for target arch
download_file "${KUBEADM_URL}" "${STAGE_DIR}/bin/kubeadm"
download_file "${KUBELET_URL}" "${STAGE_DIR}/bin/kubelet"
download_file "${KUBECTL_URL}" "${STAGE_DIR}/bin/kubectl"
chmod 0755 "${STAGE_DIR}/bin/kubeadm" "${STAGE_DIR}/bin/kubelet" "${STAGE_DIR}/bin/kubectl"

# 4. Download containerd 2.x static archive, runc, crictl, and registry
download_file "${CONTAINERD_URL}" "${STAGE_DIR}/cri/containerd-static.tar.gz"
download_file "${RUNC_URL}" "${STAGE_DIR}/cri/runc"
chmod 0755 "${STAGE_DIR}/cri/runc"

download_file "${CRICTL_URL}" "${DL_DIR}/crictl.tar.gz"
tar -xzf "${DL_DIR}/crictl.tar.gz" -C "${STAGE_DIR}/bin/" crictl
chmod 0755 "${STAGE_DIR}/bin/crictl"

download_file "${REGISTRY_URL}" "${DL_DIR}/registry.tar.gz"
tar -xzf "${DL_DIR}/registry.tar.gz" -C "${STAGE_DIR}/cri/" registry
chmod 0755 "${STAGE_DIR}/cri/registry"

# 5. Resolve control-plane image list & exact pause image using host-arch kubeadm
if [[ "${ARCH}" == "${HOST_ARCH}" ]]; then
  HOST_KUBEADM="${STAGE_DIR}/bin/kubeadm"
else
  HOST_KUBEADM="${DL_DIR}/kubeadm-${HOST_ARCH}"
  download_file "${HOST_KUBEADM_URL}" "${HOST_KUBEADM}"
  chmod 0755 "${HOST_KUBEADM}"
fi

echo "==> Generating images/shim/DefaultImageList via kubeadm config images list (${K8S_VERSION})"
"${HOST_KUBEADM}" config images list --kubernetes-version="${K8S_VERSION}" >"${STAGE_DIR}/images/shim/DefaultImageList"
echo "${LVSCARE_REF}" >"${STAGE_DIR}/images/shim/LvscareImageList"

PAUSE_FULL="$(grep -E '/pause:' "${STAGE_DIR}/images/shim/DefaultImageList" | head -n 1 || true)"
if [[ -z "${PAUSE_FULL}" ]]; then
  echo "ERROR: failed to detect pause image from kubeadm config images list" >&2
  cat "${STAGE_DIR}/images/shim/DefaultImageList" >&2
  exit 1
fi
SANDBOX_IMAGE="${PAUSE_FULL#*/}"
echo "==> Detected sandboxImage=${SANDBOX_IMAGE}"
echo "==> DefaultImageList:"
cat "${STAGE_DIR}/images/shim/DefaultImageList"

# Ensure all scripts in staging are executable
chmod +x "${STAGE_DIR}/scripts/"*.sh

# 6. Build cluster image via `sealos build`
echo "==> Running ${HOST_SEALOS} build for linux/${ARCH}"
pushd "${STAGE_DIR}" >/dev/null
"${HOST_SEALOS}" build \
  --label="sealos.io.type=rootfs" \
  --label="sealos.io.version=v1beta1" \
  --label="version=${K8S_VERSION}" \
  --label="image=${LVSCARE_REF}" \
  --label="org.opencontainers.image.source=https://github.com/pokitpeng/sealos-k8s" \
  --env="defaultVIP=10.103.97.2" \
  --env="sandboxImage=${SANDBOX_IMAGE}" \
  --env="SEALOS_SYS_KUBE_VERSION=${K8S_VERSION}" \
  --platform="linux/${ARCH}" \
  -t "${IMAGE_TAG_ARCH}" \
  .
popd >/dev/null

if [[ "${PUSH}" == "true" ]]; then
  echo "==> Pushing ${IMAGE_TAG_ARCH}"
  "${HOST_SEALOS}" push "${IMAGE_TAG_ARCH}"
fi

echo "==> Successfully built ${IMAGE_TAG_ARCH}"
