# Kubernetes Rootfs Layer (`rootfs/k8s/`)

本目录改编自上游 [`labring-actions/runtime`](https://github.com/labring-actions/runtime)（Apache License 2.0，基线 commit `ac453ddb30234dbec93005e97c08a8b7b55dbba9`），面向 `sealos-k8s` 独立维护的 Kubernetes `v1.34` / `v1.35` / `v1.36` 离线集群镜像。

## 现代版本适配要点

- 移除 kubelet 已废弃/删除的命令行参数（`--container-runtime=remote`、`--pod-infra-container-image`、`--runtime-request-timeout`、`--container-runtime-endpoint`、`--image-service-endpoint`），统一由 `KubeletConfiguration`（`/var/lib/kubelet/config.yaml`）配置。
- `sysctl` 配置改为写入 `/etc/sysctl.d/` drop-in 文件，兼容无 `/etc/sysctl.conf` 的现代 Linux 发行版。
- `image-cri-shim` 显式依赖 `containerd.service`，启动后等待 CRI shim socket 就绪，并支持无密码仓库模式。
- 端口检查优先使用 `lsof`，在未安装 `lsof` 的节点自动回退至 `ss`。
