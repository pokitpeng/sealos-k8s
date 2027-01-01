# Sealos CLI (`cli/`) 上游溯源与修改说明

## 上游来源

- **上游仓库**：[`labring/sealos`](https://github.com/labring/sealos)
- **基线标签**：`v5.2.0`
- **基线 Commit**：`dd56f304b8538356e1dceebd741be502aea69c1a`
- **引入子目录**：`lifecycle/`（通过 `git sparse-checkout set lifecycle` 完整引入至本目录 `cli/`）
- **引入日期**：`2026-12-30`

> 上游原始 README 保留在 [`cli/README.md`](./README.md)。

## 许可证约束

- 本目录引入自 `labring/sealos@v5.2.0` 的源码及衍生修改受根目录 [`../LICENSE.md`](../LICENSE.md)（**Sealos Sustainable Use License v1.0**）约束。
- 仅限**内部业务使用**或**个人非商业使用**，严禁向第三方提供公有云、私有云或托管服务，严禁商业分发。
- 对本目录内任何上游源码文件的修改均需保留原始版权与许可声明，并在此处及文件头记录修改说明（Modified Notice）。

## 兼容性核查与修改记录（Modified Notice）

### 1. `image-cri-shim` 私有仓库（`sealos.hub:5000`）认证机制核查

- `staging/src/github.com/labring/image-cri-shim/pkg/types/config.go`（`PreProcess`）读取 `/etc/image-cri-shim.yaml` 中的 `address`（如 `http://sealos.hub:5000`）与 `auth`（`<username>:<password>`），构建高优先级离线仓库凭据（`OfflineCRIConfigs`）。
- `staging/src/github.com/labring/image-cri-shim/pkg/server/cri_server_v1.go`（`PullImage`）在改写镜像名后，当调用方未显式传入 `req.Auth` 时会自动将 `OfflineCRIConfigs` 透传为 CRI `api.AuthConfig`（`req.Auth = ToV1AuthConfig(auth)`）。
- **结论**：经由 `image-cri-shim` 的 kubelet 镜像拉取会自动携带认证信息；但 containerd CRI 运行时自身直接拉取 `pinned_images.sandbox`（pause 镜像）及直接调用 containerd 接口的场景不经由 `image-cri-shim`。由于 containerd 2.x 移除了 `config.toml` 中的 `registry.configs`，必须在 `rootfs/containerd/` 中通过隔离目录 `/etc/sealos-containerd/certs.d/<domain>:<port>/hosts.toml` 的 `[host."http://..."].header` 配置 Basic Auth 以形成双保险。

### 2. `pkg/runtime/kubernetes/` 针对 K8s `v1.34~v1.36` 核查

- `pkg/runtime/kubernetes/kubeadm.go`（`getterKubeadmAPIVersion`）与 `config_versioning.go`（`shouldUseKubeadmV1beta4Features`）对 `>= v1.31.0` 自动使用 `kubeadm.k8s.io/v1beta4` 并附加证书有效期字段，对 `v1.34` / `v1.35` / `v1.36` 无硬编码上限阻塞。
- `pkg/runtime/kubernetes/kubeadm.go`（`setCGroupDriverAndSocket`）通过 `sealctl cri cgroup-driver --short` 探测节点 cgroup driver，其底层调用 `staging/src/github.com/labring/image-cri-shim/pkg/cri/cri.go`。

### 3. 修改文件清单

| 文件 | 修改日期 | 修改说明 |
| --- | --- | --- |
| `staging/src/github.com/labring/image-cri-shim/pkg/cri/cri.go` | 2026-12-30 | 修复 `ContainerdRuntime.processConfigFile()` 仅解析 containerd 1.x `io.containerd.grpc.v1.cri` 的问题，新增对 containerd 2.x（`version = 3`）`io.containerd.cri.v1.runtime` 的解析支持，确保 `sealctl cri cgroup-driver` 在 containerd 2.x 下正确返回 `systemd`。 |
| `staging/src/github.com/labring/image-cri-shim/pkg/cri/cri_test.go` | 2026-12-30 | 新增 `processConfigFile()` 单元测试，覆盖 containerd 2.x（`version = 3`）与 containerd 1.x（`version = 2`）配置解析场景。 |
| `pkg/runtime/kubernetes/types/kubeadm_config_test.go` | 2026-12-30 | 修复上游遗留的 `TestKubeadmRuntime_setFeatureGatesConfiguration4Controller` 测试样例将已废弃 `kubeadm.k8s.io/v1beta2` 更新为 `kubeadm.k8s.io/v1beta3`，与 `decode.go` 保持一致。 |
| `pkg/runtime/kubernetes/types/default_kubeadm_config.go` | 2026-12-30 | 在 `defaultKubeadmKubeletConfiguration` 中默认内置 kubelet NUMA TopologyManager 推荐基线：`topologyManagerPolicy: best-effort`、`topologyManagerScope: container`、`topologyManagerPolicyOptions["prefer-closest-numa-nodes"]: "true"`。 |
| `pkg/runtime/kubernetes/types/kubeadm_config.go` | 2026-12-30 | 为 `KubeadmConfig` 增加 `DeepCopy()` 并在 `LoadFromClusterfile()` 中深拷贝用户配置防止默认合并反向污染用户 map；新增 `FinalizeKubeletTopologyManagerConfiguration()`（由 `FinalizeFeatureGatesConfiguration()` 自动调用），在目标 K8s `< v1.28.0` 时自动移除 `prefer-closest-numa-nodes`（map 为空时置 `nil`）同时保留 `topologyManagerPolicy` 与 `topologyManagerScope`。 |
| `pkg/runtime/kubernetes/runtime.go` | 2026-12-30 | `GetRawConfig()` 改为从全新的 `types.NewKubeadmConfig()` 初始化后再执行 `CompleteKubeadmConfig()`，避免浅拷贝导致默认合并阶段覆写用户 `Clusterfile` 中的 map（如 `topologyManagerPolicyOptions`）。 |
| `pkg/runtime/kubernetes/config_versioning.go` & `pkg/runtime/kubernetes/upgrade.go` | 2026-12-30 | 在 `marshalConfigsForVersion()` 与 `sanitizeKubeletConfigForVersion()` 中补充渲染/升级侧 `< v1.28.0` 兼容防护，兜底剥离不兼容的 `prefer-closest-numa-nodes`。 |
| `pkg/runtime/kubernetes/types/topology_manager_test.go` & `pkg/runtime/kubernetes/topology_manager_test.go` | 2026-12-30 | 新增单元测试，覆盖默认 TopologyManager 配置、`Clusterfile` 显式覆盖优先，以及 K8s `v1.36.8` / `v1.34.13` / `v1.28.0` 保留与 `v1.27.16` 剥离行为。 |
| `pkg/types/v1beta1/cluster.go`, `pkg/types/v1beta1/utils.go` & `pkg/types/v1beta1/mixed_arch_test.go` | 2026-12-31 | 为 `MountImage` 新增可选 `Arch` 字段及 `NormalizeArch` / `EffectiveArch` / `MatchesArch`、`GetRootfsImageByArch` / `GetRootfsImages` / `FindImageByArch` 辅助方法；改造 `ReplaceRootfsImage()` 按架构分组替换，允许同一 `ImageName` 的 `amd64` 与 `arm64` rootfs/patch 在 `Status.Mounts` 共存并保持对存量单架构完全兼容。 |
| `pkg/exec/arch.go` & `pkg/buildah/platform.go` & `pkg/buildah/platform_test.go` | 2026-12-31 | 新增并行节点架构探测（`DetectHostArch` / `DetectHostsArch`）及 `PlatformImageResolver.ResolveImageForPlatform()`，支持从本地/远程 OCI Image Index 与 Docker Manifest List 解析具体 `<repo>@sha256:...` digest，避免同机先后拉取双架构同名 Tag 时在 `containers/storage` 中互相覆盖，并兼容单架构离线镜像及缺失架构清晰报错。 |
| `pkg/apply/processor/interface.go`, `create.go`, `install.go`, `scale.go`, `mixed_arch_test.go` & `pkg/checker/crictl_checker.go` | 2026-12-31 | 改造 `MountClusterImages` 支持目标架构集合与按 `(ImageName, Arch)` 匹配挂载；`CreateProcessor` 探测集群全节点架构并透传缓存；`InstallProcessor` 按 `(ImageName, Arch)` 去重避免安装应用误删异构 rootfs；`ScaleProcessor` 支持异构节点扩容自动拉取挂载新架构、在 `MountRootfs` 后新增 `MirrorRegistry` 合并同步并持久化 `Clusterfile`；`CRICtlChecker` 优先匹配本机架构 `sandboxImage`。 |
| `pkg/filesystem/rootfs/rootfs_default.go`, `rootfs_mixed_arch_test.go`, `pkg/guest/guest.go` & `guest_mixed_arch_test.go` | 2026-12-31 | `MountRootfs` 按节点架构仅分发匹配的 `RootfsImage` / `PatchImage` 与对应架构环境变量，`syncSealctlToRootfsWithArch` 严禁跨架构覆盖 `opt/sealctl`；`Guest.Apply` 按节点架构过滤 rootfs/patch 执行，避免双架构挂载导致同一节点重复执行并保持 `--cmd` 覆盖对双架构一致生效。 |
| `pkg/filesystem/registry/merge.go`, `sync.go` & `merge_test.go` | 2026-12-31 | 当存在多架构 `registry/` 或异构扩容时，通过内置 `distribution` registry 与 `go-containerregistry` 自动将同名 `<repo>:<tag>` 合并为标准 Docker Manifest List / OCI Image Index（保留单架构独占镜像原样），兼容 HTTP 同步（含增量合并远端已有架构）与 SSH 回退路径，单架构场景保持零开销原路径。 |
| `pkg/types/v1beta1/utils.go`, `pkg/apply/processor/{interface,create,install,scale}.go`, `pkg/filesystem/rootfs/rootfs_default.go`, `pkg/guest/guest.go` & `pkg/filesystem/registry/{sync,merge_test}.go` | 2026-12-31 | 补齐混部集群与跨架构场景下多架构 `AppImage`（如 Calico/Cilium/Helm/OpenEBS）的自动按平台 digest 拉取挂载与单架构优雅降级；`InstallProcessor` 支持多架构 `AppImage` 安装、覆盖重装清理全部旧架构容器及 `MirrorRegistry` 启用 `NewWithMerge` 合并同步；`ScaleProcessor` 异构扩容引入新架构时自动补拉已装 `AppImage` 新架构并纳入合并同步与 `Clusterfile` 持久化；`MountRootfs` 与 `Guest.Apply` 共享 `SelectAppMountIndicesForArch` 对同逻辑名多架构 `AppImage` 按 `master0` 架构去重，确保仅拷贝匹配架构并仅执行一次 `CMD`/`ENTRYPOINT`。 |
| `pkg/types/v1beta1/{cluster,utils}.go`, `pkg/ssh/remote.go`, `cmd/sealctl/cmd/cri.go`, `staging/src/github.com/labring/image-cri-shim/pkg/cri/{cri,cri_unix,cri_test}.go` | 2026-12-31 | 新增 `SEALOS_SYS_CRI_ENDPOINT` / `SEALOS_SYS_CRI_CONFIG` / `SEALOS_SYS_CRI_BIN_DIR` 读取辅助方法与 `Remote.CGroupWithCRI` / `SocketWithCRI` 显式透传；`sealctl cri socket` 优先识别 `/run/sealos-containerd/containerd.sock` 并支持显式 `--socket-path` 校验；`ContainerdRuntime` 支持隔离 `/opt/sealos-cri/bin/crictl` 探测，且显式 `--config` 缺失或隔离 socket 缺少 `/etc/sealos-containerd/config.toml` 时 Fail-Closed 报错，严禁静默回退读取宿主机 `/etc/containerd/config.toml`。 |
| `pkg/runtime/kubernetes/{kubeadm,commands,master,kubeconfig,reset,isolated_cri_test}.go` & `pkg/bootstrap/context.go` | 2026-12-31 | `KubeadmRuntime` 优先读取 `SEALOS_SYS_CRI_ENDPOINT` 与 `SEALOS_SYS_CRI_CONFIG` 并在 `cgroup-driver` 探测时显式透传 `--socket-path` / `--config`；`kubeadm init/join/reset` 前置隔离 `PATH` 且 `reset` 显式传入 `--cri-socket`；`imagePull` 与 `restartStaticPod` 使用隔离 `crictl` 及显式 endpoint；`bootstrap` 注入 `SEALOS_SYS_IS_MASTER` / `SEALOS_SYS_IS_REGISTRY` 支持按节点角色执行端口与存储预检。 |
| `pkg/checker/{host_checker,host_checker_test,crictl_checker,initsystem_check}.go` & `pkg/apply/processor/{create,scale}.go` | 2026-12-31 | 升级 `ContainerdChecker` 为非侵入式精准冲突预检：放行宿主机 `docker` 与系统 `containerd`，精准拦截 `sealos-containerd` / 旧 `kubelet` 残留、按节点角色校验关键端口（含 `registryPort` 改端口提示）并检测宿主机路由表/Docker 网桥与 `PodSubnet`/`ServiceSubnet` 的 CIDR 重叠；`InitSystemChecker` 纳入 `sealos-containerd`，`CRICtlChecker` 优先使用隔离 `/opt/sealos-cri/bin/crictl` 与 `/etc/sealos-containerd/crictl.yaml`。 |
| `pkg/clusterfile/{clusterfile,pre_process,clusterfile_test}.go`, `pkg/apply/processor/{create,scale,isolated_preflight_test}.go`, `pkg/checker/{host_checker,host_checker_test,crictl_checker}.go`, `pkg/runtime/kubernetes/{kubeadm,upgrade,isolated_cri_test}.go` & `staging/src/github.com/labring/image-cri-shim/pkg/cri/{cri,cri_test}.go` | 2027-01-01 | 修复跨模型 Code Review 发现的问题：`ClusterFile.Process()` 持久化并重放首次 `processErr` 且 `ScaleProcessor.JoinCheck` 显式传播非 `ErrClusterFileNotExists` 错误；`buildContainerdCheckerOptions` 与 `resolveContainerdCheckerOptions` 统一按 `extraEnvs > cluster.Spec.Env > mounted rootfs` 优先级读取 `SEALOS_SYS_CRI_ENDPOINT` 与 `registryPort`；`crictlCommandPrefix` 与 `CRICtlChecker` 严格从 `cluster.GetCRIConfig()`/`GetCRIBinDir()` 推导隔离路径并对参数引号转义（不再静默回退宿主机 `/etc/crictl.yaml`）；收敛 Worker 端口预检为 `10248`/`10250`/`10256`、`ss` 探测改为 `ss -Htnl` 并在缺工具时输出 `WARN`；`upgrade.go` 远程 `kubeadm` 入口统一包裹 `withCRIBinPath`；补齐相关边界单元测试。 |
| `pkg/runtime/kubernetes/{reset,isolated_cri_test}.go` | 2027-01-01 | 修复 `cleanKubernetesFiles` 中 `rm -rf /etc/cni` 删除 `/etc/cni/net.d` 目录节点本身导致宿主机 `containerd 2.x` 与隔离 `sealos-containerd` 因 CRI CNI conf dir inotify 监听异常退出的问题：改为仅清空 `/etc/cni/net.d` 目录内部文件而保留 `/etc/cni` 与 `/etc/cni/net.d` 目录本身，并在 `isolated_cri_test.go` 补充单元测试断言。 |
| `pkg/apply/processor/{install,mixed_arch_test}.go`, `pkg/types/v1beta1/{utils,mixed_arch_test}.go` & `pkg/runtime/kubernetes/{runtime,upgrade,upgrade_test}.go` | 2027-01-01 | 补齐混合架构集群 `RootfsImage` 平滑滚动升级能力并加固隔离运行时升级链路：`InstallProcessor` 放开混部 `RootfsImage`（保持拦截 `PatchImage` 与单命令多 `RootfsImage`），在 `PreProcess` 顶部即注册基于 `committed` 标志的回滚 `defer`（任一提前失败均清理本轮新增 Buildah 容器并按 `ClusterFile.GetCluster().Spec.Image` 回滚 `cluster.Spec.Image`、`cluster.Status.Mounts` 与 `NewMounts`，防止 `run.go` 预写入的被拒绝镜像污染 `Clusterfile`）；`inspectOrPullImageForArchs` 支持未缓存镜像按平台回退拉取并在失败时透传包装 `pullErr`；拉取挂载前对全部现有 `RootfsImage` 挂载执行 Fail-Closed semver 校验（拒绝跨主版本、降级、跨 minor 跳级，允许同版本重放）并强制探测填充全部节点（含独立 `registry`）`hostArchs`，按架构解析 digest 挂载并仅按显式白名单（`rootfsUpgradePreservedEnvKeys`）继承实例级环境变量，升级成功后原子替换并 best-effort 清理旧 rootfs Buildah 容器（兼容同 Tag `ForceOverride`）；`ReplaceRootfsImage` 按规范化架构分组替换并在跨架构操作机升级单架构 legacy 空 `Arch` 集群时归并至唯一显式目标架构组；`KubeadmRuntime.Upgrade` 补充主版本跨越校验并修正跨 minor 报错文案，`changeCRIVersion` 仅在 `/etc/image-cri-shim.yaml` 含遗留 `v1alpha2` 时才执行替换与重启，避免 `v1.34+` 节点无谓重启 `image-cri-shim`/`kubelet`。 |

## 构建与测试提醒

- 请勿在低配开发机直接执行 `go test` 或重型编译；相关构建与单元测试统一在高配独立构建机或 GitHub Actions 中执行（详见根目录 [`../AGENTS.md`](../AGENTS.md)）。
