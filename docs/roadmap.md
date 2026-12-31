# 对标 Palantir Ontology：`ontology-go` 差距分析与演进路线图

> 本文档对照 Palantir Foundry Ontology（Object Storage V2 + Kinetic + AIP）盘点 `ontology-go` 的现状与差距，并固化 **架构边界、核心机制契约、已确认缺陷与三道交付门槛**。
>
> **评定基线**：首次评定 2026-12-17，提交 `0150e3b`；2026-12-18 安全修复合并后更新至 `43f9636`，第四节其余缺陷的修复合并后更新至 `0273682`。结论来自阅读代码，没有逐项运行验证。第四节各项都已对照代码复核；第一节矩阵与第七节复核结论中，未出现在第四节的内容来自代码审计，开工前需再确认。

---

## 一、 现状评定

**结论：现有功能已经可信，接下来补运维能力，再补功能差距。** 复核时最大的问题不是缺功能，而是一批功能已有界面和接口，却没有接通、结果不对，或绕过了权限；这些已在门槛一修复（2026-12-18）。

### 定位与完成标准

- **定位**：可私有化交付的商业产品，每个客户一套部署。
- **对标范围**：本体内核（对象、关系、动作、函数、权限）+ AIP + 应用搭建 + 单机规模的数据管道。
- **验收场景**：MRO（`examples/ontology`）、供应链（`examples/supply-chain`）、企业智能体（`examples/enterprise-agent`）三个示例。
- **完成标准**：同时满足以下三条才算“已具备”，否则一律记为“待完善”：
  1. 有真实后端并持久化，不依赖内置样例、浏览器本地存储或默认的模拟模式；
  2. 所有读写路径都执行权限；
  3. 有端到端测试，并在 CI 中运行。

### 分层能力对比矩阵

| 领域 | 较扎实的部分 | 缺失或待完善 | 归属 |
| :--- | :--- | :--- | :--- |
| **语义模型** | 标量、数组、`struct`、`geopoint`、`geoshape`、附件、向量、**一等 `mediaReference` 多模态引用属性（规则 `OT041`，对象/文档双层交集鉴权 `403 MEDIA_REFERENCE_ACCESS_DENIED`、`206` Range 流式媒体与 `409 MEDIA_DOCUMENT_REFERENCED` 擦除保护）**；**列级信封加密 `cipherChannels` / `cipher`（规则 `OT043`，`ENCRYPT`/`DECRYPT` 独立许可与单字段审计解密）**；共享属性；**安全裁剪派生属性与按页向量化托管函数派生属性 `derived.function`（规则 `OT044`，200 行批量求值、15s 权限隔离缓存与非静默 `__computeErrors`）**；**大表无锁分批 `transformProperty` 表达式迁移引擎（规则 `MG004` / `000094`）与零锁表 `renameObjectType` 对象类型重命名（规则 `MG005` / `000098`，保留物理存储表、`_edited_props`、别名注册表与全历史连续性）**；**跨本体联邦 `exports`/`imports` 与契约依赖图谱门禁（规则 `FD001`–`FD002` / `000096`）**；**HyperAuto 外部数据源自动发现与草稿分支一键引导建库（`ontoctl hyperauto`）**；多数据源融合绑定（`PRIMARY`/`ENRICHMENT` 优先级与属性级 `_edited_props` 保护）；对象化关系（`viaObjectType` 双向写与双层权限裁剪）；**全栈多态接口（多继承 DAG、协变收窄、多态 ObjectSet/Action/ObjectView/Workshop 绑定与跨层聚合，规则 `VW015`）**；声明式对象状态机 `stateMachine`（规则 `OT040` 与运行期非法状态转移 `409` 拦截）；7 层属性/列级血缘图谱与仅限草稿分支的 YAML 建模副驾驶（`403` 主干硬锁 + 编译器自检 2 轮修复 + 零自动落盘） | 暂无（已达成 1.1.0 闭环） | v1.1.0（已达成） |
| **对象集与查询** | 并交差与 `searchAround` 在 SQL 内执行；**零拷贝 OLAP 虚拟表联邦（`clickhouse`/`mssql` 5 方言 `RestrictedView` SQL 下推 + 平台托管 `iceberg` 无外网 DuckDB 沙箱直查，规则 `OT042`、`409 VIRTUAL_OBJECT_READ_ONLY` 与 fail-closed `audit.read_log(channel='virtual_table')`）**；时态 `asOf` 任意历史时间点查询与图谱遍历；**原生安全裁剪流程挖掘引擎（`POST /process/analyze`，自动聚合重命名前后 `obj.*__history` 状态转移频次、耗时瓶颈、变体路径与合规偏离）**；精确聚合、跨 1 跳单值外键关联属性 `groupBy` / `orderBy`（自动织入目标对象 OpenFGA/受限视图/Markings 谓词并兼容 CoW 沙箱）与高阶分析聚合（`countDistinct`、`percentile` P50/P90/P95/P99、`dateHistogram` 含 IANA 时区、`range` 数值区间桶，严格执行 `403 FIELD_NOT_PERMITTED`）；纯 Go 无状态时序公式引擎（`POST /timeseries/formula`）；Vertex CoW 沙箱图谱 What-If 级联推演（`POST /graph/propagate`）；无状态 GraphQL 网关全功能对齐；单对象历史回溯；可声明在线索引；无 `OFFSET` 稳定深翻页；永久可保存与共享对象集 | 暂无（已达成 1.1.0 闭环） | v1.1.0（已达成） |
| **检索** | 全文、向量与 RRF 混合检索；OpenSearch 与内置 `pgvector` 双后端安全裁剪动态分面（`facets`）、加密 `(score, pk)` 游标翻页（`pageToken` / `search_after`）、标准 HTTP 语义重排（`ONTO_RERANK_URL`，未配置严格报 `503 RERANK_NOT_CONFIGURED`）与 CoW 沙箱新建/修改/删除对象零污染实时融合检索；OpenSearch 蓝绿重建；控制台纯双语分面筛选侧栏与重排开关 | 暂无（已达成闭环） | 门槛四（已达成） |
| **数据接入** | PostgreSQL、MySQL、S3 Parquet、Kafka（Debezium）；游标只在数据提交后前移，中断后重读不丢不重；每批由多个事务同时写入（默认 4 个，积压时自动加到 8 个）；分批可续传全量同步（每批 5,000 行短事务提交、增量可见、崩溃/接管断点续传、`indexer.sync_epoch_pk` 租户 RLS 安全对账软删与防误删守门）；基于纯 Go 零 CGO `github.com/jackc/pglogrepl` 的可选 PostgreSQL 逻辑复制实时 WAL CDC（`syncMode: logical_replication`，未开启 `wal_level=logical` 时严格 fail-closed 报错绝不静默降级）；控制台纯双语同步水位、批次进度与 WAL 槽位/LSN 观测；提供可一键复现的增量同步吞吐压测工具（`cmd/seed incremental-bench` / `make loadtest-incremental-sync`） | 1000 万对象的增量同步达标：2026-12-23 至 24 全规模实测，每轮 1 万行（80% 更新、20% 新增），要求 p95 不超过 10 秒。修复增量查询、改成按批并由多个事务同时写入后，p95 从 20.1 秒降到 2.0 至 2.9 秒（三次），首次全量同步从约 75 分钟降到 11 分 39 秒。非专用机器，条件与数据见 [`loadtest/README.md`](../loadtest/README.md) | 门槛四（已达成） |
| **数据管道** | 独立 CGO `pipeline-runner` 进程（DuckDB v2.0.1，主仓零 CGO）与 Apache Iceberg v2（PostgreSQL SQL Catalog + S3）数据湖表；可视化 9 种算子 + 只读 DuckDB SQL 沙箱（`enable_external_access=false`）+ Python 函数容器 `@transform`（`JSON_BATCH` / ≥10k 行自动切换 `S3_PARQUET`）+ 管道 `AIP_LOGIC` 结构化 AI 推理节点（含批量并发、行级隔离与租户配额扣减）；直连 PG/MySQL/MSSQL/ClickHouse/S3/REST 外部连接器；**5 类数据源零行元数据 Schema Drift 预检（PG/MySQL/MSSQL/ClickHouse/S3 Parquet Footer）与高阶质检 `volumeDrift`/`numericBounds`/`customPredicate` + `BLOCK_DOWNSTREAM` 级联熔断器（规则 `HC005`、第 44 条告警 `OntologyDataHealthCircuitOpen` 与 HTTP 428 应急放行）**；数据集版本、分支隔离、Fast-Forward 合并（分叉报 `409 BRANCH_DIVERGED`）、回滚、不可变 Time-Travel 与 O(delta) 增量快照消费；CBAC Markings 拦截与等保三级 `audit.read_log` 读审计；异步并发池、心跳、取消与僵尸回收 | 暂无（50 GB 单机压测已于 2026-12-23 全规模通过：2.2 亿行、52.97 GiB，在 3 GB 内存上限内用时 11 分 14 秒；非专用机器，条件与数据见 [`pipeline-runner/README.md`](../pipeline-runner/README.md)） | v0.8.0（已达成） |
| **动作** | 跨对象事务、乐观锁、幂等键、Temporal 写回与补偿；**托管只读函数提交校验器（规则 `AT016`，`parameterErrors` 字段级表单标红与 fail-closed `503 VALIDATION_FUNCTION_UNAVAILABLE`）与对象级外部写回状态账本 `edits.object_writeback_status`（`000092`，Object 360°/Workshop 同步徽标与沙箱 `STAGED_IN_SCENARIO` 隔离）**；单次最多 1 万对象；动作撤销（严格乐观版本校验 `409 UNDO_CONFLICT`、管理员强制覆盖、外部写回补偿、`undoable: false` 与物理擦除墓碑拦截）；声明式与函数型 `createOrModifyObject`；单事务原子批量提交 `applyBatch(atomic: true)`；**可撤回延时定时动作（`scheduledAt` 审批通过后入队、幂等去重 `000093`、`GET/cancel` 管控与 MCP/GraphQL 齐备、到期二次权限/状态机/乐观锁重验 `FAILED_CONFLICT`）**；主数据实体可逆合并/解绑；动态级联与函数预填动作表单（规则 `AT021` 与 `/resolve-form`） | 暂无（已达成 GA 闭环） | v1.0.0（已达成） |
| **审批与场景** | 多级审批，禁止自批，**带时效与范围限定的审批代理委托（严禁自批与链式转委托，审计回执记录 `decidedBy`/`onBehalfOf`）**；场景提交同样走审批；写时复制沙箱、**多协作者共享、分支 Fork 与三方 Rebase（冲突检测 `409 SCENARIO_REBASE_CONFLICT`）**、多方案对比；全渠道通知中心（站内实时 SSE 收件箱、个人偏好、邮件 SMTP、飞书与钉钉加签机器人，全面接入动作/场景/智能体与工作流/本体变更提案四类审批、`notifyTo` 副作用与**逐收件人安全裁剪活文档定时水印订阅**，租户 RLS、出站白名单与死信重试完备） | 暂无（已达成闭环） | v0.8.0（已达成） |
| **函数** | 轻量无 K8s + 可选 K8s 三驱动容器托管控制面（`DockerDriver` 支持 Docker / Rootless Podman 非 Root 只读容器沙箱 + `--internal` 隔离桥接网络与 `docker-socket-proxy`，`KubernetesDriver` 基于官方纯 Go `k8s.io/client-go` 编排非 Root 只读 `Deployment`/`Service`/`Secret`/`NetworkPolicy`（函数只能访问平台的回调端口，不能访问外网、集群内其他服务和 DNS）与最小权限 Helm `Role`/`RoleBinding`，`ExternalDriver` 支持零特权外部托管）；统一 HTTP 容器协议覆盖 Go（`pkg/functionsdk` + `runtimes/go`）、TypeScript、Python，彻底移除 Go 进程内执行；不可变版本发布、`/healthz` + `/functions` 契约门禁、每包独立 AES-256-GCM 加密 Bearer 令牌与零停机轮换；1% 精度平滑灰度分流（Bresenham）、`HEADER`/`GROUP`/`BRANCH` 定向规则、分版本独立熔断器与故障自动回滚、温热备保留与秒级回滚；全局分支绑定与提案合并原子晋升；`ontoctl fn` CLI、OpenAPI、Prometheus 告警与 `web/console` 纯双语函数托管工作台 | 暂无（已达成闭环） | 门槛三（已达成） |
| **自动化** | 事件、对象集进出、阈值、时序与定时触发；**有序多步 `effects[]` 管线（`functionCall` -> `steps.<id>.output`、`action`/`notify`/`agentTask`、CEL `when`、`onError: ABORT\|CONTINUE`、`(runId, stepId)` 确定性幂等与断点死信重放，规则 `AU010`）**；**受管安全裁剪实时外推事件订阅 `eventSubscriptions`（规则 `ES001` / `000099`，绑定启用 `SERVICE` 主体实时执行 OpenFGA/受限视图/CBAC/列脱敏/Cipher 遮罩、不可见变更抑制、零泄漏 `REMOVED`、高敏 fail-closed `audit.read_log`、`ontoctl events` 与死信二次复核重放 `DROPPED_UNAUTHORIZED`）**；**PG 19 严格 RLS 静默冷却（`muteWindow`）与多副本 `FOR UPDATE SKIP LOCKED` 摘要汇聚（`digestWindow`）**；分区租约、防环、死信与指数退避自动重试工作器；对象集阈值触发 CEL AST → SQL `COUNT(*)` 下推；时序触发 HTTP/PG/MySQL 只读窗口聚合；控制台纯双语运维、事件订阅与定时动作面板 | 暂无（已达成 1.1.0 闭环） | v1.1.0（已达成） |
| **变更流程** | 变更提案全生命周期与**六项自动合并前门禁（语义编译/三方冲突/影响面与破坏性评估/OSDK 消费者兼容性 `sdk_consumer_compatibility`/AIP 评测回归 `aip_eval_regression`（`live` 缺密钥严格 `503 LLM_PROVIDER_NOT_CONFIGURED`）/独立评审批准）**；禁止自批、新提交自动失效历史批准、文件/行/资产锚定评论、破坏性变更 HTTP 428 强制确认与不可篡改检查点账本；**分支级五语言 OSDK 协同开发（预发布 SemVer `<ver>-branch.<slug>.v<head>` 与正式发版主干硬锁 `409 SDK_RELEASE_REQUIRES_MAIN`）**；按本体可配置主干保护策略（`OPTIONAL`/`PROTECTED`、角色分离与 `requireSdkCompat`/`evalGateMode`）；CoW 全局分支、统一 `global-diff`、三栏冲突解决器与单事务原子合入；`ontoctl proposal` 与 `ontoctl sdk --branch` CLI | 暂无（已达成闭环） | v0.9.0（已达成） |
| **安全治理** | 对象、属性、密级标记三层权限与对象级 `markingInheritance` / 行级 `writePolicy`（`OT038`）；**列级信封加密 Cipher 通道与独立加解密许可治理（`000091` / `OT043`）及七层对象访问权限诊断器（`POST /security/explain`、`ontoctl security explain`、控制台诊断台与 Object 360°「为何不可执行？」气泡）**；**Compass 8 级防成环文件夹树、祖先 CBAC Markings/密级单调并集继承、跨 7 类资产全链路强制鉴权（`internal/compassguard`）与 30 天软删回收站**；**`DomainMemory` CBAC 密级裁剪、人工核验流与强制 HTTP 428 物理擦除回执**；受限视图覆盖所有读取路径；令牌范围与应用本体范围；OIDC、标准 SAML 2.0 SP、LDAP、TOTP、403 自助 JIT 提权；全渠道读操作审计（`audit.read_log`）与高敏/全量 fail-closed；4 张审计账本微秒级 SHA-256 / SM3 混合可验哈希链与数据库行级/语句级防篡改、≥180 天留存；审计自动冷归档调度与物理擦除；双模国密商用密码基线（`ONTO_CRYPTO_PROFILE=standard\|gm`）、`.ontopkg.tar.gz` 双轨数字签名（`ed25519` / 国密 `sm2-sm3`、`ONTO_PACKAGE_VERIFY_MODE=required` fail-closed 与零写入推广预检）与可插拔外置信封加密 KMS/硬件密码机网关（`ONTO_KMS_PROVIDER=local\|vault_transit\|http_kms`）；实时审计 SIEM 流式外推（RFC 5424 Syslog TLS 与 HMAC-SHA256/SM3 Webhook）；标准 RFC 7643 / RFC 7644 SCIM 2.0 目录同步与完整 `api/openapi/iam.yaml` 契约守门 | 暂无（已达成 GA 闭环） | v1.0.0（已达成） |
| **AI** | **MCP 4 版本协议协商兼容与全能力对齐（`geoshape`、高阶分桶/百分位、时态 `asOf`、`timeseries_formula`、`media_reference_meta`、`process_analyze`、`workshop_saved_views_list`、`scheduled_actions_list`/`cancel` 含 Elicitation 确认）**、GraphQL 网关全能力对齐、会话与流式输出、LLM 配额账本、带引用的 RAG；一等可版本化 `AgentType` 元模型；**零 CGO 多模态视觉在环 AIP Logic 与 Agent（规则 `FT008`，双层权限交集图像注入与非可信视觉输入污点写降级审批围栏）**；Temporal 持久化智能体工作流引擎；**Workshop 嵌入式 `aip_agent` 强制 Scenario-First 沙箱优先决策与交互式「沙箱方案预览卡」（含 KPI 前后对比 Delta、整页切入沙箱预览与一键提交审批）**；独立模型评委打分（LLM-as-a-Judge）、生产在线抽样评测、人机反馈飞轮与**一等红队安全评测断言 `EvalCase.securityAssertions`（`replay`/`live` 双模真实穿透守门并联动提案第 6 门禁 `aip_eval_regression`）**；**PII 脱敏全阶段瀑布流执行追踪（`agent.execution_trace`/`execution_span`）与只读沙箱候选 Prompt/模型重放对比器**；四层提示词注入防护（直接拦截/间接 Nonce 隔离/污点写降级审批/金丝雀防泄密与 `agent.security_event` 审计账本） | 暂无（已达成 1.1.0 闭环） | v1.1.0（已达成） |
| **应用** | 一线运营门户（Carbon 风格角色裁剪工作空间）与控制台全局 `Cmd+K` 跨资产安全裁剪搜索（11 类资产深度跳转）；**`VisualWorkshopBuilder` 100% 组件覆盖（含 `quiver_card`/`pivot_table`/`object_list`/`aip_agent`/`process_flow` 可视化配置与无损双向 YAML 同步）**；多页面 Workshop 应用（`pages[]`、`tabs`/`sidebar` 导航、服务端聚合通用图表、零 `eval` 事件引擎、甘特图、`markdown_card`/`object_diff`（`VW012`）、`navigateApp`/`openActionDrawer`/`tree_table` 层次树表（`VW013`）、离线多图层空间态势地图 `spatial_map` / 一线 SLA 分诊队列 `operational_queue`（`VW014`）、**零缓存筛选书签 `workshop_saved_view`（`?savedView=<id>` 深链、按查看人实时求值与非阻塞陈旧属性提醒条）、参数化 `quiver_card` 嵌入控件（`VW015`）及交互式流程挖掘画布 `process_flow`（`VW016`）**）；OMS 应用/页面级权限强裁剪；Quiver 持久化共享看板；逐收件人安全裁剪活文档定时水印订阅；多模态 Media Sets（含一等 `mediaReference` 预览器）；**五语言最小权限 OSDK 2.0 全特性对齐（草稿分支预发布、多态接口、`mediaReference`、Cipher 审计解密、定时动作管控、外部写回状态、七层权限诊断与流程分析）**；三套示例完整验证 | 暂无（已达成 1.1.0 闭环） | v1.1.0（已达成） |
| **生产运维** | 核心 API、索引器与权限同步多副本零停机滚动升级、链路追踪、全服务 `/metrics`、44 条 Prometheus 告警规则与 Grafana 面板；持续备份、按时间点恢复与恢复演练；带版本号和签名的全栈 `linux/amd64` + `linux/arm64` 双架构镜像、CI 原生 `linux/loong64` 纯 Go 编译守门、GM/T 0024 TLCP 双证书网关模板、信创与密评/硬件密码机交付手册（`docs/xinchuang.md`）、自动化升级测试与离线安装包（Helm Chart `1.1.0`） | 暂无（已达成 1.1.0 闭环） | v1.1.0（已达成） |

**不算差距**：Palantir 的对象类型同样[只有一个主键属性](https://www.palantir.com/docs/foundry/object-link-types/create-object-type)，因此不做联合主键。

---

## 二、 架构边界与明确不做项

### 边界

1. **轻量运行内核**：`PostgreSQL（含 PostGIS + RLS）+ OpenSearch + S3 兼容对象存储`。目标是单本体 **1000 万活跃业务对象**。2026-12-19 在单机上实测，查询和动作延迟达标；对外引用这个数字时，要同时说明测试条件和限制（见 [`loadtest/README.md`](../loadtest/README.md)）。
2. **管道单机运行**：对齐 Palantir 的单机批处理模式（[Faster pipelines](https://www.palantir.com/docs/foundry/building-pipelines/create-faster-pipeline-pb)），支持批处理与增量，单次约 50 GB 以内。实时数据继续走 Kafka 变更同步。
3. **纯 Go，仅一处例外**：各服务保持零 JVM、零 CGO。只有管道执行进程允许使用 CGO，以便接入 DuckDB 官方 Go 客户端，并单独构建镜像。
4. **生产级多租户与单租户双模部署**：支持单客户独立部署，亦正式支持**生产级多租户（Multi-Tenant Production）**——涵盖 PostgreSQL 19 严格 RLS（`onto_tenant_rls`）并发隔离验证、租户级资源配额与 QPS 限流（`iam.organization_quota`、`429 TENANT_RATE_LIMITED` / `402 TENANT_QUOTA_EXCEEDED`）、组织专属 OIDC/SAML 2.0/LDAP 身份提供商与邮箱域名自动发现、`role-org-admin` 组织管理员委托，以及原子入驻/1 秒内冻结（`403 ORGANIZATION_SUSPENDED`）/恢复/HTTP 428 安全物理清退与不可变回执账本。
5. **YAML + Git 是生产主干的权威源**：控制台只能在 OMS 草稿分支上可视化建模，并导出标准 YAML 或 Patch。
6. **原始时序流不落本地库**：通过零拷贝虚拟表与外接 `timeseries` 联邦读取。
7. **AI 写入必须经由动作或场景**：`query-service` 不内嵌大模型推理。`live` 模式缺少密钥时返回 `503 LLM_PROVIDER_NOT_CONFIGURED`；`replay` 与脚本化模型只能显式选择，不得作为默认值。

### 明确不做

- Spark 分布式计算、Flink 流处理、TimescaleDB 及内置时序库（已支持纯 Go ClickHouse 读入连接器）
- 在线代码仓库：函数与管道代码放在客户自己的 Git 中
- Slate、Contour、Machinery 的独立前端替代品（一线运营门户、活文档简报与 CoW 沙箱图谱级联推演均已于 v0.6.0 原生内置）
- 机器学习模型注册中心：模型通过函数容器调用
- （已全面落地，详见 `docs/xinchuang.md`：SAML 2.0 SP、生产级多租户、双模国密 SM2/SM3/SM4/TLCP 与 `amd64`/`arm64`/`loong64` 信创多架构交付）

---

## 三、 核心架构机制契约

> 以下契约继续有效，标题中的 M1–M4 对应第七节的历史里程碑。标为 **修订** 的条目以修订内容为准；实现与契约不符之处见第四节。

### 1. 统一变更总线、属性级合并与 Automate 防护契约（M1）

- **统一 Outbox 事件载荷**：
  - `indexer`（`internal/objstore/sync.go`）在源数据合并产生实质行级增删改时，在同一事务内写入 `edits.outbox` 的 `ObjectEdited` 事件，与 `internal/action/pgcommit.go` 共用管道。
  - `payload` 统一包含：`source`（`"ACTION"` | `"DATASOURCE"`）、`initialSync`（`bool`，某对象类型首次基线全量导入时为 `true`）、`op`（`CREATE` | `MODIFY` | `DELETE` | `LINK` | `UNLINK`）、`before`（变更前完整属性快照，含 `DELETE` 场景）、`changedFields`（本次实际改变的属性名数组）、`causalDepth`（因果链路深度，人工/源数据发起为 `0`，自动化触发递增 `+1`）。
- **属性级时间戳冲突合并**：
  - `obj.*` 系统列 `_edited_props` 由 `TEXT[]` 升级为 `JSONB`（形如 `{"priority": "2026-12-16T03:00:00Z", "_deleted": "2026-12-16T03:05:00Z"}`）。
  - `MOST_RECENT_VALUE` 按**单属性级别**比较源数据行时间戳 `row.TS` 与 `_edited_props[prop]`：源数据更新仅覆盖编辑时间早于 `row.TS` 的属性并清除该属性的编辑键，晚于 `row.TS` 的其他人工编辑属性得以保留。
- **Automate 风暴抑制、边沿条件与高可用**：
  - **风暴抑制**：`AutomationTrigger.Event` 新增可选 `sources: [ACTION, DATASOURCE]`（默认全含）与 `includeInitialSync: bool`（**默认 `false`**，自动跳过 `initialSync: true` 的历史数据首次灌库批次）。
  - **边沿触发（Edge Trigger）**：CEL 环境注入 `object`（当前值）、`previous`（`before` 快照）及辅助函数 `changed("status")`，支持编写 `changed("status") && previous.status == "ACTIVE" && object.status == "GROUNDED"`。
  - **防死循环熔断**：当事件 `causalDepth >= maxDepth`（默认 `5`）时拒绝继续派发动作，在 `automate.run` 记录 `FAILED`（错误码 `CYCLE_LIMIT_EXCEEDED`）以供告警与死信排查。
  - **分片多副本消费**：采用按虚拟分区桶（`abs(hashtext(aggregate || ':' || aggregate_id)) % P`）的数据库租约游标表 `automate.partition_cursor`，多副本各自认领分区独立推进，严格保证同一对象主键的事件顺序。

### 2. 组合式语义查询层：`ObjectSet`、`Derived Properties` 与 `Interfaces v2`（M2）

- **ObjectSet 集合代数与临时句柄**：
  - 请求原生接受递归 `ObjectSet` JSON AST：`base`（对象类型或接口类型）、`filter`、`searchAround`（沿关系多跳集合透视）、`union` / `intersect` / `subtract`。
  - 支持 `POST /objectSets` 将 AST 注册为 **24 小时 TTL 的临时 `objectSetId`**（不设永久文件夹与独立 ACL），便于前端分页与 MCP 多步工具链按句柄传递。
  - **修订**：门槛三新增可保存、可共享的永久对象集，并带独立权限；临时句柄保留。
- **按调用者裁剪的查询期派生属性（Security-Trimmed Derived Properties）**：
  - 支持在 `ObjectType` 上声明只读 `derived` 属性：① 单值关系拉取；② 多值关系聚合（`count`/`sum`/`avg`/`min`/`max`）；③ 标量算术/字符串表达式。
  - **强制安全裁剪**：SQL 编译器生成的关联子查询自动织入目标对象类型的行级可见性谓词；若引用字段高于调用者脱敏权限，该派生属性同样置 `null` 并记入 `__redacted`。
- **完备多态接口（Interfaces v2）与共享属性**：
  - 引入顶层 `sharedProperties` 跨类型与接口复用属性语义、值类型和敏感度定义；支持非标量属性与接口级关系约束；
  - `InterfaceSearch` 与 `InterfaceAggregate` 生成跨实现表的参数化 `UNION ALL` 子查询，原生支持跨实现类型的 `groupBy` 与全局精确 `orderBy` 归并。

### 3. 两阶段作用域权限下推、动态属性脱敏与零拷贝 `[Log]` 对象（M2）

- **两阶段作用域 SQL 下推（突破 1 万 ID 上限）**：
  - 编译器静态分析 `authz.tuples` 与 OpenFGA 模型的继承路径（直接属性模板如 `base:{{baseAirport}}`，或经 1 跳单值外键关联如 `WorkOrder -> Aircraft -> base`）：
  - 查询时第 1 步调用 OpenFGA `ListObjects` 获取调用者有权限的**上层作用域实例集合**以及直接手工授权的单对象集合；第 2 步将其直接编译为 SQL 谓词（如 `WHERE (a.base_airport = ANY($1) OR w._pk = ANY($2))`），使百万级受保护表的分页与 `Aggregate` 完全在 PostgreSQL 内一次完成；无法静态归约的复杂图关系平滑回退至现有策略。
- **叠加式动态属性脱敏（`visibleToRelation`）**：
  - 属性除 `sensitivity` 外可选声明 `visibleToRelation: <relation>`。调用者静态组 Clearance 达标时 O(1) 直接放行；未达标时对当前页结果集按 `visibleToRelation` 执行批量校验决定是否解锁。
  - 静态 Clearance 未达标时，仅当 `visibleToRelation` 可编译为 SQL 作用域谓词时才允许对该字段过滤/排序/聚合（自动将字段作用域谓词 `AND` 入查询条件），否则返回 `403 FIELD_NOT_PERMITTED`。
- **零拷贝虚拟 `[Log]` 动作日志对象**：
  - 开启 `actionLog` 后，编译器自动注册只读虚拟对象类型（如 `AssignWorkOrderLog` 及通用接口 `ActionLog`）和指向被编辑对象的多对多虚拟 Link，查询直接映射 `edits.action_run` JOIN `edits.object_edit`，复用审计可见性规则。

### 4. Copy-on-Write Scenarios 数据推演沙箱契约（M3）

- **存储模型**：`edits.scenario`（状态：`OPEN` | `PENDING_APPROVAL` | `COMMITTED` | `DISCARDED` | `SCHEMA_OUTDATED`）、`edits.scenario_object_overlay`（记录 `(scenario_id, object_type, pk, base_version, op, props_delta, deleted)`）与 `edits.scenario_link_overlay`。
- **写回拦截**：沙箱内执行动作绝不触发真实外部 HTTP `WRITEBACK` 或 `notify`，仅渲染并保存待执行副作用计划。
- **检索融合**：沙箱内 `text` / `semantic` 检索先召回基线 OpenSearch 候选，剔除 Overlay 中已删除或修改后失配的对象，并对沙箱内脏对象做补充匹配合并。
- **提交与跨本体版本显式确认**：`Commit` 时校验触碰对象的主库 `_version` 是否偏离基线，通过后触发真实 Temporal 写回并原子落盘；OMS 发布新版本导致沙箱基线版本滞后时，系统默认阻断（破坏性迁移返回 `409 SCENARIO_SCHEMA_OUTDATED`，非破坏性增量版本返回 `409 SCENARIO_VERSION_CHANGED`），必须由用户在 API / `web/console`（或 MCP `scenario_upgrade` Elicitation）显式确认升级适配后才更新沙箱基线版本。

### 5. 只读计算函数（`FunctionType`）、多模态属性与纯 Go 连接器（M3）

- **读写双栖函数与统一内部 OSDK**：
  - 新增顶层 `functionTypes` 元模型，自动暴露至 REST、GraphQL、SDK 与 MCP。
  - 容器默认禁公网，外部 HTTP / 模型调用必须在 YAML 中显式声明引用的 `webhooks` 由宿主代理执行。
  - 内部读回调转发至绑定当前调用者身份与 `X-Onto-Scenario` 的内部查询代理，使 TS/Python 函数直接 `import` `ontoctl sdk generate` 生成的强类型客户端。
  - **修订**：门槛三改为每个函数包一个容器镜像，由平台管理版本、灰度与回滚；移除 Go 进程内方式。
- **S3 附件、空间算子与纯 Go 连接器**：
  - **`attachment` 两阶段绑定**：`POST /attachments/upload` 生成 `staging/{uploader}/{id}` 预签名 PUT URL；仅在 Action 提交将该 ID 写入对象属性后转为 `BOUND(type, pk, prop)`，下载预签名 URL 严格校验父对象 OpenFGA `viewer` 与属性脱敏权限；24h 未绑定暂存文件自动清扫回收。扩展 `OT008` 支持 `vector(N)` 从 `attachment` 派生（内置 `.txt`/`.md` 读取，PDF/OCR 通过可选 `ONTO_TEXT_EXTRACTOR_URL` HTTP 服务抽取）。
  - **`struct` & `geopoint`**：支持 `struct` 强类型字段定义与点号路径过滤；`geopoint` 基于 PostGIS `GEOGRAPHY(Point, 4326)` 与 OpenSearch `geo_point` 支持 `withinDistance` / `withinBoundingBox`。
  - **连接器扩展**：基于成熟纯 Go 生态库（`twmb/franz-go`、`go-sql-driver/mysql`、`parquet-go/parquet-go`、`aws-sdk-go-v2/service/s3`）新增 **Kafka / Redpanda Debezium CDC 消费者**、**MySQL 源连接器**与 **S3 Parquet 批同步器**。
  - **修订**：零 CGO 约束对管道执行进程例外，见第二节。

### 6. AIP 双轨提案协同与通用控制台 `web/console`（M4）

- **AI 智能体双轨确认与子图打包**：
  - 保留单步 MCP `elicitation`；新增 `scenario_create` / `scenario_apply_action` / `scenario_diff` / `scenario_propose` 工具组，支持 Agent 在沙箱内连续规划试跑多步动作并提交 `PENDING_APPROVAL` 供人工汇总确认或控制台异步审批。
  - **修订**：场景内的动作如果声明了审批策略，提交场景前必须完成同等审批，不得因走场景而绕过。
  - 新增纯确定性 `objects_context` 接口与 MCP 工具：按锚点对象、`maxHops`、`maxTokens` 预算及调用者权限 BFS 组装属性、关联对象、最近虚拟 `[Log]` 与附件摘要（带精确 RID 引用）。
- **通用元数据驱动控制台（`web/console`）**：
  - 由 OMS `/compiled` 与各服务标准 API 驱动的零代码工作台，覆盖四大模块：① **Schema 拓扑图与分支 Diff / 迁移查看器**；② **通用 Object 360° 搜索、聚合与多跳图谱浏览器**；③ **动态 Action 表单与 Scenario 推演对比/审批台**；④ **Indexer / FGA / Automate / Temporal 写回健康监控面板**。

---

## 四、 已确认缺陷

> 第 1 至 10 类都已修复或得出结论，目前没有已知但未修复的缺陷。第 2 至 5 类随 [PR #2](https://github.com/z-fenix/ontology-go/pull/2) 合并（`0273682`），CI 全部通过。

### 1. 安全、审批与部署：已修复（2026-12-18）

修复随 [PR #1](https://github.com/z-fenix/ontology-go/pull/1) 合并（`43f9636`），CI 全部通过。升级要点见 `README.md` 与 `docs/iam-architecture.md`。下表行号为修复前的 `0150e3b`。

| 已修复的问题 | 修复前位置 |
| :--- | :--- |
| 演示登录默认开启，知道用户名即可免密登录任意启用的账号，包括管理员；Helm 未关闭 | `internal/iam/http.go:442`、`cmd/iam-service/main.go:35` |
| 聚合与权限下推搜索不执行受限视图 | `internal/objstore/compile_sql.go:789`、`:921`，`internal/query/service.go:842` |
| 对象历史不检查受限视图与对象级密级标记 | `internal/query/history.go:97` |
| 实时订阅推送删除事件时不检查可见性，会泄露主键 | `internal/query/watch.go:302` |
| 场景内执行动作跳过审批，创建者可直接提交 | `internal/action/engine.go:416`、`internal/action/scenario.go:447` |
| 审批不检查申请人与审批人是否同一人；阶段的 `mode: ALL` 不生效 | `internal/action/approval.go:564`、`:634` |
| 智能体审批通过后，以审批人而非会话所有者的身份继续会话 | `internal/agent/runtime.go:1063` |
| 任何登录用户都能列出所有租户的用户 | `internal/iam/http.go:996` |
| 修改 LLM 配额的接口不检查调用者 | `internal/agent/http_governance.go:204` |
| 外部 MCP 服务未配置令牌时，转发用户自己的令牌 | `internal/agent/mcpclient.go:223` |
| 请求携带 `consent_approved=1` 即可跳过第三方应用授权确认 | `internal/iam/oidc.go:124` |
| 外部身份仅凭用户名相同就关联到本地账号 | `internal/iam/federation.go:357` |
| 未配置 owner 组时任何登录用户都能发布本体，而 Helm 未配置 | `internal/oms/handler.go:112` |
| Helm 未设置 IAM 监听地址，服务只监听 `127.0.0.1`；严格行级隔离默认关闭 | `cmd/iam-service/main.go:28`、`deploy/helm/ontology/values.yaml:40` |

同批还修复了：内部策略接口无需认证、受限视图模拟器返回未脱敏数据、工作流审批角色不校验、智能体会话不检查所有者、令牌范围与应用本体范围不生效、多因素认证可直接关闭、外呼默认放行、函数只凭查看权限就能修改对象。

第二批（2026-12-18，分支 `governed-access-and-writeback`，已合并），行号以 `dcae843` 为准：

| 已修复的问题 | 修复前位置 | 现在的做法 |
| :--- | :--- | :--- |
| 智能体经 MCP 或令牌交换访问受保护对象时查不到数据 | `internal/iam/oidc.go:343`、`internal/query/visibility.go:64` | 管理员按本体给智能体授权，未授权一律拒绝；对象与动作按它代表的用户检查 |
| 按关系过滤时不裁剪不可见的关联对象，可通过过滤条件推断其属性 | `internal/query/service.go:513` | 过滤条件与派生属性涉及的每个对象类型都按调用者裁剪 |
| SQL 回写可写平台库的任意表，且不写声明的连接器，也不受外呼策略约束 | `internal/writeback/sink.go:607`、`:651` | 写到声明的连接器；目标是平台数据库时拒绝；由本体引用的地址要过白名单 |
| 回写事件几乎全部被跳过，也没有后台进程 | `internal/writeback/sink.go:225` | automate-service 后台投递，多副本时只有一个在投递，晚提交的变更不会漏 |

### 2. 安全遗留项：已修复（2026-12-18）

> 第 2 至 5 类的行号以 `43f9636` 为准。每项都有回归测试。旧代码上能运行的测试都确认会失败；依赖新接口的测试无法在旧代码上编译，这类问题靠阅读旧代码或单独试验确认。3 项控制台问题（Workshop 指标卡、界面默认值、健康状态）由 `web/console` 的组件测试覆盖，随 CI 运行。升级步骤见 [`upgrading.md`](upgrading.md)。

| 已修复的问题 | 修复前位置 | 现在的做法 |
| :--- | :--- | :--- |
| 虚拟表的数据库连接不受外呼策略约束 | `internal/query/virtual.go` | 由本体引用的地址要过白名单；没有配置源时报错，不再读平台数据库 |
| OMS 的项目写入与资源挂载、健康告警处理、漂移检查不检查所有者；任何登录用户都能查看密钥元数据、隔离行与死信 | `internal/oms/handler.go:145`、`:159`、`:192`、`:197` | 只对本体管理员开放 |
| 令牌内省接口不要求认证；吊销接口接受未验签的 JWT | `internal/iam/oidc.go:500`、`:532` | 两者都要客户端认证，并验证签名与归属 |
| 密码授权不检查客户端是否启用了该方式 | `internal/iam/oidc.go:467` | 所有授权方式都按客户端登记检查 |
| 客户端 IP 直接取自 `X-Forwarded-For`，审计记录可被伪造 | `internal/iam/http.go:1982` | 只信任配置的代理网段 |
| 外部登录的状态保存在内存中，IAM 多副本时登录会失败 | `internal/iam/service.go:40` | 状态存入数据库 |
| 智能体动作获批后以审批人的身份执行 | `internal/agent/runtime.go:976` | 以申请人的身份和当前权限执行，由内置 IAM 签发短期令牌 |
| 实时订阅的用户组与标记在连接时固定，权限收回后不会立即生效 | `internal/query/watch.go:232` | 连接期间定期复核，令牌过期即断开 |
| Helm 把整个 Secret 注入每个 Pod | `deploy/helm/ontology/templates/deployment.yaml:137` | 每个组件只得到列出的键 |
| OpenFGA 对象标识不含租户，主键相同时会共享授权；仅影响实验性的多租户 | `internal/authz/fgasync.go:26` | 非默认组织的标识带上组织 |

### 3. 结果错误：已修复（2026-12-18）

| 已修复的问题 | 修复前位置 | 现在的做法 |
| :--- | :--- | :--- |
| 管道超过 1 万行被截断，水位仍会前移，后续可能漏数据 | `internal/pipeline/executor.go:106`、`:211` | 用游标处理全部行，数据与水位同事务提交 |
| 管道写入无数据源的对象类型时，历史快照的 `PIPELINE` 来源不在约束允许范围内，整个事务会失败 | `internal/pipeline/executor.go:479`、`migrations/000024_pipelines_history_and_automate_ops.up.sql:74` | 约束允许该来源 |
| Kafka 一次拉取为空时，把未读分区直接提交到末尾位移，可能丢数据 | `internal/indexer/kafka.go:202` | 只越过已读到或代理确认为空的位移 |
| 自动化按自增编号推进游标，编号较小但提交较晚的事件可能被跳过 | `internal/automate/store.go:204` | 先等正在写入的事务结束再推进 |
| PostgreSQL 时序查询先截断（默认 500 点、最多 5000 点）再聚合，长时间范围结果不准 | `internal/query/timeseries.go:137`、`:327` | 在源库对整个范围聚合 |
| pgvector 后备检索忽略过滤条件，且只索引前 500 个对象 | `internal/query/pgvector_search.go:50`、`:211` | 索引全部对象，过滤与权限在查询内执行 |
| Workshop 指标卡只统计前 50 行 | `web/console/src/views/ViewEngine.tsx:682` | 由服务端聚合 |
| 问卷导出写入内置样例文件，而不是用户上传的文件 | `internal/workbench/server.go:914` | 写入用户上传的文件 |
| 扫描版 PDF 的视觉抽取不发送页面图像，模型看不到内容 | `internal/media/vision.go:268` | 把原文件发给视觉模型 |
| Agent Studio 默认选中脚本化模型，即使已配置真实 LLM | `internal/agent/provider.go:1003`、`web/console/src/modules/AipAgentStudioView.tsx:123` | 默认选真实模型 |
| AI 函数、工作流、提示词对比与视觉抽取的界面默认 `replay`；媒体向量默认用哈希算法 | `web/console/src/components/AIEngineeringPanel.tsx:66`、`web/console/src/modules/MediaSetsView.tsx:86` | 默认 `live`；`replay` 与哈希算法要明确选择 |
| 控制台在首次探测前就显示 6/6 健康 | `web/console/src/App.tsx:43` | 探测前显示“—” |

### 4. 没有接通：已修复（2026-12-18）

| 已修复的问题 | 修复前位置 | 现在的做法 |
| :--- | :--- | :--- |
| 阈值与时序触发器只在试运行中计算，正式运行时不会触发 | `internal/automate/poller.go:192`、`internal/automate/ops.go:108` | 定期评估，状态入库，条件成立时触发一次 |
| 自动化与回写的后台进程只处理默认租户；仅影响实验性的多租户 | `cmd/automate-service/main.go` | 对每个启用的组织分别运行 |
| 管道的 `scheduleCron` 与 `writeMode` 只保存，不执行 | `internal/pipeline/types.go:109`、`:139` | automate-service 按时运行；支持 `UPSERT` 与 `APPEND_ONLY` |
| 提示词版本的“激活”只更新标记，执行时仍使用 YAML 中的提示词 | `internal/agent/domain_memory.go:449`、`internal/agent/logic.go:253` | 激活的版本对真实模型调用生效 |
| `runtime: go` 的动作函数一律返回 501 | `internal/action/engine.go:550` | 发布时拒绝并说明原因；Go 函数留到门槛三的函数托管 |
| 边属性不从数据源同步 | `internal/indexer/source.go:222` | `columnMapping` 列出的边属性随链接同步，动作改过的值保留 |
| 虚拟表对象的关系导航返回空结果，且不提示 | `internal/query/virtual.go:1193` | 可以沿关系导航；其余不支持的用法返回 501 |

### 5. 待复核：已有结论（2026-12-18）

| 待复核的问题 | 结论 |
| :--- | :--- |
| 场景覆盖层可能丢失对象级密级标记（`internal/objstore/scenario.go`） | **属实，已修复。** 无权的人能在场景里读到带标记的对象，提交后标记也会丢失；现在标记随场景保存并参与检查 |
| 审批等待较久后，远程函数可能因没有用户令牌而无法回调查询 | **属实，已修复。** 执行时由内置 IAM 为申请人签发短期令牌；使用外部身份提供方时，等申请人回来执行 |

### 6. 修复中新发现的问题：已修复（2026-12-18）

| 已修复的问题 | 现在的做法 |
| :--- | :--- |
| 控制台只在实时视图里自动换新令牌，其他页面在令牌过期（15 分钟）后要重新加载 | 所有请求在过期前自动续期，被拒绝时续期并重发一次；多个标签页共用一次续期；登录结束时回到登录页 |
| 提示词版本的温度参数没有传给模型 | 支持温度的模型按设置生效；Claude 4.7 及以后的模型不支持，运行结果与界面注明“未使用”；温度可以不填 |
| 工作流获批后继续执行时，只使用当初保存的凭据 | 由内置 IAM 为发起人签发短期令牌；由智能体发起的仍只有该智能体的权限 |
| 管道水位只认更大的值；后来写入、水位值相同的行不会被读到 | 记录水位值上已处理的行，只补读新行 |
| 管道写入配有数据源的对象类型时，索引器的全量同步会把这些对象当作源里已删除 | 全量同步只删除来自数据源的对象 |
| 长时间运行的管道会推迟自动化与回写，直到事务结束 | 变更事件在提交前才写入 `edits.outbox` |
| 健康报告中的示例主键、运行状态中的错误文本，非管理员仍可查看 | 只返回给本体管理员，其他人只看到状态 |
| `internal/search` 的两个集成测试一直失败，且不在 CI 中 | 失败原因是测试用的本体写法过期，检索代码没有问题；测试已修正并加入 CI |
| 多组织（实验性）：`fga-sync` 只为默认组织生成元组；服务账号受行级隔离约束时，动作历史、审计、写回工作流与清扫的部分查询查不到其他组织的数据 | 每个数据库连接都带上当前组织；`fga-sync` 与清扫对每个组织分别运行，写回工作流携带组织 |
| 自动化调用需要审批的动作时返回 501，不会提交审批申请 | 提交审批申请，执行记为 `PENDING_APPROVAL`，重复投递不重复申请 |
| 自动化触发的动作不能生成业务编号，也不能调用函数声明的 webhook | 可以生成与调用 |
| 动作把属性设为原来的值时，写历史失败，整个动作回滚 | 正常提交 |
| 服务账号受行级隔离约束时，对象查找与幂等查询查不到其他组织的数据；管道丢掉时间的小数秒和长小数的尾数，并写错 UUID 主键 | 查询带上组织；数值与主键原样写入 |

### 7. 迟到数据、多来源对象与多组织同步（2026-12-18 修复）

| 问题 | 现在的行为 |
| :--- | :--- |
| 管道不会读到水位值比已保存值更小的迟到行 | 每条管道可设回看窗口（如 `24h` 或 `1000`），窗口内的迟到行会读到，已处理的行不重复写。默认不回看；比窗口更早的行仍要手动改小水位 |
| 同一对象由数据源和管道共同提供时，删除跟随数据源 | 任一来源还提供，对象就保留；数据源映射的属性归数据源，其余归管道，互不覆盖 |
| 使用外部身份提供方时，工作流获批后的步骤失败，要由发起人重试 | 运行记为 `WAITING_FOR_REQUESTER`，发起人打开控制台的工作流页面时自动继续；由智能体代为发起的运行需要点一次“以我的身份继续” |
| 三套示例前端（`mro-app`、`supply-chain-app`、`enterprise-workbench`）不自动续期令牌 | 到期前自动续期，服务拒绝令牌时续期后重发一次；三套前端都在 CI 中测试和构建 |
| 索引器只为默认组织同步数据（多组织为实验性） | 为每个启用的组织同步。非默认组织只用自己密钥里的地址，受自己的出站白名单限制；检索索引按组织分开 |
| 实时订阅在权限收回的同时到达的变更，可能仍按旧权限发出一条 | 先读变更，再核对权限 |
| 名称带斜杠的密钥（如示例本体引用的 `mro/db`）不能通过接口、控制台或 `ontoctl` 保存 | 可以保存和删除，经过会解码路径的代理时也一样 |

### 8. 外部系统的地址与凭据按组织分开（2026-12-18 修复）

| 问题 | 现在的行为 |
| :--- | :--- |
| 虚拟表、时序与回写对所有组织都优先使用部署级地址 `ONTO_SOURCE_<连接器>_DSN` 与 `_URL`，非默认组织使用共享本体时，读写的是部署方的外部库（多组织为实验性） | 部署级地址只给默认组织用。其他组织只用自己密钥里的地址，受自己的出站白名单限制，规则集中在 `internal/connector`；没有配置时查询返回 503，回写暂停并说明原因 |
| `ONTO_SOURCE_<连接器>_URL` 的主机对所有组织自动放行 | 只对默认组织放行 |
| REST 与 HTTP 时序连接器可以把部署方的凭据（`env://`、外部 Vault）发往非默认组织选择的主机 | 非默认组织的 `authSecretRef` 只能指向自己的密钥，否则不发请求 |
| 非默认组织的 webhook 认证（`secretRef`）可以引用部署方的 `env://` 变量和外部 Vault，有权发布本体的人能把它们发往自己白名单里的主机 | 只能引用自己的密钥，否则不发请求；动作、场景提交、函数和回写目标的 webhook 都适用 |
| 非默认组织试运行时序自动化时，请求不受出站白名单限制 | 与正式运行使用相同的地址、凭据和白名单 |
| 用 `dsnRef` 连接 Kafka 回写目标时，后台建立的连接按默认组织的白名单检查 | 按发起投递的组织检查 |

### 9. 自动化试运行、旧库迁移、示例与开发环境（2026-12-18 修复）

| 问题 | 现在的行为 |
| :--- | :--- |
| 默认组织试运行时序自动化时不带连接器凭据，也不受出站白名单限制 | 与正式运行使用相同的地址、凭据和白名单 |
| `supply-chain` 与 `enterprise-agent` 的种子数据直接写入对象表，绕过了数据接入；声明的源表并不存在，索引器同步会失败 | 种子数据写入源表，由索引器同步；得到的对象与以前一致 |
| 整套开发环境中，遥测自动化读不到数据（主机不在白名单），维修工单写回的外部系统不存在 | 白名单已补齐，外部维修系统由 mock-mro 代替 |
| 本地启动器 `run-ontology-go` 无法启动：引用了从未提交的脚本，发布时不带管理员组，演示数据缺新列 | 可以启动；脚本与整套开发环境共用，数据直接用示例的 `seed.sql` |
| 2026-12-16 之前建的库无法完成迁移：`000011` 用了 PostgreSQL 不允许的写法，只要有对象表就失败 | 迁移可以完成，人工修改记录保留。这类库的对象表仍是不带本体前缀的旧表名，发布新版本会被拒绝（PUB003），不在支持的升级范围内 |
| 配置文件的拼写检查把 `ONTO_EMBEDDING_*`、`ONTO_VISION_*`、`ONTO_SECRETS_MASTER_KEY`、`ONTO_AGENT_URL` 与 `ONTO_SOURCE_<连接器>_URL` 误报为未知 | 不再误报；测试保证服务读取的变量都在清单里 |

### 10. 进程中断与长事务（2026-12-19 修复）

做高可用时发现，只有一个副本时也会发生。

| 问题 | 现在的行为 |
| :--- | :--- |
| `fga-sync` 先写 OpenFGA 再记账。在两步之间崩溃、随后对象又变更时，旧权限不会被撤回，或者该恢复的权限没有恢复 | 先记为未确认再写，写完确认；重启或接管后先处理未确认的 |
| 全文索引按对象的更新时间推进游标，而更新时间是事务开始的时刻。管道等长事务提交时游标已经越过它，这些变更不会进入 OpenSearch | 游标不越过仍在进行的事务，长事务提交后会补上 |
| `fga-sync` 每次启动都先对账全部对象，对象多时，期间的权限变更要等对账结束才生效 | 上次对账的时间存在数据库里，没到间隔就直接处理变更 |

---

## 五、 三道交付门槛

> 依次推进，不设固定日期。前一道未通过，不开始后一道的功能开发；第三道的技术验证可以提前做。

### 门槛一：现有功能可信（2026-12-18 完成）

| 交付项 | 验收标准 |
| :--- | :--- |
| 清零第四节的缺陷（完成） | 每项都有回归测试，且在修复前的代码上会失败；待复核项得出结论 |
| 三个示例端到端可用（完成，见 `internal/e2e/examples_test.go`） | 每个示例都有一条用例在 CI 中运行，覆盖数据接入、查询、动作、审批与写回；`enterprise-agent` 补齐视图、管道与评测 |
| 测试覆盖补齐（完成） | `pkgbundle` 与 `search` 进入 CI 集成测试；4 套前端都在 CI 构建；控制台关键流程（执行动作、审批、提交场景、合并分支、运行管道、安装软件包）有自动化测试 |
| 文档与实际一致（完成） | `README.md` 逐节核对，没有过期说明；规则码表由测试保证与代码一致 |

### 门槛二：能交付运维（2026-12-21 完成）

| 交付项 | 验收标准 |
| :--- | :--- |
| 1000 万对象实测（完成，2026-12-19） | 在 1000 万对象下，p95 达到：单对象 100 毫秒、搜索 300 毫秒、聚合 500 毫秒、无写回动作 500 毫秒；结果记入 `loadtest/README.md` |
| 查询与索引（完成，2026-12-19） | 可为过滤和排序字段声明索引，在线创建不长时间锁表；深分页不再依赖 `OFFSET` |
| 高可用（完成，2026-12-19，见 `internal/e2e/replicas_test.go`） | 索引器与 `fga-sync` 支持多副本接管；停掉任一副本，不丢数据、不重复写 |
| 备份与恢复（完成，2026-12-19，见 [备份与恢复](backup-and-restore.md)） | 覆盖 PostgreSQL、对象存储与 OpenFGA；恢复演练可重复执行（`make test-restore`，CI 每次运行）。目标：最多丢失 5 分钟数据，4 小时内恢复；实测丢失 45 秒，22 GB 数据库加 32 GB 日志 10 分 20 秒恢复 |
| 发布与升级（完成，2026-12-19，见 [发布](releasing.md) 与 [离线安装](offline-installation.md)） | 镜像带版本号发布；从上一版本升级有自动化测试；支持离线安装。推送版本标签即发布 9 个镜像和 2 个 chart，附签名、SBOM 与来源证明；首个版本 [`v0.3.0`](https://github.com/z-fenix/ontology-go/releases/tag/v0.3.0) 已发布，11 个包的签名和离线安装包均已核对。升级测试从 `a154a31` 的真实程序和数据开始（`TestUpgrade`，CI 每次运行）；1.0 GB 的离线包在没有外网的 k3s 里照文档装通（`make test-offline`，CI 每次运行） |
| 监控告警（完成，2026-12-21） | 关键服务（含 `iam-service` 与 `workbench-service`）均接入 `/metrics` 与 HTTP/业务域指标；提供 32 条 Prometheus 告警规则（`deploy/observability/alerts.yaml` 及 Helm `PrometheusRule` 模板）与 18 面板 Grafana 看板；CI 运行 `promtool` 与指标注册对齐测试 |
| 等保三级基线（完成，2026-12-21） | 全渠道读操作审计（`audit.read_log` + `X-Onto-Channel` + `ONTO_READ_AUDIT_MODE` fail-closed，纳入 6 文件水印合规 ZIP）；4 张审计账本（`iam.audit_log`、`oms.secret_audit`、`iam.checkpoint_event`、`audit.read_log`）统一 SHA-256 哈希链 + ≥180 天留存基线 + PostgreSQL `BEFORE UPDATE/DELETE/TRUNCATE` 防篡改/防清空触发器（并覆盖擦除回执 `iam.erasure_receipt` 与冷归档回执 `iam.audit_archive_receipt`）与受控过期清理；对象级与 IAM 用户级物理数据擦除（强制 `DATA_ERASURE` HTTP 428 门禁、不可变 `iam.erasure_receipt`、`edits.erased_object` 防索引回灌墓碑及 `ontoctl erase`）；双主密钥零停机轮换（`ONTO_IAM_MASTER_KEY_PREVIOUS` / `ONTO_SECRETS_MASTER_KEY_PREVIOUS`、`recovery rotate-keys` / `recovery check` 及 `docs/upgrading.md` SOP） |

### 门槛三：能力对齐（2026-12-22 完成，8/8 全部收口）

1. **数据管道（完成，2026-12-22；50 GB 单机压测 2026-12-23 通过）**
   - 技术验证（见 `pipeline-runner/verify/` 与 `pipeline-runner/README.md`）：DuckDB 扩展离线预打镜像（`--network=none` 实测通过）；`apache/iceberg-go` 基于 PostgreSQL SQL Catalog + RustFS S3 完成提交、回滚、分支、Fast-Forward 合并与 O(delta) 增量消费验证；50 GB 单机压测（`pipeline-verify duckdb-bench`）于 2026-12-23 在本机（12 核、26 GB 内存、NVMe，非专用机器）全规模通过：2.2 亿行、未压缩 52.97 GiB，容器内存上限 3 GB，聚合加排序 457.6 秒，关联 14.6 秒，磁盘溢出峰值 20.4 GiB，没有内存溢出；数据与命令见 `pipeline-runner/README.md`。
   - 独立进程执行（`pipeline-runner/`，CGO 仅限该子模块与镜像，主仓 CI 强制 `CGO_ENABLED=0` 守门）；数据集以 Apache Iceberg v2 格式存放在 S3，支持无损 64 位快照 ID、事务提交、`STRICT`/`ADD_COLUMNS` 模式演进、分支隔离、回滚与不可变 Time-Travel；数据集访问强制执行 CBAC Markings 与等保三级 `audit.read_log` 读审计。
   - 支持可视化 9 种 DAG 节点与 DuckDB SQL 沙箱节点（`enable_external_access=false`），支持调用 Python 函数容器 `@transform`（自动按 10k 行切换 `JSON_BATCH` / `S3_PARQUET` 预签名直传）与直连 PG/MySQL/S3/REST 外部连接器；`web/console` 已上线双页签工作台（可视化管道编排器 + Iceberg 数据集中心），Compose / Bake / Helm / Prometheus 告警（33 条）/ OpenAPI / 离线安装文档与 CI 全部接通。
2. **本体变更流程（完成，2026-12-22）**
   - **提交、评审与主干保护**：新增 `oms.branch_protection`、`oms.change_proposal`、`oms.proposal_review`、`oms.proposal_comment`（含完整租户 RLS 策略，迁移 `000053`）；支持按本体配置 `OPTIONAL` / `PROTECTED` 模式（保护模式下直发或直合主干返回 `409 PROPOSAL_REQUIRED`）及贡献者/评审人/合并者/绕过四类角色组分离；实现提案全生命周期、4 项自动合并前门禁（编译诊断、三方冲突、影响面/破坏性风险、独立批准数）、禁止自批（`403 SELF_APPROVAL_FORBIDDEN`）、分支新提交自动失效历史批准、文件/行/资产锚定线程评论，以及破坏性变更 HTTP 428 事由确认并写入 SHA-256 哈希链检查点账本。
   - **全局分支与零 DDL / 沙箱隔离**：将 CoW 分支叠加层（`branch` / `deleted_in_branch` / `base_hash`）扩展至管道定义、函数运行时与业务编码规则，并提供统一跨资产 `global-diff`、三方主干同步 `sync-main`、乐观锁冲突回写 `resolve-conflicts` 及单事务原子跨资产合入（可选联动 Iceberg Fast-Forward 分支晋升与失败重试 `/promote-iceberg`）；`query-service` 支持携带 `X-Onto-Branch` 的零 DDL 动态投影读预览，`action-service` 强制非主干分支写操作经由分支绑定 Scenario（直写返回 `409 BRANCH_WRITE_REQUIRES_SCENARIO`、禁止直提主干返回 `409 BRANCH_SCENARIO_COMMIT_FORBIDDEN`、分支合入后自动标记 `BRANCH_MERGED`）。
   - **控制台、CLI 与 OpenAPI 闭环**：`web/console` 上线顶栏全局分支切换器、非主干分支上下文提示条、三页签分支治理工作室（工作区 + 全局跨资产差异 / 变更提案评审台 / 主干保护策略）与三栏合并冲突解决器，通过纯简体中文与纯英文双语实测及 51/51 前端单测；同步提供 `ontoctl proposal` / `ontoctl branch` 命令与 `api/openapi/oms.yaml` 规范。
3. **函数托管（完成，2026-12-22；轻量无 K8s 路线）**
   - **轻量双驱动控制面（`internal/fnhost`，迁移 `000054`）**：按客户私有化单机部署诉求采用纯 Go 零 CGO、零 Kubernetes 依赖方案——内置 `DockerDriver`（基于官方 Docker Engine Go SDK `v28.5.2`，原生兼容 Rootless Podman，支持非 Root `65532:65532` 只读根文件系统、`CapDrop: ALL`、`no-new-privileges`、CPU/内存/PIDs 限额、`--internal` 断外网隔离桥接网络与 `docker-socket-proxy` 最小权限代理）与 `ExternalDriver`（零特权外部端点托管）；完整移除 Go 进程内执行（`FunctionRegistry` / `QueryFunctionRegistry` / `runtime == "go"`），统一 Go（`pkg/functionsdk` + `runtimes/go` distroless 模板）、TypeScript、Python 于同一 HTTP 容器协议；每包独立 AES-256-GCM 加密 Bearer 令牌（支持双主密钥轮换）、`/healthz` + `/functions` 契约完整性预检门禁、温热备保留与自动 GC。
   - **多版本灰度分流、自动回滚与全局分支绑定（`internal/runtimeclient`）**：支持 `X-Onto-Function-Version` / `HEADER` > 全局分支绑定（`oms.function_runtime.target_release_version` 与 `BRANCH` 规则，分支提案合入时单事务原子晋升）> `GROUP` > 1% 精度平滑 Bresenham 灰度权重 > `ACTIVE` 的完整路由优先级；分版本独立熔断器 + 滑动窗口自动回滚护栏（持续异常即时本地止损并上报 `/api/v1/internal/runtimes/auto-rollback` 同步状态与触发 `OntologyFunctionCanaryAutoRollback` Prometheus 告警）；完整接入 `action-service`、`query-service`、`automate-service` 与 `pipeline-runner`。
   - **CLI、OpenAPI 与纯双语控制台**：提供 `ontoctl fn` 全生命周期命令组（`list`/`get`/`release`/`rollout`/`promote`/`rollback`/`logs`/`retire`/`rotate-token`）、`api/openapi/oms.yaml` 全部 13 条托管与内部路由端点文档，以及 `web/console` 纯中英双语**函数托管与灰度**工作台（包管理、实时流量分配条、不可变版本表、百分比灰度与定向规则编排、一键热备回滚、策略与令牌轮换、实时容器日志抽屉、审计时间线），通过真实多版本隔离容器灰度/崩溃自动回滚 E2E 与双语浏览器实测。
4. **语义与动作（完成，2026-12-22）**
   - **动作撤销、Create-or-Modify 与原子批量（迁移 `000055`）**：新增 `POST /actionRuns/{actionRid}/undo`（基于原动作 `edits.object_edit` / `edits.link_edit` 快照严格校验对象当前 `_version` 与删除状态，并发修改返回结构化 `409 UNDO_CONFLICT`，支持管理员 `force` 强制覆盖与 `skipWriteback` 选项、外部 `WRITEBACK` 补偿回放、`undoable: false` 契约门禁、`edits.erased_object` 物理擦除墓碑阻断、`pkReuse: forbid` 恢复、写入关联反向补偿动作记录并将原记录标记 `UNDONE`）；新增声明式 `createOrModifyObject` 与远程函数 `CREATE_OR_MODIFY` 副作用，按存在性动态落盘 `CREATE`/`MODIFY` 并支持 `onCreateOnly` / `createDefaults`；`applyBatch` 新增 `atomic: true` 单 PostgreSQL 事务全成功或全回滚执行模式（并按规范拦截审批与外部写回动作）。
   - **可保存与共享的永久对象集（迁移 `000055`）**：新增 `query.saved_object_set` 与 `query.saved_object_set_share`（含完整租户 RLS 策略），支持永久 `sos_*` ID、`DYNAMIC`（持久化 AST）与 `STATIC`（固化主键列表）双模式、`PRIVATE`/`SHARED`/`ORG` 可见性与 `USER`/`GROUP` + `VIEWER`/`EDITOR`/`OWNER` ACL 共享管理；通过 `{ ref: { objectSetId: "sos_..." } }` 与 `/savedObjectSets/{id}/search`、`/aggregate` 在执行期实时按当前登录调用者的 OpenFGA、受限视图与 Markings 动态裁剪，杜绝共享提权。
   - **多数据源对象、对象化关系与接口继承 DAG**：支持单 `ObjectType` 绑定多个 `datasources[]`（`PRIMARY` / `ENRICHMENT` 生命周期、`priority` 仲裁、`_source_states` 来源快照 JSONB 与独立同步游标 `object:<Type>:<sourceID>`，保护人工编辑字段 `_edited_props`）；支持 `LinkType.viaObjectType` 对象化关系（`LT009` 校验、SQL 导航双层裁剪中间实体与目标实体权限/Marking、动作 `addLink`/`updateLink`/`removeLink` 自动翻译为中间实体 `CREATE`/`MODIFY`/`DELETE` 并天然兼容 CoW 沙箱与动作撤销）；支持 `InterfaceType.extends` 多继承 DAG（`IF005` 环检测与 `IF006` 协变收窄/冲突校验、自动传递展开 `ObjectType.implements` 与 `EXTENDS` 血缘边、支持祖先接口跨多层实现的多态查询/聚合与 SDK 生成）。
   - **CLI、OpenAPI 与纯双语控制台**：新增 `ontoctl action undo` 与 `ontoctl objectset` 命令组及完整 OpenAPI 规范；`web/console` 上线纯中英双语动作撤销确认与冲突处理弹窗、对象浏览器与 Quiver 画布已保存/共享对象集抽屉（含共享 ACL 管理），以及本体建模视图的多数据源融合卡、对象化关系跳转与拓扑标识、接口继承链与属性来源徽章，通过 PostgreSQL 19 集成测试、全栈实时 API E2E 与双语浏览器实测。
5. **智能体（完成，2026-12-22）**
   - **可版本化的智能体类型（`agentTypes`，迁移 `000056`）**：在 `internal/spec` 新增一等 `AgentType` 声明式元模型与 JSON Schema（`schemas/agent-types.schema.json`，规则 `AG001`–`AG004`、`AU008`、`G007`），纳入本体编译、血缘图与发布 Diff 破坏性检查，随本体 YAML、全局分支与变更提案统一评审发布（已在 `examples/supply-chain/agents/supply_chain_agents.yaml` 与 `examples/enterprise-agent/agents/enterprise_agents.yaml` 落地）；`agent.session` 记录 `agent_type` 与 `agent_version`，会话创建时锁定绑定本体版本与能力白名单（对象/动作/函数/MCP 仅允许收窄，不得越过调用者权限与 CBAC Markings）。
   - **Temporal 持久化智能体工作流（`internal/agent/temporalwf`，迁移 `000056`）**：将多智能体 DAG 编排迁至 Temporal 持久化执行（专用任务队列 `agent-workflows`，支持 `workflow.Go` 真并行扇出、`HUMAN_APPROVAL` Signal 挂起与超时、`WAITING_FOR_REQUESTER` 续跑 Signal、失败节点定向 `retry_step` Signal 不重复已成功上游、以及 `POST /workflows/runs/{runId}/cancel` 取消）；用户凭据绝不写入 Temporal 事件历史（由内置 IAM 短期令牌或内存 `RequesterTokens` 回调提供）；生产环境缺少 `ONTO_TEMPORAL_HOSTPORT` 严格 fail-closed 返回 `503 TEMPORAL_NOT_CONFIGURED`；已在真实 Docker Compose + Temporal 1.29.3 上通过运行期 `docker kill` 强杀 `agent-service` 容器后的自动断点自愈实测（已成功节点 `attempts=1` 直接历史回放，中断节点重启恢复后全流程 `SUCCEEDED`）。
   - **LLM-as-a-Judge 与在线评测（迁移 `000056`、`000057`）**：扩展 `EvalSuite` 同时支持 `AIP_LOGIC` 与 `AGENT_TYPE` 及 `llmJudge` 多维度加权评分（`live` 模式缺密钥严格返回 `503 LLM_PROVIDER_NOT_CONFIGURED`，`replay` 模式须显式指定 `judgeMode=replay` 与回放样例）；新增 `agent.online_eval_policy` 与 `agent.online_eval_result`（含租户 RLS），支持生产请求异步按比例抽样、每日最大样本数与费用（CNY）硬上限、`onto_agent_online_eval_score` / `onto_agent_online_eval_runs_total` 指标与 3 条新增 Prometheus 告警（规则总数 37 条）。
   - **四层提示词注入防护、CLI、OpenAPI 与纯双语控制台**：在 `internal/agent/guardrails.go` 落地直接注入阻断（中英文 + 零宽字符剥离 + Base64 解码探测，返回 `400 PROMPT_INJECTION_BLOCKED`）、间接工具输出随机 Nonce 标签隔离净化、污点会话自动写动作降级人工审批、以及每会话金丝雀口令与系统提示词防泄密拦截，所有事件持久化写入租户隔离表 `agent.security_event`；同步交付 `ontoctl agent` 命令组、`api/openapi/agent.yaml` 全路由对齐（`TestAgentRoutesDocumented`），以及 `web/console` 纯中英双语**智能体类型详情卡**、**版本化对话选择器**、**Temporal 工作流状态/取消面板**、**LLM-as-a-Judge 与在线评测策略工作台**及**安全护栏实时探针与审计账本**（62/62 Vitest 测试与双语浏览器实测通过）。
6. **应用搭建（完成，2026-12-22）**
   - **Workshop 多页面、通用图表、声明式事件与应用/页面级服务端权限（`internal/spec`、`internal/oms`、`schemas/views.schema.json`）**：扩展 `views/*.yaml` 元模型与编译规则 `VW005`–`VW008`，支持一等 `pages[]` + `navigation: tabs | sidebar` 与 `?page=` URL 双向同步（向后兼容旧单页 `widgets[]`）、直连 `query-service` `POST /objects/aggregate` 的通用 `chart` 组件（Recharts `bar`/`line`/`area`/`pie`/`donut`，实时继承筛选/Scenario/OpenFGA/Markings，支持点击柱/扇区联动下钻）、零 `eval` 强类型事件系统（`navigatePage` / `setVariable` / `openDrawer` / `closeDrawer` / `runAction` / `refreshObjectSet` / `resetFilters`）、`button_group` 与 `semantic_search` 组件；在 `internal/oms` 对 `/compiled` 及新增端点 `GET /workshopApps`、`GET /workshopApps/{appName}` 按调用者 Groups/Roles/CBAC Markings 服务端强裁剪（无权应用与页面直接剥离，直访返回 `403 APP_ACCESS_DENIED`，按主体权限指纹隔离 `ETag` 与 `Vary: Authorization`）。
   - **可编辑甘特图与服务端持久化共享 Quiver 看板（迁移 `000058`、`internal/query`、`cmd/ontoctl`）**：升级 `WorkshopGanttWidget` 支持指针拖拽平移、左右端点缩放改期与精确时间/泳道编辑弹窗，全部经由绑定 `ActionType` 提交至 `action-service`（原生兼容 CoW Scenario 沙箱、乐观锁与多级审批）；新增 `query.quiver_board` 与 `query.quiver_board_share`（开启 PostgreSQL 19 租户 RLS），提供完整 CRUD + `PRIVATE`/`SHARED`/`ORG` 与 `USER`/`GROUP` + `VIEWER`/`EDITOR`/`OWNER` 共享 ACL API、`ontoctl quiver` 命令组与 `api/openapi/query.yaml` 规范，彻底移除控制台 `localStorage` 存储，任意共享看板均按查看者实时权限与 Markings 动态执行；升级 `VisualWorkshopBuilder` 与 `workshopYaml.ts` 支持全量新字段的可视化编辑与无损 YAML 双向同步。
   - **三套示例多页面 Workshop 重做与全栈双语验收**：保留 `web/mro-app`、`web/supply-chain-app`、`web/enterprise-workbench` 作为 SDK 开发示例不动；在 `examples/ontology` 新增 `rescheduleWorkOrder` + `workOrder360` + 3 页 `mroOperationsWorkbench`；在 `examples/supply-chain` 新增 `rescheduleSupplyOrder` + 4 页 `supplyChainControlTower`；在 `examples/enterprise-agent` 升级 4 页侧边栏 `deliveryWorkbench`（含 `allowedGroups: [sys_admin, approvers]` 受限治理页）+ 受限管理应用 `enterpriseGovernanceConsole`。三套示例全部通过 `ontoctl validate --schema` 零报错、全栈实时 API E2E（含 `alice` vs `sales_li` 应用/页面级强裁剪与 `403 APP_ACCESS_DENIED`、Quiver 跨用户 `VIEWER` 共享与 `403` 越权编辑拦截、MRO 与供应链 CoW Scenario 甘特改期）、67/67 Vitest 单测及 `zh-CN` / `en-US` 双语 1440×900 实机浏览器验收。
7. **通知（完成，2026-12-22）**
   - **共享通知内核与多租户 RLS 数据模型（`internal/notify`，迁移 `000059`）**：新增 `notify.channel`、`notify.inbox_item`、`notify.user_preference`、`notify.delivery` 四张全量开启 `ENABLE`/`FORCE ROW LEVEL SECURITY`（`onto_tenant_rls` 角色隔离）的持久化表，支持 `dedupe_key` 幂等去重索引、基于内置 IAM（`iam.user`/`iam.group`/`iam.user_group`）的租户内活跃成员展开与申请人自动排除（匹配禁止自批规则）；零重型第三方依赖，内置纯 Go 标准库 `net/smtp` + `crypto/tls`（`starttls`/`tls`/`none`，严禁静默降级明文）、飞书自定义机器人 HMAC-SHA256 交互卡片、钉钉自定义机器人 `timestamp`+`sign` ActionCard，敏感凭证仅经 OMS 密钥库 `secretRef` 解析（非默认租户强制组织密钥隔离），外发主机强制过租户出站白名单（`secrets.EgressStore`），外发载荷自动脱敏仅携带安全摘要与回跳控制台深链。
   - **四类审批流与 `notifyTo` 全接入、OMS SSE 推送与后台投递工作器**：全面接入动作多级审批（创建/推进/超时升级/决断）、CoW 沙箱提交审批、智能体工具与 Temporal 工作流人工审批、本体变更提案（提交/评审/合并）以及 `ActionType.sideEffects[].notifyTo`；OMS 暴露全部 13 条 `/api/v1/notifications/*` 端点并通过单连接复用 PostgreSQL `LISTEN onto_notify_inbox` 实现严格按 `(orgID, recipientID)` 隔离的实时 SSE 流；`automate-service` 内置多副本安全的 `notify.Worker`（`FOR UPDATE SKIP LOCKED` + 5 级指数退避 `10s → 30s → 2m → 10m → 30m` + `DEAD_LETTER` 死信与手动重试），并注册 `onto_notify_deliveries_total` / `onto_notify_dead_letters` 指标与 2 条 Prometheus/Helm 告警规则（总规则 39 条），同步提供 `ontoctl notify` CLI 与 `api/openapi/oms.yaml` 文档。
   - **纯双语控制台与全栈实测验收**：`web/console` 上线顶栏实时未读铃铛徽章与 SSE 下拉收件箱（点击标记已读并直达审批/提案/智能体目标页），以及独立**通知中心与渠道**三页签页面（站内收件箱、个人偏好开关、管理员 SMTP/飞书/钉钉渠道 CRUD + 在线连通性测试 + 投递日志与死信重试）；同步配置 `deploy/dev/nginx/console.conf` `/oms/` SSE 零缓冲反代；通过 69/69 Vitest、真实本地 TCP SMTP / 飞书与钉钉 HMAC-SHA256 验签测试、PostgreSQL 19 严格 RLS 集成测试、10/10 全栈实时 API + Worker E2E 及 `zh-CN` / `en-US` 双语 1440×900 实机浏览器验收。
8. **开发者生态（完成，2026-12-22）**
   - **按应用裁剪 SDK 与零依赖 React Hooks（`internal/codegen`，迁移 `000060`）**：新增租户 RLS 表 `oms.sdk_application` 与不可变快照账本 `oms.sdk_application_release`；实现 `codegen.Subset` 最小暴露面裁剪与自动传递闭包（勾选动作/函数/关系时自动补全依赖对象与接口，未选资产零泄漏至生成代码）及实时本体契约漂移检测（`drift[]` 与 `409 SDK_SCOPE_DRIFT` 发布拦截），全量复用至 TypeScript / React Hooks / React npm 包 / Python / Java / Go 六种交付形态；新增零外部状态库依赖（仅 peer `react >= 18`）的 `codegen.React` 与 `codegen.ReactPackage`（`.tar.gz` 完整 npm 脚手架，含 `<OntologyProvider>`、对象级缓存失效总线、`use<Obj>` / `use<Obj>Search` / `use<Obj>Aggregate` / `use<Obj>Watch` 实时 SSE 增量合入 / `use<Iface>Search` / `use<Fn>` / `use<Action>` 动作执行后自动失效查询缓存与 Scenario 透传，公开 OIDC `clientId` 零密钥嵌入），通过真实 `tsc --strict --noEmit` 与 Vitest `@testing-library/react` 挂载实测。
   - **资产包 SemVer 依赖解析、租户仓库与升级回滚（`internal/pkgbundle`、`internal/oms`，迁移 `000060`）**：升级 `PackageManifest` 至向后兼容的 `formatVersion: "2"`（保留 v1 无损读取），内置纯 Go SemVer v2 解析器与确定性拓扑解析器 `ResolveInstallPlan`（阻断 `409 DEPENDENCY_CYCLE`、`409 MISSING_DEPENDENCY`、`409 VERSION_CONFLICT`）；新增租户 RLS 不可变包仓库 `oms.package_release`（PostgreSQL `BYTEA <= 32 MiB`）与扩展后的 `oms.package_install`（`ACTIVE` / `SUPERSEDED` / `ROLLED_BACK` / `UNINSTALLED`、`previous_install_id`、`resolved_dependencies`、`owned_assets`）；支持多包合入同一目标本体（跨包同名资产拦截 `409 ASSET_OWNERSHIP_CONFLICT`）、被依赖保护（`409 PACKAGE_IN_USE`）、拓扑级联安装、安全升级、回滚至历史版本与卸载，通过 PostgreSQL 19 引擎级 `onto_tenant_rls` 严格隔离集成测试。
   - **CLI、OpenAPI 与纯双语控制台**：扩展 `ontoctl sdk`（`generate --lang react|react-package --app`、`apps list|create|releases`）与 `ontoctl package`（`export --dep`、`publish`、`releases`、`plan`、`upgrade`、`rollback`、`uninstall`、`tree`），补齐 `api/openapi/oms.yaml` 全部新路由并过 `TestOMSRoutesDocumented` 与 `TestRoutesThatNeedAnOwner`；`web/console` 新增纯中英双语**开发者中心与 SDK**（`DeveloperConsoleView.tsx` 三页签）并将**本体应用包市场**（`PackageMarketplaceView.tsx`）全量迁至 `t("packages.*")` 词典并升级三页签（租户版本仓库、导出/拓扑计划与安装、已安装生命周期升级回滚），通过 72/72 Vitest 单测、9/9 全栈实时 API + `tsc --strict` E2E 与 `zh-CN` / `en-US` 双语 1440×900 实机浏览器验收。

### 门槛四：内核硬化与高阶商业闭环（全部达成，2026-12-23）

> 门槛一～三全部达标后，针对第一节矩阵剩余内核短板与高客户感知商业闭环设立的四个顺序交付项；继续严守第二节轻量单机与不做项边界。

1. **分析聚合与检索引擎增强**（**已完成**，2026-12-22）：
   - **聚合扩展**：已在 `internal/objstore`、`internal/query` 全路径落地 `countDistinct`（`COUNT(DISTINCT ...)`）、`percentile`（PG 原生 `percentile_cont`，支持 `p50`/`p90`/`p95`/`p99` 或任意 `0..1`）、`dateHistogram`（`date_trunc` + `AT TIME ZONE` IANA 时区校验）与数值 `range` 分桶，全量继承 OpenFGA/受限视图/Markings SQL 安全下推与 `403 FIELD_NOT_PERMITTED` 脱敏字段防护，同步透传至 `ObjectSetAggregate`、`InterfaceAggregate`、CoW Scenario 内存叠加、OpenAPI、TS/React/Python/Java/Go SDK 及 Quiver/Workshop/Explorer 图表；通过 PostgreSQL 19 实测与全栈 E2E。
   - **检索增强与沙箱一致**：已在 OpenSearch 与内置 `pgvector` 双后端补齐安全裁剪动态 **Facets（分面聚合）**、加密 `(score, pk)` **游标翻页（`pageToken` / `search_after`）**、标准 HTTP **Rerank 重排**（`ONTO_RERANK_URL` 白名单注册，未配置但显式请求 `rerank: true` 严格 fail-closed 报 `503 RERANK_NOT_CONFIGURED`），并彻底修复 **CoW 沙箱内新建/修改/删除对象的全文/语义/混合检索实时融合**（含 `VisibilityPushdown` 下未提交 `CREATE` 对象的 Marking/RestrictedView 实时校验，零污染共享索引）；同步升级 Object Explorer 纯双语左侧动态分面筛选栏、游标翻页与重排开关，通过 75/75 控制台单测、8 项实时全栈 E2E 及 1440×900 `zh-CN`/`en-US` 双语浏览器验收。
2. **数据同步与自动化可靠性硬化**（**已完成**，2026-12-22）：
   - **分批可续传全量同步与 PG WAL 逻辑复制 CDC（迁移 `000061`、`internal/objstore`、`internal/indexer`、`internal/spec`）**：全量同步升级为每批 `5,000` 行独立短事务提交（`ONTO_INDEXER_FULL_BATCH_SIZE` 可配），每批原子写入对象表、`indexer.sync_epoch_pk`（严格 PG 19 租户 RLS）与 `indexer.sync_state` 断点游标（`full_sync_epoch` / `full_sync_after_pk` / `full_sync_seen`），同步期间增量立即可见、崩溃或租约切换后无重复续传，末尾通过 `CountMissingNotInEpoch` + `MarkMissingNotInEpochWith` 精确对账软删并保留防误删守门与人工新建/多源/管道供给对象保护；引入纯 Go 零 CGO `github.com/jackc/pglogrepl` 实现可选 `datasource.syncMode: logical_replication`（规则 `OT033` 编译期校验），前置校验 `SHOW wal_level` 非 `logical` 时严格返回 `ErrLogicalReplicationDisabled`（绝不静默降级），完整支持自动建 Publication/Slot、基线快照后实时消费 `pgoutput` `INSERT`/`UPDATE`/`DELETE`/`COMMIT` 并复用 `_edited_props` 合并保护与 `StandbyStatusUpdate` 槽位推进，通过真实 PG 19 断点续传与 `wal_level=logical` 实时 WAL CDC 集成测试。
   - **Automate 三项硬化与纯双语运维视图（迁移 `000061`、`internal/automate`、`internal/oms`、`web/console`）**：① 新增 `automationType.retryPolicy`（规则 `AU009`）与多副本安全 `RetryWorker`（`FOR UPDATE SKIP LOCKED`），区分瞬态故障（5xx/429/408/超时/写回与 Webhook 故障进入 `RETRYING` 指数退避重试）与永久业务/权限错误（400/403/404/409/422 直落 `PENDING` 死信）；② 实现 CEL AST → `objstore.Where` 翻译器（`threshold_sql.go`），将 `OBJECT_SET` `THRESHOLD` 触发与 Dry-Run 下推至单次 SQL `COUNT(*)` 聚合（复杂不可翻译表达式透明回退 `CEL_SCAN`）；③ 扩展 `SeriesReader` 直接支持 `postgres` / `mysql` 连接器只读窗口 SQL 聚合（`AVG`/`MAX`/`MIN`/`last`，严格表名标识符校验与租户 Vault/Egress 边界）；④ `web/console` 同步上线纯中英双语同步进度 / WAL 槽位 LSN 观测、规则 `retryPolicy` 徽标、Dry-Run `SQL_AGGREGATE` 下推徽标与全宽重试/死信队列，通过 77/77 Vitest 单测、真实 PG 19 集成测试、全栈实时 API E2E 及 1440×900 `zh-CN`/`en-US` 双语浏览器验收。
3. **高阶业务与 AIP 闭环**（**已完成**，2026-12-22）：
   - **文档到对象自动抽取流水线（迁移 `000062`、`internal/media`、`internal/attachment`、`internal/query`、`internal/spec`）**：新增 PG 19 严格 RLS 表 `media.extraction_pipeline` 并扩展 `media.extraction_draft`（`AUTO_COMMITTED` 状态、`pipeline_id`、`min_confidence`、`bound_attachment_id`）；支持 `attachment` 动作参数编译与 `attachment.Manager.StageDirect` 源文档直传暂存；在 `query-service` 上线 `/media-sets/{id}/pipelines` 全套 CRUD、手动 `/run` 与上传入库自动触发（`triggerOnIngest`），执行双轨置信度门禁（`autoCommitEnabled && minConfidence >= threshold && warnings == 0` 自动绑定溯源附件并经由 `action-service` 落盘，低置信度/告警草稿留存 `PENDING_REVIEW` 并经 `internal/notify` 推送 `EXTRACTION_REVIEW` 复核通知；`live` 模式缺密钥严格报 `503` 绝不静默降级）。
   - **受控 Excel/CSV 批量导入向导（`internal/action/import.go`、`api/openapi/action.yaml`）**：复用 `github.com/xuri/excelize/v2` 与 `encoding/csv`（支持多工作表、UTF-8 BOM 与中英文 `i18n` 表头自动参数映射）在 `action-service` 提供 `POST /import/preview`（上限 10,000 行，超限严报 `400 IMPORT_ROW_LIMIT_EXCEEDED`，逐行真实执行 `Engine.Apply(..., ModeValidate)` 并输出 RFC 4180 错误行 CSV）与 `POST /import/commit`（支持逐行或 `atomic: true` 单事务提交，100% 过受控 `ActionType`、OpenFGA、CBAC Markings、CoW Scenario 与不可篡改审计日志）。
   - **对象级协作评论与 @提及（迁移 `000062`、`internal/query/comments.go`、`internal/notify`）**：新增 PG 19 严格 RLS 表 `oms.object_comment`，在 `query-service` 挂载 `/objects/{type}/{pk}/comments` 完整线程回复/编辑/软删接口，读写强制先过 `Service.Get` 核验 OpenFGA `viewer` + 受限视图 + CBAC Markings（无权返回 404/403 零泄漏），作者/管理员独占编辑软删权（越权返回 `403 COMMENT_FORBIDDEN`）；服务端正则解析 `@userId` 与 `@group:name`（排除邮箱与自提及）并经通知中心推送 `COMMENT_MENTION` 站内与多渠道提醒及直达对象 360° 评论页签深链。
   - **7 层全局端到端血缘图与纯双语控制台（`internal/spec/compile_lineage.go`、`internal/oms/lineage.go`、`web/console`）**：为全部 `LineageNode` 赋予 `1..7` 层级标签并补充 `CONNECTOR`、`PIPELINE`、`ICEBERG_DATASET`、`QUIVER_BOARD`、`SDK_APPLICATION` 节点；`GET /api/v1/ontologies/{ont}/lineage?scope=full` 按租户 RLS 动态合并数据库持久化资产贯通 7 层端到端上下游溯源与发布爆炸半径高亮；`web/console` 同步上线纯中英双语抽取流水线配置卡、受控批量导入向导弹窗、对象 360° 协作评论页签、7 层血缘泳道图与通知中心两项新事件订阅开关，通过 PostgreSQL 19 严格 RLS 集成测试、82/82 Vitest 单测、全栈实时 API E2E 及 1440×900 `zh-CN`/`en-US` 双语实机浏览器验收。
4. **企业合规运维与多架构交付**（**已完成**，2026-12-23）：
   - **审计自动冷归档调度与受控裁剪（迁移 `000063`、`internal/audit/archive.go`、`cmd/automate-service`、`internal/iam`）**：扩展 `iam.audit_retention_policy`（`auto_archive_enabled`、`archive_cron`、`prune_after_archive`，坚守 `retention_days >= 180` 等保三级红线）并新增开启 PostgreSQL 19 严格租户 RLS 的回执账本 `iam.audit_archive_receipt`（含 `(org_id, table_name, archive_date)` 幂等部分唯一索引）；基于纯 Go `github.com/parquet-go/parquet-go` 按 `(org_id, table, day)` 为 4 张不可篡改审计账本导出强类型 Parquet + SHA-256 哈希链 `manifest.json` 至 S3/RustFS（支持 `ONTO_AUDIT_ARCHIVE_S3_BUCKET` 独立归档桶），上传后强制回读 S3 重算 SHA-256 验签一致才落盘 `ARCHIVED` 回执；支持纯冷备归档（`prune=false` 保留热库）与归档并裁剪（`prune=true` 仅裁剪严格早于 `retention_days >= 180` 天的数据并写入 `PURGE_ANCHOR`，`<180` 天受 DB 触发器硬阻断）；`automate-service` 通过 `pg_try_advisory_lock` 多副本互斥定时调度，`iam-service` 暴露策略配置、手动触发、回执检索与短期预签名下载端点，同步新增 3 项指标与第 40 条告警规则 `OntologyAuditColdArchiveFailed`（`promtool` 与 Helm 校验通过）。
   - **IAM SCIM 2.0 企业目录同步（迁移 `000063`、`internal/iam/scim_tokens.go`、`internal/iam/scim.go`）**：扩展 `iam.user.external_id` 与租户 RLS 表 `iam.scim_token`（仅存 SHA-256 哈希，明文创建时一次性展示，RLS 策略内置 `app.scim_token_lookup_hash` 单哈希安全反查）；实现标准 RFC 7643 / RFC 7644 `/scim/v2` 端点（`ServiceProviderConfig`、`Schemas`、`ResourceTypes`、`/Users` 完整 CRUD + `filter`(`eq`/`co`/`sw`/`pr`/`and`) 分页 + Enterprise User 扩展映射至 `attributes` + `409 uniqueness` + `PatchOp`、`/Groups` 增量成员 `PatchOp`）；离职/停用（`PATCH active=false` / `DELETE`）软禁用用户并**立即吊销全部活跃 Session、Refresh Token 与 PAT**，实时推送 `iam_events` 与 OpenFGA 同步，全量操作写入不可篡改 `iam.audit_log`。
   - **全栈 `linux/amd64,linux/arm64` 双架构交付与纯双语控制台**：升级 `deploy/dev/postgres.Dockerfile` 为官方双架构 `postgres:19` + 原生 PGDG `postgresql-19-postgis-3` / `postgresql-19-postgis-3-scripts` / `postgresql-19-pgvector` / `pgbackrest`（Apple Silicon 原生 `aarch64` 实测全部 63 条迁移通过）；升级 `Dockerfile`、`runtimes/go/Dockerfile` 与 `web/Dockerfile` 采用 `--platform=$BUILDPLATFORM` 高速原生交叉构建，`docker-bake.hcl` 全量 10 个发布目标声明 `linux/amd64,linux/arm64`，`release.yml` 接入固定提交哈希的 `docker/setup-qemu-action`，`deploy/offline/build.sh` 与 `Makefile` 支持 `ARCH=amd64|arm64`，`ci.yml` 增加多架构 `docker buildx bake --print` 契约门禁；`web/console` 上线纯中英双语冷归档调度/回执/预签名下载面板与 SCIM 2.0 令牌管理工作台，通过 PostgreSQL 19 严格 RLS + 真实 RustFS S3 集成测试、84/84 Vitest 单测、全栈实时 API E2E 及 `zh-CN`/`en-US` 双语实机浏览器验收。

### 门槛五：Palantir 深度对齐与生态闭环（**已完成** · `v0.5.0`）

1. **空间几何（`geoshape`）、语义生命周期、本体反向物化与三类纯 Go 连接器**（**已完成**，2026-12-23）：
   - **空间几何引擎与语义元模型（`internal/spec`、`schemas/`、`internal/objstore`、`internal/search`）**：新增一等 `geoshape` 类型，原生编译为 PostGIS `GEOMETRY(Geometry, 4326)` + `GIST` 索引 + `ST_IsValid` 检查约束与 OpenSearch `geo_shape` 映射；支持 `withinPolygon`（`ST_Within`）、`intersects`（`ST_Intersects`）、`contains`（`ST_Contains`）、`withinDistance` 与 `withinBoundingBox` 及 CoW 沙箱内存精确射线法/多边形相交判定；为 `ObjectType` 与 `Property` 增加语义生命周期（`status: EXPERIMENTAL|ACTIVE|DEPRECATED`、`deprecatedReason`、`replacedBy`）、`aliases` / `aiHints` 与声明式 `retention` TTL 策略（规则 `OT034`–`OT036`）。
   - **三类纯 Go 零 CGO 连接器（`internal/indexer`、`internal/oms`）**：引入微软官方纯 Go `github.com/microsoft/go-mssqldb`（SQL Server，复用 `EgressStore` `HostDialer`）、`github.com/pkg/sftp` + `golang.org/x/crypto/ssh`（SFTP CSV/Parquet，强制 `SHA256:` `hostKeyFingerprint` 校验防 MITM），并上线 `POST /api/v1/ingest/{ont}/{objectType}` Webhook Push 推入端（HMAC-SHA256 + ±5 分钟防重放 + `Idempotency-Key` 去重与负载冲突 `409` + 单批 ≤5,000 行 + 复用 `UpsertFromSourceWith` 保护 `_edited_props` 与 `edits.outbox`）。
   - **本体反向物化与对象级 TTL 冷归档（迁移 `000066`、`internal/pipeline`、`pipeline-runner`、`internal/automate`、`internal/oms`、`cmd/ontoctl`、`web/console`）**：在 `pipeline-runner` 新增 `POST /v1/datasets/write` 原子写入 Apache Iceberg v2 快照；`MaterializationExecutor` 默认剔除 `CONFIDENTIAL`/`RESTRICTED` 及 `visibleToRelation` 列（除非显式 `includeSensitive: true`）并强制将源对象 CBAC Markings 无降级合并继承至目标 `pipeline.dataset`；`RunTTLArchive` 自动跳过活跃 FK/M2M 链接引用对象与在途 Scenario/审批对象，严格先验签 Iceberg `snapshotId > 0 && writtenRows == expected` 再执行热表受控裁剪与 `edits.outbox` 墓碑投递；接入 7 层血缘图（`MATERIALIZATION` 节点）、`automate-service` 多副本互斥定时调度、`ontoctl materialize` CLI、OpenAPI 契约与纯中英双语 `web/console` 建模/物化管理面板。
2. **Workshop × AIP 深度融合与 PDF 坐标级高亮溯源**（**已完成**，2026-12-23）：
   - **Workshop 响应式低代码内核增强（`internal/spec`、`schemas/views.schema.json`、`web/console`）**：新增只读 `function` 与 `aggregation` 派生变量（规则 `VW009` 编译期拦截未知函数、写动作与自循环依赖，前端 300ms 防抖 + `AbortController` 取消过期请求并透传 JWT / `X-Onto-Scenario` / `X-Onto-Branch`）；为控件与页面新增零 `eval` 声明式显隐条件 `visibleWhen`（规则 `VW010`）；补齐 `pivot_table`（服务端双维度交叉透视矩阵）、`object_list`（卡片流）与 **`aip_agent`**（内嵌指定 `AgentType` 实时对话面板并自动将 `selectedObject` / `objectSet` 绑定为上下文）；升级 `map` 控件为默认 100% 离线矢量经纬网格底图（可选 Helm `security.mapTileUrl` 内网瓦片，零公网 CDN 请求），支持 `geopoint` + `geoshape` 多边形渲染及交互式矩形/多边形电子围栏绘制直写目标 `objectSet` 的 `withinPolygon` 过滤条件。
   - **权限裁剪 `NL2ObjectSet` 与纯双语筛选构建器（`internal/agent/nl2query.go`、`api/openapi/agent.yaml`、`web/console`）**：新增 `POST /api/v1/agent/nl2query`，发送 LLM Prompt 前严格按调用者 CBAC Markings、Clearance 与 `visibleToRelation` 裁剪不可见元数据（含 `aliases`/`aiHints`），输出 AST 经确定性 Schema + `403 FIELD_NOT_PERMITTED` 守门校验（`live` 缺密钥严报 `503 LLM_PROVIDER_NOT_CONFIGURED`，显式 `deterministic` 模式供离线/CI 规则解析）；在 Object Explorer、Quiver 与 Workshop 筛选栏上线纯中英双语「先审阅可删改芯片、确认后执行」自然语言筛选入口。
   - **PDF.js 离线坐标级高亮溯源（迁移 `000067`、`internal/media`、`web/console`）**：扩展 `media.chunk.bbox_json` 与 `media.extraction_draft.citation_bboxes` 持久化 PDF 归一化 `[0, 1]` 坐标框并在 RAG 检索与抽取草稿全链路透传；前端引入官方 `pdfjs-dist`（Vite 静态本地打包 `pdf.worker.min.mjs`，零 CDN 外网请求），原生 `bbox` 优先叠加高亮框、无 `bbox` 时自动通过 PDF.js 文本层匹配定位绘制高亮框，全面接入视觉抽取复核抽屉、RAG 检索溯源弹窗与 Workshop 文档预览组件；同步增强 `examples/supply-chain`（`Warehouse.serviceZone` 多边形、派生 P95 延误指标、区域×级别透视表、嵌入式控制塔副驾驶与围栏地图）。
3. **受控水印导出、安全配置双人复核与 What-If 权限仿真**（**已完成**，2026-12-23）：
   - **受控水印业务导出（迁移 `000068`、`internal/query/export.go`、`api/openapi/query.yaml`、`web/console`）**：上线 `POST /objects/{type}/export`、`POST /objectSets/export`、`POST /savedObjectSets/{id}/export` 及大批量导出审批与下载接口（`GET /exports`、`POST /exports/{id}/decide`、`GET /exports/{id}/download`）；严格继承租户 RLS、OpenFGA、受限视图与 CBAC Markings，物理剥离 `__redacted` 敏感列，原生生成带 UTF-8 BOM 水印首行的 CSV 与带页眉/页脚/文档属性水印的纯 Go `excelize` Excel（`.xlsx`），硬上限 `50,000` 行（超限报 `400 EXPORT_ROW_LIMIT_EXCEEDED`），命中 `CONFIDENTIAL`/`RESTRICTED` 字段或 Markings 时强制 HTTP `428 EXPORT_JUSTIFICATION_REQUIRED`，超组织审批阈值自动挂起 `202 PENDING_APPROVAL`（严禁自批 `403 SELF_APPROVAL_FORBIDDEN`），并在落盘输出字节前写入 SHA-256 哈希链 `audit.read_log(channel='export')`。
   - **安全配置四眼双人审批（`internal/iam/security_governance.go`、`internal/oms/secrets_egress.go`、`web/console`）**：按组织可配 `iam.security_governance_policy`（`requireDualApprovalForSecurity`、导出上限/审批阈值与 428 门禁；关闭安全开关同样强制 HTTP 428 事由）；开启后全面拦截 6 类高危安全配置变更（`MARKING_POLICY`、`RESTRICTED_VIEW`、`EGRESS_POLICY`、`SCIM_TOKEN`、`AUDIT_RETENTION`、`ROLE_BINDING`），挂起 `202 PENDING_APPROVAL` 并推送站内通知，严格拦截申请人自批（`403 SELF_APPROVAL_FORBIDDEN`），由第二位管理员批准后原子生效并记录 Checkpoints 审计事件。
   - **零副作用权限变更影响仿真器（`internal/iam/access_whatif.go`、`web/console`）**：新增只读接口 `POST /api/v1/iam/access/simulate` 与纯中英双语控制台仿真器，在不修改任何数据库或 OpenFGA 状态（`sideEffects: "NONE"`）的前提下，预览拟增删用户组/角色/CBAC Markings 对对象类型可见性、受限视图抽样可见行数、脱敏字段解锁/收紧、Workshop 应用与页面及治理动作权限的完整爆炸半径。
4. **五语言 OSDK 全能力对齐与控制台交互式调试游乐场**（**已完成**，2026-12-23）：
   - **五语言 OSDK 全能力统一（`internal/codegen/`、`examples/sdk/`）**：在 TypeScript、React Hooks、Python、Java 与 Go 五大语言生成器及运行时模板中全面补齐：强类型 `GeoShape`（RFC 7946 GeoJSON）与空间查询构建器（`withinPolygon` / `intersects` / `geoContains`，配合既有 `geopoint` `withinDistance` / `withinBoundingBox`）、客户端级与单请求级上下文透传（`withBranch` / `withContext`、Go `WithBranchContext`/`WithScenarioContext`、React `OntologyProvider branch={...}`，统一转发 `X-Onto-Branch` 与 `X-Onto-Scenario`）、语义生命周期 `@deprecated` / `DeprecationWarning` / `@Deprecated` / `// Deprecated:` IDE 提示，并与两阶段 Attachment 上传下载、联邦 TimeSeries 查询与 Live Watch SSE 订阅达成五语言全量对齐；同步通过 `tsc --strict`、`mypy --strict`、`javac -Xlint:all -Werror` 与 `go test -race` 严格校验（覆盖 `mro` 与含真实 `geoshape` 的 `supply-chain`）。
   - **控制台三协议实时交互游乐场（`web/console`、`internal/graphqlgw`、`internal/mcp`、`deploy/`）**：在开发者中心上线第 4 页签「**API / GraphQL / MCP 交互游乐场**」（纯 `zh-CN` / `en-US` 双语），所有请求严格携带当前登录用户真实 JWT、选中本体、全局分支（`X-Onto-Branch`）与激活沙箱（`X-Onto-Scenario`）；支持 REST 快捷模板（Search / Aggregate / 受控 CSV 导出 / Action Validate & Apply）与安全占位 `curl` 一键复制、GraphQL 实时 `__schema` 内省浏览与查询执行、以及直连 `mcp-server`（MCP `2026-07-28` Streamable HTTP，Nginx `/mcp/` 与 `/graphql/` 代理同步覆盖本地 Compose 与 Helm Chart）的按权限裁剪 `tools/list`、`tools/call` 与高危写入动作人工确认 **Elicitation** 全流程联调。

### 门槛六：政企运营深度、多租户转正与国密信创交付（**已完成**，2026-12-24）

1. **运营交互、全局渲染内核、Vertex 深度图谱与活文档简报 PDF**（**已完成**，2026-12-23）：
   - **本体级全局渲染元数据（`internal/spec`、`schemas/`、`web/console`）**：为 `ObjectType.properties`、`SharedProperty` 与 `InterfaceType.properties` 新增声明式 `renderHints`（`format`/`unit`/`precision`/`thousandsSeparator`/`currencyCode`）与零 `eval` 条件格式规则 `conditionalFormatting[]`（编译规则 `OT037`），由 `Object Explorer`、`Object Views 360°`、`Workshop` 与 `Quiver` 统一继承。
   - **Workshop 实时 SSE、多选批量动作与受控行内直改（`internal/spec`、`web/console`）**：新增规则 `VW011`，支持 `objectSet` 变量声明 `live: true` + `debounceMs` 复用 `query-service` SSE 实时推送（权限收回即断流提示）、`object_table` 多选勾选栏直走 `action-service applyBatch`（支持 `atomic` 模式与逐行回执），以及显式绑定 `ActionType` 的行内单元格受控编辑（100% 走 `Validate` + `Apply` + 审批/审计，绝不直写对象表）。
   - **Vertex 受控图算法、持久化图谱视图与纯 Go 水印 PDF 活文档（迁移 `000069`、`internal/query`、`api/openapi/query.yaml`、`web/console`）**：新增严格 PG 19 租户 RLS 表 `query.vertex_graph_view` / `_share` 与 `query.live_report` / `_share`；上线逐跳执行 OpenFGA + RestrictedView + Markings 的 BFS 最短路径（`maxHops<=5` / `maxVisited<=2000`）与多节点时间轴回放 API；引入纯 Go 零 CGO `github.com/signintech/gopdf` 与内置 SIL OFL 中文字体，提供活文档简报工作室、实时权限裁剪预览及发流前先写 `audit.read_log(channel='report_pdf')` 的防伪水印 PDF 导出（高敏命中强制 HTTP 428 事由确认）；同步在 `examples/ontology` 与 `examples/supply-chain` 落地并通过实机 `1440×900` 双语浏览器验收。
2. **AIP 知识库/PII/容灾、事件驱动数据集级联编排与双向连接器扩展**（已完成，2026-12-23：`AgentType` 声明式 `knowledgeSources` + PDF `bbox` 溯源与 `subAgents` DAG 委派严格能力交集（`AG005`）、外网 LLM 内存可逆 PII 令牌化与 `PII_REDACTED` 审计、多供应商主备容灾与每模型滑动窗口熔断器（`onto_agent_model_failovers_total`）、迁移 `000070` 跨资产环检测 `409 ORCHESTRATION_CYCLE_DETECTED` + 幂等级联调度（`maxCascadeDepth=8`/冷却）+ 拓扑回填规划执行续跑、MSSQL/S3 Parquet/REST OAuth2 写回目标与纯 Go `ClickHouse` / REST OAuth2 游标分页连接器）
3. **SAML 2.0、对象密级自动继承/写策略与多租户正式转正**（已完成，2026-12-24：迁移 `000071`；标准 SAML 2.0 SP（Metadata/登录/ACS/SLO，断言防重放）与按邮箱域名发现组织专属身份提供商；`markingInheritance` 与 `writePolicy`（`OT038`）在动作与管道写入时强制执行；控制台 `403` 缺少标记时自助申请临时权限；租户入驻、冻结、恢复与清退及不可变回执，按组织的配额与 QPS 限流，`role-org-admin` 委托管理；严格 RLS 并发隔离测试在 CI 中运行）
4. **国密双模（SM2/SM3/SM4）与信创多架构交付**（已完成，2026-12-24：迁移 `000072`；`ONTO_CRYPTO_PROFILE=standard|gm` 切换 SM4-GCM 静态加密、SM3 审计链与 SM2 令牌签名，`recovery rotate-keys` 双向在线迁移；`ontoctl compliance verify-bundle` 离线验签；TLCP 双证书网关模板；CI 对 `linux/arm64` 与 `linux/loong64` 做编译检查；交付手册见 `docs/xinchuang.md`）
5. **一线运营门户与 Workshop 富文本/对比控件**（已完成，2026-12-24：迁移 `000073`；按用户组和角色分发的门户工作空间，应用、简报与智能体由服务端按权限裁剪；新增 `markdown_card` 与 `object_diff` 控件（`VW012`），并在 `examples/supply-chain` 的控制塔应用中使用）

---

## 六、 决策记录（2026-12-17）

| 议题 | 决定 | 理由 |
| :--- | :--- | :--- |
| 管道范围 | 对齐功能，不对齐分布式规模 | Palantir 新建批处理管道默认就是单机引擎 |
| 管道引擎 | DuckDB，独立进程 | 继续用业务库会拖慢在线业务；DataFusion 需要多维护一种语言 |
| 数据集格式 | Apache Iceberg + PostgreSQL 目录 | 自带快照、回滚与分支，不必自创格式 |
| 部署形态 | 每客户一套 | 决定时索引器只处理默认租户；现在支持多组织，但仍为实验性 |
| 应用层重心 | 低代码 Workshop | 4 套前端并行维护成本高 |
| 合规基线 | 等保三级 | 国内私有化交付常见的合规要求 |
| 函数托管底座 | 轻量无 K8s 双驱动（Docker / Rootless Podman + External） | 私有化单机交付避免强绑 K8s 运维复杂度，同时以 `HostDriver` 接口保留未来接入 K8s 的可扩展性 |
| 推进顺序 | 可信 → 可运维 → 对齐 | 在不可靠的功能上继续加能力，会放大返工 |

### 需要留意的风险

- `iceberg-go` 仍处于 0.x 版本，接口可能变动，必须先通过技术验证。
- DuckDB 的 CGO 依赖只限管道镜像，其他镜像继续以 `CGO_ENABLED=0` 构建，并在 CI 中检查。
- 用 Workshop 重做三个示例的界面工作量大，可能暴露目前没有列出的控件缺口。

---

## 七、 历史里程碑复核

> 早期里程碑曾标为“已完成”。按第一节的完成标准复核后，主体功能成立。当时发现的缺陷见第四节，现已修复；下表只保留仍然存在的偏差。

### 底座里程碑（M1 → M4）

| 里程碑 | 核心交付物 | 关键涉及模块 | 验收标志 | 复核结论 |
| :--- | :--- | :--- | :--- | :--- |
| **M1：底座闭环** | 1. `indexer -> edits.outbox` 统一变更流（含 `initialSync` 与 `before`）<br>2. `_edited_props` JSONB 属性级时间戳迁移与合并<br>3. `automate` 分片租约多副本、`previous`/`changed()`、`maxDepth=5` 防环<br>4. OpenSearch RRF 混合检索 + 发布期 Mapping 自动演进<br>5. TS/Py/Java SDK 与 GraphQL 补齐全文/语义检索、接口查询与强类型 `link.where` | `internal/objstore`<br>`internal/indexer`<br>`internal/automate`<br>`internal/search`<br>`internal/codegen`<br>`internal/graphqlgw` | 源表字段修改秒级触发 `fga-sync` 与边沿 Automate 规则；首次全量同步零误触发；互为因果的 Automate 规则在深度 5 准确熔断 | 成立。Kafka 丢数据、自动化与索引器只处理默认租户已修复 |
| **M2：语义与治理** | 1. 两阶段作用域 SQL 权限下推（突破 1 万行限制）<br>2. `visibleToRelation` 动态属性解锁 + 防侧信道校验<br>3. 零拷贝虚拟 `[Log]` 动作日志对象类型与关联<br>4. `ObjectSet` JSON AST（`searchAround` / 并交差）+ 24h TTL 句柄<br>5. 按调用者裁剪的 SQL `Derived Properties`<br>6. `sharedProperties` + `UNION ALL` 版 `Interfaces v2` | `internal/spec`<br>`internal/authz`<br>`internal/objstore`<br>`internal/query`<br>`internal/codegen`<br>`internal/graphqlgw`<br>`internal/mcp` | 10 万+ 受保护对象表精确完成分组聚合不报 `422`；一次 `ObjectSet` 请求完成 3 跳集合透视；接口查询支持跨类型 `groupBy` 与全局排序 | 成立。受限视图漏执行已修复。偏差：接口不支持继承 |
| **M3：动效与多模态** | 1. CoW `Scenarios` 沙箱（Overlay 合并、写回拦截、检索修补、乐观锁提交与跨版本保护）<br>2. 独立只读 `FunctionType` + 声明式 Webhook 出网代理 + 内部统一强类型 OSDK<br>3. S3 `attachment` 两阶段绑定/孤儿回收 + 可插拔文本抽取向量化<br>4. 强类型 `struct` + PostGIS / WGS84 `geopoint` 空间查询<br>5. 纯 Go Kafka/Debezium CDC、MySQL、S3 Parquet 连接器 | `internal/action`<br>`internal/query`<br>`internal/attachment`<br>`runtimes/*`<br>`internal/indexer`<br>`internal/codegen`<br>`internal/graphqlgw`<br>`internal/mcp` | 沙箱内连续执行 3 个写回类 Action 不触发外部调用、聚合结果实时反映沙箱变更，Commit 时检测并发版本冲突并重放真实写回 | 成立。场景绕过审批已修复。偏差：不支持 Go 函数，发布时会拒绝 |
| **M4：AIP 与工作台** | 1. MCP Scenario 多步提案工具流（`PENDING_APPROVAL` 异步工作台审批 + `commitNow` 汇总 Elicitation）<br>2. 确定性 Token 预算 `objects_context` 子图打包 API、SDK、GraphQL 与 MCP 工具<br>3. OMS 本体发现、版本 Diff/迁移校验与全栈运维健康聚合接口<br>4. 通用零代码元数据驱动控制台 `web/console` 四大运行时模块 | `internal/query`<br>`internal/mcp`<br>`internal/oms`<br>`internal/codegen`<br>`internal/graphqlgw`<br>`web/console` | 导入任意新 YAML 本体无需写一行前端代码即可在 `web/console` 浏览拓扑、360° 探索对象并审批 AI Agent 提交的多步 Scenario 提案 | 成立。误导性的健康初始值已修复 |

### 企业级深化（Stage 1 → Stage 4）

| 阶段 | 核心交付物 | 关键领域模块（领域语义命名） | 验收标志 | 复核结论 |
| :--- | :--- | :--- | :--- | :--- |
| **Stage 1：生产交付与多租户安全底座** | 1. 修复 IAM `prompt=login` 演示登录跳转循环<br>2. 全栈对齐 `deploy/helm/ontology`（IAM/Workbench/Agent/4 前端/RustFS/Split-Horizon）<br>3. 控制面与数据面多租户隔离（`_org_id` + PostgreSQL RLS + `SET LOCAL app.current_org_id` + `tenantScope`）<br>4. 多维 Markings (CBAC) 强制交集（与 OpenFGA 严格 AND 叠加）及派生/附件/AI 上下文自动传播 | `internal/tenant`<br>`internal/authz`<br>`internal/iam`<br>`internal/objstore`<br>`internal/oms`<br>`internal/query`<br>`internal/action`<br>`deploy/helm/ontology` | 跨租户零越权（PG RLS 实测）；多维 Marking 交集及派生/Agent 自动传播通过；`helm lint`/`helm template` 全栈通过；IAM `prompt=login` 无循环 | 成立（多租户已通过配额治理、组织管理员委托、组织专属 SAML/OIDC 域名发现、入驻/冻结/428 清退生命周期及 PG 19 高并发严格 RLS 压测，正式升级为生产级）。 |
| **Stage 2：治理闭环与运行时增强** | 1. OMS 编译期字段级 Data Lineage DAG（`GET /lineage`）与发布爆炸半径分析（`POST /diff/impact`）<br>2. 声明式 Data Health 质量检查（新鲜度/空值率/外键/唯一性）与告警流水<br>3. 常规 `ActionType` 原生多级人工审批流（`ApprovalPolicy`）与表单动态规则<br>4. `LinkType` 一等边属性（`joinTable.properties`）<br>5. 基于 `edits.outbox` + PG `LISTEN/NOTIFY` 的 Live ObjectSet SSE 实时订阅 | `internal/spec`<br>`internal/oms`<br>`internal/indexer`<br>`internal/action`<br>`internal/query`<br>`web/console` | 发布前准确输出破坏性变更影响面；质检准确捕获延迟与空值告警；高危 Action 自动挂起多级审批并通过后落盘/写回；边属性读写与 SSE 断线续传实测通过 | 成立。自批、场景绕过审批与边属性不同步已修复 |
| **Stage 3：AIP 工程化与零拷贝联邦** | 1. 一等声明式 AI 函数 **AIP Logic**（`functionTypes(kind: llm)`，强类型 JSON Schema 输出 + 权限/Marking 继承）<br>2. **AIP Evals** 评测套件（`evals/*.yaml`、`ontoctl eval run` CLI 与控制台回归对比）<br>3. 按租户/用户/函数维度的 LLM Token 与费用配额账本（`429 AI_QUOTA_EXCEEDED`）<br>4. 零拷贝只读 **Virtual Tables**（PG/MySQL/REST）与外接 **`timeseries`** 联邦读取协议 | `internal/agent`<br>`internal/spec`<br>`internal/query`<br>`cmd/ontoctl`<br>`web/console` | `AIP Logic` 严格区分 `live`（无 Key 报 503）与 `replay`（CI 100% 确定性通过）；超配额精准阻断；Virtual Table 直查外部库与外接时序点位查询 E2E 通过 | 部分成立。界面默认 `replay`、时序聚合先截断已修复。偏差：评测回放不能发现提示词变化，需用 `live` 评测 |
| **Stage 4：混合建模、低代码视图与资产包** | 1. `web/console` **Model Studio**（OMS 草稿分支可视化编辑 + 实时编译诊断 + YAML/Git Patch 导出 + 合并激活）<br>2. 声明式 `views/*.yaml`（**Object Views** 360° 详情页 + **轻量化 Workshop** 变量联动渲染引擎）<br>3. **Ontology Package (`.ontopkg.tar.gz`)** 打包导出、参数绑定插槽与跨租户一键安装（Marketplace） | `internal/spec`<br>`internal/oms`<br>`cmd/ontoctl`<br>`web/console` | 草稿分支可视化改模型并导出标准 YAML；1 套示例视图迁移至纯声明式 `views/*.yaml` 完整运行；资产包跨新租户参数化一键安装成功 | 成立。Workshop 指标只算 50 行与资产包跨包 Max-Satisfying SemVer 依赖求解/事务资产所有权锁（`oms.package_asset_lock`）均已闭环 |

### 路线图之外已加入的功能

以下功能由后续提交加入，此前没有写进路线图，现按第五节的门槛统一管理：受限视图、密钥库与出网白名单、Media Sets 与视觉抽取、SQL 管道与可视化 Pipeline Builder、回写目标、对象历史、Quiver 分析、智能体工作流与记忆、合规治理中心、跨本体联邦契约与依赖保护、HyperAuto 数据源自动发现引导建库、流程挖掘引擎、零锁表对象类型重命名、大规模主数据实体解析（MDM 2.0）、Atlas 零外键空间连接与动态地理围栏自动化、Quiver 群体时序 Rollup 与异常窗口、动态跨沙箱 Cherry-Pick 组合与参数网格扫描、全资产日落生命周期契约、零阻塞使用遥测账本与提案活跃消费门禁、以及 AIP 确定性引用真伪核验护栏。

### 门槛七：全量 Palantir Foundry Ontology 对齐交付（`v1.3.0`–`v1.4.0`，**已完成**，2026-12-31）

1. **单元格级动态脱敏、物理量纲、属性溯源与跨类型混合检索**（规则 `OT046`、`VT004`）：`maskingPolicy` 逐单元格脱敏、`GET /objects/{type}/{pk}/provenance`、物理量纲/单位、`array<struct>` `arrayUnnest`/`elemMatch` 及多态跨对象类型混合检索。
2. **跨本体联邦 2.0**（规则 `FD003`）：跨本体双向只读关联、跨本体一跳派生属性与联邦接口多态聚合。
3. **动态动作编排、异步批量作业与外部写回对账**（迁移 `000107`–`000108`，规则 `AT017`–`AT019`、`WS003`）：`PRE_COMMIT` 同步 Webhook、条件规则 `when` 与步骤引用、`objectSet` 参数、持久化异步批量作业与 REST HMAC 写回对账。
4. **Vertex 拓扑分析与 Motif、Machinery 跨对象流程挖掘与根因归因、Quiver 时序预测与事件叠加**：`pagerank`/`degree`/`betweenness`/`components`（上限 10,000 节点 / 50,000 边）、多阶段流程漏斗与 Lift Ratio 根因排行、`forecast`（Linear / Holt-Winters）与 `/timeseries/correlate`、`/timeseries/events-overlay`。
5. **AIP 多实体子图抽取、跨对象守恒不变量、联邦智能体、评测矩阵、`ask_clarification`、MCP 订阅与 `skillTypes`**（迁移 `000109`，规则 `HC006`、`SK001`、`AG002`）：`SUBGRAPH` 主从原子批量写入（`{{$batch.<stepId>}}`）、第 45 条告警 `OntologyCrossObjectInvariantViolated`、多模型×Prompt 评测矩阵与实时安全裁剪 MCP `resources/subscribe`。
6. **ObjectView 360° 受控多页签、参数化水印档案与 Workshop 嵌入子模块/暂存动作购物车**（迁移 `000110`、`000114`，规则 `VW017`、`VW018`）：服务端无权页签剥离与 `ETag` 隔离、单对象/批量（上限 100）水印 PDF/ZIP 档案及 `embedded_module` + Staged Action Cart。
7. **湖仓 Iceberg `MERGE / SCD_TYPE_2`、事件驱动管道 DAG、S3/SFTP 增量清单、HyperAuto 启发式关系、Drift 一键提案、软删列回收、托管函数第 9 门禁与 Automate 历史回测**（迁移 `000111`、`000115`、`000116`，规则 `FT010`）。
8. **定期权限复核战役、到期授权自动回收、企业微信/签名通用 Webhook、租户 FinOps 统一归因、双向 GitOps 与 `.ontopkg` 推广语义预检**（迁移 `000113`）：后台秒级过期授权清扫器、严禁自我复核（`403 SELF_REVIEW_FORBIDDEN`）+ `SHA-256`/`SM3` 哈希链存证战役、`WECOM`/`WEBHOOK`（`HMAC-SHA256` / `HMAC-SM3`）、`GET /api/v1/finops/summary` + `ontoctl finops summary`、`ontoctl branch pull`/`diff` + `.onto-branch-lock.json` + `409 BRANCH_HEAD_CONFLICT`、`POST /api/v1/packages/preflight-diff` + `ontoctl package preflight`。
9. **零已知限制全量闭环（迁移 `000117`–`000122`）**：PBAC 合规事由绑定、`Break-Glass` 紧急破窗与 4 维 What-If 模拟；带 `edgeWhere` 的边属性过滤；Iceberg `MERGE` 缺列保留、`SCD_TYPE_2` `closeMissingRows` 与冷却拖尾触发；`date -> timestamp` 漂移提案；推演沙箱提交 Saga、流式批量导入、服务端持久化动作购物车与 MDM 自动提议；MySQL GTID 严格单调 CDC、Connector mTLS、CloudEvents 1.0、隔离区死信分诊与 `PROPERTY_COMPARISON` 跨对象守恒不变量；三语言函数 `/search`/`/search-around`/`/aggregate` 读回调、`FT010`（`asPrincipal`/`mockLinks`/`mockLlmOutput`）与 Automate 全触发器分页回测；无粘性多副本 PostgreSQL MCP 订阅、全端 `ask_clarification`（含 `onto-agent` 退出码 `22`）、MediaSet S3 前缀增量入图与抽取期 PII 确定性涂黑、Trace-to-Eval 与只读并行子智能体扇出；`.ontopkg` 跨包 Max-Satisfying SemVer 求解与事务资产所有权锁、五语言 OSDK 2.0 & GraphQL 网关全量拉齐、全局 `Cmd+K` 15 类资产目录与 7 层血缘贯通、孤儿报告 PDF 自动 GC 与 `cmd/recovery` 全组件灾备核验。
