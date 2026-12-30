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

# Resolve locked component versions and build matrices from versions.yaml.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

MINOR="all"
ARCH="all"
FORMAT="json"
VERSIONS_FILE="${REPO_ROOT}/versions.yaml"

usage() {
  cat <<'EOF'
Usage: resolve-versions.sh [options]

Options:
  --minor <v1.34|v1.35|v1.36|all>   Kubernetes minor version to resolve (default: all)
  --arch <amd64|arm64|all>          Target architecture filter (default: all)
  --format <json|matrix|env>        Output format (default: json)
  --versions-file <path>            Path to versions.yaml (default: <repo>/versions.yaml)
  -h, --help                        Show this help message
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
    --format)
      FORMAT="${2:?missing value for --format}"
      shift 2
      ;;
    --versions-file)
      VERSIONS_FILE="${2:?missing value for --versions-file}"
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

if ! command -v python3 >/dev/null 2>&1; then
  echo "ERROR: python3 is required to parse ${VERSIONS_FILE}" >&2
  exit 1
fi

if [[ ! -f "${VERSIONS_FILE}" ]]; then
  echo "ERROR: versions file not found: ${VERSIONS_FILE}" >&2
  exit 1
fi

python3 - "${VERSIONS_FILE}" "${MINOR}" "${ARCH}" "${FORMAT}" <<'PY'
import json
import shlex
import sys

try:
    import yaml
except ImportError as exc:
    print(f"ERROR: PyYAML (python3-yaml) is required: {exc}", file=sys.stderr)
    sys.exit(1)

versions_file, req_minor, req_arch, out_format = sys.argv[1:5]

with open(versions_file, "r", encoding="utf-8") as f:
    data = yaml.safe_load(f)

registry_primary = data["registry"]["primary"]
sealos_cli = data["sealos_cli"]
cli_baseline_version = sealos_cli["baseline_version"]
cli_version = str(sealos_cli.get("release_version") or "").strip() or cli_baseline_version
lvscare_repo = sealos_cli.get("lvscare_image_repo", "lvscare")
all_archs = list(data.get("architectures", ["amd64", "arm64"]))

if req_arch == "all":
    selected_archs = all_archs
else:
    if req_arch not in all_archs:
        print(f"ERROR: unsupported arch '{req_arch}', supported: {all_archs}", file=sys.stderr)
        sys.exit(1)
    selected_archs = [req_arch]

runtime = data["runtime"]
containerd_ver = runtime["containerd"]["version"]
containerd_url_tpl = runtime["containerd"]["asset_url_template"]
runc_ver = runtime["runc"]["version"]
runc_url_tpl = runtime["runc"]["asset_url_template"]
crictl_default_ver = runtime["crictl"]["default_version"]
crictl_url_tpl = runtime["crictl"]["asset_url_template"]
registry_ver = runtime["registry"]["version"]
registry_url_tpl = runtime["registry"]["asset_url_template"]
k8s_url_tpl = data["kubernetes"]["download_url_template"]

releases = data["kubernetes"]["releases"]
if req_minor == "all":
    selected_releases = releases
else:
    selected_releases = [r for r in releases if r["minor"] == req_minor]
    if not selected_releases:
        supported = [r["minor"] for r in releases]
        print(f"ERROR: unsupported minor '{req_minor}', supported: {supported}", file=sys.stderr)
        sys.exit(1)

normalized_releases = []
for rel in selected_releases:
    crictl_ver = rel.get("crictl_version") or crictl_default_ver
    normalized_releases.append({
        "minor": rel["minor"],
        "k8s_version": rel["version"],
        "image_tag": rel.get("image_tag", rel["version"]),
        "status": rel.get("status", ""),
        "runtime_profile": rel.get("runtime_profile", "containerd-2x"),
        "cgroup_version": rel.get("cgroup_version", "v2"),
        "crictl_version": crictl_ver,
    })

if out_format == "json":
    payload = {
        "schema_version": data.get("schema_version", 1),
        "updated_at": data.get("updated_at", ""),
        "registry_primary": registry_primary,
        "cli_version": cli_version,
        "cli_baseline_version": cli_baseline_version,
        "lvscare_image": f"{registry_primary}/{lvscare_repo}:{cli_version}",
        "architectures": selected_archs,
        "runtime": {
            "containerd_version": containerd_ver,
            "containerd_url_template": containerd_url_tpl,
            "runc_version": runc_ver,
            "runc_url_template": runc_url_tpl,
            "crictl_url_template": crictl_url_tpl,
            "registry_version": registry_ver,
            "registry_url_template": registry_url_tpl,
        },
        "k8s_url_template": k8s_url_tpl,
        "releases": normalized_releases,
    }
    print(json.dumps(payload, indent=2))
elif out_format == "matrix":
    include = []
    for rel in normalized_releases:
        for arch in selected_archs:
            include.append({
                "minor": rel["minor"],
                "k8s_version": rel["k8s_version"],
                "image_tag": rel["image_tag"],
                "crictl_version": rel["crictl_version"],
                "arch": arch,
                "containerd_version": containerd_ver,
                "runc_version": runc_ver,
                "registry_version": registry_ver,
                "cli_version": cli_version,
                "registry_primary": registry_primary,
            })
    print(json.dumps({"include": include}, separators=(",", ":")))
elif out_format == "env":
    if len(normalized_releases) != 1:
        print("ERROR: --format env requires a single --minor (e.g. --minor v1.36)", file=sys.stderr)
        sys.exit(1)
    rel = normalized_releases[0]
    env_vars = {
        "REGISTRY_PRIMARY": registry_primary,
        "CLI_VERSION": cli_version,
        "CLI_BASELINE_VERSION": cli_baseline_version,
        "LVSCARE_IMAGE": f"{registry_primary}/{lvscare_repo}:{cli_version}",
        "K8S_MINOR": rel["minor"],
        "K8S_VERSION": rel["k8s_version"],
        "K8S_IMAGE_TAG": rel["image_tag"],
        "K8S_URL_TEMPLATE": k8s_url_tpl,
        "CONTAINERD_VERSION": containerd_ver,
        "CONTAINERD_URL_TEMPLATE": containerd_url_tpl,
        "RUNC_VERSION": runc_ver,
        "RUNC_URL_TEMPLATE": runc_url_tpl,
        "CRICTL_VERSION": rel["crictl_version"],
        "CRICTL_URL_TEMPLATE": crictl_url_tpl,
        "REGISTRY_VERSION": registry_ver,
        "REGISTRY_URL_TEMPLATE": registry_url_tpl,
        "ARCHITECTURES": " ".join(selected_archs),
    }
    for k, v in env_vars.items():
        print(f"{k}={shlex.quote(str(v))}")
else:
    print(f"ERROR: unsupported format '{out_format}', expected json|matrix|env", file=sys.stderr)
    sys.exit(1)
PY
