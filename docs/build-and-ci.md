# 构建、版本规范与 CI/CD 流水线指南

本文档说明 `sealos-k8s` 的版本号与产物命名规范、完整版本矩阵、仓库目录结构、本地/构建机脚本用法以及 GitHub Actions 自动化发布机制。

---

## CLI 压缩包与镜像标签规范

### 1. CLI 独立 SemVer 与压缩包内容

- **独立版本号**：本仓库 CLI 采用**独立标准 SemVer**（如预发布 **`v0.1.0-rc.5`** -> 正式版 `v0.1.0`，上游基线为 [`labring/sealos@v5.2.0`](https://github.com/labring/sealos)），不与官方 `labring/sealos` `v5.x` 版本号冲突。
- **Release 资产命名**：
  - `sealos-k8s_<ver>_linux_<arch>.tar.gz`（支持 `amd64`、`arm64`）
  - `sealos-k8s_<ver>_checksums.txt`
- **包内二进制保留原名**：压缩包内包含 `sealos`、`sealctl`、`image-cri-shim`、`lvscare` 四个可执行文件，均保持原名以兼容现有运维脚本。
  - 仅安装 `sealos`：
    ```bash
    sudo tar -xzf "sealos-k8s_${CLI_VER}_linux_${ARCH}.tar.gz" -C /usr/local/bin sealos
    ```
  - 如需在离线节点单独使用 `sealctl`、`image-cri-shim` 或 `lvscare`，去掉 `tar` 命令末尾的 `sealos` 参数即可解压安装全部 4 个二进制：
    ```bash
    sudo tar -xzf "sealos-k8s_${CLI_VER}_linux_${ARCH}.tar.gz" -C /usr/local/bin
    ```

### 2. 多架构镜像仓库与标签规范

默认主推镜像仓库为 GitHub Container Registry：

```text
ghcr.io/pokitpeng/sealos-k8s
```

- **多架构集群镜像**：
  - `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8`（以及 `v1.36.8-v5.2.0`、`v1.36.8-v0.1.0-rc.5`）
  - `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.35.12`（以及 `v1.35.12-v5.2.0`、`v1.35.12-v0.1.0-rc.5`）
  - `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.34.13`（以及 `v1.34.13-v5.2.0`、`v1.34.13-v0.1.0-rc.5`）
- **`lvscare` 镜像**：
  - `ghcr.io/pokitpeng/sealos-k8s/lvscare:v0.1.0-rc.5`
  - **预发布不覆盖 `latest`**：仅标准 3 段正式版（正则 `^v[0-9]+\.[0-9]+\.[0-9]+$`，如 `v0.1.0`）会同步更新 `lvscare:latest`；预发布版（如 `v0.1.0-rc.5`）不会覆盖 `latest`。
- **生产锁定建议**：生产集群建议锁定带 CLI 版本后缀的不可变 Kubernetes 镜像 tag（如 `ghcr.io/pokitpeng/sealos-k8s/kubernetes:v1.36.8-v5.2.0` 或 `v1.36.8-v0.1.0-rc.5`），避免浮动标签受后续发布影响；已发布的 `v1.34.13` / `v1.35.12` / `v1.36.8`（以及 `v1.36.8-v5.2.0` 等）集群镜像均可直接配合 `v0.1.0-rc.5` CLI 使用。

### 3. 完整锁定版本矩阵

版本信息统一由根目录 [`versions.yaml`](../versions.yaml) 管理（上游版本与官方下载资产 URL 核对日期：`2026-12-30`）：

| Kubernetes 小版本 | 锁定补丁版本 | 对应 `crictl` | 运行时栈 | 支持架构 |
| --- | --- | --- | --- | --- |
| `v1.34` | `v1.34.13` | `v1.34.0` | `containerd v2.4.4` + `runc v1.6.1` + `registry v2.8.3`（`cgroup v2`） | `linux/amd64`, `linux/arm64` |
| `v1.35` | `v1.35.12` | `v1.35.0` | `containerd v2.4.4` + `runc v1.6.1` + `registry v2.8.3`（`cgroup v2`） | `linux/amd64`, `linux/arm64` |
| `v1.36` | `v1.36.8` | `v1.36.0` | `containerd v2.4.4` + `runc v1.6.1` + `registry v2.8.3`（`cgroup v2`） | `linux/amd64`, `linux/arm64` |

- **控制面与 `pause` 镜像**：构建 rootfs 时自动通过对应版本 `kubeadm config images list --kubernetes-version=vX.Y.Z` 解析生成 `images/shim/DefaultImageList` 与 `sandboxImage`，无需在 `versions.yaml` 中手工硬编码。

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
├── docs/                           # 详细专题文档
│   ├── mixed-arch.md               # 单集群 amd64 + arm64 混部与多架构 AppImage 指南
│   ├── numa-topology.md            # 内置 kubelet NUMA TopologyManager 基线详解
│   ├── build-and-ci.md             # 构建、版本规范与 CI/CD 流水线指南
│   └── upstream-and-license.md     # 上游关系、双许可证合规与演进路线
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
├── README.md                       # 项目概览与快速开始
└── versions.yaml                   # 统一版本清单与镜像仓库配置
```

---

## 本地 / 构建机脚本（`scripts/`）

> **算力提示**：请勿在低配开发机直接运行 Go 编译、单元测试或容器镜像打包；请在独立高配构建机或 GitHub Actions 中执行（详见 [`AGENTS.md`](../AGENTS.md)）。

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

---

## GitHub Actions 流水线（`.github/workflows/`）

### 1. [`ci-cli.yml`](../.github/workflows/ci-cli.yml)

- **常规校验**：PR 与 `push main` 仅执行 `go vet`、`go test -race` 与双架构 CLI 编译校验，**不会**覆盖或推送发布产物。
- **自动发布**：推送 Git Tag（`v*`）或手动触发 `workflow_dispatch` 时，按开关执行：
  - `publish-lvscare`（`publish_lvscare`，默认 `true`）：构建并推送多架构 `ghcr.io/pokitpeng/sealos-k8s/lvscare:<cli_version>`。仅标准 3 段正式版（`^v[0-9]+\.[0-9]+\.[0-9]+$`，如 `v0.1.0`）同步更新 `latest`；预发布版（如 `v0.1.0-rc.5`）不覆盖 `latest`。
  - `publish-release`（`publish_release`，默认 `true`）：打包并自动发布 GitHub Releases 资产（`sealos-k8s_<ver>_linux_amd64.tar.gz`、`sealos-k8s_<ver>_linux_arm64.tar.gz` 与 `sealos-k8s_<ver>_checksums.txt`），供用户免登录直接下载。预发布版自动标记为 `--prerelease --latest=false`，标准 3 段正式版自动标记为 `--latest`。
- **Fail-Closed 防覆盖保护**：两个发布 Job 均内置防覆盖校验，默认禁止覆盖 GHCR 中已存在的同名版本 tag 或已存在的 GitHub Release 资产；如需显式覆盖，仅限通过 `workflow_dispatch` 手动勾选 `allow_overwrite=true`。

### 2. [`build-k8s-images.yml`](../.github/workflows/build-k8s-images.yml)

- 支持通过 `workflow_dispatch` 选择 `v1.34` / `v1.35` / `v1.36` / `all`。
- 提供 `dry_run` 与可选 `smoke_test` 开关。
- 自动完成 `versions.yaml` 版本解析、CLI/`lvscare` 准备、双架构（`amd64` / `arm64`）rootfs 并行构建与多架构 manifest 发布至 `ghcr.io/pokitpeng/sealos-k8s/kubernetes`。

---

## 相关文档

- 返回项目主页：[`README.md`](../README.md)
- 仓库开发与算力边界规范：[`AGENTS.md`](../AGENTS.md)
- 统一版本清单：[`versions.yaml`](../versions.yaml)
