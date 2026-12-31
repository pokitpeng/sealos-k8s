# 默认内置 kubelet NUMA TopologyManager 基线

> 适用版本：CLI `v0.1.0-rc.1` 及以上版本。

---

## 默认配置

从 **`v0.1.0-rc.1`** 起，CLI 默认生成的 `KubeletConfiguration` 已内置以下 NUMA 拓扑管理推荐基线：

```yaml
topologyManagerPolicy: best-effort
topologyManagerScope: container
topologyManagerPolicyOptions:
  prefer-closest-numa-nodes: "true"
```

---

## 适用场景与设计收益

- **多卡 GPU / RDMA 节点优化**：在多卡、多 NUMA 的 GPU/RDMA 节点上，kubelet 会优先将同一容器的 CPU、内存与设备（GPU / NIC）对齐到同一个或拓扑距离最近的 NUMA 节点，显著降低跨 NUMA 访存与 PCIe 通信开销。
- **不阻断普通 Pod 准入**：采用 `best-effort` 策略，即使节点无法满足最优拓扑对齐，也不会拒绝 Pod 调度与启动。
- **单 NUMA 节点零副作用**：在普通单 NUMA 节点上该配置无任何负面影响，可安全作为统一集群基线。

---

## 旧版 Kubernetes（`< v1.28.0`）自动兼容

`prefer-closest-numa-nodes` 策略选项自 Kubernetes `v1.28.0` 起引入。若目标集群 Kubernetes 版本 `< v1.28.0`：

- CLI 会在配置定稿、渲染与升级阶段**自动剥离** `prefer-closest-numa-nodes`（当 `topologyManagerPolicyOptions` 变为空 map 时自动置为 `nil`），同时保留 `topologyManagerPolicy` 与 `topologyManagerScope`。
- 避免旧版 kubelet 在启动校验阶段因不识别该字段而失败。

---

## 通过 `Clusterfile` 显式覆盖

用户配置**始终优先**于内置默认值。在 `Clusterfile` 中追加 `KubeletConfiguration` 文档即可显式覆盖任意字段，例如在严格绑核场景下切换为 `single-numa-node` 或关闭 `prefer-closest-numa-nodes`：

```yaml
apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
topologyManagerPolicy: single-numa-node   # 可选：none / best-effort / restricted / single-numa-node
topologyManagerScope: pod                 # 可选：container / pod
topologyManagerPolicyOptions:
  prefer-closest-numa-nodes: "false"
```

使用方式示例：

```bash
sealos apply -f Clusterfile
```

---

## 相关文档

- 返回项目主页：[`README.md`](../README.md)
- 上游源码改动记录：[`cli/UPSTREAM.md`](../cli/UPSTREAM.md)
