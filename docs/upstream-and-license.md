# 上游关系、双许可证合规与演进路线

> **重要声明（与官方 Sealos 仓库的关系）**
>
> 本项目（`sealos-k8s`）是一个**独立社区维护的衍生整合仓库（Monorepo）**，与官方组织 [`labring`](https://github.com/labring) / [`labring/sealos`](https://github.com/labring/sealos) 及 [`labring-actions`](https://github.com/labring-actions) **无任何隶属、官方背书或合作关系**。

---

## 创建背景

随着官方 Sealos 团队重心逐步转向 Sealos Cloud 平台，面向纯 Kubernetes 离线集群交付的官方产物出现以下现状：

1. **镜像版本停滞**：Docker Hub 官方 `labring/kubernetes` 正式集群镜像停留在 `v1.33.x`，尚未覆盖后续 Kubernetes 版本。
2. **构建链路分散**：原有 CLI、运行时 rootfs、中间缓存与集群插件分散在 `labring/sealos`、`labring-actions/runtime`、`labring-actions/cache`、`labring-actions/cluster-image` 等多个仓库中，跨仓依赖复杂、维护成本高。

为此，本项目采用 **Monorepo 一体化维护模式**：

- 统一收编集群交付工具（`sealos` 生命周期子系统）、离线根文件系统镜像（rootfs）、常用集群插件与版本清单。
- 精简历史包袱，**仅保留 `containerd 2.x`（`version = 3` 配置 + `cgroup v2`）及现代 Kubernetes 版本**，不再维护 Docker/CRI-Dockerd 及历史陈旧版本。
- 持续跟进 **Kubernetes `v1.34+`**，首批覆盖 `v1.34`、`v1.35`、`v1.36`，并直接从官方上游源拉取二进制，彻底消除对废弃 `ghcr.io/labring-actions/cache` 的依赖。

---

## 目录与上游官方仓库对照表

| 本仓目录 / 文件 | 对应上游官方仓库 | 同步基线与维护关系 | 上游许可协议 |
| --- | --- | --- | --- |
| `cli/` | [`labring/sealos`](https://github.com/labring/sealos)（`lifecycle/` 子目录） | 已以 `sparse-checkout` 引入 `v5.2.0`（`dd56f304`），并补齐 `containerd 2.x` cgroup driver 解析、NUMA 基线、混部与多架构 `AppImage` 适配（详见 [`cli/UPSTREAM.md`](../cli/UPSTREAM.md)） | **Sealos Sustainable Use License v1.0**（见根目录 [`LICENSE.md`](../LICENSE.md)） |
| `rootfs/` | [`labring-actions/runtime`](https://github.com/labring-actions/runtime) | 已迁入精简版 `containerd/`、`k8s/`、`registry/`，升级至 `containerd 2.x` `version = 3`、`certs.d` Basic Auth 与 K8s `v1.34+` kubelet drop-in | **Apache License 2.0**（见根目录 [`LICENSE-APACHE-2.0`](../LICENSE-APACHE-2.0)） |
| `scripts/` & `versions.yaml` | [`labring-actions/cache`](https://github.com/labring-actions/cache) | **替代**原有跨仓 GHCR 缓存同步链路，由 [`versions.yaml`](../versions.yaml) 统一声明锁定版本并直接从 `dl.k8s.io` 与 GitHub Releases 拉取官方静态资产 | 本仓原创/重构脚本遵循 **Apache License 2.0**（[`LICENSE-APACHE-2.0`](../LICENSE-APACHE-2.0)） |
| `addons/` | [`labring-actions/cluster-image`](https://github.com/labring-actions/cluster-image) | 按需保留常用集群插件（如 CNI、Ingress、Storage、Metrics 等）的离线集群镜像定义 | **Apache License 2.0**（见根目录 [`LICENSE-APACHE-2.0`](../LICENSE-APACHE-2.0)） |

---

## 分目录双许可证说明（合规必读）

本仓库采用**分目录多协议合规保留**策略，完整保留上游原始许可证且未作任何删改：

1. **Sealos Sustainable Use License v1.0（[`LICENSE.md`](../LICENSE.md)）**：
   - 适用于 `cli/` 目录（源自 `labring/sealos@v5.2.0` 的 `lifecycle/`）及基于其派生的集群生命周期工具组件。
   - **关键约束**：
     - 仅限用于**内部业务目的（Internal business purposes）**或**个人非商业用途（Personal, non-commercial use）**。
     - **严禁**用于向任何第三方提供任何形式的云服务（包括公有云、私有云或托管服务，无论免费或收费）。
     - **严禁**商业分发；仅允许出于非商业目的免费分发，且必须随附完整的许可证副本。
     - 修改上游源码时，必须在修改副本中保留原版权/许可声明，并添加显著的修改声明（Modified Notice）。
2. **Apache License 2.0（[`LICENSE-APACHE-2.0`](../LICENSE-APACHE-2.0)）**：
   - 适用于 `rootfs/`、`addons/`、`scripts/`、`docs/` 及根目录 `versions.yaml` 等源自 `labring-actions/runtime`、`labring-actions/cluster-image` 以及本仓独立编写的构建、编排脚本、文档与版本清单。

> 如对 Sealos Sustainable Use License v1.0 存在商业授权需求，请直接联系上游官方：`license@sealos.io`。

---

## 演进路线

- **Phase 1 — 仓库骨架与规范初始化（已完成）**：
  - 建立 Monorepo 目录结构、上游双许可证合规落盘、`versions.yaml` 清单、`README.md` 与 `AGENTS.md`。
- **Phase 2 — 核心代码迁入、多架构集群镜像发布与混部能力实机验证（已完成）**：
  - 通过 `sparse-checkout` 引入 `labring/sealos@v5.2.0` 的 `lifecycle/` 至 `cli/`，核查 `image-cri-shim` 鉴权与 K8s `v1.34~v1.36` 兼容性，修复 `sealctl cri cgroup-driver` 对 `containerd 2.x`（`version = 3`）的解析。
  - 迁入精简版 `rootfs/`（`containerd/`、`k8s/`、`registry/`），完成 `containerd 2.x` `version = 3`、`certs.d` Basic Auth 与 K8s `v1.34~v1.36` kubelet 配置适配；落地 `scripts/` 与 `.github/workflows/` 多架构 CI/CD 流水线。
  - 完成 **`v1.34.13`、`v1.35.12`、`v1.36.8`** 多架构集群镜像正式发布，以及 CLI `v0.1.0-rc.1` ~ `v0.1.0-rc.3` 的 **kubelet NUMA TopologyManager 基线**、**单集群 `amd64 + arm64` 混部**、**多架构 `AppImage` 自动合并**与**异构扩容**实机端到端验证。
  - 在 CLI **`v0.1.0-rc.4`** 中全量默认启用非侵入式隔离运行时 `sealos-containerd`（五独立隔离，与宿主机 Docker / 系统 `containerd.service` 零冲突共存），并补齐精准端口与 CIDR 冲突预检、防火墙仅 `WARN` 提醒、节点本地 Install Manifest 所有权感知无损清理及 GPU 机器共存指南。
  - 在 CLI **`v0.1.0-rc.5`** 中修复 `sealos reset` 保留 `/etc/cni/net.d` 目录本身（避免宿主机 `containerd 2.x` 与隔离 `sealos-containerd` 因 CRI CNI 目录 inotify 监听异常退出），并补齐 `clean-containerd.sh` 隔离容器/shim 子进程树（含 `(pid, starttime)` 防 PID 复用校验）及挂载点零残留清理加固。
  - 在 CLI **`v0.1.0-rc.6`** 中补齐混合架构 `amd64 + arm64` 逐 minor 平滑滚动升级、`PreProcess` 事务回滚（防止被拒镜像污染 `Clusterfile`）、实例级环境变量白名单继承、`changeCRIVersion` 守卫（避免 Kubernetes `v1.34+` 无谓重启），以及 `90-sealos-k8s.conf` `floor` 内核基线加固与 `kube-ipvs0` 自动清理。
- **Phase 3 — 常用插件收编与正式版发布（进行中 / 规划中）**：
  - 按需收编常用 `addons/` 离线集群镜像定义（如 Cilium / Calico、Helm、Ingress、Local Path 等）。
  - 完成稳定性收敛并发布 CLI **`v0.1.0`** 正式版与对应长期维护镜像。

---

## 致谢与免责声明

- **致谢**：感谢 [`labring/sealos`](https://github.com/labring/sealos)、[`labring-actions`](https://github.com/labring-actions) 社区以及 Kubernetes、containerd、runc、cri-tools、Distribution 等上游开源项目所做的卓越工作。
- **免责声明**：本仓库所有产物均按 **"AS IS"（按原样）** 提供，不附带任何明示或暗示的担保。使用者在生产或内部环境部署前应自行完成充分验证，并自行承担遵守相关上游许可证（特别是 Sealos Sustainable Use License v1.0）的全部合规责任。
