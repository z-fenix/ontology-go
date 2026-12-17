# 对标 Palantir Ontology：`ontology-go` 差距分析与演进路线图

> 本文档对照 Palantir Foundry Ontology（Object Storage V2 + Kinetic + AIP）盘点 `ontology-go` 的现状与核心架构缺口，并固化经架构评审锁定的 **顶层边界（Non-Goals）、核心机制契约与 M1–M4 里程碑规格**。

---

## 一、 全景能力对标与核心差距

`ontology-go` 已实现对标 Palantir **OSv2 + AIP** 的核心骨架：**读写合一状态收敛**（`APPLY_USER_EDITS` / `MOST_RECENT_VALUE`）、**写后即读一致性**、**受治理的 Action 事务引擎**（CEL 前置校验 + Go/TS/Python 进程外函数 + Temporal 写回与逆向补偿）、**Ontology-as-Code 编译器与草稿分支发布**、**OpenFGA 关系鉴权下推 + 属性级脱敏**，以及 **REST / GraphQL / 零依赖多语言 SDK / OAuth 2.1 MCP** 消费矩阵。

### 分层能力对比矩阵

| 架构维度 | Palantir Ontology (Foundry OSv2 + AIP) | `ontology-go` 当前实现 | 当前差距与演进结论 |
| :--- | :--- | :--- | :--- |
| **元模型与研发流** | Ontology Manager 可视化建模 + Marketplace 打包 + 分支合并 | YAML 编译器（`internal/spec/model.go`）、SARIF / JSON Schema、破坏性迁移门禁 `PUB002`、OMS 三方文件合并分支（`internal/oms/branch.go`） | **保持 GitOps 单一事实源优势**；补齐零代码只读拓扑/Diff 控制台，不在浏览器端改 Schema |
| **多态与共享语义** | Shared Properties 独立复用、Interfaces 支持继承、接口级关系与跨类型聚合 | `ValueType` 仅复用约束；`InterfaceType`（`internal/query/interface.go`）仅限标量（`IF002`），应用层 `scatter` 扫表无全局排序与 `groupBy` | 升级为 `sharedProperties` + 接口级 Link + SQL `UNION ALL` 下推（**M2**） |
| **派生属性 (Derived)** | 查询期动态计算：跨关系拉取属性、跨 `1:N`/`M:N` 聚合指标、行内表达式 | `Property.DerivedFrom`（`internal/spec/rules.go` `OT008`）**仅专用于** `vector(N)` 向量嵌入 | 扩展为按调用者可见性裁剪（Security-Trimmed）的 SQL 编译期派生属性（**M2**） |
| **高阶多模态属性** | Time Series、Media Sets（文件/OCR）、Geotime 空间算子、强类型 Struct | 无时序；`attachment` 为裸 `TEXT`（`internal/objstore/ddl.go`）；`geopoint`/`struct` 为不透明 `JSONB`（`internal/objstore/codec.go`） | 落地 S3 两阶段绑定 `attachment`、强类型 `struct`、PostGIS `geopoint`（**M3**）；**明确排除内置 `timeseries`** |
| **对象集 (Object Sets)** | 可组合集合代数（`Filter` + `Union/Intersect/Subtract` + `SearchAround` 多跳集合透视） | 单次无状态查询（`internal/query/handler.go`），仅支持单主键关系导航与 3 层 `link` 过滤 | 引入无状态 `ObjectSet` JSON AST + 24h TTL 临时句柄（**M2**） |
| **场景推演 (Scenarios)** | 数据级 Copy-on-Write 沙箱（`scenarioRid`）：隔离执行多步 Action/Function、对比指标后提交 | 仅有 OMS 元数据草稿分支，无运行时数据状态分支，所有 Action 直接改写 `obj.*` | 基于 Delta Overlay 表构建完整 Scenarios 推演与审批沙箱（**M3**） |
| **函数体系 (FoO)** | 支持写编辑函数与**只读计算函数**；内部可调完整强类型 OSDK 与外部服务 | 函数仅服务于写 `ActionType`（`runtimes/README.md`）；读回调仅支持简单 `get` 与 `eq/in` `find` | 新增一等公民只读 `FunctionType` + 声明式 Webhook 出网代理 + 统一内部 OSDK 代理（**M3**） |
| **审计与动作日志** | 自动生成 `[Log] <Action>` 一等对象类型并建立与被改对象的关联 | 独立关系表 `edits.action_run` / `edits.object_edit`（`internal/action/pgcommit.go`），仅支持专用 `/actionRuns` 接口 | 编译器合成零拷贝只读虚拟 `[Log]` 对象类型与虚拟 Link（**M2**） |
| **数据漏斗与自动化** | 百余种批流连接器、属性级时间戳合并、分布式高可用 Automate | `indexer`（`internal/indexer/indexer.go`）仅支持 PG 源且不写 Outbox；行级 `_edit_ts` 比较；`automate`（`internal/automate/poller.go`）单副本且无防环 | 打通统一变更总线、`_edited_props` JSONB、Automate 分片防环（**M1**）；补齐纯 Go Kafka CDC / MySQL / Parquet 连接器（**M3**） |
| **细粒度安全治理** | 对象/属性多维 Markings + 动态角色权限，索引层原生过滤 | OpenFGA `ListObjects` 下推上限 1 万条；属性脱敏（`internal/authz/redact.go`）仅为静态 4 级用户组映射 | 两阶段作用域 SQL 谓词下推突破万级上限 + `visibleToRelation` 动态属性解锁（**M2**） |
| **AI 原生 (AIP)** | Agent Studio、本体子图 RAG 上下文编排、Scenario 提案式人机协同审批 | MCP Server（`internal/mcp/tools.go`）支持 RFC 8693 委托双鉴权、OAuth 2.1、单步 `elicitation` 与 SSE 订阅 | 升级“单步 Elicitation + 多步 Scenario 提案审批”双轨机制 + 确定性 `objects_context` 子图组装（**M4**） |

---

## 二、 锁定的架构边界与明确不做项（Non-Goals）

1. **存储边界（Operational Kernel Only）**：坚守 `PostgreSQL（含 PostGIS）+ OpenSearch + S3 兼容对象存储` 轻量内核，目标承载单本体 **≤1000 万活跃业务对象**；**不引入** ClickHouse、Spark、TimescaleDB 等重型 OLAP / 时序数据库引擎。
2. **多模态取舍（No Core TimeSeries）**：**不在内核实现 `timeseries` 时序存储**（离散业务事件采用带 `timestamp` 的普通 ObjectType，高频传感器原始流留在外部系统并通过只读 `FunctionType` 按需联邦读取）；连接器严守**纯 Go 零 JVM / 零 CGO** 边界。
3. **GitOps 单一事实源（No Browser Schema Authoring）**：YAML + Git + `ontoctl` 是创建和修改本体模型的唯一权威通道；通用 Web 控制台仅提供运行时拓扑查看、对象探索、推演审批与运维监控，不提供网页端 Schema 编辑功能。
4. **查询内核确定性（No Embedded LLM in Core）**：`query-service` 保持 100% 确定性与可审计性，子图上下文组装（`objects_context`）仅做基于权限与 Token 预算的结构化裁剪，不在存储查询层内嵌大模型推理或 Prompt 状态机。

---

## 三、 核心架构机制契约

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
- **S3 附件、空间算子与纯 Go 连接器**：
  - **`attachment` 两阶段绑定**：`POST /attachments/upload` 生成 `staging/{uploader}/{id}` 预签名 PUT URL；仅在 Action 提交将该 ID 写入对象属性后转为 `BOUND(type, pk, prop)`，下载预签名 URL 严格校验父对象 OpenFGA `viewer` 与属性脱敏权限；24h 未绑定暂存文件自动清扫回收。扩展 `OT008` 支持 `vector(N)` 从 `attachment` 派生（内置 `.txt`/`.md` 读取，PDF/OCR 通过可选 `ONTO_TEXT_EXTRACTOR_URL` HTTP 服务抽取）。
  - **`struct` & `geopoint`**：支持 `struct` 强类型字段定义与点号路径过滤；`geopoint` 基于 PostGIS `GEOGRAPHY(Point, 4326)` 与 OpenSearch `geo_point` 支持 `withinDistance` / `withinBoundingBox`。
  - **连接器扩展**：基于成熟纯 Go 生态库（`twmb/franz-go`、`go-sql-driver/mysql`、`parquet-go/parquet-go`、`aws-sdk-go-v2/service/s3`）新增 **Kafka / Redpanda Debezium CDC 消费者**、**MySQL 源连接器**与 **S3 Parquet 批同步器**。

### 6. AIP 双轨提案协同与通用控制台 `web/console`（M4）

- **AI 智能体双轨确认与子图打包**：
  - 保留单步 MCP `elicitation`；新增 `scenario_create` / `scenario_apply_action` / `scenario_diff` / `scenario_propose` 工具组，支持 Agent 在沙箱内连续规划试跑多步动作并提交 `PENDING_APPROVAL` 供人工汇总确认或控制台异步审批。
  - 新增纯确定性 `objects_context` 接口与 MCP 工具：按锚点对象、`maxHops`、`maxTokens` 预算及调用者权限 BFS 组装属性、关联对象、最近虚拟 `[Log]` 与附件摘要（带精确 RID 引用）。
- **通用元数据驱动控制台（`web/console`）**：
  - 由 OMS `/compiled` 与各服务标准 API 驱动的零代码工作台，覆盖四大模块：① **Schema 拓扑图与分支 Diff / 迁移查看器**；② **通用 Object 360° 搜索、聚合与多跳图谱浏览器**；③ **动态 Action 表单与 Scenario 推演对比/审批台**；④ **Indexer / FGA / Automate / Temporal 写回健康监控面板**。

---

## 四、 四阶段交付里程碑（M1 → M4）

| 里程碑 | 核心交付物 | 关键涉及模块 | 验收标志 |
| :--- | :--- | :--- | :--- |
| **M1：底座闭环（✅ 已完成）** | 1. `indexer -> edits.outbox` 统一变更流（含 `initialSync` 与 `before`）<br>2. `_edited_props` JSONB 属性级时间戳迁移与合并<br>3. `automate` 分片租约多副本、`previous`/`changed()`、`maxDepth=5` 防环<br>4. OpenSearch RRF 混合检索 + 发布期 Mapping 自动演进<br>5. TS/Py/Java SDK 与 GraphQL 补齐全文/语义检索、接口查询与强类型 `link.where` | `internal/objstore`<br>`internal/indexer`<br>`internal/automate`<br>`internal/search`<br>`internal/codegen`<br>`internal/graphqlgw` | 源表字段修改秒级触发 `fga-sync` 与边沿 Automate 规则；首次全量同步零误触发；互为因果的 Automate 规则在深度 5 准确熔断 |
| **M2：语义与治理（✅ 已完成）** | 1. 两阶段作用域 SQL 权限下推（突破 1 万行限制）<br>2. `visibleToRelation` 动态属性解锁 + 防侧信道校验<br>3. 零拷贝虚拟 `[Log]` 动作日志对象类型与关联<br>4. `ObjectSet` JSON AST（`searchAround` / 并交差）+ 24h TTL 句柄<br>5. 按调用者裁剪的 SQL `Derived Properties`<br>6. `sharedProperties` + `UNION ALL` 版 `Interfaces v2` | `internal/spec`<br>`internal/authz`<br>`internal/objstore`<br>`internal/query`<br>`internal/codegen`<br>`internal/graphqlgw`<br>`internal/mcp` | 10 万+ 受保护对象表精确完成分组聚合不报 `422`；一次 `ObjectSet` 请求完成 3 跳集合透视；接口查询支持跨类型 `groupBy` 与全局排序 |
| **M3：动效与多模态（✅ 已完成）** | 1. CoW `Scenarios` 沙箱（Overlay 合并、写回拦截、检索修补、乐观锁提交与跨版本保护）<br>2. 独立只读 `FunctionType` + 声明式 Webhook 出网代理 + 内部统一强类型 OSDK<br>3. S3 `attachment` 两阶段绑定/孤儿回收 + 可插拔文本抽取向量化<br>4. 强类型 `struct` + PostGIS / WGS84 `geopoint` 空间查询<br>5. 纯 Go Kafka/Debezium CDC、MySQL、S3 Parquet 连接器 | `internal/action`<br>`internal/query`<br>`internal/attachment`<br>`runtimes/*`<br>`internal/indexer`<br>`internal/codegen`<br>`internal/graphqlgw`<br>`internal/mcp` | 沙箱内连续执行 3 个写回类 Action 不触发外部调用、聚合结果实时反映沙箱变更，Commit 时检测并发版本冲突并重放真实写回 |
| **M4：AIP 与工作台（✅ 已完成）** | 1. MCP Scenario 多步提案工具流（`PENDING_APPROVAL` 异步工作台审批 + `commitNow` 汇总 Elicitation）<br>2. 确定性 Token 预算 `objects_context` 子图打包 API、SDK、GraphQL 与 MCP 工具<br>3. OMS 本体发现、版本 Diff/迁移校验与全栈运维健康聚合接口<br>4. 通用零代码元数据驱动控制台 `web/console` 四大运行时模块 | `internal/query`<br>`internal/mcp`<br>`internal/oms`<br>`internal/codegen`<br>`internal/graphqlgw`<br>`web/console` | 导入任意新 YAML 本体无需写一行前端代码即可在 `web/console` 浏览拓扑、360° 探索对象并审批 AI Agent 提交的多步 Scenario 提案 |

---

## 五、 企业级深化演进路线图（Stage 1 → Stage 4）

> 在完成 M1–M4 底座、内置 IAM/OIDC SSO、AIP Agent 工作室、多语言适配、双轨 UUID + 业务编码引擎与 Docker Compose 全栈开发环境部署后，对照完整版 Palantir Foundry Ontology + Kinetic + AIP + Workshop 锁定以下四阶段深化演进计划。

### 修订后的架构边界

1. **轻量运行内核不变**：坚守 `PostgreSQL（含 PostGIS + RLS）+ OpenSearch + RustFS S3`，不引入 ClickHouse / Spark / TimescaleDB 等重型 OLAP / TSDB 内核。
2. **受控混合建模流**：GitOps YAML 仍是生产主干权威源，开放 `web/console` **仅限 OMS 草稿分支（Branch）** 的可视化建模编辑与标准 YAML/Patch 导出。
3. **零拷贝与外接时序联邦**：新增 `datasource.mode: VIRTUAL` 零拷贝只读对象类型（PG/MySQL/REST）与外接 `BaseType: timeseries` 联邦读取协议，原始时序流不落本地 PG。
4. **AI 执行确定性边界**：`AIP Logic` 仅执行只读推理与强类型结构化输出，写变更一律经由 `ActionType` / `Scenario`；默认 `live` 模式缺失密钥即返回 `503 LLM_PROVIDER_NOT_CONFIGURED`，离线/CI 评测通过显式 `replay` 录制回放模式运行并输出 `X-AI-Provider-Mode` 响应头。

### 四阶段交付清单

| 阶段 | 核心交付物 | 关键领域模块（领域语义命名） | 验收标志 |
| :--- | :--- | :--- | :--- |
| **Stage 1：生产交付与多租户安全底座** | 1. 修复 IAM `prompt=login` 演示登录跳转循环<br>2. 全栈对齐 `deploy/helm/ontology`（IAM/Workbench/Agent/4 前端/RustFS/Split-Horizon）<br>3. 控制面与数据面多租户隔离（`_org_id` + PostgreSQL RLS + `SET LOCAL app.current_org_id` + `tenantScope`）<br>4. 多维 Markings (CBAC) 强制交集（与 OpenFGA 严格 AND 叠加）及派生/附件/AI 上下文自动传播 | `internal/tenant`<br>`internal/authz`<br>`internal/iam`<br>`internal/objstore`<br>`internal/oms`<br>`internal/query`<br>`internal/action`<br>`deploy/helm/ontology` | 跨租户零越权（PG RLS 实测）；多维 Marking 交集及派生/Agent 自动传播通过；`helm lint`/`helm template` 全栈通过；IAM `prompt=login` 无循环 |
| **Stage 2：治理闭环与运行时增强** | 1. OMS 编译期字段级 Data Lineage DAG（`GET /lineage`）与发布爆炸半径分析（`POST /diff/impact`）<br>2. 声明式 Data Health 质量检查（新鲜度/空值率/外键/唯一性）与告警流水<br>3. 常规 `ActionType` 原生多级人工审批流（`ApprovalPolicy`）与表单动态规则<br>4. `LinkType` 一等边属性（`joinTable.properties`）<br>5. 基于 `edits.outbox` + PG `LISTEN/NOTIFY` 的 Live ObjectSet SSE 实时订阅 | `internal/spec`<br>`internal/oms`<br>`internal/indexer`<br>`internal/action`<br>`internal/query`<br>`web/console` | 发布前准确输出破坏性变更影响面；质检准确捕获延迟与空值告警；高危 Action 自动挂起多级审批并通过后落盘/写回；边属性读写与 SSE 断线续传实测通过 |
| **Stage 3：AIP 工程化与零拷贝联邦** | 1. 一等声明式 AI 函数 **AIP Logic**（`functionTypes(kind: llm)`，强类型 JSON Schema 输出 + 权限/Marking 继承）<br>2. **AIP Evals** 评测套件（`evals/*.yaml`、`ontoctl eval run` CLI 与控制台回归对比）<br>3. 按租户/用户/函数维度的 LLM Token 与费用配额账本（`429 AI_QUOTA_EXCEEDED`）<br>4. 零拷贝只读 **Virtual Tables**（PG/MySQL/REST）与外接 **`timeseries`** 联邦读取协议 | `internal/agent`<br>`internal/spec`<br>`internal/query`<br>`cmd/ontoctl`<br>`web/console` | `AIP Logic` 严格区分 `live`（无 Key 报 503）与 `replay`（CI 100% 确定性通过）；超配额精准阻断；Virtual Table 直查外部库与外接时序点位查询 E2E 通过 |
| **Stage 4：混合建模、低代码视图与资产包** | 1. `web/console` **Model Studio**（OMS 草稿分支可视化编辑 + 实时编译诊断 + YAML/Git Patch 导出 + 合并激活）<br>2. 声明式 `views/*.yaml`（**Object Views** 360° 详情页 + **轻量化 Workshop** 变量联动渲染引擎）<br>3. **Ontology Package (`.ontopkg.tar.gz`)** 打包导出、参数绑定插槽与跨租户一键安装（Marketplace） | `internal/spec`<br>`internal/oms`<br>`cmd/ontoctl`<br>`web/console` | 草稿分支可视化改模型并导出标准 YAML；1 套示例视图迁移至纯声明式 `views/*.yaml` 完整运行；资产包跨新租户参数化一键安装成功 |
