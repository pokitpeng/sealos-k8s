# AGENTS.md — sealos-k8s 仓库维护规范

本文件定义了在 `sealos-k8s` 仓库中开展开发、维护与自动化协作的统一规则。任何贡献者及 AI Agent 在本仓库内工作时必须严格遵守以下约束。

---

## 1. 仓库定位与目录职责

`sealos-k8s` 是一个独立社区维护的 Kubernetes 离线集群交付 Monorepo，采用**路线 B**（后续收编 `labring/sealos@v5.2.0` 的 `lifecycle/`），首批聚焦 Kubernetes `v1.34`、`v1.35`、`v1.36` 及 `containerd 2.x` + `cgroup v2`。

| 目录 / 文件 | 职责说明 |
| --- | --- |
| `cli/` | 存放后续以 `sparse-checkout` 引入的 `labring/sealos@v5.2.0` `lifecycle/` 源码及适配改动 |
| `rootfs/k8s/` | Kubernetes `v1.34` / `v1.35` / `v1.36` 集群镜像（rootfs）构建定义与 `Kubefile` |
| `rootfs/containerd/` | `containerd 2.x`、`runc`、`crictl` 及 `cgroup v2` 配置层构建定义 |
| `rootfs/registry/` | 离线内建 OCI Registry 组件构建定义 |
| `addons/` | 按需保留的常用集群插件离线镜像定义（参考 `labring-actions/cluster-image`） |
| `scripts/` | 基于 `versions.yaml` 的上游下载、构建、校验与发布脚本 |
| `versions.yaml` | 仓库统一版本清单与镜像仓库配置（Single Source of Truth） |
| `.github/workflows/` | GitHub Actions 自动化 CI/CD 流水线 |

---

## 2. 路线 B 许可证与合规边界

本仓库同时包含两种上游许可协议，必须严格区分并保持合规：

1. **严禁修改、删减或覆盖根目录许可证文件**：
   - `LICENSE.md`：原样保留自 `labring/sealos@v5.2.0/LICENSE.md`（Sealos Sustainable Use License v1.0）。
   - `LICENSE-APACHE-2.0`：原样保留自 `labring-actions/runtime/main/LICENSE`（Apache License 2.0）。
2. **`cli/` 目录受 Sealos Sustainable Use License v1.0 约束**：
   - 仅限内部业务使用或个人非商业使用；**禁止**将其用于向第三方提供任何公有云、私有云或托管服务，也**禁止**任何商业分发。
   - 任何对 `cli/` 中上游文件的修改，必须保留原有版权与许可头，并在修改处或目录文档中提供清晰的修改说明（Modified Notice）。
3. **`rootfs/`、`addons/`、`scripts/` 遵循 Apache-2.0**：
   - 借鉴或迁移自 `labring-actions/runtime` 与 `labring-actions/cluster-image` 的文件必须保留必要的上游归属与许可声明。
4. **品牌与归属清晰**：
   - 任何文档、镜像标签描述或发布说明均不得暗示本项目隶属于 `labring` 官方组织。

---

## 3. 计算资源与执行位置规范

本仓库涉及 Go 二进制编译、多架构容器镜像构建以及大体积 Kubernetes 离线包处理，对 CPU、内存与磁盘空间要求较高。为避免低配开发机出现 OOM 或磁盘耗尽，请遵循以下执行位置规范：

- **避免在低配开发机直接执行的重型操作**：
  - Go 单元测试（`go test`、`make test*`）及大型 Go 二进制重型编译；
  - 容器镜像 / 集群 rootfs 构建与打包（`docker build`、`buildx`、`buildah`、`sealos build`）；
  - 大体积上游离线包批量下载与解压打包。
- **常规开发机适合执行的操作**：
  - 代码/文档/YAML 编辑、Git 分支与本地提交操作、轻量 YAML/Shell 语法检查、轻量代码审查与静态检查。
- **重型任务推荐执行位置**：
  - **GitHub Actions（`.github/workflows/`）**：负责多架构（`amd64`/`arm64`）正式镜像构建、校验与向 `ghcr.io/pokitpeng/sealos-k8s` 发布。
  - **高配独立构建机 / 测试机**：在本地之外进行重型编译、单元测试与 OCI 镜像构建时，建议在独立的高配构建机上执行；同步代码或触发构建时，**严禁携带** `.env`、私钥（`*.key`、`*.pem`）、`kubeconfig`、Registry Token 等任何敏感文件，并排除 `.git` 与临时构建产物。

---

## 4. Git 工作流与安全边界

1. **严禁直接推送 `main` 分支**：
   - 所有改动必须在独立特性/修复分支（如 `feat/*`、`fix/*`、`chore/*`）上进行，经校验和评审后通过 Pull Request 合并至 `main`。
   - 除非收到用户明确指令，AI Agent **不得自行执行 `git push`**。
2. **严禁提交或同步敏感信息**：
   - 禁止将 `.env`、私钥（`*.key`、`*.pem`）、`kubeconfig`、GHCR/Docker Registry Token 等任何凭据提交到 Git 或同步至远程构建/测试环境。
3. **工作区边界**：
   - 仅限在当前仓库根目录内读写文件，严禁触碰仓库外的无关目录或宿主敏感文件。
4. **版本管理原则**：
   - 新增或升级 Kubernetes、containerd、runc、crictl、registry 版本时，必须先更新 `versions.yaml` 并注明核对日期与兼容说明，避免在脚本和 Workflow 中硬编码版本号。
