# 发布

推送版本标签后，[发布流水线](../.github/workflows/release.yml)自动完成全部测试、构建、签名和发布。普通提交和 PR 只构建和测试，不发布任何东西。

| 产物 | 位置 |
| :--- | :--- |
| 10 个双架构镜像（`linux/amd64`、`linux/arm64`） | `ghcr.io/z-fenix/ontology`、`ontology-pipeline-runner`、`ontology-migrate`、`ontology-runtime-{python,typescript}`、`ontology-web-{console,mro,supply-chain,enterprise-workbench}`、`ontology-postgres` |
| 2 个 Helm chart | `oci://ghcr.io/z-fenix/charts/ontology`、`oci://ghcr.io/z-fenix/charts/ontology-dependencies`（PostgreSQL、OpenFGA、Temporal、对象存储各一个副本，供试用） |
| 双架构离线安装包 | GitHub 发布页的 `ontology-offline-<版本>-amd64.tar` 与 `ontology-offline-<版本>-arm64.tar`，见[离线安装](offline-installation.md) |

镜像、chart 和离线包的版本号都来自 `deploy/helm/*/Chart.yaml`，程序报告的版本也是它（`ontoctl version`）。标签与它不一致时，流水线在发布前失败。

## 版本号

标签是 `v主.次.补丁`。`v1.0.0` 之前，次版本可以包含不兼容的变化，补丁版本只修复问题。需要使用者处理的变化都写进[升级说明](upgrading.md)。候选版本写作 `v0.4.0-rc.1`，在 GitHub 上标为预发布，升级测试不以它为起点。

## 发布一个版本

1. 用一个 PR 把 `deploy/helm/ontology/Chart.yaml` 和 `deploy/helm/dependencies/Chart.yaml` 的 `version` 与 `appVersion` 改成新版本，并整理[升级说明](upgrading.md)。
2. 合并后在 `main` 上打标签并推送：

   ```sh
   git tag -a v0.4.0 -m v0.4.0
   git push origin v0.4.0
   ```

3. 流水线依次：核对版本号 → 运行 CI 的全部检查（含升级测试）→ 发布镜像和 chart 并签名 → 用刚发布的镜像制作离线包，在没有外网的集群里装一遍 → 创建 GitHub 发布页。

中途失败时重新运行即可，同一版本会被覆盖。发布页一旦创建，这个版本就不能再改，有问题请发布新版本。

新增镜像或 chart 后，第一次发布完要确认不登录也能拉取；拉取不到时，在 GitHub 的 Packages 页面把它改为公开。`v0.3.0` 的 9 个镜像和 2 个 chart 均可直接拉取；`v0.4.0` 新增 `ontology-pipeline-runner` 镜像，发布后请同样设为公开。

## 升级测试

`TestUpgrade`（`internal/e2e/upgrade_test.go`）在 CI 中运行。它用上一个正式版本的程序建库、发布三个示例并写入数据，再迁移到当前版本，检查：

- 迁移后、换程序前，旧版服务仍能读写；
- 换成当前版本后，对象、权限过滤、登录、待审批的申请和场景都与升级前一致，动作可以继续执行；
- 再次同步源数据、发布新版示例后，人工修改仍在。

起点是当前提交之前最近的正式版本标签；还没有正式版本时是 `a154a31`。本机运行：`make dev-up` 后执行 `make test-upgrade`。

## 核对签名

镜像和 chart 由流水线以 GitHub 身份签名（cosign，无需密钥），镜像还附有 SBOM 和构建来源：

```sh
cosign verify ghcr.io/z-fenix/ontology:0.4.0 \
  --certificate-identity https://github.com/z-fenix/ontology-go/.github/workflows/release.yml@refs/tags/v0.4.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
docker buildx imagetools inspect ghcr.io/z-fenix/ontology:0.4.0 --format '{{ json .SBOM }}'
docker buildx imagetools inspect ghcr.io/z-fenix/ontology:0.4.0 --format '{{ json .Provenance }}'
```
