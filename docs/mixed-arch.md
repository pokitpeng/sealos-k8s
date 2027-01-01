# 单集群 `amd64 + arm64` 混合架构部署与多架构 AppImage 指南

> 适用版本：CLI `v0.1.0-rc.2` 起原生支持单集群 `amd64 + arm64` 混合架构部署、异构扩容与跨架构远程交付；`v0.1.0-rc.3` 进一步补齐混部集群多架构 `AppImage` 自动合并与异构扩容自动补齐能力；`v0.1.0-rc.6` 补齐混部集群逐 minor Kubernetes 平滑滚动升级能力（`v1.34 → v1.35 → v1.36`）。

---

## 核心架构原理

在保持单架构集群镜像体积不变的前提下，`sealos-k8s` 于 `cli/` 层原生实现多架构编排与离线镜像合并，支持在任意架构运维机（例如 `amd64` 运维机）上直接部署纯 `arm64` 或 `amd64 + arm64` 混部集群：

1. **自动架构探测与按 Digest 拉取**
   - 并行探测目标节点 `uname -m`，自动解析多架构 OCI Image Index / Docker Manifest List 中各平台的不可变 digest（`<repo>@sha256:...`）分别拉取挂载。
   - 彻底避免同机先后拉取双架构同名 Tag 时在本地 `containers/storage` 中互相覆盖。
2. **按架构精准分发与去重**
   - 每个节点仅接收与其 CPU 架构匹配的 `rootfs` / `patch` 与环境变量，且严禁将运维机异构 `sealctl` 覆盖到目标节点。
   - `Guest.Apply` 按节点架构过滤执行，避免双架构挂载导致同一节点重复执行。
3. **多架构 `AppImage` 自动拉取、合并与单次执行去重（`v0.1.0-rc.3` 新增）**
   - 在混部集群创建或追加安装多架构 `AppImage`（如 `calico`、`cilium`、`helm`、`openebs` 等）时，CLI 自动按集群全部架构解析 digest 分别拉取挂载，并通过 `MirrorRegistry` 合并推送为 `sealos.hub:5000` 中的标准多架构 Manifest List / OCI Image Index。
   - 若某 `AppImage` 仅为单架构镜像，则输出 `Warn` 并优雅跳过缺失架构，不阻断整体部署。
   - 向 `master0` 拷贝与执行 `CMD` / `ENTRYPOINT` 时自动按 `master0` 架构去重，仅拷贝匹配架构并仅执行一次。
4. **异构扩容自动补齐已装 `AppImage`**
   - 先在单架构集群安装 `calico` 等 `AppImage` 后，再通过 `sealos add --nodes <异构节点>` 扩容新架构节点时，CLI 会自动为已装多架构 `AppImage` 补拉新架构挂载、与 `master0` 现有单架构离线镜像合并升级为多架构 Manifest List，并持久化至 `Clusterfile`（单架构 `AppImage` 优雅跳过）。
5. **离线仓库多架构 Manifest 自动合并**
   - 同步至内建 `sealos.hub:5000` 时，自动将 `pause`、`kube-proxy`、`coredns`、`lvscare` 以及多架构 `AppImage` 内置容器镜像合并为标准多架构 Manifest List / OCI Image Index。
   - 扩容追加新架构或覆盖重装应用时自动保留并合并 `master0` 现有架构标签，各节点 `containerd 2.x` 按本机平台透明拉取；单架构集群仍走零额外开销原路径。
6. **混部集群 Kubernetes 平滑滚动升级（逐 minor，`v0.1.0-rc.6` 新增）**
   - 支持在 `amd64 + arm64` 混部集群上直接执行 `sealos run <新版 K8s 镜像>` 逐 minor 平滑升级（如 `v1.34.13 → v1.35.12 → v1.36.8`），升级前自动 Fail-Closed 校验全部已有 Rootfs 挂载的版本合法性（拒绝单次命令传入多个不同 `RootfsImage`、跨主版本、降级与跨 minor 跳级，允许同版本重放恢复），并强制探测全部节点（含独立 `registry` 节点）架构。
   - 目标 `RootfsImage` 必须同时包含集群所需全部架构；若缺失任一架构则直接 Fail-Closed 并回滚本轮临时容器，不污染现有集群状态。同 Tag 强制重装（`--force`）会保持旧挂载与旧容器完整直至升级成功后原子替换并 best-effort 清理旧容器。升级过程按实例级配置白名单继承原有隔离运行时与仓库配置（`SEALOS_SYS_CRI_*` / `criData` / `registry*` / `defaultVIP` / `disableApparmor`），不覆盖新镜像默认键（如 `sandboxImage`）。
   - **边界说明**：混部集群上的 `PatchImage` 安装仍处于拦截状态（仅支持 `RootfsImage` 升级与 `AppImage` 安装）。

---

## 混部前提与宿主机依赖

- **多架构集群基础镜像**：基础集群镜像必须同时包含 `linux/amd64` 与 `linux/arm64`（本仓库发布的 `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13` / `v1.35.12` / `v1.36.8` 均已原生支持）。
- **多架构插件与工作负载**：集群内安装的 **CNI 插件（如 Cilium / Calico / Flannel）及业务 DaemonSet / 工作负载镜像**同样需为多架构镜像，或通过 `nodeSelector` / `kubernetes.io/arch` 节点亲和性调度至对应架构节点。
- **宿主机系统要求**：
  - 所有节点须启用 **`cgroup v2`**（与 `containerd 2.x` 配合）。
  - 本仓库不再从废弃的 `ghcr.io/labring-actions/cache` 拷贝未验证的宿主机二进制，请确保各架构节点操作系统已预装基础网络依赖包（特别是 **`conntrack`**，以及 `iptables`/`nftables`、`socat`、`ebtables`）。

---

## 完整操作示例

### 1. 一步部署 `amd64 + arm64` 混合架构集群

假设 `192.168.0.2`（`master0`）与 `192.168.0.5`（`node1`）为 `amd64`，`192.168.0.6`（`node2`）为 `arm64`：

```bash
sealos run ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8 \
  --masters 192.168.0.2 \
  --nodes 192.168.0.5,192.168.0.6 \
  -p <ssh-password>
```

### 2. 安装多架构 `AppImage`（如 CNI 插件）

CLI 会自动拉取集群所需双架构并合并推送至 `sealos.hub:5000`，`master0` 仅执行一次安装命令：

```bash
sealos run labring/calico:v3.27.4
```

### 3. 已有单架构集群在线异构扩容

已有全 `amd64` 集群（含已装 Calico 等 `AppImage`）在线新增 `arm64` 工作节点时，CLI 自动补拉 `arm64` rootfs 与已装多架构 `AppImage` 并合并离线镜像：

```bash
sealos add --nodes 192.168.0.7
```

### 4. 平滑滚动升级混部集群（逐 minor）

需逐 minor 依次升级（不可跳过 minor 版本，如 `v1.34.13 → v1.35.12 → v1.36.8`）：

```bash
# 第一步：v1.34.13 -> v1.35.12
sealos run ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12

# 第二步：v1.35.12 -> v1.36.8
sealos run ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8
```

### 5. 缩容或重置混部集群

缩容与重置会自动清理全部架构挂载：

```bash
# 缩容指定节点
sealos delete --nodes 192.168.0.7

# 重置整个混部集群
sealos reset
```

---

## 相关文档

- 返回项目主页：[`README.md`](../README.md)
- 上游源码改动记录：[`cli/UPSTREAM.md`](../cli/UPSTREAM.md)
- 版本清单与节点前提说明：[`versions.yaml`](../versions.yaml)
