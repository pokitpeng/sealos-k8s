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

# Build sealos, sealctl, image-cri-shim, and lvscare binaries from cli/ into _output/.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

OS="${OS:-linux}"
ARCH="${ARCH:-}"
BINS="${BINS:-sealos sealctl image-cri-shim lvscare}"
OUTPUT_DIR="${OUTPUT_DIR:-${REPO_ROOT}/_output}"
CLI_DIR="${CLI_DIR:-${REPO_ROOT}/cli}"
VERSION="${VERSION:-}"
CC_OVERRIDE="${CC:-}"

usage() {
  cat <<'EOF'
Usage: build-cli.sh [options]

Options:
  --arch <amd64|arm64>       Target architecture (default: host go GOARCH)
  --bins "<bin1 bin2 ...>"   Space-separated binaries to build (default: "sealos sealctl image-cri-shim lvscare")
  --output <dir>             Output root directory (default: <repo>/_output)
  --version <ver>            Version string embedded via ldflags (default: from versions.yaml)
  -h, --help                 Show this help message

Environment variables:
  ARCH, BINS, OUTPUT_DIR, VERSION, CC
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --arch)
      ARCH="${2:?missing value for --arch}"
      shift 2
      ;;
    --bins)
      BINS="${2:?missing value for --bins}"
      shift 2
      ;;
    --output)
      OUTPUT_DIR="${2:?missing value for --output}"
      shift 2
      ;;
    --version)
      VERSION="${2:?missing value for --version}"
      shift 2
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

if ! command -v go >/dev/null 2>&1; then
  echo "ERROR: go toolchain not found in PATH" >&2
  exit 1
fi

HOST_OS="$(go env GOOS)"
HOST_ARCH="$(go env GOARCH)"
if [[ -z "${ARCH}" ]]; then
  ARCH="${HOST_ARCH}"
fi

case "${ARCH}" in
  amd64|arm64) ;;
  *)
    echo "ERROR: unsupported ARCH '${ARCH}' (expected amd64 or arm64)" >&2
    exit 1
    ;;
esac

if [[ -z "${VERSION}" ]]; then
  VERSION="$("${SCRIPT_DIR}/resolve-versions.sh" --format json | python3 -c 'import json,sys; print(json.load(sys.stdin)["cli_version"])')"
fi

GIT_COMMIT="$(git -C "${REPO_ROOT}" rev-parse --short=8 HEAD 2>/dev/null || echo "unknown")"
BUILD_DATE="$(date -u +'%Y-%m-%dT%H:%M:%SZ')"
VERSION_PKG="github.com/labring/sealos/pkg/version"

GO_LDFLAGS_BASE="-X ${VERSION_PKG}.gitVersion=${VERSION} -X ${VERSION_PKG}.gitCommit=${GIT_COMMIT} -X ${VERSION_PKG}.buildDate=${BUILD_DATE} -s -w"
GO_LDFLAGS_CGO="${GO_LDFLAGS_BASE} -extldflags '-static --static'"
GO_TAGS="containers_image_openpgp netgo exclude_graphdriver_devicemapper static osusergo exclude_graphdriver_btrfs"

OUT_BIN_DIR="${OUTPUT_DIR}/bin/${OS}_${ARCH}"
mkdir -p "${OUT_BIN_DIR}"

resolve_c_compiler() {
  local target_arch="$1"
  if [[ -n "${CC_OVERRIDE}" ]]; then
    echo "${CC_OVERRIDE}"
    return 0
  fi
  if [[ "${OS}" == "${HOST_OS}" && "${target_arch}" == "${HOST_ARCH}" ]]; then
    for cand in "$(go env CC)" gcc cc clang; do
      if [[ -n "${cand}" ]] && command -v "${cand%% *}" >/dev/null 2>&1; then
        echo "${cand}"
        return 0
      fi
    done
  else
    local gnu_arch
    case "${target_arch}" in
      amd64) gnu_arch="x86_64" ;;
      arm64) gnu_arch="aarch64" ;;
      *) gnu_arch="${target_arch}" ;;
    esac
    for cand in "${gnu_arch}-linux-gnu-gcc" "${gnu_arch}-pc-linux-gnu-gcc"; do
      if command -v "${cand}" >/dev/null 2>&1; then
        echo "${cand}"
        return 0
      fi
    done
  fi
  return 1
}

pushd "${CLI_DIR}" >/dev/null
for bin in ${BINS}; do
  pkg="./cmd/${bin}"
  if [[ ! -d "${pkg}" ]]; then
    echo "ERROR: command package not found: ${CLI_DIR}/${pkg}" >&2
    exit 1
  fi
  out_path="${OUT_BIN_DIR}/${bin}"
  echo "==> Building ${bin} (${VERSION}) for ${OS}/${ARCH} -> ${out_path}"

  if [[ "${bin}" == "sealos" || "${bin}" == "sealctl" ]]; then
    target_cc="$(resolve_c_compiler "${ARCH}")" || {
      echo "ERROR: no C compiler found for ${OS}/${ARCH}. Install gcc / cross-compiler or set CC." >&2
      exit 1
    }
    CGO_ENABLED=1 CC="${target_cc}" GOOS="${OS}" GOARCH="${ARCH}" \
      go build -tags "${GO_TAGS}" -trimpath -ldflags "${GO_LDFLAGS_CGO}" \
      -o "${out_path}" "${pkg}"
  else
    CGO_ENABLED=0 GOOS="${OS}" GOARCH="${ARCH}" \
      go build -tags "${GO_TAGS}" -trimpath -ldflags "${GO_LDFLAGS_BASE}" \
      -o "${out_path}" "${pkg}"
  fi
  chmod 0755 "${out_path}"
done
popd >/dev/null

echo "==> Built CLI binaries in ${OUT_BIN_DIR}:"
ls -lh "${OUT_BIN_DIR}"
