# sealos-k8s

> **重要声明（与官方 Sealos 仓库的关系）**
>
> 本项目（`sealos-k8s`）是一个**独立社区维护的衍生整合仓库（Monorepo）**，与官方组织 [`labring`](https://github.com/labring) / [`labring/sealos`](https://github.com/labring/sealos) 及 [`labring-actions`](https://github.com/labring-actions) **无任何隶属、官方背书或合作关系**。

## 创建背景

随着官方 Sealos 团队重心逐步转向 Sealos Cloud 平台，面向纯 Kubernetes 离线集群交付的官方产物出现以下现状：

1. **镜像版本停滞**：Docker Hub 官方 `labring/kubernetes` 正式集群镜像停留在 `v1.33.x`，尚未覆盖后续 Kubernetes 版本。
2. **构建链路分散**：原有 CLI、运行时 rootfs、中间缓存与集群插件分散在 `labring/sealos`、`labring-actions/runtime`、`labring-actions/cache`、`labring-actions/cluster-image` 等多个仓库中，跨仓依赖复杂、维护成本高。

为此，本项目采用 **Monorepo 一体化维护模式（路线 B）**：

- 统一收编集群交付工具（`sealos` 生命周期子系统）、离线根文件系统镜像（rootfs）、常用集群插件与版本清单。
- 精简历史包袱，**仅保留 `containerd` 运行时（面向 `containerd 2.x` 与 `cgroup v2`）及现代 Kubernetes 版本**，不再维护 Docker/CRI-Dockerd 及历史陈旧版本。
- 持续跟进 **Kubernetes `v1.34+`**，首批覆盖 `v1.34`、`v1.35`、`v1.36`。

---

## 目录与上游官方仓库对照表

| 本仓目录 / 文件 | 对应上游官方仓库 | 同步基线与维护关系 | 上游许可协议 |
| --- | --- | --- | --- |
| `cli/` | [`labring/sealos`](https://github.com/labring/sealos)（`lifecycle/` 子目录） | 基线标签 `v5.2.0`；后续以 `sparse-checkout` 引入 `lifecycle/` 并在本仓按需做现代 K8s / 容器运行时适配 | **Sealos Sustainable Use License v1.0**（见根目录 [`LICENSE.md`](./LICENSE.md)） |
| `rootfs/` | [`labring-actions/runtime`](https://github.com/labring-actions/runtime) | 借鉴并重构其 `kubernetes`、`containerd`、`registry` 集群镜像构建定义；精简仅保留 `containerd` 与现代 K8s 版本 | **Apache License 2.0**（见根目录 [`LICENSE-APACHE-2.0`](./LICENSE-APACHE-2.0)） |
| `scripts/` & `versions.yaml` | [`labring-actions/cache`](https://github.com/labring-actions/cache) | **替代**原有跨仓 GHCR 缓存同步链路，改为由本仓 `versions.yaml` 统一声明版本清单、拉取上游二进制并触发构建 | 本仓原创/重构脚本遵循 **Apache License 2.0**（[`LICENSE-APACHE-2.0`](./LICENSE-APACHE-2.0)） |
| `addons/` | [`labring-actions/cluster-image`](https://github.com/labring-actions/cluster-image) | 按需保留常用集群插件（如 CNI、Ingress、Storage、Metrics 等）的离线集群镜像定义 | **Apache License 2.0**（见根目录 [`LICENSE-APACHE-2.0`](./LICENSE-APACHE-2.0)） |

---

## 许可证说明（合规必读）

本仓库采用**分目录多协议合规保留**策略，完整保留上游原始许可证且未作任何删改：

1. **Sealos Sustainable Use License v1.0（[`LICENSE.md`](./LICENSE.md)）**：
   - 适用于 `cli/` 目录（源自 `labring/sealos@v5.2.0` 的 `lifecycle/`）及基于其派生的集群生命周期工具组件。
   - **关键约束（路线 B 边界）**：
     - 仅限用于**内部业务目的（Internal business purposes）**或**个人非商业用途（Personal, non-commercial use）**。
     - **严禁**用于向任何第三方提供任何形式的云服务（包括公有云、私有云或托管服务，无论免费或收费）。
     - **严禁**商业分发；仅允许出于非商业目的免费分发，且必须随附完整的许可证副本。
     - 修改上游源码时，必须在修改副本中保留原版权/许可声明，并添加显著的修改声明（Modified Notice）。
2. **Apache License 2.0（[`LICENSE-APACHE-2.0`](./LICENSE-APACHE-2.0)）**：
   - 适用于 `rootfs/`、`addons/`、`scripts/` 及根目录 `versions.yaml` 等源自 `labring-actions/runtime`、`labring-actions/cluster-image` 以及本仓独立编写的构建、编排脚本与版本清单。

> 如对 Sealos Sustainable Use License v1.0 存在商业授权需求，请直接联系上游官方：`license@sealos.io`。

---

## 首批目标版本矩阵

版本信息统一由根目录 [`versions.yaml`](./versions.yaml) 管理（上游最新稳定补丁版本核对日期：`2026-12-30`，数据来源：`https://dl.k8s.io/release/stable-1.{34,35,36}.txt`）：

| Kubernetes 小版本 | 当前锁定目标补丁 | 定位与运行时要求 | 支持架构 |
| --- | --- | --- | --- |
| `v1.34` | `v1.34.13` | 过渡版本，统一采用 `containerd 2.x` + `cgroup v2`（注：承接官方 `v1.33.x`，上游已于 2026-10-27 EOL，按需提供过渡交付） | `linux/amd64`, `linux/arm64` |
| `v1.35` | `v1.35.12` | 上游维护期版本，统一采用 `containerd 2.x` + `cgroup v2` | `linux/amd64`, `linux/arm64` |
| `v1.36` | `v1.36.8` | 活跃维护主线版本，统一采用 `containerd 2.x` + `cgroup v2` | `linux/amd64`, `linux/arm64` |

**CLI 与运行时基线**：

- **Sealos CLI（`cli/`）**：基线 `labring/sealos@v5.2.0`（`lifecycle/`）。
- **容器运行时（`rootfs/containerd/`）**：统一采用 **`containerd 2.x`**（适配 Kubernetes `v1.35+` 与 `cgroup v2` / `systemd` cgroup 驱动），配套 `runc`、`crictl` 及离线 `registry`（具体锁定版本详见 [`versions.yaml`](./versions.yaml) 并在后续构建阶段完成集成验证）。

---

## 默认推荐镜像仓库

本仓库默认主推镜像仓库为 GitHub Container Registry：

```text
ghcr.io/pokitpeng/sealos-k8s
```

例如后续产物命名规划（示例）：

- `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8`
- `ghcr.io/pokitpeng/sealos-k8s/containerd:v2.x`（待锁定具体版本）
- `ghcr.io/pokitpeng/sealos-k8s/registry:<tag>`（`v2.8.x` / `v3.x` 待兼容验证后锁定）

同时，[`versions.yaml`](./versions.yaml) 预留了**可选镜像仓库切换与双推配置位**，支持后续在 CI/CD 中按需切换或双推至 Docker Hub、自建 Harbor 或云厂商镜像服务。

---

## 仓库目录结构

```text
sealos-k8s/
├── .github/
│   └── workflows/          # GitHub Actions 自动化构建、多架构推送与版本巡检流水线
├── addons/                 # 常用集群插件离线镜像定义（参考 labring-actions/cluster-image）
├── cli/                    # Sealos 集群生命周期 CLI（待引入 labring/sealos@v5.2.0 lifecycle/）
│   └── README.md
├── rootfs/                 # 离线根文件系统与集群镜像构建目录（参考 labring-actions/runtime）
│   ├── containerd/         # containerd 2.x + runc + crictl 运行时层
│   ├── k8s/                # Kubernetes v1.34 / v1.35 / v1.36 集群镜像定义
│   └── registry/           # 离线内置镜像仓库组件
├── scripts/                # 统一构建、上游二进制拉取、镜像打包与校验脚本
├── AGENTS.md               # 仓库级开发、构建资源边界与合规维护规范
├── LICENSE.md              # Sealos Sustainable Use License v1.0（原样保留）
├── LICENSE-APACHE-2.0      # Apache License 2.0（原样保留）
├── README.md               # 项目说明文档
└── versions.yaml           # 统一版本清单与镜像仓库配置
```

---

## 后续分阶段演进路线

- **Phase 1 — 仓库骨架与规范初始化（当前阶段）**：
  - 建立 Monorepo 目录结构、上游双许可证合规落盘、`versions.yaml` 清单、`README.md` 与 `AGENTS.md`。
- **Phase 2 — 收编 `sealos` 生命周期工具（路线 B）**：
  - 通过 `git sparse-checkout` 引入 `labring/sealos@v5.2.0` 的 `lifecycle/` 至 `cli/`。
  - 梳理独立 Go 模块构建与依赖清理，并在修改文件中按协议要求添加修改声明。
- **Phase 3 — 现代运行时与 K8s `v1.34~v1.36` Rootfs 构建**：
  - 完成 `rootfs/containerd`（`containerd 2.x` + `cgroup v2`）、`rootfs/registry` 与 `rootfs/k8s` 镜像构建脚本。
  - 锁定 `runc`、`crictl`、`registry` 经过集成测试验证的版本，实现基于 `versions.yaml` 的可复现离线构建。
- **Phase 4 — 常用插件、自动化 CI/CD 与集群端到端验证**：
  - 按需迁移常用 `addons/`（如 Cilium/Calico、Helm、Ingress、Local Path 等）。
  - 落地 GitHub Actions 多架构（`amd64`/`arm64`）镜像构建与 `ghcr.io/pokitpeng/sealos-k8s` 发布，以及远程测试环境端到端装机验证。

---

## 致谢与免责声明

- **致谢**：感谢 [`labring/sealos`](https://github.com/labring/sealos)、[`labring-actions`](https://github.com/labring-actions) 社区以及 Kubernetes、containerd、runc、cri-tools、Distribution 等上游开源项目所做的卓越工作。
- **免责声明**：本仓库所有产物均按 **"AS IS"（按原样）** 提供，不附带任何明示或暗示的担保。使用者在生产或内部环境部署前应自行完成充分验证，并自行承担遵守相关上游许可证（特别是 Sealos Sustainable Use License v1.0）的全部合规责任。
