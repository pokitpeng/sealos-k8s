# Sealos CLI (`cli/`)

本目录预留用于存放集群生命周期管理工具（`sealos` CLI）源码。

## 下一阶段接入计划（Phase 2 / 路线 B）

下一阶段将通过 `git sparse-checkout` 从上游仓库 [`labring/sealos`](https://github.com/labring/sealos) 的 `v5.2.0` 基线标签引入 `lifecycle/` 子目录至本目录，并完成以下工作：

1. 保留原始目录归属与版权信息，确保符合 [`../LICENSE.md`](../LICENSE.md)（Sealos Sustainable Use License v1.0）要求。
2. 在修改上游代码时添加清晰的修改声明（Modified Notice）。
3. 梳理独立 Go 模块构建方式，针对 `containerd 2.x`、`cgroup v2` 及 Kubernetes `v1.34` / `v1.35` / `v1.36` 进行兼容性验证与按需适配。

## 许可证提示

- 本目录引入自 `labring/sealos@v5.2.0` 的源码及衍生修改受根目录 [`LICENSE.md`](../LICENSE.md)（**Sealos Sustainable Use License v1.0**）约束。
- 仅限**内部业务使用**或**个人非商业使用**，禁止向第三方提供云服务/托管服务或进行商业分发。

## 构建与测试提醒

- 请勿在低配本地 `vmware` 宿主机直接执行 `go test` 或重型编译；相关构建与单元测试统一在远程 `km-test-gpu` 或 GitHub Actions 中执行（详见根目录 [`AGENTS.md`](../AGENTS.md)）。
