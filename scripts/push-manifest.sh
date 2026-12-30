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

# Create and push multi-arch OCI manifests for Kubernetes cluster images:
#   <registry>/kubernetes:<k8s_version>
#   <registry>/kubernetes:<k8s_version>-<cli_version>

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

MINOR=""
REGISTRY_OVERRIDE=""
ARCHS=""
TOOL="auto"
DRY_RUN="false"

usage() {
  cat <<'EOF'
Usage: push-manifest.sh --minor <v1.34|v1.35|v1.36> [options]

Options:
  --minor <v1.34|v1.35|v1.36>   Kubernetes minor version defined in versions.yaml (required)
  --registry <prefix>           Override registry prefix (default: versions.yaml registry.primary)
  --archs "<arch1 arch2>"       Space-separated architectures (default: from versions.yaml)
  --tool <auto|buildah|docker>  Manifest tool to use (default: auto)
  --dry-run                     Print manifest plan without pushing
  -h, --help                    Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --minor)
      MINOR="${2:?missing value for --minor}"
      shift 2
      ;;
    --registry)
      REGISTRY_OVERRIDE="${2:?missing value for --registry}"
      shift 2
      ;;
    --archs)
      ARCHS="${2:?missing value for --archs}"
      shift 2
      ;;
    --tool)
      TOOL="${2:?missing value for --tool}"
      shift 2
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

if [[ -z "${MINOR}" ]]; then
  echo "ERROR: --minor is required" >&2
  usage >&2
  exit 1
fi

eval "$("${SCRIPT_DIR}/resolve-versions.sh" --minor "${MINOR}" --format env)"

REGISTRY_PREFIX="${REGISTRY_OVERRIDE:-${REGISTRY_PRIMARY}}"
TARGET_ARCHS="${ARCHS:-${ARCHITECTURES}}"

TARGET_TAGS=(
  "${REGISTRY_PREFIX}/kubernetes:${K8S_IMAGE_TAG}"
  "${REGISTRY_PREFIX}/kubernetes:${K8S_IMAGE_TAG}-${CLI_VERSION}"
)

SOURCE_IMAGES=()
for arch in ${TARGET_ARCHS}; do
  SOURCE_IMAGES+=("${REGISTRY_PREFIX}/kubernetes:${K8S_IMAGE_TAG}-${arch}")
done

if [[ "${TOOL}" == "auto" ]]; then
  if command -v buildah >/dev/null 2>&1; then
    TOOL="buildah"
  elif command -v docker >/dev/null 2>&1; then
    TOOL="docker"
  elif [[ "${DRY_RUN}" == "true" ]]; then
    TOOL="auto"
  else
    echo "ERROR: neither buildah nor docker found in PATH" >&2
    exit 1
  fi
fi

echo "==> Manifest push plan (tool=${TOOL})"
echo "    Sources:"
for src in "${SOURCE_IMAGES[@]}"; do
  echo "      - ${src}"
done
echo "    Targets:"
for dst in "${TARGET_TAGS[@]}"; do
  echo "      - ${dst}"
done

if [[ "${DRY_RUN}" == "true" ]]; then
  echo "==> Dry-run mode enabled; exiting without pushing manifests."
  exit 0
fi

case "${TOOL}" in
  buildah)
    for dst in "${TARGET_TAGS[@]}"; do
      echo "==> Creating and pushing manifest ${dst} with buildah"
      buildah manifest rm "${dst}" >/dev/null 2>&1 || true
      buildah manifest create "${dst}"
      for src in "${SOURCE_IMAGES[@]}"; do
        buildah manifest add "${dst}" "docker://${src}"
      done
      buildah manifest push --all "${dst}" "docker://${dst}"
    done
    ;;
  docker)
    for dst in "${TARGET_TAGS[@]}"; do
      echo "==> Creating and pushing manifest ${dst} with docker buildx imagetools"
      docker buildx imagetools create -t "${dst}" "${SOURCE_IMAGES[@]}"
    done
    ;;
  *)
    echo "ERROR: unsupported --tool '${TOOL}' (expected auto|buildah|docker)" >&2
    exit 1
    ;;
esac

echo "==> Multi-arch manifests pushed successfully."
