# sealos-k8s

> **重要声明（与官方 Sealos 仓库的关系）**
>
> 本项目（`sealos-k8s`）是一个**独立社区维护的衍生整合仓库（Monorepo）**，与官方组织 [`labring`](https://github.com/labring) / [`labring/sealos`](https://github.com/labring/sealos) 及 [`labring-actions`](https://github.com/labring-actions) **无任何隶属、官方背书或合作关系**。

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
| `cli/` | [`labring/sealos`](https://github.com/labring/sealos)（`lifecycle/` 子目录） | 已以 `sparse-checkout` 引入 `v5.2.0`（`dd56f304`），并补齐 `containerd 2.x` cgroup driver 解析适配（详见 [`cli/UPSTREAM.md`](./cli/UPSTREAM.md)） | **Sealos Sustainable Use License v1.0**（见根目录 [`LICENSE.md`](./LICENSE.md)） |
| `rootfs/` | [`labring-actions/runtime`](https://github.com/labring-actions/runtime) | 已迁入精简版 `containerd/`、`k8s/`、`registry/`，升级至 `containerd 2.x` `version = 3`、`certs.d` Basic Auth 与 K8s `v1.34+` kubelet drop-in | **Apache License 2.0**（见根目录 [`LICENSE-APACHE-2.0`](./LICENSE-APACHE-2.0)） |
| `scripts/` & `versions.yaml` | [`labring-actions/cache`](https://github.com/labring-actions/cache) | **替代**原有跨仓 GHCR 缓存同步链路，由 `versions.yaml` 统一声明锁定版本并直接从 `dl.k8s.io` 与 GitHub Releases 拉取官方静态资产 | 本仓原创/重构脚本遵循 **Apache License 2.0**（[`LICENSE-APACHE-2.0`](./LICENSE-APACHE-2.0)） |
| `addons/` | [`labring-actions/cluster-image`](https://github.com/labring-actions/cluster-image) | 按需保留常用集群插件（如 CNI、Ingress、Storage、Metrics 等）的离线集群镜像定义 | **Apache License 2.0**（见根目录 [`LICENSE-APACHE-2.0`](./LICENSE-APACHE-2.0)） |

---

## 许可证说明（合规必读）

本仓库采用**分目录多协议合规保留**策略，完整保留上游原始许可证且未作任何删改：

1. **Sealos Sustainable Use License v1.0（[`LICENSE.md`](./LICENSE.md)）**：
   - 适用于 `cli/` 目录（源自 `labring/sealos@v5.2.0` 的 `lifecycle/`）及基于其派生的集群生命周期工具组件。
   - **关键约束**：
     - 仅限用于**内部业务目的（Internal business purposes）**或**个人非商业用途（Personal, non-commercial use）**。
     - **严禁**用于向任何第三方提供任何形式的云服务（包括公有云、私有云或托管服务，无论免费或收费）。
     - **严禁**商业分发；仅允许出于非商业目的免费分发，且必须随附完整的许可证副本。
     - 修改上游源码时，必须在修改副本中保留原版权/许可声明，并添加显著的修改声明（Modified Notice）。
2. **Apache License 2.0（[`LICENSE-APACHE-2.0`](./LICENSE-APACHE-2.0)）**：
   - 适用于 `rootfs/`、`addons/`、`scripts/` 及根目录 `versions.yaml` 等源自 `labring-actions/runtime`、`labring-actions/cluster-image` 以及本仓独立编写的构建、编排脚本与版本清单。

> 如对 Sealos Sustainable Use License v1.0 存在商业授权需求，请直接联系上游官方：`license@sealos.io`。

---

## 首批锁定版本矩阵

版本信息统一由根目录 [`versions.yaml`](./versions.yaml) 管理（上游版本与官方下载资产 URL 核对日期：`2026-12-30`）：

| Kubernetes 小版本 | 锁定补丁版本 | 对应 `crictl` | 运行时栈 | 支持架构 |
| --- | --- | --- | --- | --- |
| `v1.34` | `v1.34.13` | `v1.34.0` | `containerd v2.4.4` + `runc v1.6.1` + `registry v2.8.3`（`cgroup v2`） | `linux/amd64`, `linux/arm64` |
| `v1.35` | `v1.35.12` | `v1.35.0` | `containerd v2.4.4` + `runc v1.6.1` + `registry v2.8.3`（`cgroup v2`） | `linux/amd64`, `linux/arm64` |
| `v1.36` | `v1.36.8` | `v1.36.0` | `containerd v2.4.4` + `runc v1.6.1` + `registry v2.8.3`（`cgroup v2`） | `linux/amd64`, `linux/arm64` |

- **Sealos CLI（`cli/`）**：基于 `labring/sealos@v5.2.0` 上游基线，采用本仓库独立标准 SemVer（当前预发布 **`v0.1.0-rc.3`** -> 后续正式版 `v0.1.0`；包内 4 个二进制仍保留 `sealos`、`sealctl`、`image-cri-shim`、`lvscare` 原名以兼容现有脚本）。
- **控制面与 `pause` 镜像**：构建 rootfs 时自动通过对应版本 `kubeadm config images list --kubernetes-version=vX.Y.Z` 解析生成 `images/shim/DefaultImageList` 与 `sandboxImage`。

---

## 下载与安装 CLI

> **CLI 版本号与压缩包命名规范**：本仓库采用**独立标准 SemVer**（如预发布 `v0.1.0-rc.3` -> 正式版 `v0.1.0`，上游基线为 [`labring/sealos@v5.2.0`](https://github.com/labring/sealos)），不与官方 `labring/sealos` `v5.x` 版本号冲突。Release 压缩包统一命名为 `sealos-k8s_<ver>_linux_<arch>.tar.gz` 与 `sealos-k8s_<ver>_checksums.txt`，包内 4 个二进制仍保留 `sealos`、`sealctl`、`image-cri-shim`、`lvscare` 原名以兼容现有脚本；该 CLI 已补齐 `containerd 2.x`（`version = 3`）`cgroup driver` 解析适配、默认内置 kubelet NUMA TopologyManager 推荐基线，并原生支持单集群 `amd64 + arm64` 混合架构部署、多架构 `AppImage` 自动合并同步与异构扩容，**可直接配合本仓库已发布的 `v1.34.13` / `v1.35.12` / `v1.36.8`（以及 `v1.36.8-v5.2.0` 等）集群镜像使用**。

无需登录 GitHub，可直接从 [GitHub Releases](https://github.com/pokitpeng/sealos-k8s/releases) 下载 `linux/amd64` 或 `linux/arm64` 预编译压缩包（内含 `sealos`、`sealctl`、`image-cri-shim`、`lvscare` 四个可执行文件）：

### Linux `amd64`

```bash
CLI_VER="v0.1.0-rc.3"
ARCH="amd64"
curl -fsSLO "https://github.com/pokitpeng/sealos-k8s/releases/download/${CLI_VER}/sealos-k8s_${CLI_VER}_linux_${ARCH}.tar.gz"
curl -fsSLO "https://github.com/pokitpeng/sealos-k8s/releases/download/${CLI_VER}/sealos-k8s_${CLI_VER}_checksums.txt"

# 校验 SHA256
sha256sum --ignore-missing -c "sealos-k8s_${CLI_VER}_checksums.txt"

# 解压并安装到 /usr/local/bin（包内 4 个二进制保持原名：sealos / sealctl / image-cri-shim / lvscare）
sudo tar -xzf "sealos-k8s_${CLI_VER}_linux_${ARCH}.tar.gz" -C /usr/local/bin sealos
sealos version
```

### Linux `arm64`

```bash
CLI_VER="v0.1.0-rc.3"
ARCH="arm64"
curl -fsSLO "https://github.com/pokitpeng/sealos-k8s/releases/download/${CLI_VER}/sealos-k8s_${CLI_VER}_linux_${ARCH}.tar.gz"
curl -fsSLO "https://github.com/pokitpeng/sealos-k8s/releases/download/${CLI_VER}/sealos-k8s_${CLI_VER}_checksums.txt"

# 校验 SHA256
sha256sum --ignore-missing -c "sealos-k8s_${CLI_VER}_checksums.txt"

# 解压并安装到 /usr/local/bin（包内 4 个二进制保持原名：sealos / sealctl / image-cri-shim / lvscare）
sudo tar -xzf "sealos-k8s_${CLI_VER}_linux_${ARCH}.tar.gz" -C /usr/local/bin sealos
sealos version
```

> 如需在离线节点单独使用 `sealctl`、`image-cri-shim` 或 `lvscare`，可去掉 `tar` 命令末尾的 `sealos` 参数，将压缩包内全部 4 个二进制解压安装。

### 默认内置 kubelet NUMA TopologyManager 基线

从 **`v0.1.0-rc.1`** 起，CLI 默认生成的 `KubeletConfiguration` 已内置以下 NUMA 拓扑管理推荐基线：

```yaml
topologyManagerPolicy: best-effort
topologyManagerScope: container
topologyManagerPolicyOptions:
  prefer-closest-numa-nodes: "true"
```

- **适用场景**：在多卡、多 NUMA 的 GPU/RDMA 节点上优先将同容器的 CPU、内存与设备（GPU/NIC）对齐到同一或距离最近的 NUMA 节点，降低跨 NUMA 访存与 PCIe 通信开销；采用 `best-effort` 策略不会拒绝 Pod 准入，且在单 NUMA 节点上**零副作用**。
- **旧版 K8s 兼容**：若目标集群版本 `< v1.28.0`，CLI 会自动剥离 `prefer-closest-numa-nodes`（同时保留 `topologyManagerPolicy` 与 `topologyManagerScope`），避免旧版 kubelet 启动校验失败。
- **按需覆盖**：在 `Clusterfile` 中追加 `KubeletConfiguration` 文档即可显式覆盖任意字段（用户配置始终优先于内置默认值），例如切换为 `single-numa-node` 或关闭选项：

```yaml
apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
topologyManagerPolicy: single-numa-node   # 或 none / restricted
topologyManagerScope: pod                 # 或 container
topologyManagerPolicyOptions:
  prefer-closest-numa-nodes: "false"
```

---

## 镜像仓库与使用示例

本仓库默认主推镜像仓库为 GitHub Container Registry：

```text
ghcr.io/pokitpeng/sealos-k8s
```

### 多架构集群镜像标签

- `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8`（以及 `v1.36.8-v5.2.0`、`v1.36.8-v0.1.0-rc.3`）
- `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12`（以及 `v1.35.12-v5.2.0`、`v1.35.12-v0.1.0-rc.3`）
- `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13`（以及 `v1.34.13-v5.2.0`、`v1.34.13-v0.1.0-rc.3`）
- `ghcr.io/pokitpeng/sealos-k8s/lvscare:v0.1.0-rc.3`（仅标准 3 段正式版如 `v0.1.0` 同步更新 `lvscare:latest`，预发布版如 `v0.1.0-rc.3` 不覆盖 `latest`）

> 生产集群建议锁定带 CLI 版本后缀的不可变 Kubernetes 镜像 tag（如 `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8-v5.2.0` 或 `v1.36.8-v0.1.0-rc.3`），避免浮动标签受后续发布影响；已发布的 `v1.34.13` / `v1.35.12` / `v1.36.8`（以及 `v1.36.8-v5.2.0` 等）集群镜像均可直接配合 `v0.1.0-rc.3` CLI 使用。

### 使用示例（离线/在线部署集群）

```bash
# 1. 拉取集群镜像（amd64 / arm64 自动匹配）
sealos pull ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8

# 2. 部署高可用多节点集群（要求宿主机启用 cgroup v2）
sealos run ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8 \
  --masters 192.168.0.2,192.168.0.3,192.168.0.4 \
  --nodes 192.168.0.5,192.168.0.6 \
  -p <ssh-password>

# 3. 单节点快速部署
sealos run ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8 --single
```

### 单集群 `amd64 + arm64` 混合架构部署与异构扩容

从 **`v0.1.0-rc.2`** 起，CLI 在保持单架构集群镜像体积不变的前提下，于 `cli/` 层原生支持单集群 `amd64 + arm64` 混合架构部署、异构节点扩容与跨架构远程交付（例如在 `amd64` 运维机上直接部署纯 `arm64` 或 `amd64 + arm64` 混部集群）：

- **自动架构探测与按 Digest 拉取**：并行探测目标节点 `uname -m`，自动解析多架构 OCI Index / Docker Manifest List 中各平台的不可变 digest（`<repo>@sha256:...`）分别拉取挂载，避免同名 Tag 在本地 `containers/storage` 互相覆盖。
- **按架构精准分发与去重**：每个节点仅接收与其 CPU 架构匹配的 `rootfs`/`patch`（且严禁将运维机异构 `sealctl` 覆盖到目标节点），`Guest.Apply` 按节点架构去重执行。
- **多架构 `AppImage` 自动拉取、合并与单次执行去重（`v0.1.0-rc.3` 新增）**：在混部集群创建或追加安装多架构 `AppImage`（如 `calico`、`cilium`、`helm`、`openebs` 等）时，CLI 自动按集群全部架构解析 digest 分别拉取挂载，并通过 `MirrorRegistry` 合并推送为 `sealos.hub:5000` 中的标准多架构 Manifest List / OCI Image Index（若某 `AppImage` 仅为单架构镜像，则输出 `Warn` 并优雅跳过缺失架构而不阻断部署）；向 `master0` 拷贝与执行 `CMD`/`ENTRYPOINT` 时自动按 `master0` 架构去重，仅拷贝匹配架构并仅执行一次。
- **异构扩容自动补齐已装 `AppImage`**：先在单架构集群安装 `calico` 等 `AppImage` 后，再通过 `sealos add --nodes <异构节点>` 扩容新架构节点时，CLI 会自动为已装多架构 `AppImage` 补拉新架构挂载、与 `master0` 现有单架构离线镜像合并升级为多架构 Manifest List 并持久化至 `Clusterfile`（单架构 `AppImage` 优雅跳过）。
- **离线仓库多架构 Manifest 自动合并**：同步至内建 `sealos.hub:5000` 时，自动将 `pause`、`kube-proxy`、`coredns`、`lvscare` 以及多架构 `AppImage` 内置容器镜像合并为标准多架构 Manifest List / OCI Image Index（扩容追加新架构或覆盖重装应用时自动保留并合并 `master0` 现有架构标签），各节点 `containerd 2.x` 按本机平台透明拉取；单架构集群仍走零额外开销原路径。

```bash
# 1. 一步部署 amd64 + arm64 混合架构集群（例如 master0 为 amd64，node1 为 amd64，node2 为 arm64）
sealos run ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8 \
  --masters 192.168.0.2 \
  --nodes 192.168.0.5,192.168.0.6 \
  -p <ssh-password>

# 2. 在混部集群上安装多架构 AppImage（如 Calico / Cilium，自动拉取双架构并合并推送至 sealos.hub:5000，master0 仅执行一次安装）
sealos run labring/calico:v3.27.4

# 3. 已有全 amd64 集群（含已装 Calico）在线异构扩容 arm64 工作节点（自动补拉 arm64 rootfs 与 Calico 并合并离线镜像）
sealos add --nodes 192.168.0.7

# 4. 缩容或重置混部集群（自动清理全部架构挂载）
sealos delete --nodes 192.168.0.7
sealos reset
```

> **混部前提**：基础集群镜像必须为同时包含 `linux/amd64` 与 `linux/arm64` 的多架构镜像（本仓库发布的 `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13` / `v1.35.12` / `v1.36.8` 均已原生支持）；集群内安装的 **CNI 插件（如 Cilium / Calico / Flannel）及业务 DaemonSet / 工作负载镜像**同样需为多架构镜像，或通过 `nodeSelector` / `kubernetes.io/arch` 节点亲和性调度至对应架构节点。

---

## 构建脚本与 CI/CD 流水线

> **算力提示**：请勿在低配开发机直接运行 Go 编译、单元测试或容器镜像打包；请在独立高配构建机或 GitHub Actions 中执行（详见 [`AGENTS.md`](./AGENTS.md)）。

### 本地/构建机脚本（`scripts/`）

```bash
# 1. 从 versions.yaml 解析版本清单与构建矩阵
./scripts/resolve-versions.sh --minor all --format json
./scripts/resolve-versions.sh --minor v1.36 --format env

# 2. 编译 CLI 二进制（输出至 _output/bin/linux_<arch>/）
./scripts/build-cli.sh --arch amd64
./scripts/build-cli.sh --arch arm64   # 交叉编译需安装 gcc-aarch64-linux-gnu

# 3. 预览或构建指定架构的 Kubernetes 集群镜像（不依赖 labring-actions/cache）
./scripts/build-rootfs.sh --minor v1.36 --arch amd64 --dry-run
sudo ./scripts/build-rootfs.sh --minor v1.36 --arch amd64 --push

# 4. 合并推送 multi-arch manifest（amd64 + arm64）
./scripts/push-manifest.sh --minor v1.36 --tool buildah
```

### GitHub Actions 流水线（`.github/workflows/`）

- **[`ci-cli.yml`](./.github/workflows/ci-cli.yml)**：PR 与 `push main` 仅执行 `go vet`、`go test -race` 与双架构 CLI 编译校验，不会覆盖推送发布产物；当推送 Git Tag（`v*`）或手动触发 `workflow_dispatch` 时，按开关自动执行：
  - `publish-lvscare`（`publish_lvscare`，默认 `true`）：构建并推送多架构 `ghcr.io/pokitpeng/sealos-k8s/lvscare:<cli_version>`（仅标准 3 段正式版 `^v[0-9]+\.[0-9]+\.[0-9]+$` 如 `v0.1.0` 同步更新 `latest`，预发布版如 `v0.1.0-rc.1` 不覆盖 `latest`）。
  - `publish-release`（`publish_release`，默认 `true`）：打包并自动发布 GitHub Releases 资产（`sealos-k8s_<ver>_linux_amd64.tar.gz`、`sealos-k8s_<ver>_linux_arm64.tar.gz` 及 `sealos-k8s_<ver>_checksums.txt`，包内 4 个二进制仍保留 `sealos`、`sealctl`、`image-cri-shim`、`lvscare` 原名），供用户免登录直接下载；预发布版自动标记为 `--prerelease --latest=false`，标准 3 段正式版自动标记为 `--latest`。
  - 两个发布 Job 均内置 fail-closed 防覆盖保护，默认禁止覆盖 GHCR 中已存在的同名版本 tag 或已存在的 GitHub Release 资产（如需显式覆盖，仅限 `workflow_dispatch` 手动勾选 `allow_overwrite=true`）。
- **[`build-k8s-images.yml`](./.github/workflows/build-k8s-images.yml)**：支持 `workflow_dispatch` 选择 `v1.34` / `v1.35` / `v1.36` / `all`，提供 `dry_run` 与可选 `smoke_test` 开关，自动完成版本解析、CLI/lvscare 准备、双架构 rootfs 并行构建与多架构 manifest 发布至 `ghcr.io/pokitpeng/sealos-k8s/kubernetes`。

---

## 仓库目录结构

```text
sealos-k8s/
├── .github/
│   └── workflows/
│       ├── ci-cli.yml              # CLI vet/test、双架构构建、lvscare 镜像与 GitHub Releases 发布
│       └── build-k8s-images.yml    # K8s v1.34~v1.36 双架构 rootfs 构建与 manifest 推送
├── addons/                         # 常用集群插件离线镜像定义（预留）
├── cli/                            # Sealos 集群生命周期 CLI（源自 labring/sealos@v5.2.0 lifecycle/）
│   ├── UPSTREAM.md                 # 上游溯源与 Modified Notice 记录
│   └── ...
├── rootfs/                         # 离线根文件系统与集群镜像构建目录（改编自 labring-actions/runtime）
│   ├── containerd/                 # containerd 2.x (version=3) + certs.d Basic Auth + runc
│   ├── k8s/                        # Kubernetes v1.34~v1.36 kubelet/image-cri-shim/sysctl 模板
│   └── registry/                   # 离线内置 Distribution v2.8.3 Registry 组件
├── scripts/
│   ├── resolve-versions.sh         # 解析 versions.yaml 生成 JSON/Matrix/Env
│   ├── build-cli.sh                # 构建 sealos / sealctl / image-cri-shim / lvscare
│   ├── build-rootfs.sh             # 拉取官方上游资产并执行 sealos build
│   └── push-manifest.sh            # 合并推送 multi-arch manifest
├── AGENTS.md                       # 仓库级开发、构建资源边界与合规维护规范
├── LICENSE.md                      # Sealos Sustainable Use License v1.0（原样保留）
├── LICENSE-APACHE-2.0              # Apache License 2.0（原样保留）
├── README.md                       # 项目说明文档
└── versions.yaml                   # 统一版本清单与镜像仓库配置
```

---

## 演进路线

- **Phase 1 — 仓库骨架与规范初始化（已完成）**：
  - 建立 Monorepo 目录结构、上游双许可证合规落盘、`versions.yaml` 清单、`README.md` 与 `AGENTS.md`。
- **Phase 2 — 核心代码迁入、containerd 2.x 适配与自动化流水线（已完成）**：
  - 通过 `sparse-checkout` 引入 `labring/sealos@v5.2.0` 的 `lifecycle/` 至 `cli/`，核查 `image-cri-shim` 鉴权与 K8s `v1.34~v1.36` 兼容性，并修复 `sealctl cri cgroup-driver` 对 containerd 2.x `version = 3` 的解析。
  - 迁入精简版 `rootfs/`（`containerd/`、`k8s/`、`registry/`），完成 containerd 2.x `version = 3`、`certs.d` Basic Auth 与 K8s `v1.34~v1.36` kubelet 配置适配。
  - 锁定 `versions.yaml` 上游组件版本，落地 `scripts/` 统一构建脚本与 `.github/workflows/` 多架构 CI/CD 流水线。
- **Phase 3 — 常用插件收编与实机端到端验收（规划中）**：
  - 按需迁移常用 `addons/`（如 Cilium/Calico、Helm、Ingress、Local Path 等）。
  - 触发 GitHub Actions 正式发布 `v1.34.13`、`v1.35.12`、`v1.36.8` 多架构集群镜像，并在真实多节点 cgroup v2 环境完成端到端装机与升级验证。

---

## 致谢与免责声明

- **致谢**：感谢 [`labring/sealos`](https://github.com/labring/sealos)、[`labring-actions`](https://github.com/labring-actions) 社区以及 Kubernetes、containerd、runc、cri-tools、Distribution 等上游开源项目所做的卓越工作。
- **免责声明**：本仓库所有产物均按 **"AS IS"（按原样）** 提供，不附带任何明示或暗示的担保。使用者在生产或内部环境部署前应自行完成充分验证，并自行承担遵守相关上游许可证（特别是 Sealos Sustainable Use License v1.0）的全部合规责任。
