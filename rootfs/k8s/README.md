# Kubernetes Rootfs Layer (`rootfs/k8s/`)

本目录改编自上游 [`labring-actions/runtime`](https://github.com/labring-actions/runtime)（Apache License 2.0，基线 commit `ac453ddb30234dbec93005e97c08a8b7b55dbba9`），面向 `sealos-k8s` 独立维护的 Kubernetes `v1.34` / `v1.35` / `v1.36` 离线集群镜像。

## 现代版本适配要点

- 移除 kubelet 已废弃/删除的命令行参数（`--container-runtime=remote`、`--pod-infra-container-image`、`--runtime-request-timeout`、`--container-runtime-endpoint`、`--image-service-endpoint`），统一由 `KubeletConfiguration`（`/var/lib/kubelet/config.yaml`）配置。
- `sysctl` 配置改为写入 `/etc/sysctl.d/90-sealos-k8s.conf` drop-in 文件（排在发行版默认配置之后、低于 `99-*.conf` 上层治理配置，并在安装/卸载时自动清理遗留的 `sealos-k8s.conf`），兼容无 `/etc/sysctl.conf` 的现代 Linux 发行版；已移除高风险的 `net.ipv4.ip_local_port_range=1024 65535`，补齐 `fs.inotify.max_user_instances` / `fs.inotify.max_user_watches` 等 5 项资源上限基线，并在安装期对这 5 项采用只升不降（`floor`）的幂等渲染逻辑，避免降级大内存或存量宿主机已有配置。
- `image-cri-shim` 显式依赖 `containerd.service`，启动后等待 CRI shim socket 就绪，并支持无密码仓库模式。
- 端口检查优先使用 `lsof`，在未安装 `lsof` 的节点自动回退至 `ss`。
