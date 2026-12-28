# 信创多架构交付与商用密码应用安全性评估（密评）手册

> 本文档面向政企、央国企、航空制造、能源与金融等信创合规场景，提供 `ontology-go` 在国产 CPU（鲲鹏 / 飞腾 / 龙芯 / 海光 / 兆芯）、国产操作系统（统信 UOS / 麒麟 KylinOS）离线部署、双模国密算法（SM2 / SM3 / SM4 / TLCP）启用、零停机密钥轮换迁移与商用密码应用安全性评估（GB/T 39786-2021）的完整工程交付手册。

---

## 1. 国产化硬件与操作系统适配矩阵

`ontology-go` 主仓库所有服务端与命令行二进制（`oms`、`iam-service`、`action-service`、`query-service`、`indexer`、`fga-sync`、`automate-service`、`agent-service`、`workbench-service`、`graphql-gateway`、`mcp-server`、`recovery`、`ontoctl`）均严格遵守 **纯 Go 零 CGO（`CGO_ENABLED=0`）** 编译约束，不依赖宿主机 `glibc` 版本，可直接静态运行于主流国产 CPU 与操作系统。

| 维度 | 型号 / 发行版 | 目标架构 | 构建方式 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| **x86_64 信创芯片** | 海光（Hygon）、兆芯（Zhaoxin） | `linux/amd64` | `docker buildx bake` / `make build` | 完整支持全部 10 个容器镜像（含 `pipeline-runner`）与离线安装包 |
| **ARM64 信创芯片** | 鲲鹏（Kunpeng 920）、飞腾（Phytium） | `linux/arm64` | `make build-arm64` / `ARCH=arm64 make offline-package` | 全量双架构 CI 验证，含 `postgres:19`（PostGIS 3 + pgvector + pgBackRest）与 `pipeline-runner` |
| **LoongArch64 芯片** | 龙芯（Loongson 3A5000 / 3C5000） | `linux/loong64` | `make build-loong64`（CI 强制编译守门） | 主仓全量服务端与 `ontoctl` 100% 原生静态编译；`pipeline-runner`（DuckDB CGO）若需运行可部署于 `arm64`/`amd64` 算力节点或仅启用主仓纯 Go 数据管道 |
| **国产操作系统** | 统信 UOS V20 Server、银河麒麟 KylinOS V10 SP3 | `amd64` / `arm64` / `loong64` | 离线 tarball + 静态二进制 / 容器镜像 | 支持 `systemd` 原生进程托管、Docker CE、Rootless Podman 与离线 k3s / Kubernetes 集群 |

### 离线构建与交叉编译验证命令

```bash
# 1. 验证主仓纯 Go 零 CGO 多架构原生静态编译（含龙芯 loong64）
make build-arm64
make build-loong64

# 2. 构建 amd64 / arm64 离线完整交付包（含镜像、Helm Chart、ontoctl 与 SHA256SUMS）
ARCH=arm64 make docker-build offline-package
# 产物: dist/ontology-offline-<version>-arm64.tar 及 .sha256
```

离线集群导入与断网安装步骤详见 [docs/offline-installation.md](offline-installation.md)。

---

## 2. 数据库、对象存储与容器底座选型对照

| 底座组件 | 生产推荐底座 | 国产替代 / 兼容选型说明 |
| :--- | :--- | :--- |
| **核心关系与空间数据库** | PostgreSQL 19 + PostGIS 3.7 + pgvector + pgBackRest（官方双架构 `deploy/dev/postgres.Dockerfile`） | **KingbaseES V9（PostgreSQL 兼容模式） / OpenGauss（PG 模式）**：需核验 `ENABLE/FORCE ROW LEVEL SECURITY`、`current_setting('app.current_org_id', true)`、`pg_advisory_xact_lock`、PostGIS `GEOGRAPHY(Point, 4326)` / `GEOMETRY` 及 `BEFORE TRUNCATE` 语句级触发器支持；若目标库未提供 `pgvector`，向量检索可切换至独立 OpenSearch 集群，空间属性需保留原生 PostGIS 扩展。 |
| **对象存储（S3）** | RustFS / MinIO（支持 `amd64`/`arm64` 及国密接入网关） | 兼容任何标准 S3v4 协议对象存储（含华为云 OBS、杉岩/宏杉/XSKY 企业对象存储），支持独立 WORM 合规冷归档桶（`ONTO_AUDIT_ARCHIVE_S3_BUCKET`）。 |
| **容器运行时与编排** | containerd / Docker / Rootless Podman / Kubernetes / k3s | 函数容器托管支持无 K8s 的 `DockerDriver`（兼容 Rootless Podman 非 Root 只读零出网沙箱）与 `KubernetesDriver`（基于 `k8s.io/client-go` 最小权限编排）。 |
| **外部数据源与数仓** | PostgreSQL / MySQL / SQL Server / ClickHouse / Kafka / S3 Parquet / SFTP / REST | 全部基于纯 Go 零 CGO 驱动，可直接对接国产分析型与交易型数据源（TiDB / OceanBase MySQL 模式 / ClickHouse / Dameng REST 网关）。 |

---

## 3. 双模国密算法架构（`ONTO_CRYPTO_PROFILE`）

`ontology-go` 引入纯 Go 零 CGO 商用密码库 `github.com/emmansun/gmsm`，通过部署级环境变量 **`ONTO_CRYPTO_PROFILE`** 在国际标准算法与国密商用密码之间平滑切换：

- **`ONTO_CRYPTO_PROFILE=standard`**（默认值，向后兼容存量部署）
- **`ONTO_CRYPTO_PROFILE=gm`**（启用国密 SM2 / SM3 / SM4 全栈基线；服务启动时自动执行 GM/T 0028 算法上电自检）
- **Fail-Closed 守门**：若配置任何非法值（如拼写错误），所有微服务与 `recovery` 工具在 `config.MustLoad` 启动阶段即拒绝启动并退出（Exit Code `2`），绝不静默降级。

### 算法对照表

| 安全能力域 | 标准模式（`standard`） | 国密模式（`gm`） | 国标 / 密评依据 |
| :--- | :--- | :--- | :--- |
| **静态密钥与凭据加密**（IAM 签名私钥、MFA 种子、IdP 密钥、租户密钥库 `oms.tenant_secret`、函数令牌） | `AES-256-GCM`（密文版本前缀 `v1:`，兼容无前缀历史密文） | `SM4-GCM`（128 位密钥经 SM3-KDF 从 32 字节主密钥派生，密文版本前缀 `gm1:`） | GB/T 32907-2016 |
| **不可篡改审计哈希链**（`iam.audit_log`、`oms.secret_audit`、`iam.checkpoint_event`、`audit.read_log`） | `SHA-256`（行标记 `hash_alg='SHA256'`） | `SM3`（行标记 `hash_alg='SM3'`）；验链器逐行按 `hash_alg` 自动分发，支持历史 SHA-256 链与新 SM3 链连续无断点核验 | GB/T 32905-2016 |
| **合规回执与归档清单**（冷归档 Parquet 回执、物理擦除回执、组织清退回执、合规导出 ZIP） | `SHA-256` 摘要 + `signature.sig`（`RS256`/`ES256`） | `SM3` 摘要（保留 `SHA-256` 兼容字段） + `signature.sm2`（`SM2-with-SM3` 分离签名） | GB/T 32905 + GB/T 32918 |
| **资产包离线交付签名（`.ontopkg.tar.gz`）** | `ed25519` + `SHA-256` 规范化 `manifest.json` 摘要（`signature.json`） | `sm2-sm3`（`SM2-with-SM3`，`SM3` 规范化 `manifest.json` 摘要，受 `ONTO_CRYPTO_PROFILE=gm` 自动设为默认） | GB/T 32918 / GM/T 0009-2023 |
| **身份令牌（JWT / OIDC）签名与 JWKS 验签** | `RS256`（默认）/ `ES256` | `SM2`（`sm2p256v1` 曲线，JWK `kty="EC", crv="SM2", alg="SM2"`，`SM2-with-SM3` 64 字节 R\|\|S 签名）；全栈 `internal/auth` JWKS 验证器原生同时验证 `RS256`、`ES256` 与 `SM2` | GB/T 32918.2-2016 / GM/T 0009-2023 |
| **传输层加密（入口网关）** | TLS 1.3（`TLS_AES_256_GCM_SHA384`） | **TLCP 双证书**（SM2 签名证书 + SM2 加密证书）+ TLS 1.3 自适应双协议（Tongsuo / BabaSSL Nginx） | GM/T 0024-2023 |
| **算法上电自检** | 启动参数校验 | 启动自动运行 `sm2.SelfTest()`、`sm3.SelfTest()`、`sm4.SelfTest()`，并在控制台合规中心实时展示状态 | GM/T 0028-2014 |

---

## 4. `standard` → `gm` 零停机切换与双向回切 SOP

存量运行于 `standard` 模式的集群无需停机、无需清空数据库或重新录入密钥，可按以下 5 步平滑升级至 `ONTO_CRYPTO_PROFILE=gm`（反向回切至 `standard` 步骤完全对称）：

### 步骤 1：应用数据库迁移 `000072`

迁移 `000072_crypto_profile_and_sm_audit.up.sql` 仅对 4 张审计账本与 3 张回执表执行元数据级 `ADD COLUMN IF NOT EXISTS hash_alg TEXT NOT NULL DEFAULT 'SHA256'`，无锁表风险且不触发不可变行级触发器：

```bash
# Helm 升级会自动执行 migrate Job，或本地/离线手工执行
migrate -path migrations -database "$ONTO_DB_DSN" up
```

### 步骤 2：开启 `ONTO_CRYPTO_PROFILE=gm` 并滚动发布服务

在 Helm `values.yaml` 中设置：

```yaml
security:
  cryptoProfile: "gm"
```

或在环境变量中配置 `ONTO_CRYPTO_PROFILE=gm`（若同时轮换 32 字节主密钥，将旧主密钥填入 `ONTO_IAM_MASTER_KEY_PREVIOUS` 与 `ONTO_SECRETS_MASTER_KEY_PREVIOUS`）。

- 服务重启后立即执行 SM2/SM3/SM4 上电自检；
- 既有 `v1:` 与无前缀 `AES-256-GCM` 密文仍可自动识别解密（同时累加 `onto_crypto_legacy_key_decrypts_total` 观测指标）；
- 新写入的审计记录自动使用 `SM3` 并标记 `hash_alg='SM3'`，既有 `SHA256` 历史行继续无缝通过连续链核验。

### 步骤 3：零停机轮换存量密文为 `SM4-GCM`（`gm1:`）

运行 `recovery rotate-keys` 事务性批处理工具，先预检待重加密行数，再在线完成全量 `v1:` → `gm1:` 重加密：

```bash
# 1. 预检（只读，不修改任何数据）
ONTO_CRYPTO_PROFILE=gm \
ONTO_DB_DSN="$ONTO_DB_DSN" \
ONTO_IAM_MASTER_KEY="$ONTO_IAM_MASTER_KEY" \
ONTO_SECRETS_MASTER_KEY="$ONTO_SECRETS_MASTER_KEY" \
./bin/recovery rotate-keys --scope all --dry-run

# 2. 执行全量零停机重加密（覆盖 iam.signing_key、iam.user.mfa_secret_enc、iam.identity_provider.secret_enc、oms.tenant_secret）
ONTO_CRYPTO_PROFILE=gm \
ONTO_DB_DSN="$ONTO_DB_DSN" \
ONTO_IAM_MASTER_KEY="$ONTO_IAM_MASTER_KEY" \
ONTO_SECRETS_MASTER_KEY="$ONTO_SECRETS_MASTER_KEY" \
./bin/recovery rotate-keys --scope all

# 3. 核验确认 legacyEncrypted.total == 0
ONTO_CRYPTO_PROFILE=gm ./bin/recovery check
```

> 若业务需要双向回切至 `standard`，只需将 `ONTO_CRYPTO_PROFILE=standard` 并再次运行 `recovery rotate-keys --scope all`，即可将所有 `gm1:` 密文安全重加密回 `v1:`（`AES-256-GCM`）。

### 步骤 4：零停机轮换 IAM JWT 签名密钥为 `SM2`

调用密钥轮换接口（或在控制台「统一身份与权限 → 签名密钥」点击轮换，留空 `alg` 在 `gm` 模式下自动选择 `SM2`）：

```bash
curl -s -X POST "$IAM_URL/api/v1/iam/keys/rotate" \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"alg":"SM2"}'
```

- 新签发的 Access Token / ID Token 立即切换为 `alg: "SM2"`（`SM2-with-SM3`）；
- 旧 `RS256` 密钥自动转为 `VERIFY_ONLY` 状态并继续保留在 `/.well-known/jwks.json`，确保全集群在途会话零中断；
- 全栈下游微服务（`oms`、`query-service`、`action-service`、`agent-service`、`graphql-gateway`、`mcp-server`、`workbench-service`）通过 `internal/auth` 自动拉取并验签 `SM2` JWK。

### 步骤 5：离线合规包导出与独立验签

在控制台「合规治理中心 → 审计导出」或调用 `POST /api/v1/iam/compliance/export` 导出审计 ZIP 包（`gm` 模式下自动生成 `SM3` 摘要与 `signature.sm2` 分离签名），并通过 `ontoctl` 离线独立核验：

```bash
# 导出平台公钥集（离线交付给外部审计方或密评机构）
curl -s "$IAM_URL/.well-known/jwks.json" -o trusted-jwks.json

# 完全离线校验：文件摘要、清单 SM3/SHA256、4 条审计哈希链、SM2 分离签名与受信任 JWKS 公钥绑定
ontoctl compliance verify-bundle compliance-audit-default-20261224.zip --jwks trusted-jwks.json
```

---

## 5. 传输层国密 TLCP（GM/T 0024）双证书网关配置

传输层采用入口网关终结国密 TLCP 双证书连接（签名证书 `sign.crt/sign.key` + 加密证书 `enc.crt/enc.key`），并支持与国际 TLS 1.3 自适应双协议并存（国密浏览器如 360/奇安信/红莲花走 `ECC-SM2-SM4-GCM-SM3`，常规浏览器平滑协商 TLS 1.3）。

平台控制台与三个独立业务应用（`web/console`、`web/enterprise-workbench`、`web/mro-app`、`web/supply-chain-app`）统一支持的浏览器基线：

- **Chromium 111+**（Chrome 111+、Edge 111+ 以及内核为 **Chromium 111** 及以上的国产信创浏览器）；
- **Firefox 128+**、**Safari 16.4+**；
- 四个前端应用使用的界面与等宽字体（`IBM Plex`、`Source Sans 3 / Source Code Pro`、`Barlow / B612 Mono`、`Archivo / JetBrains Mono`）均已通过 `@fontsource/*` 打包在离线静态资源内，断网环境下**零外部 CDN / Google Fonts 请求**。

> **信创浏览器内核注意事项**：同一品牌浏览器不同发行版的底层内核差异较大，选型时请以 `navigator.userAgent` / 关于页面中的实际 Chromium 内核版本为准，切勿只看浏览器自身版本号。
> - **360 安全浏览器信创版（常见存量版本基于 Chromium 95 内核）**低于 Chromium 111 最低要求，不支持直接加载新版前端，访问时会自动触发内置 `browser-support.js` 升级提示页（标明当前检测内核与最低要求，并提供一键复制地址以便切换浏览器），绝不静默降级至破损页面。
> - 信创终端请选用 **Chromium 111 及以上内核**的政企浏览器版本（如奇安信可信浏览器、红莲花安全浏览器或统信 UOS 浏览器的 Chromium 111+ 版本），并确保处于**“极速模式”**（禁止以 IE 内核“兼容模式”打开）。上线前请在目标终端的实际浏览器版本上完成最终冒烟验收。

### 方式 A：独立 Tongsuo / BabaSSL Nginx 网关

使用仓库预置模板 [deploy/xinchuang/tlcp-nginx.conf.tmpl](../deploy/xinchuang/tlcp-nginx.conf.tmpl)：

```bash
export ONTO_SERVER_NAME="ontology.xinchuang.local"
export ONTO_IAM_UPSTREAM="127.0.0.1:8087"
export ONTO_OMS_UPSTREAM="127.0.0.1:8080"
export ONTO_QUERY_UPSTREAM="127.0.0.1:8082"
export ONTO_ACTION_UPSTREAM="127.0.0.1:8081"
export ONTO_GRAPHQL_UPSTREAM="127.0.0.1:8084"
export ONTO_MCP_UPSTREAM="127.0.0.1:8083"
export ONTO_AGENT_UPSTREAM="127.0.0.1:8089"
export ONTO_WORKBENCH_UPSTREAM="127.0.0.1:8088"
export ONTO_CONSOLE_UPSTREAM="127.0.0.1:5174"

envsubst < deploy/xinchuang/tlcp-nginx.conf.tmpl > /etc/nginx/conf.d/ontology-tlcp.conf
nginx -t && nginx -s reload
```

### 方式 B：Kubernetes Helm 一键生成 TLCP 网关配置

1. 创建双证书 Secret（含 SM2 签名证、SM2 加密证及可选国际 TLS 证书）：

```bash
kubectl create secret generic ontology-tlcp-certs -n ontology \
  --from-file=sign.crt=./sm2_sign.crt \
  --from-file=sign.key=./sm2_sign.key \
  --from-file=enc.crt=./sm2_enc.crt \
  --from-file=enc.key=./sm2_enc.key \
  --from-file=tls.crt=./rsa_tls.crt \
  --from-file=tls.key=./rsa_tls.key
```

2. 启用 Helm `tlcp` 与 `security.cryptoProfile=gm`：

```bash
helm upgrade --install ontology deploy/helm/ontology -n ontology \
  --set secrets.existingSecret=ontology-secrets \
  --set security.cryptoProfile=gm \
  --set security.iamPublicUrl=https://ontology.xinchuang.local/iam \
  --set tlcp.enabled=true \
  --set tlcp.serverName=ontology.xinchuang.local \
  --set tlcp.secretName=ontology-tlcp-certs
```

Helm 将自动生成 `<release>-tlcp-nginx` ConfigMap（完整映射集群内 IAM/OMS/Query/Action/GraphQL/MCP/Agent/Workbench/Console 服务地址及 SSE 透传配置），可直接挂载至企业标准 Tongsuo / BabaSSL Nginx Ingress 网关容器的 `/etc/nginx/conf.d/tlcp.conf`。

---

## 6. 外置信封加密 KMS 与国产硬件密码机（HSM）HTTP 网关对接

除本地 32 字节主密钥模式（`ONTO_KMS_PROVIDER=local`，默认值）外，`ontology-go` 在保持 100% **纯 Go 零 CGO（`CGO_ENABLED=0`）** 与跨架构交付的前提下，提供可插拔**每记录独立 DEK 信封加密（Envelope Encryption）**，可直接对接 HashiCorp Vault Transit 引擎或符合国密 SDF/SKF 标准的国产硬件密码机（三未信安、卫士通、江南天安、渔翁等）HTTP 代理网关。

### 6.1 环境变量与安全约束

| 环境变量 | 说明 | 默认值 / 约束 |
| :--- | :--- | :--- |
| `ONTO_KMS_PROVIDER` | 信封 KEK 后端：`local`、`vault_transit`、`http_kms` | 默认 `local`；非法值启动即 fail-closed 退出 |
| `ONTO_KMS_ENDPOINT` | Vault 或密码机 HTTP 网关地址（`https://...`） | `vault_transit` / `http_kms` 时必填 |
| `ONTO_KMS_KEY_ID` | Vault Transit 密钥名或硬件密码机主密钥槽位标识 | `vault_transit` / `http_kms` 时必填 |
| `ONTO_KMS_TOKEN` | Vault `X-Vault-Token` 或网关 `Authorization: Bearer` 凭据 | Helm 通过 `secretKeys` 精确挂载，绝不全量暴露 |
| `ONTO_KMS_MOUNT` | Vault Transit 挂载路径 | 默认 `transit` |
| `ONTO_KMS_CA_CERT` | 自定义根 CA 证书文件路径或内联 PEM（用于企业私签/密码机网关证书校验） | 可选；强制 TLS 1.2+ |
| `ONTO_KMS_FALLBACK_PROVIDER` | 双向回切 `kms1:` → `local` 时用于解包存量 DEK 的临时回退后端 | 仅在回切轮换期间配置 |

### 6.2 信封密文格式与硬件密码机 HTTP 网关契约

- **信封格式**：每条敏感记录（IAM 签名私钥、MFA 种子、IdP 密钥、`oms.tenant_secret`）在内存中生成独立随机 32 字节 DEK，调用外部 KMS/密码机加密封装 DEK，数据载荷本地仍严格按 `ONTO_CRYPTO_PROFILE` 使用 `AES-256-GCM`（`v1:`）或 `SM4-GCM`（`gm1:`）加密，并立即清零内存 DEK：
  ```text
  kms1:<base64url(wrappedDEK)>:<v1|gm1>:<nonce+ciphertext>
  ```
- **HashiCorp Vault Transit 契约（`ONTO_KMS_PROVIDER=vault_transit`）**：
  - 封装：`POST {endpoint}/v1/{mount}/encrypt/{keyId}`（Header `X-Vault-Token`，Body `{"plaintext":"<base64>"}` → `{"data":{"ciphertext":"vault:v1:..."}}`）
  - 解封：`POST {endpoint}/v1/{mount}/decrypt/{keyId}`（Body `{"ciphertext":"vault:v1:..."}` → `{"data":{"plaintext":"<base64>"}}`）
- **国产硬件密码机 HTTP 代理网关契约（`ONTO_KMS_PROVIDER=http_kms`）**：
  - 封装：`POST {endpoint}/v1/wrap`（Header `Authorization: Bearer <token>`，Body `{"keyId":"<id>","plaintext":"<base64(32B DEK)>"}` → `{"wrappedKey":"<opaque>"}`）
  - 解封：`POST {endpoint}/v1/unwrap`（Body `{"keyId":"<id>","wrappedKey":"<opaque>"}` → `{"plaintext":"<base64(32B DEK)>"}`）
- **Fail-Closed 保障**：外部 KMS 或硬件密码机不可达、鉴权失败或返回非 2xx 时，加解密一律直接报错失败，绝不静默回退到本地主密钥。

### 6.3 本地主密钥 ↔ 硬件密码机信封零停机双向迁移

```bash
# 1. 本地 v1:/gm1: 平滑升级至硬件密码机信封加密（kms1:...:gm1:）
ONTO_CRYPTO_PROFILE=gm \
ONTO_KMS_PROVIDER=http_kms \
ONTO_KMS_ENDPOINT="https://hsm-gateway.corp.internal:8443" \
ONTO_KMS_KEY_ID="sm4-hsm-slot-01" \
ONTO_KMS_TOKEN="$HSM_GATEWAY_TOKEN" \
ONTO_KMS_CA_CERT="/etc/ssl/certs/hsm-ca.pem" \
ONTO_DB_DSN="$ONTO_DB_DSN" \
ONTO_IAM_MASTER_KEY="$ONTO_IAM_MASTER_KEY" \
ONTO_SECRETS_MASTER_KEY="$ONTO_SECRETS_MASTER_KEY" \
./bin/recovery rotate-keys --scope all

# 2. 反向迁移（kms1: 回切至本地 gm1:/v1:）
ONTO_CRYPTO_PROFILE=gm \
ONTO_KMS_PROVIDER=local \
ONTO_KMS_FALLBACK_PROVIDER=http_kms \
ONTO_KMS_ENDPOINT="https://hsm-gateway.corp.internal:8443" \
ONTO_KMS_KEY_ID="sm4-hsm-slot-01" \
ONTO_KMS_TOKEN="$HSM_GATEWAY_TOKEN" \
ONTO_DB_DSN="$ONTO_DB_DSN" \
ONTO_IAM_MASTER_KEY="$ONTO_IAM_MASTER_KEY" \
ONTO_SECRETS_MASTER_KEY="$ONTO_SECRETS_MASTER_KEY" \
./bin/recovery rotate-keys --scope all
```

---

## 7. 商用密码应用安全性评估（密评 / GB/T 39786-2021）对照表

| 密评评测层面 | 核心评测指标 | `ontology-go` 对应实现与核验证据 |
| :--- | :--- | :--- |
| **网络与通信安全** | 通信实体身份鉴别、通信数据机密性与完整性 | 入口网关启用 GM/T 0024 TLCP 双证书（`ECC-SM2-SM4-GCM-SM3`），配合 `deploy/xinchuang/tlcp-nginx.conf.tmpl` 与 Helm `tlcp-configmap.yaml`；审计 SIEM 外推支持 RFC 5424 Syslog over TLS 1.2+/1.3 与 HMAC-SM3 加签 Webhook。 |
| **应用与数据安全 — 身份鉴别** | 采用商用密码技术保证登录用户身份真实性 | IAM 支持 `SM2`（`sm2p256v1`）JWT/OIDC 令牌签发、TOTP MFA、企业 SAML 2.0 SP 与 OIDC 联邦，以及 Argon2id 抗暴力破解口令保护。 |
| **应用与数据安全 — 重要数据存储机密性** | 密钥、凭据、MFA 种子等核心敏感数据加密存储 | `ONTO_CRYPTO_PROFILE=gm` 下统一采用 `SM4-GCM`（`gm1:`）；支持 `ONTO_KMS_PROVIDER=vault_transit|http_kms` 将每记录随机 DEK 交由外置 KMS 或硬件密码机封装（`kms1:`）。 |
| **应用与数据安全 — 审计与重要数据完整性** | 防止审计记录被非授权篡改与删除，支持不可否认性 | 4 张核心审计账本与 3 张合规回执表均启用数据库 `BEFORE UPDATE/DELETE/TRUNCATE` 防篡改触发器与 `SM3` 链式摘要（`hash_alg='SM3'`）；支持实时 SIEM 外推至独立 SOC；合规导出包内置 `SM2-with-SM3` 分离签名（`signature.sm2`）并支持 `ontoctl compliance verify-bundle --jwks` 离线独立验签。 |
| **密钥管理与应急处置** | 密钥全生命周期保护、定期轮换与平滑迁移 | 支持外置 KMS/硬件密码机信封加密、双代本地主密钥零停机轮换、`recovery rotate-keys` 在线双向重加密（`v1:`/`gm1:` ↔ `kms1:`）、IAM JWT 签名密钥在线轮换（`ACTIVE` → `VERIFY_ONLY`）与上电自检（GM/T 0028）。 |
| **合规可视化观测** | 算法基线与外推状态透明可审 | `GET /api/v1/iam/compliance/crypto-profile` 与控制台「合规治理中心 → 读操作审计与四账本核验」实时展示当前密码基线（`standard` / `gm`）、KMS/密码机信封状态、自检状态、各账本 `SHA256`/`SM3` 分布与实时 SIEM 外推游标健康度。 |

---

## 8. `.ontopkg.tar.gz` 资产包国密 `sm2-sm3` 签名与零信任验签 SOP

为保障跨环境/跨网闸交付本体应用包（`.ontopkg.tar.gz`）的来源真实性与防篡改完整性，`ontology-go` 在保持纯 Go 零 CGO 的前提下提供 **Ed25519（国际）** 与 **`sm2-sm3`（GB/T 32918 / GM/T 0009 国密）** 双轨分离签名（嵌入归档内 `signature.json`）。当 `ONTO_CRYPTO_PROFILE=gm` 时，`ontoctl package keygen` 默认签发 `sm2-sm3` 密钥对。

### 8.1 离线密钥生成、签发与本地独立验签

```bash
# 1. 生成国密 SM2-SM3 资产包签发密钥对（私钥 0600，公钥 SPKI PEM 0644）
ontoctl package keygen --alg sm2-sm3 \
  --out-priv release-sm2.priv.pem \
  --out-pub  release-sm2.pub.pem

# 2. 导出并直接签名本体应用包（或对既有归档执行 ontoctl package sign）
ontoctl package export examples/ontology \
  --out mro-1.0.0.ontopkg.tar.gz \
  --name aviation-mro --version 1.0.0 \
  --sign-key release-sm2.priv.pem

# 3. 离线独立验签（强制校验 SHA-256 文件摘要 + SM2-with-SM3 规范化清单签名 + 公钥钉扎）
ontoctl package verify mro-1.0.0.ontopkg.tar.gz --pub release-sm2.pub.pem
```

### 8.2 生产 OMS 强制验签与零写入推广预检

在生产集群 Helm `values.yaml` 中开启强制公钥钉扎（未签名、篡改签名或非信任公钥签署的包在发布、安装、升级与回滚时均严格 fail-closed 返回 `403 PACKAGE_SIGNATURE_INVALID`）：

```yaml
security:
  cryptoProfile: "gm"
  packageVerifyMode: "required"          # optional（默认，仍拒收篡改）| required（强制受信任公钥）
  packageTrustedPubkeys: |
    -----BEGIN PUBLIC KEY-----
    ...（填入 release-sm2.pub.pem 内容，可连续粘贴多个 PEM 块）...
    -----END PUBLIC KEY-----
```

升级推广前可调用零写入只读预检接口 `POST /api/v1/ontologies/{ont}/packages/preflight`（或在控制台「本体应用包市场」点击「跨环境推广预检」），一次性确认签名信任状态、SemVer 依赖计划、必填参数绑定、资产所有权冲突与破坏性模式 Diff。
