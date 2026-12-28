# 离线安装

在不能访问互联网的 Kubernetes 集群里安装平台。安装包包含全部镜像、两个 Helm chart、命令行工具 `ontoctl`、示例本体和本文。

<!-- `make test-offline` 在没有外网的 k3s 里依次执行本文的 bash 代码块。其他代码块用别的标记，不会执行。 -->

## 需要准备

| | 要求 |
| :--- | :--- |
| 集群 | Kubernetes 1.30 以上，**linux/amd64** 或 **linux/arm64** 节点，有默认存储类。试用至少 4 核、8 GB 内存、60 GB 磁盘 |
| 安装机器 | 能访问集群的 Linux，已装 `kubectl`、`helm`、`curl` |
| 域名与证书 | 登录服务和控制台各一个内网域名，以及浏览器信任的证书 |
| 客户端浏览器 | 控制台与三个独立业务应用（`web/console`、`web/enterprise-workbench`、`web/mro-app`、`web/supply-chain-app`）统一要求 **Chromium 111+**（Chrome 111+、Edge 111+ 及 Chromium 111+ 内核的信创浏览器）、Firefox 128+ 或 Safari 16.4+；所有字体已本地自托管在前端离线包内（零外部 CDN / Google Fonts 请求），内核低于要求时自动显示内置浏览器升级提示页（`browser-support.js`） |

PostgreSQL（含 PostGIS、pgvector）、OpenFGA、Temporal 和对象存储可以用包里的 `ontology-dependencies` chart 安装。它们**各只有一个副本，也不备份**，适合试用和可以停机的小规模部署；正式环境请使用自己的高可用服务，并按[备份与恢复](https://github.com/z-fenix/ontology-go/blob/main/docs/backup-and-restore.md)设置备份。

不在包里的：OpenSearch（不装时用 PostgreSQL 检索）、模型服务、集群本身。地图的在线底图需要外网，离线时自动改用内置的经纬网格。独立的 `ontology-pipeline-runner` 镜像已在构建期预置 DuckDB 离线扩展（`httpfs`、`postgres`、`mysql`、`iceberg`、`avro`），运行时无需外网下载。

## 1. 下载并核对

在能上网的机器上，按目标集群 CPU 架构（`amd64` 或 `arm64`）从[发布页](https://github.com/z-fenix/ontology-go/releases)下载对应的 `ontology-offline-<版本>-<arch>.tar`、`.tar.sha256` 和 `.tar.sigstore.json`，用 [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) 确认它由本仓库的发布流水线生成（以下以 `amd64` 为例，ARM64 集群替换为 `arm64`）：

```sh
sha256sum -c ontology-offline-0.4.0-amd64.tar.sha256
cosign verify-blob ontology-offline-0.4.0-amd64.tar --bundle ontology-offline-0.4.0-amd64.tar.sigstore.json \
  --certificate-identity https://github.com/z-fenix/ontology-go/.github/workflows/release.yml@refs/tags/v0.4.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

把 `.tar` 带进内网，解开并核对每个文件：

```bash
tar xf ontology-offline-*.tar
cd ontology-offline-*/
sha256sum -c SHA256SUMS >/dev/null
export PATH=$PWD/bin:$PATH
```

## 2. 导入镜像

两种方式选一种。

**没有内部镜像仓库**：在**每个节点**上以 root 执行，直接导入节点的 containerd（自动识别 k3s）：

```bash
./load-images.sh
```

**有内部镜像仓库**：在装有 Docker 的机器上执行一次，后面两条 `helm install` 都加上 `--set imageRegistry=registry.internal:5000`。仓库需要登录时先 `docker login`，并设置 chart 的 `imagePullSecrets`。

```sh
./load-images.sh --registry registry.internal:5000
```

## 3. 生成密钥

```bash
kubectl create namespace ontology
kubectl config set-context --current --namespace=ontology

random() { head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
database=$(random)
kubectl create secret generic ontology-secrets \
  --from-literal=POSTGRES_PASSWORD="$database" \
  --from-literal=ONTO_DB_DSN="postgres://onto:$database@ontology-dependencies-postgres:5432/ontology?sslmode=disable" \
  --from-literal=ONTO_S3_ACCESS_KEY=ontology \
  --from-literal=ONTO_S3_SECRET_KEY="$(random)" \
  --from-literal=ONTO_IAM_MASTER_KEY="$(random)" \
  --from-literal=ONTO_IAM_SERVICE_TOKEN="$(random)" \
  --from-literal=ONTO_SECRETS_MASTER_KEY="$(random)" \
  --from-literal=ONTO_PIPELINE_RUNNER_TOKEN="$(random)" \
  --from-literal=ONTO_FUNCTION_RUNTIME_TOKEN="$(random)" \
  --from-literal=ONTO_MCP_CONFIRM_SECRET="$(random)" \
  --from-literal=ONTO_IAM_BOOTSTRAP_ADMIN=admin \
  --from-literal=ONTO_IAM_BOOTSTRAP_ADMIN_PASSWORD="Aa1-$(random)"
```

**另外保管 `ONTO_IAM_MASTER_KEY` 和 `ONTO_SECRETS_MASTER_KEY`**：丢了它们，登录和已存的密钥无法恢复。

## 4. 安装依赖

用自己的 PostgreSQL、OpenFGA、Temporal 和对象存储时跳过这一步，把上面的 `ONTO_DB_DSN`、S3 密钥和下面的地址换成自己的，并建好存储桶。

```bash
helm install ontology-dependencies charts/ontology-dependencies-*.tgz \
  --set existingSecret=ontology-secrets --wait --timeout 10m
```

把权限模型写入 OpenFGA，并记下它的编号。示例的模型包含平台自己需要的全部类型；以后在它的基础上加入你的本体需要的类型，再执行一次：

```bash
kubectl port-forward service/ontology-dependencies-openfga 18080:8080 >/dev/null &
until curl -sf http://127.0.0.1:18080/healthz >/dev/null; do sleep 1; done
ontoctl fga init examples/enterprise-agent --fga-url http://127.0.0.1:18080 \
  --model examples/enterprise-agent/openfga-model.json >openfga.env
kill %%
. ./openfga.env
kubectl patch secret ontology-secrets --type merge \
  -p "{\"stringData\":{\"ONTO_FGA_STORE_ID\":\"$ONTO_FGA_STORE_ID\",\"ONTO_FGA_MODEL_ID\":\"$ONTO_FGA_MODEL_ID\"}}"
```

## 5. 安装平台

把域名换成自己的。`ontology-tls` 是用证书建的 TLS Secret（`kubectl create secret tls`）。要在浏览器里上传和下载附件，还要给对象存储一个浏览器能访问的地址，填在 `storage.s3.publicEndpoint`。

```bash
cat >values.yaml <<'YAML'
secrets:
  existingSecret: ontology-secrets
security:
  iamPublicUrl: https://iam.ontology.internal
  consoleUrl: https://console.ontology.internal
ingress:
  enabled: true
  hosts:
    iam: iam.ontology.internal
    console: console.ontology.internal
  tls:
    - secretName: ontology-tls
      hosts: [iam.ontology.internal, console.ontology.internal]
storage:
  s3:
    endpoint: http://ontology-dependencies-objects:9000
config:
  ontologies: [enterprise_agent] # 索引器、权限同步和自动化处理的本体；这里是第 7 步的示例
  temporal:
    hostport: ontology-dependencies-temporal:7233
  fga:
    url: http://ontology-dependencies-openfga:8080
YAML
helm install ontology charts/ontology-[0-9]*.tgz -f values.yaml --timeout 10m
kubectl rollout status deployment/ontology-iam --timeout 10m
```

自动化规则、回写投递、定时管道、邮件/飞书/钉钉通知和审计冷归档由 `automate` 组件执行，它默认关闭。用到任何一项，就在 `values.yaml` 里加上 `components.automate.enabled: true`。控制台从 `security.consoleUrl` 登录，通知里的链接也指向它。

## 6. 给平台服务一个令牌

服务用它读取本体。以第一个管理员登录并签发（有效期一年，到期前重做这一步）：

```bash
secret() { kubectl get secret ontology-secrets -o "jsonpath={.data.$1}" | base64 -d; }
kubectl port-forward service/ontology-iam 18087:8087 >/dev/null &
until curl -sf http://127.0.0.1:18087/healthz >/dev/null; do sleep 1; done
access=$(curl -sSf http://127.0.0.1:18087/api/v1/iam/auth/login -H 'Content-Type: application/json' \
  -d "{\"username\":\"admin\",\"password\":\"$(secret ONTO_IAM_BOOTSTRAP_ADMIN_PASSWORD)\"}" |
  sed 's/.*"access_token":"\([^"]*\)".*/\1/')
service=$(curl -sSf http://127.0.0.1:18087/api/v1/iam/account/pats -H "Authorization: Bearer $access" -H 'Content-Type: application/json' \
  -d '{"name":"platform-services","scopes":["openid","profile","groups","ontology:read","ontology:write"],"expiresInDays":365}' |
  sed 's/.*"token":"\([^"]*\)".*/\1/')
kill %%
kubectl patch secret ontology-secrets --type merge -p "{\"stringData\":{\"ONTO_OMS_TOKEN\":\"$service\"}}"
kubectl rollout restart deployment --selector app.kubernetes.io/instance=ontology
kubectl rollout status deployment --selector app.kubernetes.io/instance=ontology --timeout 10m
```

打开控制台，用 `admin` 和下面的密码登录，**修改密码**，再从 Secret 中删除 `ONTO_IAM_BOOTSTRAP_ADMIN` 和 `ONTO_IAM_BOOTSTRAP_ADMIN_PASSWORD`：

```bash
secret ONTO_IAM_BOOTSTRAP_ADMIN_PASSWORD
```

## 7. 试一下

发布一个示例本体，新建一张服务工单：

```bash
export ONTO_TOKEN=$service
kubectl port-forward service/ontology-oms 18081:8080 >/dev/null &
kubectl port-forward service/ontology-action-api 18082:8081 >/dev/null &
until curl -sf http://127.0.0.1:18081/healthz >/dev/null && curl -sf http://127.0.0.1:18082/healthz >/dev/null; do sleep 1; done
ontoctl publish examples/enterprise-agent --oms http://127.0.0.1:18081 --git-commit example
curl -sSf http://127.0.0.1:18082/api/v1/ontologies/enterprise_agent/actions/createServiceTicket/apply \
  -H "Authorization: Bearer $service" -H 'Content-Type: application/json' -d '{"parameters":{"title":"离线安装验证"}}'
```

## 升级

下载新版本的包，重做第 1、2 步，再执行 `helm upgrade`（依赖和平台各一次，参数与安装时相同）。升级前先备份，并阅读[升级说明](https://github.com/z-fenix/ontology-go/blob/main/docs/upgrading.md)。
