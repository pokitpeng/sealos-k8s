# 非侵入式隔离运行时（`sealos-containerd`）与宿主机共存指南

> 本项目（`sealos-k8s`）默认全量采用**五独立隔离路径**部署 Kubernetes 专属的 `sealos-containerd` 运行时（类 K3s / RKE2 隔离架构），确保部署与卸载（`sealos reset`）均**零侵入、零冲突**于宿主机存量 Docker（`docker-ce`）、系统 `containerd.service`、宿主机 `/usr/bin/*` 与防火墙规则。

---

## 1. 五独立隔离架构与宿主机共存原理

| 维度 | 宿主机 Docker / 系统 containerd（严禁触碰） | `sealos-k8s` 隔离运行时（全量默认） | 环境变量 / 配置来源 |
| --- | --- | --- | --- |
| **二进制目录** | `/usr/bin/{containerd,runc,ctr,crictl,...}` | `/opt/sealos-cri/bin` | `SEALOS_SYS_CRI_BIN_DIR` |
| **Systemd 服务** | `docker.service` / `containerd.service` | `sealos-containerd.service` | `/etc/systemd/system/sealos-containerd.service` |
| **配置与证书目录** | `/etc/containerd/`、`/etc/docker/`、`/etc/crictl.yaml` | `/etc/sealos-containerd/config.toml`<br>`/etc/sealos-containerd/certs.d`<br>`/etc/sealos-containerd/crictl.yaml` | `SEALOS_SYS_CRI_CONFIG` |
| **数据目录** | `/var/lib/containerd`、`/var/lib/docker` | `/var/lib/sealos-containerd` | `criData`（支持 `--env criData=...` 覆写） |
| **State 与 Socket** | `/run/containerd/containerd.sock`<br>`/var/run/docker.sock` | `/run/sealos-containerd`<br>`/run/sealos-containerd/containerd.sock`<br>`/run/sealos-containerd/containerd-debug.sock` | `SEALOS_SYS_CRI_ENDPOINT` |

### 共存与无损清理机制

1. **独立的进程与 `PATH` 隔离**：`sealos-containerd.service` 启动时显式传入 `--config /etc/sealos-containerd/config.toml`，并在 Unit 内前置 `Environment="PATH=/opt/sealos-cri/bin:..."`，避免拉起宿主机旧版 `/usr/bin/runc` 或 `containerd-shim-runc-v2`。
2. **CLI 与 `sealctl` 显式透传**：`sealos` 优先读取 rootfs 内置的 `SEALOS_SYS_CRI_ENDPOINT` 与 `SEALOS_SYS_CRI_CONFIG`，在探测 `cgroup-driver` 时向 `sealctl cri cgroup-driver --short` 显式透传 `--socket-path` 与 `--config`（缺失时 Fail-Closed，绝不静默回退读取宿主机 `/etc/containerd/config.toml`）；`image-cri-shim` 与 `kubelet` 直接对接隔离 socket。
3. **精准冲突预检**：前置检查不再拦截宿主机存量 `docker`、`containerd.io`、`/var/run/docker.sock`；仅精准拦截 `sealos-containerd` / 旧 `kubelet` 残留、关键端口占用及与宿主机路由/Docker 网桥冲突的 CIDR 网段。
4. **无损 `sealos reset` 与节点本地 Install Manifest**：卸载集群时通过 `--cri-socket unix:///run/sealos-containerd/containerd.sock` 执行 `kubeadm reset`，并**仅清空 `/etc/cni/net.d` 内部配置文件而保留 `/etc/cni` 与 `/etc/cni/net.d` 目录节点本身**（防止宿主机 `containerd 2.x` 与隔离 `sealos-containerd` 因 CRI CNI conf dir inotify 监听目录被删而 fatal 退出）；随后由 `clean-containerd.sh` 以节点本地安装清单为唯一事实源执行隔离清理，**绝不触碰**宿主机 Docker、系统 `containerd.service`、`/etc/crictl.yaml` 以及系统 `/usr/bin/conntrack`：
   - **部署期所有权落盘（`/var/lib/sealos-k8s/cri-install.manifest`）**：`init-containerd.sh` 在创建或写入任何目标目录**之前**先判定各目录所有权，并以纯数据 `KEY=VALUE`（`SCHEMA_VERSION=1`，目录权限 `0700`、文件权限 `0600`，`mktemp` + `mv -f` 原子落盘）记录实际安装的二进制目录与精确文件清单（`CRI_BIN_FILES`）、专用父目录、配置目录（`config.toml`、`crictl.yaml`、`certs.d/<domain>:<port>/hosts.toml`）、数据目录（`criData`）、State/Socket 目录及 `OWNED` 标记（`1` 表示部署前目录不存在/完全为空或属于幂等重试；`0` 表示部署前宿主机该目录已有存量文件）。
   - **防路径漂移与命令注入免疫**：卸载期 `clean-containerd.sh` 严禁通过 `source`/`eval` 解析 manifest，仅以纯 Bash 逐行白名单读取。当外部传入的 `criData` 或 `SEALOS_SYS_CRI_*` 与节点本地 manifest 不一致（例如换机操作、手工清理或误传 `--env`）时，输出明确 `WARN` 并**忽略外部漂移路径**，严格按节点本地 manifest 清理；所有清理目标同时叠加词法规范化、`..` 路径穿越拦截、`realpath -m` 符号链接解析与系统关键目录黑名单（含 `/etc/systemd`、`/opt/cni`、`/etc/cni`、`/var/lib/cni`、`/var/lib/docker`、`/var/lib/containerd` 等）双保险。
   - **`OWNED=0` 精确文件级清理**：对于 `OWNED=1` 的隔离专用目录执行安全 `rm -rf`；对于 `OWNED=0` 的共享目录**严禁 `rm -rf` 整个目录**，仅精确删除 manifest 中登记的本脚本写入文件（如 `CRI_BIN_FILES`、`config.toml`、`crictl.yaml`、`hosts.toml`、socket 文件），并在子目录已清空时尝试 `rmdir`，完整保留宿主机原有业务文件（旧集群无 manifest 时平滑回退至环境变量 + 黑名单守卫逻辑）。
   - **隔离容器优雅清理、精准 Shim 及子进程树终止与倒序卸载挂载点**：由于 `sealos-containerd.service` 采用 `KillMode=process`，停服后可能遗留隔离 `containerd-shim-runc-v2` 进程、容器孤儿子进程（如忽略 `SIGTERM` 的进程）及其挂载点（如 `/run/sealos-containerd/.../shm`、`/run/sealos-containerd/.../rootfs`）。卸载按严格顺序执行：① 停服前仅使用隔离 `${CRI_BIN_DIR}/crictl`（绝不回退宿主机 `$PATH`）并显式指定 `--runtime-endpoint unix://${CRI_SOCK}` 优雅停止/删除隔离容器与 Pod Sandbox；② 停止并移除 `sealos-containerd.service`；③ 逐一读取 `/proc/[0-9]*/cmdline`（严禁 `pkill`/`killall`），精准识别 argv 归属本隔离实例且经 `realpath -m` 校验绝不命中宿主机 Docker / 系统 containerd 路径的 shim 进程，并递归遍历 `/proc/[0-9]*/stat` 收集其容器后代子进程树（排除 PID `1`、`$$` 及当前脚本祖先链，并对每个后代同样执行宿主机运行时路径守卫）；先向子进程树与隔离 shim 发送 `SIGTERM` 等待最多约 3s，对仍存活进程在发送每个 `SIGKILL` 前**就地**二次复核身份与 `/proc/<pid>/stat` 第 22 字段 `(pid, starttime)` 防止 PID 复用；④ 读取 `/proc/mounts`（解码八进制转义）并仅对隔离目录（`OWNED=0` 时仅限 `${CRI_STATE_DIR}/io.containerd.*`）按路径深度从长到短倒序执行 `umount`（失败时尝试 `umount -l`），任一挂载点卸载失败时跳过该目录 `rm -rf`；⑤ 仅当所有隔离目录均安全清理且无挂载/删除残留错误时才移除 `/var/lib/sealos-k8s/cri-install.manifest`，若出现卸载失败或 `Device or resource busy` 则保留 manifest 并返回非零，便于释放占用后重试。

---

## 2. 宿主机运维排障命令速查

为避免污染宿主机可能已有的 `/usr/bin/crictl` 与 `/etc/crictl.yaml`，`sealos-k8s` 将 `crictl` 与 `ctr` 安装在 `/opt/sealos-cri/bin`，并将独立配置文件放在 `/etc/sealos-containerd/crictl.yaml`。排障 Kubernetes 容器时请使用隔离工具和隔离 socket：

```bash
# 1. 查看 sealos-containerd 与 image-cri-shim 服务状态与日志
systemctl status sealos-containerd image-cri-shim kubelet
journalctl -u sealos-containerd -f

# 2. 使用隔离 crictl 查看 Pod / 容器 / 镜像（方式 A：指定独立配置文件）
/opt/sealos-cri/bin/crictl --config /etc/sealos-containerd/crictl.yaml ps -a
/opt/sealos-cri/bin/crictl --config /etc/sealos-containerd/crictl.yaml pods
/opt/sealos-cri/bin/crictl --config /etc/sealos-containerd/crictl.yaml images

# 3. 使用隔离 crictl（方式 B：显式指定 endpoint 参数）
/opt/sealos-cri/bin/crictl \
  --runtime-endpoint unix:///run/sealos-containerd/containerd.sock \
  --image-endpoint unix:///var/run/image-cri-shim.sock \
  info

# 4. 如需在当前 Shell 会话中临时简化命令，可设置别名（不改宿主机全局文件）
alias kcrictl='/opt/sealos-cri/bin/crictl --config /etc/sealos-containerd/crictl.yaml'
alias kctr='/opt/sealos-cri/bin/ctr --address /run/sealos-containerd/containerd.sock -n k8s.io'

# 使用 kctr 查看 k8s.io 命名空间下的镜像与任务
kctr images ls
kctr tasks ls
```

> **注意**：直接执行宿主机的 `docker ps` 或 `ctr`（默认指向 `/run/containerd/containerd.sock`）看到的是宿主机 Docker 工作负载，与 Kubernetes 隔离运行时完全互不影响。

---

## 3. 防火墙端口、资源预留与 CIDR 避让建议

### 3.1 防火墙放行端口清单（仅预检提醒，绝不自动关闭防火墙）

`sealos-k8s` 在预检阶段检测到宿主机开启 `firewalld` 或 `ufw` 时，仅输出 `WARN` 日志提醒放行端口，**绝不会自动停止、禁用或清空宿主机防火墙**（避免破坏宿主机存量 Docker / 业务安全规则）。

| 适用节点 | 协议 / 端口 | 用途说明 |
| --- | --- | --- |
| **Control Plane（Master）** | `TCP 6443` | Kubernetes API Server |
| **Control Plane（Master）** | `TCP 2379-2380` | etcd 服务端与节点间通信 |
| **Control Plane（Master）** | `TCP 10250-10259`（核心校验 `10248`/`10250`/`10251`/`10252`/`10256`/`10257`/`10259`） | `kubelet`、`kube-scheduler`、`kube-controller-manager`、`kube-proxy` |
| **Worker 节点** | `TCP 10248`, `TCP 10250`, `TCP 10256` | `kubelet` 健康检查/API 与 `kube-proxy` 健康检查 |
| **Worker 节点** | `TCP/UDP 30000-32767` | NodePort Services |
| **所有节点（CNI 按选型）** | Calico: `TCP 179` / `UDP 4789` / `IP-in-IP (proto 4)`<br>Flannel: `UDP 8472`<br>Cilium: `TCP 4240` / `UDP 8472` | 集群 Pod 跨节点网络通信 |
| **Registry / Master0 节点** | `TCP 5000`（或自定义 `registryPort`） | 离线内建 OCI Registry（`sealos.hub`） |

> 若 Master0 / Registry 节点的 `5000` 端口已被宿主机 Docker 容器占用，无需停服，直接在部署时通过 `--env registryPort=5001` 切换离线仓库端口即可。

### 3.2 CIDR 网段避让提示

`sealos-k8s` 预检会自动扫描所有目标节点的路由表与网卡/Docker 网桥网段（如 `docker0`、`br-*`、`eth0`），并与集群 `PodSubnet`（默认 `100.64.0.0/10`）、`ServiceSubnet`（默认 `10.96.0.0/22`）做重叠校验；一旦发现重叠将立即 Fail-Closed 拦截并指出具体冲突网段。

若宿主机位于 `100.64.0.0/10`（CGNAT / 云内网 / Tailscale）或自定义 Docker 网桥与默认网段重叠，可在 `Clusterfile` 中显式调整集群网段：

```yaml
apiVersion: kubeadm.k8s.io/v1beta4
kind: ClusterConfiguration
networking:
  podSubnet: 10.244.0.0/16
  serviceSubnet: 10.98.0.0/16
```

### 3.3 Swap 与 `systemReserved` 资源预留建议

- **Swap 处理**：`kubelet` 默认配置 `failSwapOn: true`，且 `kubelet-pre-start.sh` 会执行 `swapoff --all`。若宿主机存量业务依赖 Swap，建议提前评估或在生产节点保持关闭 Swap。
- **共存节点资源预留（`systemReserved` / `kubeReserved`）**：当宿主机同时运行存量 Docker 业务与 Kubernetes Pod 时，强烈建议在 `Clusterfile` 的 `KubeletConfiguration` 中为宿主机与 Docker 预留充足的 CPU / 内存资源，防止 K8s 工作负载抢占导致宿主机 Docker OOM：

```yaml
apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
systemReserved:
  cpu: "2"
  memory: "4Gi"
  ephemeral-storage: "10Gi"
kubeReserved:
  cpu: "1"
  memory: "2Gi"
  ephemeral-storage: "10Gi"
evictionHard:
  memory.available: "1Gi"
  nodefs.available: "10%"
```

### 3.4 宿主机内核参数（`sysctl`）基线与共存保护

为避免集群部署影响存量宿主机业务端口、大内存内核上限或上层节点治理组件（如 `99-*.conf` / `kongming-node-sysctl`），`sealos-k8s` 对宿主机 `sysctl` 落盘采用以下保护策略：

- **数字前缀规范与平滑兼容**：主配置文件命名为 `/etc/sysctl.d/90-sealos-k8s.conf`，排在发行版默认配置之后、低于 `99-*.conf` 上层治理配置；安装（`init-kube.sh`）与卸载（`clean-kube.sh`）时均会自动清理旧版遗留的 `/etc/sysctl.d/sealos-k8s.conf`，避免升级或卸载后出现双文件残留。
- **移除高风险端口段覆写**：不再设置 `net.ipv4.ip_local_port_range=1024 65535`，保留宿主机内核默认（通常为 `32768 60999`）或既有配置，防止临时出站端口抢占存量业务监听端口及 `30000-32767` NodePort 段。
- **5 项资源上限采用 `floor`（只升不降）幂等渲染**：对 `fs.inotify.max_user_instances`（`8192`）、`fs.inotify.max_user_watches`（`1048576`）、`fs.file-max`（`1048576`）、`vm.max_map_count`（`2147483642`）与 `net.core.somaxconn`（`65535`）5 项基线参数，安装期通过纯 Bash 任意精度非负整数比较探测宿主机 `/proc/sys` 当前值——仅当宿主机当前值**严格大于**目标基线时跳过写入（以注释记录，绝不降级大内存宿主机的现有高值），当宿主机当前值小于或等于目标值时均正常落盘，保证重复安装幂等且重启后不回退；`/proc/sys` 缺失或异常时安全回退写入基线值。

---

## 4. GPU 机器共存指南（宿主机已装驱动 + Docker `nvidia-container-runtime`）

在已安装 NVIDIA 驱动、且宿主机 Docker 已配置 `nvidia-container-runtime`（`/etc/docker/daemon.json`）的 GPU 服务器上部署 `sealos-k8s` 时，可通过 NVIDIA `gpu-operator` 将容器工具链**精确注入到隔离的 `sealos-containerd`**，完全不触碰宿主机 `/etc/containerd`、`/etc/docker` 或已安装的宿主驱动。

### 4.1 核心配置要点

1. **复用宿主机驱动**：设置 `driver.enabled=false`，防止 `gpu-operator` 覆盖或重启宿主机驱动，影响宿主机 Docker 中正在运行的 GPU 容器。
2. **仅配置隔离的 `sealos-containerd`**：通过 `toolkit.env` 显式指向 `sealos-containerd` 的配置文件与 socket，确保 `nvidia-container-toolkit` 只修改 `/etc/sealos-containerd/config.toml` 并仅通知 `/run/sealos-containerd/containerd.sock` 重载（绝不触碰宿主机 `/etc/containerd/config.toml` 或 `/etc/docker/daemon.json`）。
3. **版本兼容要求（containerd 2.x `version = 3` 配置格式）**：`sealos-k8s` 内置 `containerd 2.x` 并采用 `version = 3` TOML 配置结构（`[plugins.'io.containerd.cri.v1.runtime']`），因此**必须搭配支持 containerd v3 配置格式的较新版本 `gpu-operator` / `nvidia-container-toolkit`**（例如 `nvidia-container-toolkit >= v1.17.x`、`gpu-operator >= v24.9.x`）；过旧版本仅识别 containerd 1.x `version = 2`（`io.containerd.grpc.v1.cri`），可能导致运行时注入失败或破坏 `config.toml`。
4. **显式绑定 `RuntimeClass`**：设置 `CONTAINERD_RUNTIME_CLASS=nvidia`（可按需保持 `CONTAINERD_SET_AS_DEFAULT=false` 或 `true`；若只希望需要 GPU 的 Pod 使用 `nvidia` 运行时，推荐 `CONTAINERD_SET_AS_DEFAULT=false` 并在 Pod 中指定 `runtimeClassName: nvidia`）。

### 4.2 标准 Helm 部署示例

```bash
helm upgrade --install gpu-operator nvidia/gpu-operator \
  -n gpu-operator --create-namespace \
  --set driver.enabled=false \
  --set toolkit.enabled=true \
  --set "toolkit.env[0].name=CONTAINERD_CONFIG" \
  --set "toolkit.env[0].value=/etc/sealos-containerd/config.toml" \
  --set "toolkit.env[1].name=CONTAINERD_SOCKET" \
  --set "toolkit.env[1].value=/run/sealos-containerd/containerd.sock" \
  --set "toolkit.env[2].name=CONTAINERD_RUNTIME_CLASS" \
  --set "toolkit.env[2].value=nvidia" \
  --set "toolkit.env[3].name=CONTAINERD_SET_AS_DEFAULT" \
  --set "toolkit.env[3].value=false"
```

若使用 Helm `values.yaml` 管理（推荐生产环境）：

```yaml
# gpu-operator-values.yaml
driver:
  enabled: false

toolkit:
  enabled: true
  env:
    - name: CONTAINERD_CONFIG
      value: /etc/sealos-containerd/config.toml
    - name: CONTAINERD_SOCKET
      value: /run/sealos-containerd/containerd.sock
    - name: CONTAINERD_RUNTIME_CLASS
      value: nvidia
    - name: CONTAINERD_SET_AS_DEFAULT
      value: "false"
```

### 4.3 共存验证清单

部署完成后，在 GPU 节点上验证宿主机 Docker 与 Kubernetes 均能正常调用 GPU 且互不干扰：

```bash
# 1. 验证宿主机 Docker 的 GPU 运行时未被修改且正常工作
docker run --rm --gpus all nvidia/cuda:12.4.1-base-ubuntu22.04 nvidia-smi

# 2. 验证 /etc/docker/daemon.json 与宿主机 /etc/containerd 未被篡改
ls -la /etc/sealos-containerd/config.toml /etc/docker/daemon.json

# 3. 验证 Kubernetes 节点已正确上报 GPU 资源
kubectl get nodes -o custom-columns=NAME:.metadata.name,GPUS:.status.allocatable.'nvidia\.com/gpu'

# 4. 在 Kubernetes 中调度测试 Pod（当 CONTAINERD_SET_AS_DEFAULT=false 时指定 runtimeClassName: nvidia）
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: Pod
metadata:
  name: gpu-coexist-smoke
spec:
  restartPolicy: Never
  runtimeClassName: nvidia
  containers:
    - name: cuda
      image: nvidia/cuda:12.4.1-base-ubuntu22.04
      command: ["nvidia-smi"]
      resources:
        limits:
          nvidia.com/gpu: 1
EOF
```

> **提示**：同一张物理 GPU 卡如同时被宿主机 Docker 容器与 Kubernetes Pod 争用显存，可能导致 OOM。建议在共存节点通过 `NVIDIA_VISIBLE_DEVICES`（Docker 侧）或 MIG / 物理卡分组做好设备隔离规划；若需搭配多卡 NUMA 亲和性优化，可同时参考 [`docs/numa-topology.md`](./numa-topology.md)。
