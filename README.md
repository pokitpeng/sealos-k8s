# sealos-k8s

> **重要声明（与官方 Sealos 仓库的关系）**
>
> 本项目（`sealos-k8s`）是一个**独立社区维护的衍生整合仓库（Monorepo）**，与官方组织 [`labring`](https://github.com/labring) / [`labring/sealos`](https://github.com/labring/sealos) 及 [`labring-actions`](https://github.com/labring-actions) **无任何隶属、官方背书或合作关系**。完整上游对照表与双许可证合规条款详见 [`docs/upstream-and-license.md`](./docs/upstream-and-license.md)。

## 核心特性

- **现代 Kubernetes 与非侵入式隔离运行时栈**：聚焦 Kubernetes `v1.34` ~ `v1.36`，默认采用**五独立隔离**的 `sealos-containerd` 2.x（`version = 3`）+ `cgroup v2`，与宿主机存量 Docker / 系统 `containerd.service` 零冲突共存，支持精准冲突预检、防火墙仅预检提醒与无损 `sealos reset`。
- **独立 SemVer CLI**：基于 `labring/sealos@v5.2.0` 生命周期源码（`cli/`）独立发布标准 SemVer（当前 **`v0.1.0-rc.5`**），包内 4 个二进制保留 `sealos` / `sealctl` / `image-cri-shim` / `lvscare` 原名以兼容现有脚本。
- **单集群 `amd64 + arm64` 混部与多架构 `AppImage`**：原生支持跨架构交付、异构节点扩缩容，以及多架构集群镜像与 `AppImage` 自动按 digest 拉取并在 `sealos.hub:5000` 合并为标准 Manifest List。
- **内置 kubelet NUMA TopologyManager 基线**：默认开启 `best-effort` + `container` + `prefer-closest-numa-nodes: "true"`，优化多卡 GPU/RDMA 节点拓扑亲和性，单 NUMA 零副作用且自动兼容 `< v1.28.0`。
- **零 `labring-actions/cache` 依赖**：由 [`versions.yaml`](./versions.yaml) 作为单一事实来源，直接从 `dl.k8s.io` 与 GitHub Releases 拉取官方静态资产完成多架构构建。

---

## 版本与镜像速查

主镜像仓库：`ghcr.io/pokitpeng/sealos-k8s` ｜ 当前 CLI 版本：**`v0.1.0-rc.5`**（上游基线 `v5.2.0`，完整清单见 [`versions.yaml`](./versions.yaml)）

| Kubernetes 版本 | 集群镜像（多架构） | 运行时与内置组件 | 支持架构 |
| --- | --- | --- | --- |
| `v1.34.13` | `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13` | `containerd v2.4.4` + `runc v1.6.1` + `registry v2.8.3`（`cgroup v2`） | `linux/amd64`, `linux/arm64` |
| `v1.35.12` | `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12` | `containerd v2.4.4` + `runc v1.6.1` + `registry v2.8.3`（`cgroup v2`） | `linux/amd64`, `linux/arm64` |
| `v1.36.8` | `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8` | `containerd v2.4.4` + `runc v1.6.1` + `registry v2.8.3`（`cgroup v2`） | `linux/amd64`, `linux/arm64` |

> 生产集群建议锁定带 CLI 版本后缀的不可变 tag（如 `kubernetes:v1.36.8-v5.2.0` 或 `kubernetes:v1.36.8-v0.1.0-rc.5`）；`lvscare` 镜像位于 `ghcr.io/pokitpeng/sealos-k8s/lvscare:v0.1.0-rc.5`。

---

## 快速开始（Quick Start）

### 1. 下载并安装 CLI

无需登录 GitHub，直接从 [GitHub Releases](https://github.com/pokitpeng/sealos-k8s/releases) 下载对应架构压缩包并校验 SHA256：

```bash
CLI_VER="v0.1.0-rc.5"
ARCH="amd64"  # 或 arm64

curl -fsSLO "https://github.com/pokitpeng/sealos-k8s/releases/download/${CLI_VER}/sealos-k8s_${CLI_VER}_linux_${ARCH}.tar.gz"
curl -fsSLO "https://github.com/pokitpeng/sealos-k8s/releases/download/${CLI_VER}/sealos-k8s_${CLI_VER}_checksums.txt"
sha256sum --ignore-missing -c "sealos-k8s_${CLI_VER}_checksums.txt"

sudo tar -xzf "sealos-k8s_${CLI_VER}_linux_${ARCH}.tar.gz" -C /usr/local/bin sealos
sealos version
```

> 去掉 `tar` 末尾的 `sealos` 可一并解压安装 `sealctl`、`image-cri-shim` 与 `lvscare`。

### 2. 部署集群

```bash
# 单节点快速部署
sealos run ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8 --single

# 高可用多节点部署
sealos run ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8 \
  --masters 192.168.0.2,192.168.0.3,192.168.0.4 \
  --nodes 192.168.0.5,192.168.0.6 \
  -p <ssh-password>

# amd64 + arm64 混合架构部署并安装多架构 CNI（自动按架构分发并在 sealos.hub:5000 合并镜像）
sealos run ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8 \
  --masters 192.168.0.2 \
  --nodes 192.168.0.5,192.168.0.6 \
  -p <ssh-password>
sealos run labring/calico:v3.27.4
```

> **宿主机前提**：所有节点须启用 `cgroup v2`，并由操作系统预装 `conntrack`（以及 `iptables`/`nftables`、`socat`、`ebtables`）等基础网络依赖包。

---

## 详细文档导航

| 文档 | 内容简介 |
| --- | --- |
| [`docs/isolated-runtime.md`](./docs/isolated-runtime.md) | 默认五独立隔离 `sealos-containerd` 架构、宿主机 Docker 共存排障速查、防火墙/CIDR 建议与 GPU 机器共存指南 |
| [`docs/mixed-arch.md`](./docs/mixed-arch.md) | 单集群 `amd64 + arm64` 混合架构部署、多架构 `AppImage` 自动合并与异构扩缩容完整指南 |
| [`docs/numa-topology.md`](./docs/numa-topology.md) | 内置 kubelet NUMA TopologyManager 基线详解、`< v1.28.0` 自动兼容与 `Clusterfile` 覆盖方式 |
| [`docs/build-and-ci.md`](./docs/build-and-ci.md) | CLI 压缩包与镜像标签规范、仓库目录结构、`scripts/` 构建脚本与 GitHub Actions 防覆盖流水线 |
| [`docs/upstream-and-license.md`](./docs/upstream-and-license.md) | 创建背景、上游仓库对照表、分目录双许可证合规条款、演进路线与致谢 |

---

## 许可证与免责声明

- **`cli/` 目录**：遵循 **Sealos Sustainable Use License v1.0**（[`LICENSE.md`](./LICENSE.md)）——仅限内部业务或个人非商业使用，严禁向第三方提供云/托管服务或商业分发；商业授权请联系 `license@sealos.io`。
- **其余目录（`rootfs/`、`addons/`、`scripts/`、`docs/`、`versions.yaml`）**：遵循 **Apache License 2.0**（[`LICENSE-APACHE-2.0`](./LICENSE-APACHE-2.0)）。
- **免责声明**：本仓库所有产物均按 **"AS IS"（按原样）** 提供，不附带任何明示或暗示担保；使用者需自行完成验证并承担遵守上述许可证的全部合规责任。
