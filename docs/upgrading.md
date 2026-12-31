# 升级说明

---

## 升级到 1.4.0（从 1.3.0 升级）

**1.4.0** 在 1.3.0 基础上补齐其余全量企业级本体能力：文档多实体子图抽取与跨对象守恒不变量、联邦智能体/评测矩阵/缺参追问/`skillTypes`/MCP 资源订阅与 GraphQL 订阅保活、ObjectView 受控多页签与参数化水印档案、Workshop 嵌入子模块与暂存动作购物车、湖仓 Iceberg `MERGE`/`SCD_TYPE_2` 与事件驱动管道 DAG、S3/SFTP 增量清单/HyperAuto 启发式关系/Drift 提案/软删列安全回收/函数第 9 门禁/Automate 历史回测、共享对象表缺列自动补齐，以及定期权限复核战役、到期授权自动回收、企业微信与国密/国际签名通用 Webhook、租户级 FinOps 归因、双向 GitOps 与 `.ontopkg` 跨环境推广语义预检。数据库迁移为 `000109`–`000117`。从 1.2.0 或更早版本直接跨版本升级的部署，请先按[升级到 1.3.0](#升级到-130从-120-升级)完成安全修复相关的升级前检查、服务账号授权和遗留授权清理。

下面的变化不使用新功能也会遇到：

- 从分支合并来的流水线，可能已经丢失[冷却时间和级联开关](#流水线的冷却时间和级联开关随分支合并)，请检查；
- 智能体会话有[新状态 `WAITING_CLARIFICATION`](#智能体可以暂停并向用户提问迁移-000109000112)，提案的[检查项从 8 项变为 9 项](#函数可以声明契约测试规则-ft010)，自行开发的客户端请适配；
- 批量动作参数里的 [`{{$batch.…}}`](#一批里提交不同类型的动作) 会被当作引用，[MCP 通知](#mcp-客户端可以订阅资源变化)的发送方式有变化；
- 选中推演沙箱时提交的提取草稿，[不再标为已提交](#从一份文档提取主对象和多行明细迁移-000109)；
- 已到期的 Cipher 许可会被自动删除。它们此前已经不能使用，但仍留在列表里；
- 报告订阅的[群通知标题不再包含数据](#报告可以带参数按对象生成档案迁移-000110000114规则-au010vw007)，以前发出的群消息请自行检查；删除报告或订阅时，已生成的 PDF 会一并删除；
- 多组织共用对象表发布同名但类型冲突的属性时，现在严格返回 [`409 COLUMN_TYPE_CONFLICT`](#首次发布时补齐对象表缺少的列)；
- 函数的[回调地址改为各 Pod 自己的地址](#函数的回调发到发起调用的-podhelm-部署kubernetes-托管函数)，自己写了网络策略的部署请检查；平台托管在 Kubernetes 上的函数，升级后要发布一个新版本才能读取数据；
- 时序公式和相关性分析[会检查单位](#时序公式和相关性分析会检查单位)：量纲不同时返回 422，单位不同时先换算再计算，已有卡片的结果可能变化；
- 按接口导出的 CSV 和 Excel [列有变化](#对象可以导出为-parquet迁移-000117)，也可能需要填写理由；
- 自然语言查询可能返回[多跳查询](#自然语言查询支持多跳关系和接口)，自行调用这个接口的客户端请适配。

升级步骤：

1. 执行[备份](backup-and-restore.md)。
2. 完成升级前检查：
   - 从分支合并来的流水线，请核对[冷却时间和级联开关](#流水线的冷却时间和级联开关随分支合并)；
   - 多组织共用一套部署的，请核对[共享对象表补列与类型冲突说明](#首次发布时补齐对象表缺少的列)。
3. 执行数据库迁移 `000109`–`000117`（Helm 升级会自动按序执行）。九项迁移不改动业务对象表 `obj.*`：新增严格租户 RLS 治理表 `agent.eval_matrix_run`、`query.live_report_dossier_job`、`pipeline.trigger_subscription`、`indexer.file_sync_manifest`、`iam.access_review_campaign` 和 `iam.access_review_item`，给 `media.extraction_pipeline`、`media.extraction_draft`、`agent.session`、`query.live_report`、`query.live_report_subscription`、`query.live_report_snapshot`、`automate.dead_letter`、`pipeline.definition`、`pipeline.dataset`、`indexer.sync_state`、`oms.branch_protection`、`iam.user_group`、`iam.role_assignment`、`iam.principal_marking` 和 `notify.user_preference` 加列，并重建 `agent.session`、`agent.turn`、`agent.tool_call`、`ops.health_check_result`、`query.live_report_snapshot`、`query.export_job`、`notify.channel` 与 `notify.delivery` 的检查约束，重建时会短暂锁住这些元数据表。**请先完成全部迁移，再更新服务**：新版服务会读取这些迁移新增的列，缺少时相关请求会失败。例如缺少 `000113` 时，`iam-service` 无法读取组成员，各服务无法发送通知；缺少 `000114` 时，`automate-service` 无法保存失败的运行；缺少 `000115` 时，写入数据集的流水线虽然已经写入数据，但无法保存运行状态；缺少 `000112` 时，自动触发的智能体和真实调用模型的智能体评测无法创建会话。
4. 滚动更新全部平台服务与控制台：请先升级 `iam-service` 与 `pipeline-runner`，再升级 `oms`（旧版 `pipeline-runner` 不认识 `MERGE` 和 `SCD_TYPE_2`，会把结果追加到数据集）；接着升级 `action-service`，再升级 `query-service`（提交明细草稿时它调用 `action-service` 的新接口）；之后升级 `agent-service`、`automate-service`、`fga-sync`、`indexer`、`mcp-server` 和 `graphql-gateway`，最后重启 `web-console`。
5. 全部服务完成升级前，请勿发布使用[新能力](#140-核心新能力与变更说明)的本体版本（规则 `HC006`、`SK001`、`AG002`、`VW017`、`VW018`、`FT010`、`LT010`，派生属性的 `edgeProperty`，以及自动化或 Workshop 里的 `generateDossier`、`stageAction`）。旧版 `query-service` 不认识关系属性的 `maskingPolicy`，会返回未脱敏的值。建议先用新版 `ontoctl validate --schema` 完成编译期校验。

### 1.4.0 核心新能力与变更说明

- **文档多实体子图抽取、跨对象守恒不变量、联邦智能体、评测矩阵与实时订阅（迁移 `000109`、`000112`，规则 `HC006`、`SK001`、`AG002`）**：
  - 支持 `POST /api/v1/ontologies/{ont}/actions/applyBatch` 异构批量动作与 `{{$batch.<stepId>}}` 引用、文档 `SUBGRAPH` 主从子图抽取与沙箱暂存、`crossObjectInvariants` 跨对象数量/合计不变量（含告警 `OntologyCrossObjectInvariantViolated`）；
  - 本体可声明版本化 `skillTypes` 与跨本体联邦只读智能体；支持多模型 × 多提示词评测矩阵、`ask_clarification` 缺参追问、安全裁剪 MCP `resources/subscribe` 推送以及 GraphQL SSE 订阅心跳保活。
- **ObjectView 360° 多页签、参数化档案模板与 Workshop 子模块/动作购物车（迁移 `000110`、`000114`，规则 `VW017`、`VW018`）**：
  - `ObjectView` 支持受控 `tabs[]`（服务端按 `access` 剥离无权页签并按权限指纹隔离 `ETag`），可组合渲染 `propertyGroups`、`linkedTables`、`spatial_map`、`process_flow`、`media_preview` 与 `quiver_card`。
  - `LiveReport` 支持 `parameters[]` 与 `POST /api/v1/ontologies/{ont}/reports/{reportId}/generate-dossiers` 单对象水印 PDF 及批量水印 PDF ZIP（上限 100 对象，高敏强制 HTTP `428` 事由确认，写入不可篡改 `audit.read_log(channel='report_dossier')`）。详见[下文](#报告可以带参数按对象生成档案迁移-000110000114规则-au010vw007)。
  - `WorkshopWidget` 新增 `embedded_module`（`VW018` 校验参数类型、环引用与最大深度 3）及 `enableActionCart: true` 暂存动作购物车（支持 `ModeValidate` 预检、原子批量提交或一键转存 CoW Scenario）。
- **湖仓 Iceberg `MERGE / SCD_TYPE_2`、事件驱动管道 DAG、增量文件、漂移提案、软删列回收、函数第 9 门禁与 Automate 历史回测（迁移 `000111`、`000115`、`000116`，规则 `FT010`）**：
  - `ICEBERG_DATASET` 支持 Copy-on-Write `MERGE` 与 `SCD_TYPE_2`（并发提交冲突返回 `409 ICEBERG_COMMIT_CONFLICT`）；管道支持 `triggers.upstreams[]`（防环返回 `409 PIPELINE_TRIGGER_CYCLE`）。使用前请看[说明和已知限制](#流水线可以按主键合并保留历史版本并由上游触发迁移-000111000115)。
  - S3/SFTP 新增 `syncMode: incremental_files`（`indexer.file_sync_manifest`），详见[下文](#按文件增量同步-s3-parquet-和-sftp迁移-000111000116)。
  - `HyperAuto` 支持 `inferHeuristicLinks: true`；`POST /api/v1/ontologies/{ont}/drift/propose` 一键生成草稿分支补丁提案；`POST /api/v1/ontologies/{ont}/storage/reclaim-columns` 与 `ontoctl storage reclaim` 受控回收过保留期的软删物理列（强制 HTTP `428` 检查点存证）。执行前请看[说明](#回收已删除属性占用的物理列)。
  - 新增 `functionTests`（规则 `FT010`）、`ontoctl fn test` 与主干保护第 9 门禁 `function_contract_tests`；新增零副作用历史回测 `POST /api/v1/ontologies/{ont}/automations/{name}/backtest`。函数契约测试和回测都有已知限制，见[函数契约测试](#函数可以声明契约测试规则-ft010)和[历史回测](#自动化可以用历史事件回测)。
- **定期权限复核战役、到期授权回收、企微/签名 Webhook、FinOps 归因、双向 GitOps 与 `.ontopkg` 推广预检（迁移 `000113`）**：
  - `iam.user_group`、`iam.role_assignment`、`iam.principal_marking`、`iam.cipher_license` 均支持可选 `expiresAt` 与后台定时清扫回收（`POST /api/v1/iam/grants/sweep-expired`），同步刷新 OpenFGA 并记录 `grant.expired_revoked` 审计日志。
  - 新增定期权限复核战役接口 `/api/v1/iam/access-reviews/campaigns*`：按 `MARKING | ROLE | GROUP | CIPHER_LICENSE | ALL_HIGH_SENSITIVITY` 快照活跃授权，严禁自我复核（`403 SELF_REVIEW_FORBIDDEN`），封存时原子撤权并生成 `SHA-256` / 国密 `SM3` 哈希链存证回执。
  - 通知中心新增 `WECOM`（企业微信机器人 Markdown）与 `WEBHOOK`（支持 `HMAC-SHA256` 与国密 `HMAC-SM3` 签名头 `X-Onto-Signature-256` / `X-Onto-Signature-SM3`），先验出站白名单再解析 `secretRef`；同步扩展用户偏好 `wecomEnabled` / `webhookEnabled`。
  - 新增租户级统一 FinOps 归因接口 `GET /api/v1/finops/summary` 与 `ontoctl finops summary`，按组织/本体/消费者/模型汇总 API、AI 成本、管道/同步、托管函数与对象存储占用。
  - 新增双向 GitOps 命令 `ontoctl branch pull`、`ontoctl branch diff` 与 `.onto-branch-lock.json` 乐观并发锁（远端分支头推进时 `POST .../branches/{branch}/versions` 严格返回 `409 BRANCH_HEAD_CONFLICT`）；新增 `POST /api/v1/packages/preflight-diff` 与 `ontoctl package preflight` 零写入检查目标环境连接器/密钥/Webhook 槽位、OSDK 应用漂移与下游联邦本体兼容性。
- **关系属性、加权图分析、多跳自然语言查询、时序单位与 Parquet 导出（迁移 `000117`，规则 `LT010`）**：
  - `searchAround` 支持 `edgeWhere`，派生属性可以汇总关系属性，关系属性可以设置 `maskingPolicy`，见[说明](#关系的属性可以筛选汇总和脱敏规则-lt010)；最短路径和 PageRank 可以用 `weightProperty` [加权](#图分析可以按关系的属性加权)。
  - 自然语言查询支持最多 3 跳关系和接口；时序公式新增 `detectAnomalies` 并检查单位；受控导出新增 `parquet` 格式。使用前请看[自然语言查询](#自然语言查询支持多跳关系和接口)、[时序单位](#时序公式和相关性分析会检查单位)和[导出](#对象可以导出为-parquet迁移-000117)的已知限制。

### 一批里提交不同类型的动作

- **新接口 `POST /api/v1/ontologies/{ont}/actions/applyBatch`（新功能，无需操作）**：
  - 每条请求用 `actionType` 指明动作，一批最多 100 条。默认每条各自提交；`atomic: true` 时全部成功或全部不提交，带 `WRITEBACK` Webhook 的动作仍不能用于原子批量。
  - 请求可以带 `stepId`，后面的参数用 `{{$batch.<stepId>}}` 引用它创建或修改的第一个对象的主键，用 `{{$batch.<stepId>.<对象类型>}}` 指定对象类型。例如先创建订单，再创建引用该订单的明细。
  - 引用的步骤不存在、排在后面或没有成功时返回 `UNRESOLVED_BATCH_STEP_REF`；`stepId` 不合规或重复时返回 `INVALID_BATCH_STEP_ID`、`DUPLICATE_BATCH_STEP_ID`。非原子批量的错误写在各条结果的 `error` 里，HTTP 状态仍为 200。
- **原有的 `/actions/{action}/applyBatch` 也支持这些写法（请检查参数内容）**：
  - 字符串参数里的 `{{$batch.…}}` 此前原样保存，现在会被当作引用替换，无法解析时该条请求被拒绝。单条的 `/apply` 不受影响。
  - 结果新增 `stepId`、`actionType`、`createdPrimaryKey` 三个字段，原有字段不变。

### 智能体可以暂停并向用户提问（迁移 `000109`、`000112`）

- **缺少必填参数时，智能体可以用工具 `ask_clarification` 提问（自行开发界面的请适配）**：
  - 会话进入新状态 `WAITING_CLARIFICATION`，问题和表单字段在会话的 `pendingClarification` 里，并发送事件 `clarification.requested`。控制台已支持填写。
  - 用 `POST /api/v1/agent/sessions/{id}/clarify` 提交 `clarificationId` 和 `answers`，只有会话所有者可以回答。答案不符合字段要求时返回 `422 CLARIFICATION_VALIDATION_FAILED`，`fieldErrors` 说明每个字段的问题。
  - 用户发起的会话都有这个工具，不需要在本体里声明，因此调用 `agent-service` 的自有界面都可能遇到新状态。
  - 等待回答时也可以直接发送普通消息，答案可以写在消息里，但不做字段校验。提问随即关闭，会话发送事件 `clarification.skipped`，智能体读取这条消息后继续。之后再提交表单返回 `409 SESSION_NOT_WAITING_CLARIFICATION`。
- **自动触发的智能体、智能体评测和子智能体不会提问（按 `surface` 筛选会话的程序请适配）**：
  - 这些会话里没有人回答问题，因此不提供 `ask_clarification`，智能体根据已有信息直接作答。
  - 自动触发的会话和评测会话的 `surface` 现在分别为 `automation` 和 `evaluation`，此前都是 `web_console`。
- **已知限制**：
  - 命令行工具 `onto-agent`、企业工作台示例和 Workshop 的智能体组件不显示提问。用户可以在控制台回答，或直接再发一条消息。
  - `onto-agent -p … --output-format stream-json` 遇到提问时不会退出。

### 智能体技能可以随本体发布（规则 `SK001`、`AG002`）

- **本体可以声明 `skillTypes`（新功能，无需操作）**：
  - 技能写明适用场景、步骤以及用到的动作和函数，随本体版本一起发布。用到的动作和函数必须设置 `ai.exposeToAgents: true`。
  - 原有的 `SKILL.md` 文件继续有效；与本体技能同名时使用本体里的技能。
  - 智能体默认能看到本体里的全部技能。在 `capabilities.skills` 里列出技能后只能使用列出的技能，`SKILL.md` 里的技能也不再可用。
- **智能体可以只读查询其他本体（新功能，无需操作）**：
  - `capabilities.objectTypes` 可以写 `<别名>.<对象类型>` 或 `@<别名>.<接口>`，对方本体须已导入并在 `exports` 里导出它们。跨本体的动作仍不允许。
  - 新工具 `ontology_interface_search` 按接口查询，默认包括同一组织内其他本体的实现类型。声明了 `capabilities.objectTypes` 的智能体只能查询其中列出的接口。

### 对比多个模型和提示词（迁移 `000109`）

- **评测集可以按“模型 × 提示词版本”成组运行（新功能，无需操作）**：
  - `POST /api/v1/agent/evals/suites/{id}/matrix` 最多比较 4 个模型和 4 个提示词版本，合计不超过 12 组，返回每组的通过率、延迟和费用，并给出推荐组合。历史结果在 `GET /api/v1/agent/evals/matrix-runs`。
  - 默认真实调用模型，每组都要运行整个评测集，费用按组数增加。所选模型没有配置 `ONTO_OPENAI_API_KEY` 或 `ONTO_ANTHROPIC_API_KEY` 时返回 503；`providerMode: "replay"` 不调用模型。
- **新命令 `ontoctl eval run` 和 `ontoctl eval matrix`（新功能，无需操作）**：可以在 CI 里运行评测，默认为 `replay` 模式，用 `--mode live` 调用真实模型。`eval run` 的通过率低于 `--min-pass-rate`（默认 1.0）时退出码不为 0。

### 从一份文档提取主对象和多行明细（迁移 `000109`）

- **提取请求和提取流水线可以设置 `extractionMode: "SUBGRAPH"`（新功能，无需操作）**：
  - `subgraphBlueprint` 声明最多 10 种明细及其动作，例如从一份采购单提取订单和各行物料。提交草稿时，主对象和明细在一个原子批量里写入。现有流水线保持 `SINGLE`，行为不变。
  - 一份草稿最多 99 行明细，因为一批最多 100 条动作，主对象占一条。文档超过 99 行时，草稿带一条警告，写明有多少行没有保留，流水线不会自动提交它。提交超过 99 行时返回 `400 SUBGRAPH_TOO_MANY_ROWS`。
- **草稿可以先写入推演沙箱（新功能，无需操作）**：
  - 提交时设置 `stageInScenario: true`，`SINGLE` 和 `SUBGRAPH` 草稿都写入沙箱，不改动生产数据。草稿仍为待审核状态，之后还可以正式提交。
  - 默认新建沙箱，可以用 `scenarioName` 命名。用 `scenarioId` 写入已有的沙箱时，需要该沙箱的 `CONTRIBUTOR` 权限；两个参数不能同时使用。
  - 写入沙箱时每条动作各自提交，部分失败时仍返回 200，请检查响应里的 `stagingStatus`：值为 `PARTIAL_FAILED` 时，`failedSteps` 列出失败的动作和原因。一条都没有写入时返回 `422 SCENARIO_STAGING_FAILED`，新建的沙箱会被丢弃。
- **选中沙箱时提交草稿，不再标为已提交（在沙箱里提交过草稿的请检查）**：
  - 请求带 `X-Onto-Scenario`（控制台选中了沙箱）时，草稿写入该沙箱，状态仍为待审核。此时运行的提取流水线不会自动提交，草稿带一条警告并转给审核人。
  - 此前这样的草稿只写入了沙箱，却变为 `SUBMITTED` 或 `AUTO_COMMITTED`，不能再次提交。它们的 `actionResponse.status` 是 `SCENARIO_APPLIED`，升级不会修改它们。如果对应的沙箱没有提交，数据就不在生产中，请重新提取文档并提交。

### 报告可以带参数，按对象生成档案（迁移 `000110`、`000114`，规则 `AU010`、`VW007`）

- **实时报告可以声明 `parameters`（新功能，无需操作）**：
  - 参数类型为 `objectRef`、`objectSet`、`string`、`date` 或 `timestamp`，在标题、正文和筛选条件里用 `{{params.<参数>}}` 或 `{{params.<参数>.<属性>}}` 引用。调用者无权查看的属性显示为 `[REDACTED]`。
  - 对象集参数的值是主键字符串的列表或一个对象集，类型必须与声明一致，不能指向其他本体。空列表得到空区块；无效的值返回 `400 INVALID_REPORT_PARAMS`；没有传入时，引用它的区块显示错误。
  - 参数的默认值和订阅不能直接使用一天后失效的临时对象集，请先保存对象集。保存带对象集默认值的报告时，编辑者要能读取这个对象集，否则返回 400。
  - 缺少必填参数时，`render` 返回的结果标为预览（`preview: true`），并在 `missingParameters` 列出缺少的参数。导出 PDF、新建或启用订阅、手动派发返回 `400 INVALID_REPORT_PARAMS`；定时派发跳过这一次，并通知订阅的创建人。给已有订阅的报告增加必填参数后，请在控制台填好参数，再在订阅上点“改用当前参数”。
  - 新增两种区块：`chart`（柱状、折线、占比）和 `process_summary`（流程摘要）。原有报告和订阅不变，订阅可以保存固定的 `parameters`。
- **`POST /api/v1/ontologies/{ont}/reports/{reportId}/generate-dossiers` 为每个对象生成一份带水印的 PDF（新功能，无需操作）**：
  - 一个对象返回 PDF；多个主键或对象集返回 ZIP，最多 100 个对象。只要有一个对象不存在或调用者无权查看，整批都不生成。
  - 数据为机密以上级别或带有标记时，默认需要填写至少 8 个字的理由，否则返回 `428 EXPORT_JUSTIFICATION_REQUIRED`。
  - 生成记录在 `GET …/reports/{reportId}/dossier-jobs`，看得到报告的用户都能查看。平台只保存记录，不保存文件。
  - Workshop 按钮可以用 `generateDossier` 生成档案。
- **多步自动化可以用 `generateDossier` 为每个接收人生成档案（新功能，无需操作）**：
  - 必须用 `recipients` 写明 1–100 个用户名，不能用模板，否则编译报错 `AU010`。每人各得到一份按自己权限生成的 PDF，保存 168 小时，只有本人能下载：在控制台的报告快照列表里，或在业务门户点通知里的链接。
  - 需要为 `query-service` 配置对象存储（`ONTO_S3_*`），否则步骤失败，错误为 `503 STORAGE_UNAVAILABLE`。报告还要设为全组织可见，或共享给用户 `automate:<自动化名称>`。
  - 数据敏感而步骤没有写 `justification` 时，步骤失败，错误为 `428 EXPORT_JUSTIFICATION_REQUIRED`。
  - 重试不会重复发送。档案过期后再重放，步骤失败，错误为 `410 DOSSIER_EXPIRED`。
- **订阅的群通知标题不再包含参数的值（请检查以前的群消息）**：标题里的参数在飞书、钉钉、企业微信和 Webhook 通知里显示为“…”。使用过带参数标题的，以前发出的群消息可能含有群成员无权查看的数据。个人站内信和邮件不变。
- **删除报告或订阅时，已生成的 PDF 一并删除（请清理以前留下的文件）**：
  - 此前只删除记录，PDF 会一直留在对象存储的 `reports/` 下，需要自行清理。
  - 对象存储不可用时返回 `503 STORAGE_UNAVAILABLE`，报告、订阅和记录都会保留，但部分 PDF 可能已经删除，请稍后重试。
  - `query-service` 在生成档案时中断，可能留下没有记录的 PDF。建议为 `reports/` 设置生命周期规则，在最长保留期之后几天自动删除。
- **通知里的报告链接可以打开报告（无需操作）**：此前的链接打不开，旧通知里的链接现在也能使用。
- **流程分析接口新增真实的平均值、P90 和超时次数（无需操作）**：转换增加 `avgTransitionSeconds`、`p90TransitionSeconds`、`slaBreachCount`，汇总增加 `avgCycleSeconds`，原有字段不变。
- **报告的 `render` 和 PDF 接口现在拒绝无法解析的请求体和未知字段（请检查自行开发的客户端）**：返回 `400 INVALID_BODY`，此前会忽略。
- **回退到旧版本时，请同时回退迁移 `000114`**：否则有自动化档案时，旧版 `query-service` 读取接收人的快照列表和清理过期文件都会报错。回退迁移会删除这些档案的记录，PDF 仍留在对象存储里。

### 对象视图可以分页签（规则 `VW017`）

- **`objectView` 可以声明 `tabs`（新功能，无需操作）**：
  - 每个页签可以包含属性组、关联表、时序图、地图、流程轨迹、媒体预览、Quiver 卡片和动作，用 `visibleWhen` 按属性值决定是否显示。
  - 声明 `tabs` 后，控制台不再显示视图顶层的 `propertyGroups`、`linkedTables` 和 `timeseriesCharts`，请把它们移到页签里；顶层的 `headerKpis` 和 `actions` 仍然显示。
  - `access` 限制哪些用户能看到页签，由 `oms` 在返回本体时去掉无权查看的页签。它不限制读取数据：需要保密的属性仍须设置密级、标记或对象权限。

### Workshop 可以嵌入其他应用、暂存动作后一起提交（规则 `VW007`、`VW018`）

- **组件 `embedded_module` 嵌入另一个 Workshop 应用或它的一页（新功能，无需操作）**：用 `inputBindings` 和 `outputBindings` 在两个应用之间传递变量，最多嵌套 3 层，不能循环嵌套。没有目标应用权限的用户看到的是提示。在嵌入的应用里选择推演沙箱，对整个页面生效。
- **应用设置 `enableActionCart: true` 后，可以先暂存多个动作再一起提交（新功能，无需操作）**：
  - 动作表单里多出“加入待办方案”按钮，按钮事件 `stageAction` 也可以加入。使用 `stageAction` 的应用必须设置 `enableActionCart: true`，否则编译报错 `VW007`。每个动作加入时立即预检，有动作未通过时不能提交。
  - 在嵌入的应用里暂存的动作进入最外层应用的清单。只要有一个嵌入的应用设置了 `enableActionCart: true`，最外层应用就显示清单，自己不必设置。
  - 提交使用[一批里提交不同类型的动作](#一批里提交不同类型的动作)的接口，全部成功或全部不提交，最多 100 个动作；带 `WRITEBACK` Webhook 的动作不能这样提交。
  - 也可以改为写入新的推演沙箱，这时每个动作各自提交。只写入了一部分时，清单列出已写入的动作，未写入的留在清单里并注明原因；可以在同一沙箱中继续，也可以丢弃沙箱，已写入的动作会放回清单。一个都没有写入时，新建的沙箱会被丢弃。
  - 已经选中沙箱时，提交同样是逐个写入该沙箱，已写入的动作不会再次提交。
- **已知限制**：暂存的动作只保存在当前页面，刷新或离开后丢失。

### 流水线可以按主键合并、保留历史版本，并由上游触发（迁移 `000111`、`000115`）

- **写入数据集时可以选择 `MERGE` 或 `SCD_TYPE_2`（新功能，无需操作）**：
  - `MERGE` 按 `mergeKeys` 更新或新增行，`deleteWhen` 删除满足条件的行。`SCD_TYPE_2` 按 `businessKeys` 保留每次变化，并增加 `_valid_from`、`_valid_to`、`_is_current` 三列。现有流水线的写入模式不变。
  - `deleteWhen` 可以用 `=`、`!=`、`<>`、`IN`、`IS NULL`、`IS NOT NULL`、`IS TRUE`、`IS FALSE`，并用 `AND`、`OR` 和括号组合，优先级与 SQL 相同。其他写法在运行时返回 `INVALID_DELETE_WHEN`，保存时不检查。
  - 这两种模式每次运行都在内存里读取并重写整个数据集，下游流水线随后也会读取全部数据。数据集较大时，请先评估 `pipeline-runner` 的内存。
  - 运行期间数据集被其他写入修改时，本次运行失败，错误为 `ICEBERG_COMMIT_CONFLICT`，请重新运行。
- **流水线可以用 `triggers.upstreams` 声明上游（新功能，无需操作）**：
  - 上游数据集有新快照（`ICEBERG_DATASET`）或对象类型完成同步（`OBJECT_TYPE`）后自动运行。上下游形成循环时，保存返回 `409 PIPELINE_TRIGGER_CYCLE`。
  - `debounceSeconds` 是同一上游两次触发的最短间隔，默认 15 秒，填 0 也按 15 秒。第一次变化立即触发，间隔内的后续变化合并为一次，在间隔结束时按最新的变化运行。
  - `branch` 指定数据集的分支，默认 `main`，其他分支的快照不会触发。对象类型只在 `main` 上同步，填写其他分支时，保存返回 `400 INVALID_PIPELINE_TRIGGER`。
  - 流水线对某个数据集声明了启用的触发后，何时运行只由这个触发决定，不再因为读取该数据集或 `dependsOnDatasets` 而对每个快照立即运行。
  - 同步完成但发现来源表结构有变化（`DRIFT_DETECTED`）时照常触发；被 `BLOCK` 策略阻止的同步，以及只检查结构的操作不触发。
  - 首次保存触发，或触发随分支合并到主干时，如果上游已有数据，流水线会立即运行一次。
- **已知限制**：
  - `MERGE` 用新行替换整行：本次结果里没有的列会变为空值，请输出全部列。
  - `SCD_TYPE_2` 不处理来源里已删除的行，它们仍是当前版本。
  - 触发发生在流水线的 `cooldownSeconds` 冷却时间内时会被跳过，要等上游下一次变化才运行。声明了触发的流水线，请用 `debounceSeconds` 控制频率。

### 流水线的冷却时间和级联开关随分支合并

- **请检查从分支合并来的流水线**：此前合并分支时会漏掉 `cooldownSeconds` 和 `cascadeEnabled`，在分支里新建的流水线，合并后变回默认值（冷却 0 秒、启用级联）。升级不会补回这些值，需要时请重新设置。
- **不再误报冲突（无需操作）**：主干流水线设置过冷却时间或关闭过级联时，在分支里修改或删除它，合并时此前会返回 `409 MERGE_CONFLICT`，即使主干没有变化。主干没有变化时，已打开的分支现在可以直接合并。
- **主干改了这两项时会报告冲突**：分支里也修改或删除了同一条流水线时，合并返回 `409 MERGE_CONFLICT`，此前不会发现。

### 按文件增量同步 S3 Parquet 和 SFTP（迁移 `000111`、`000116`）

- **数据源可以设置 `syncMode: incremental_files`，每轮只读取新增或变化的文件（新功能，无需操作）**：
  - 首次同步是全量快照。从文件里消失的行和被移走的文件，要到下一次全量快照才会删除对应的对象。
  - 全量快照默认每 `ONTO_INDEXER_FULL_INTERVAL`（1 小时）做一次。设置 `fullReconcileEveryRuns: N` 后，该数据源改为每 N 轮做一次，不再按时间间隔。N 越大，已删除的行保留得越久。
  - 一个文件的数据全部写入后才记为已读，中断后会重读这个文件，不会跳过。属性或 `columnMapping` 变化后，所有文件会重读一遍。
  - 同一对象出现在多个文件里时，以时间戳较新的行为准，晚到的旧文件不会覆盖新数据。Parquet 数据源须声明 `timestampColumn`，否则以最后读取的文件为准。
  - 全量快照会把全部文件的数据读入内存，请按数据量配置 `indexer` 的内存。
- **只支持 `s3_parquet` 和 `sftp` 连接器**：其他连接器使用这个设置时，编译报错 `OT033`。
- 默认的 `polling` 和 `logical_replication` 不受影响，现有的 Parquet 和 SFTP 数据源无需修改。

### 回收已删除属性占用的物理列

- **可以回收用 `dropProperty` 删除的属性留下的列（新功能，无需操作）**：
  - 入口有控制台本体管理里的“回收软删物理列”、`ontoctl storage reclaim` 和 `POST /api/v1/ontologies/{ont}/storage/reclaim-columns`，只有本体所有者可以使用。升级不会自动回收任何列。
  - 默认只预览。实际删除需要设置 `dryRun: false`（命令行为 `--dry-run=false`）并填写至少 10 个字的理由，否则返回 `428 JUSTIFICATION_REQUIRED`；理由写入审计记录。
  - 最近 5 个历史版本、未关闭的分支和提案用到的列不会删除，正在回填的对象类型也会跳过。`retainVersions` 可以改变当前组织保留的版本数，设为 0 时不再保护它的历史版本。
  - 无法确认列是否仍在使用时返回 `503 COLUMN_USE_UNKNOWN`，不删除任何列。删除前会再检查一次，这时有组织正在发布或检查失败的，该列保留，原因为 `column_use_check_failed`，请稍后重试。
- **多个组织共用一套部署时，其他组织仍需要的列会保留（请先检查组织是否已登记）**：
  - 不同组织里同名的本体共用同一批 `obj.*` 表。其他组织需要的列不会删除，原因为 `used_by_another_organization`，不指明是哪个组织。无论 `retainVersions` 是多少，其他组织至少保留最近 5 个历史版本用到的列。
  - 检查以 `iam.organization` 里的登记为准。只出现在外部身份提供方的令牌里、没有登记的组织可能检查不到，请先登记再回收。
- **列删除后，不能再回退到使用该属性的旧版本（请先备份）**：
  - 激活这样的版本时返回 `409 ROLLBACK_INCOMPATIBLE`，`details.missingColumns` 列出缺少的列，当前版本不变。软件包回退也是如此。
  - 要重新使用该属性，请发布包含它的新版本，内容不能与旧版本完全相同，否则只返回 `reused: true`，不会执行。原来的数据不会恢复。

### 函数可以声明契约测试（规则 `FT010`）

- **`functionTests` 声明函数的输入和预期结果（新功能，无需操作）**：用 `ontoctl fn test` 或 `POST /api/v1/ontologies/{ont}/functions/tests/run` 运行，有测试失败时命令的退出码不为 0。
- **分支保护新增 `functionTestGateMode`（新功能，无需操作）**：默认为 `OFF`；`WARN` 只提示，`BLOCK` 在测试失败时阻止合并。设为后两者时，每次打开提案都会运行测试。
- **提案的检查项从 8 项变为 9 项（请检查自行开发的客户端）**：新增 `function_contract_tests`，门禁关闭时状态为通过。
- **测试按实际调用的方式执行**：在函数运行时里执行的函数，用同一套协议调用该分支所用的运行时；表达式可以使用 `caller` 和 `convertUnit`。测试不会调用 webhook。
- **函数运行时要能访问 `oms`（不用 Helm 部署的请检查）**：函数在测试中读取的对象由 `oms` 提供，地址默认为 `ONTO_OMS_INTERNAL_URL`。`oms` 有多个副本时，请为每个副本把 `ONTO_OMS_FUNCTION_CALLBACK_URL` 设为它自己的地址，见[契约测试](../runtimes/README.md#契约测试)。Helm 部署已经设好，使用 `oms` 的 8093 端口；自己写了网络策略的，请放行函数运行时到这个端口的连接，以及 `oms` 到函数运行时的连接。
- **已知限制**：
  - 调用者固定为 `function-contract-test`，没有组、角色和标记，与谁运行测试无关。依赖组或角色的函数，只能测试没有这些权限时的结果。
  - 函数只读得到测试的 `mockObjects`，不能做聚合和关系查询，否则返回 `422 FUNCTION_TEST_READ_UNSUPPORTED`。
  - `kind: llm` 的函数不执行，测试总是失败，请改用 `evalSuite`。为这类函数声明了测试时，请不要设为 `BLOCK`，否则提案无法合并。

### 从来源表结构变化生成提案，推断关联

- **发现来源表结构变化后，可以生成变更提案（新功能，无需操作）**：控制台按钮为“一键生成漂移变更提案”，接口为 `POST /api/v1/ontologies/{ont}/drift/propose`。平台新建一个分支，加入新列对应的属性，放宽可以兼容的类型，并创建提案，不直接修改主干。
- **放宽属性类型的提案可以直接合并**：提案同时加入对应的 `castProperty` 迁移，例如 `integer` 改为 `long`。
- **已知限制**：
  - `date` 改为 `timestamp` 没有对应的迁移，不会进入提案。提案说明、控制台和响应的 `unproposedColumns` 会列出这些列，请保留原属性，或为该列另加一个 `timestamp` 属性。没有其他变化时不创建提案，返回错误 `NO_DRIFT_CHANGES`。
  - 其他不能放宽的类型变化（例如文本改为数字）既不进入提案，也不在 `unproposedColumns` 里列出，请自行核对。
- **HyperAuto 可以在没有外键时推断关联（新功能，无需操作）**：设置 `inferHeuristicLinks`（命令行为 `--infer-heuristic-links`）后，按 `_id`、`_code` 等列名和主键类型推断，结果标为 `HEURISTIC_NAMING`。默认关闭；这些关联只是猜测，请逐条确认后再采用。

### 自动化可以用历史事件回测

- **`POST /api/v1/ontologies/{ont}/automations/{name}/backtest` 用最近 1–30 天的事件模拟自动化（新功能，无需操作）**：结果包括命中次数、预计触发次数，以及被静音窗口、摘要窗口和因果深度拦下的次数。它不执行动作，也不发送通知。控制台按钮为“历史事件回测”，只有本体所有者可以使用。
- **回测样本不显示当前用户无权查看的值**：包括属性的旧值，以及 `{{object}}` 这样的整个对象。用到这些值的动作参数为空，参数名列在 `redactedParams` 里（事件里没有所需的值时也是如此）；`changedFields` 也不列出无权查看的属性。派生属性和加密属性的旧值，对所有人都不显示。
- **已知限制**：
  - 只能回测由对象变化触发的自动化（`event` 和 `objectSet`）。按时间、时序数据和地理围栏触发的自动化，命中次数总是 0。
  - 事件超过 10 万条时只统计最早的部分，结果里的 `truncated` 为 `true`。请缩短天数。

### 检查对象之间的数量和合计（迁移 `000109`，规则 `HC006`）

- **`healthChecks` 可以声明 `crossObjectInvariants`（新功能，无需操作）**：
  - `LINK_CARDINALITY` 检查关联对象的数量，例如每张订单至少有一行明细；`AGGREGATE_EQUALITY` 检查合计，例如订单金额等于各行金额之和，可以设置误差 `tolerance`。
  - 只支持存储在平台数据库里的对象类型，不支持虚拟类型和虚拟关系。检查随 `indexer` 的同步运行。要在不满足时阻止下游流水线，须同时设置 `severity: CRITICAL` 和 `onFailure: BLOCK_DOWNSTREAM`；默认只记录告警。
- **新增告警 `OntologyCrossObjectInvariantViolated`（使用自有告警规则的请同步）**：
  - 指标 `onto_data_health_invariant_violations` 大于 0 持续 2 分钟时触发，级别为 warning。违规比例不超过 `maxViolationRatio` 时指标为 0；检查本身执行失败时指标为 1。
  - 用 `POST /api/v1/ontologies/{ont}/health/run` 手动检查时，指标由处理请求的 `oms` 实例记录，并保留到该实例下次检查或重启。因此数据修好后告警可能仍不消失，这时请再手动检查一次；`oms` 有多个实例时，请重启它们。

### MCP 客户端可以订阅资源变化

- **`mcp-server` 支持 `resources/subscribe` 和 `GET /mcp` 通知流（新功能，无需操作）**：
  - `GET /mcp` 此前返回 405，现在带 `Mcp-Session-Id` 和 `Accept: text/event-stream` 时返回 SSE 通知流。
  - 设置了 `ONTO_DB_DSN` 时变化会立即通知，为此每个 `mcp-server` 实例多占用一个数据库连接；没有设置时按 `ONTO_MCP_POLL_INTERVAL`（默认 10 秒）轮询。
- **`subscriptions/listen` 的通知有变化（请检查自行开发的客户端）**：
  - 只有调用者看得到的内容变化才会通知，只改动隐藏或脱敏字段时不再通知。
  - 对象被删除或不再可见时不再发送通知，订阅会直接取消。需要知道对象是否被删除的客户端，请定期重新读取对象。
- **多个 `mcp-server` 实例时需要会话保持**：`resources/subscribe` 的订阅只保存在接收请求的实例里，同一 `Mcp-Session-Id` 的请求必须转发到同一实例；实例重启后客户端须重新订阅。Helm Chart 默认只有一个实例。

### GraphQL 订阅没有事件时不再断开

- **经 Helm 部署的控制台代理或 Ingress 订阅时，60 秒没有事件也不会断开（无需操作）**：
  - `graphql-gateway` 现在每 20 秒发送一行 SSE 注释（`: keepalive`），控制台代理的读取超时改为 1 小时，与 `/query/`、`/agent/` 相同。
  - 平台的 SDK 和控制台会忽略注释行。自行解析 SSE 的客户端须忽略以 `:` 开头的行，这是 SSE 标准的要求。
  - 网络中断或服务重启时连接仍会断开，客户端仍需要自动重连，并用 `lastEventId` 接着接收。

### 关系的属性可以筛选、汇总和脱敏（规则 `LT010`）

- **对象集的 `searchAround` 可以用 `edgeWhere` 按关系的属性筛选（新功能，无需操作）**：
  - 适用于 `joinTable` 关系和 `viaObjectType` 关系，后者筛选的是中间对象的属性。外键关系没有属性，返回 `400 INVALID_QUERY`。
  - 不能与 `a.b` 这样的多跳写法同时使用，请改为嵌套的 `searchAround`，在需要的一跳上筛选。
  - 平台各语言的 SDK 还没有这个参数，需要时请直接调用 REST 接口。
- **派生属性可以汇总关系的属性（新功能，无需操作）**：
  - 用 `derived.aggregate.edgeProperty` 代替 `property`，例如合计各条运输线路的费用。只支持本体内的单跳关系，否则编译报错 `OT019` 或 `FD003`。
  - 对调用者脱敏的值不计入汇总，结果里也没有标记。因此同一对象的合计可能因人而异，不要把它当作完整的总数。
- **`joinTable` 关系的属性可以设置 `maskingPolicy`（新功能，无需操作）**：写法与对象属性相同，规则只能引用同一关系的属性和调用者的属性。`edgeWhere` 按脱敏后的值筛选，不能用来猜出原值。
- **已知限制**：对跨本体关系使用 `edgeWhere` 时不报错，但返回未筛选的结果，请不要这样使用。

### 图分析可以按关系的属性加权

- **`graph/shortestPath` 和 `graph/analytics` 可以设置 `weightProperty`（新功能，无需操作）**：
  - 最短路径改为求权重之和最小的路径，返回 `totalWeight` 和每一步的 `weight`，跳数仍受 `maxHops` 限制。图分析只有 PageRank 使用权重，度数、介数和连通分量不变。
  - 只经过带有这个数值属性的 `joinTable` 和 `viaObjectType` 关系，其他关系会跳过，因此结果里的对象可能比不加权时少。
- **遇到无效的权重时，整个请求失败**：
  - 经过的关系里有一条权重为空或为负数时，返回 `422 NEGATIVE_EDGE_WEIGHT`。使用前请补齐数据，或用 `linkTypes` 缩小范围。
  - 经过的关系里有一条的权重对调用者脱敏时，返回 `403 FIELD_NOT_PERMITTED`，即使另有一条不经过它的路径。
- **`shortestPath` 的 `asOf` 现在使用当时的关系（结果可能变化）**：此前沿现在的关系查找，只有对象的属性取自当时。
- **已知限制**：`asOf` 与 `weightProperty` 同时使用时，不支持 `viaObjectType` 关系，返回 `422 NEGATIVE_EDGE_WEIGHT`。

### 自然语言查询支持多跳关系和接口

- **`POST /api/v1/agent/nl2query` 可以生成最多 3 跳的查询，也可以查询接口（自行调用的客户端请适配）**：
  - 结果新增 `objectSet`、`hops` 和 `interfaceType`。多跳查询的条件在 `objectSet` 里，`where` 可能为空；只读取 `objectType` 和 `where` 的客户端会漏掉条件，返回过多的对象。请改为执行 `objectSet`。
  - 请求里的 `objectType` 现在只是起点或首选类型，结果的 `objectType` 可能是另一个类型。按接口查询时设置 `interfaceType`，结果没有 `objectType`。
  - 超过 3 跳时返回 `422 NL2QUERY_MAX_HOPS_EXCEEDED`。
- **发送给模型的内容增多（使用外部模型的请留意）**：指定了 `objectType` 时，此前只发送这个类型的结构，现在发送调用者可见的全部对象类型、接口和关系的结构，费用随之增加。不发送对象的数据；调用者无权查看的属性和加密属性不会发送。
- **已知限制**：多跳查询和接口查询的结果里，在控制台删除一个筛选条件不起作用，应用后仍按原来的条件查询。请改写问题后重新生成。

### 时序公式和相关性分析会检查单位

- **公式的加减先统一单位（请检查已有的 Quiver 卡片）**：
  - 单位取自时序属性的设置或数据，没有时取自 `valueType`。没有单位的序列照常计算。
  - 同一量纲、单位不同的两个序列，右侧先换算为左侧的单位，也可以用 `toUnit` 指定。此前直接用原始数值相加减，这类公式的结果会变化。
  - 量纲不同时（例如温度加压力）返回 `422 INCOMPATIBLE_PHYSICAL_UNITS`，此前会算出一个没有意义的值。乘除不检查单位，结果不带单位。
- **相关性分析默认拒绝不同量纲的序列（请检查已有的 Quiver 卡片）**：`timeseries/correlate` 此前不检查，现在返回 `422 INCOMPATIBLE_PHYSICAL_UNITS`。确实要比较时，请设置 `allowCrossDimension: true`，或在卡片上勾选“允许跨量纲相关性计算”。
- **公式新增 `detectAnomalies`（新功能，无需操作）**：用滚动 Z 分数（`rolling_zscore`）或中位数绝对偏差（`rolling_mad`）标出异常点，并合并为时间段。
- **已知限制**：`rolling_zscore` 用默认参数（窗口 10、阈值 3）时几乎标不出异常点，再大的突变也是如此，因为窗口为 10 时分数最大只能到 3。请把窗口设为 20 以上，或改用 `rolling_mad`。

### 对象可以导出为 Parquet（迁移 `000117`）

- **受控导出可以选择 `format: "parquet"`（新功能，无需操作）**：
  - 权限、理由、审批和行数上限与 CSV、Excel 相同。水印、操作者和导出编号写在文件末尾的元数据里，普通的表格工具不显示。
  - 只要有一行的某一列被脱敏，整列都不导出，与 CSV 相同。
  - `integer` 和 `long` 写为 INT64，`double` 和 `decimal` 写为 DOUBLE，`boolean` 写为 BOOLEAN，其他类型写为文本。
- **按接口导出的列有变化，CSV 和 Excel 也是如此（请检查读取这些文件的程序）**：
  - 此前以第一行的对象类型决定列，其他类型特有的属性会丢失。现在固定为 `_objectType`、`_pk` 和接口的属性，需要其他属性时请用 `columns` 指定。
  - 导出记录里的对象类型现在是 `@<接口>`，文件名里为 `iface_<接口>`。
  - 此前只按第一行的对象类型判断是否敏感，现在检查结果里的全部类型。含有敏感类型或标记时，没有填写理由的导出会返回 `428 EXPORT_JUSTIFICATION_REQUIRED`，定时导出的程序请补上理由。
- **已知限制**：
  - `decimal` 写为 DOUBLE 后只有约 15 位有效数字，位数更多的金额会有误差。需要精确金额时请导出 CSV。
  - `date` 和 `timestamp` 写为文本，`timestamp` 的值两端还带有双引号（CSV 也是如此），读取时请去掉再转换。
- 回退迁移 `000117` 时，会删除 Parquet 导出的记录，CSV 和 Excel 的记录保留。

### 首次发布时补齐对象表缺少的列

- **不同组织里同名的本体共用 `obj.*` 表，首次发布时现在会补上缺少的列（多个组织共用一套部署时请检查）**：
  - 此前，表已由另一个组织建立、又缺少本组织需要的列时，发布显示成功，但读取对象时报错 `column … does not exist`。新增对象类型时也是如此。
  - 升级不会修复已经发布的本体，再次发布也不会补列。请在本体里删除报错的属性并声明 `dropProperty` 迁移，发布一次；然后把属性加回来，同时改动它的定义（例如 `displayName`），再发布一次。内容与某个旧版本完全相同时，发布不会执行。最后运行 `indexer --once --full --org <组织>`，从数据源补上这个属性的值。
- **已有同名但类型不同的列时，发布返回 `409 COLUMN_TYPE_CONFLICT`（新行为）**：
  - 此前这样的发布会成功，之后读写这个属性可能出错。对象类型和多对多关系的新属性都会检查。
  - 这一列可能来自本组织以前删除的属性，也可能来自其他组织。错误信息列出冲突的属性和它们需要的类型，不说明列的来源和现有类型。
  - 请为属性换一个 `apiName` 或类型。`--dry-run` 不检查这一项。

### 函数的回调发到发起调用的 Pod（Helm 部署、Kubernetes 托管函数）

- **修正的问题**：函数读对象、调用对象 API 或 webhook 时，请求此前发到 `action-api` 的 Service，可能到达另一个副本而返回 `404 INVOCATION_NOT_FOUND`；`query` 的回调端口 8092 没有服务监听，`automate` 得到的是 `action-api` 的地址，两者的回调都会失败。现在每个 Pod 使用自己的 IP，`automate` 新增回调端口 8094。IPv6 集群也可用。
- **平台托管在 Kubernetes 上的函数可以读取数据（需重新发布）**：网络策略此前禁止这些函数的一切出方向连接，它们读不到对象，也不能调用 webhook。现在放行 `action-api`、`query`、`oms`、`automate` 的回调端口，外网、集群内的其他服务和 DNS 仍然禁止。`functionHosting.kubernetes.namespace` 与平台不同时，此前平台也调用不了这些函数，现在可以。策略随版本创建，已在运行的函数要发布一个新版本才会生效。
- **需要检查的部署**：
  - 自己写了网络策略的：函数运行时要能访问 `action-api` 8091、`query` 8092、`oms` 8093、`automate` 8094 端口的 Pod 地址，`automate` 要能调用函数运行时。chart 的 `networkPolicy.enabled` 已包含这些规则。
  - 不用 Helm 而有多个副本的：`ONTO_FUNCTION_CALLBACK_URL` 要改成各副本自己的地址，见[多个副本时的回调地址](../runtimes/README.md#多个副本时的回调地址)。
  - 给 `query-service` 设了 `ONTO_FUNCTION_CALLBACK_ADDR` 的：它现在会监听这个地址，API 端口不再接受回调，`ONTO_FUNCTION_CALLBACK_URL` 要指向这个端口。

---

## 升级到 1.3.0（从 1.2.0 升级）

**1.3.0 修复了 1.2.0 及以前版本的权限漏洞，有多个组织的部署请尽快升级**：[同名的组和角色跨组织共用权限](#同名的组和角色不再跨组织生效安全修复迁移-000106)，以及[移除成员、角色或授权后对象权限没有收回](#移除成员角色和授权后立即收回对象权限迁移-000105)。同时新增函数以服务账号读取、单元格级脱敏、属性写入来源、跨类型混合检索、双向跨本体关系、提交前 Webhook、异步批量动作、外部写回对账，以及图拓扑、流程根因和时序预测分析。数据库迁移为 `000104`–`000108`。

升级步骤：

1. 执行[备份](backup-and-restore.md)。
2. 完成下面各节标有“升级前”的检查，主要是：
   - 函数返回的修改要[带版本号](#函数修改对象必须带版本号)，用查询结果求和、查重的函数要[读全数据](#函数查询不再悄悄少返回对象)；
   - 服务账号[所在的组和角色](#服务账号按所在组和角色获得权限)、多个组织[共用的组名和角色名](#同名的组和角色不再跨组织生效安全修复迁移-000106)；
   - 以 `automate:`、`client:` 开头的[用户名](#自动化和应用可以获得对象权限)，以及 [OpenFGA 无法保存的名称](#openfga-无法保存的名称不再接受)。
3. 执行数据库迁移 `000104`–`000108`（Helm 升级会自动按序执行）。五项迁移不改动业务对象表 `obj.*`，只新增表和列，并重建 `iam.security_change_request` 和 `edits.side_effect_run` 的检查约束，重建时会短暂锁住这两张表。
4. 滚动更新全部平台服务与控制台：这次请**先升级全部 `iam-service` 实例**；使用 `eventSubscriptions` 的，接着完成[服务账号授权](#事件订阅的服务账号须先授权规则-es001)。然后升级 `oms`，再升级 `query-service`、`action-service`、`agent-service`、`automate-service`、`fga-sync`、`indexer`、`mcp-server`、`graphql-gateway`、`pipeline-runner`，最后重启 `web-console`。
5. 全部服务完成升级前，请勿发布使用[新能力](#130-核心新能力与变更说明)的本体版本（规则 `VT004`、`OT046`、`AT017`–`AT019`、`FD003`、`WS003`，以及 `array<struct>` 的 `fields` 和跨本体的反向关系）；建议先用新版 `ontoctl validate` 完成编译期校验。
6. 升级后[清理以前遗留的授权](#移除成员角色和授权后立即收回对象权限迁移-000105)：升级不会自动删除它们。

### 1.3.0 核心新能力与变更说明

- **数据保护与检索（无需迁移，规则 `VT004`、`OT046`）**：
  - 属性可以声明 `maskingPolicy`，按对象和用户的属性逐个单元格脱敏，方式为 `NULL`、`LAST4`、`EMAIL` 或 `SHA256_PREFIX`。
  - `GET /api/v1/ontologies/{ont}/objects/{type}/{pk}/provenance` 返回每个属性最近一次写入来自动作、数据源还是流水线，不返回调用者看不到明文的属性。
  - 数值类型可以声明物理量纲和单位；`array<struct>` 可以声明 `fields`。
  - 全文、语义和混合检索可以按接口进行，`POST /api/v1/ontologies/{ont}/objects/search/hybrid` 跨多个对象类型检索。
- **跨本体关系（无需迁移，规则 `FD002`、`FD003`）**：
  - 跨本体关系可以声明反向名称，两端都能只读查询；派生属性可以沿一跳跨本体关系取值或聚合；按接口查询和聚合可以包括同一组织内其他本体的实现类型。
- **动作与外部写回（迁移 `000107`，规则 `AT002`、`AT018`、`AT019`、`WS003`）**：
  - 动作可以声明一个 `PRE_COMMIT` Webhook，在提交前同步调用，并在规则里使用它的响应。
  - 规则可以带条件 `when`，也可以引用前面的规则创建的对象；参数可以是 `objectSet`。
  - `POST /api/v1/ontologies/{ont}/actions/{action}/jobs` 提交异步批量作业，重启后的行为见[下文](#异步批量动作在服务重启后继续迁移-000107000108)。
  - `POST /api/v1/ontologies/{ont}/writeback/sinks/{sink}/reconcile` 比较对象与外部系统并保存差异报告；REST 写回可以用 `hmacSecretRef` 签名。
- **GraphQL 订阅可以用 SSE 接收（无需迁移）**：没有事件时网关不发送心跳，反向代理的读取超时到了就会断开连接（Helm 部署的控制台代理为 60 秒），客户端需要自动重连。
- **分析（无需迁移）**：
  - `POST /api/v1/ontologies/{ont}/graph/analytics` 计算中心度和连通分量，`/graph/motifs` 按路径模式查找，可见的节点最多 10,000 个、边最多 50,000 条。
  - 流程挖掘可以关联多个流程，并用提升度（Lift Ratio）比较违规原因。
  - 时序公式新增 `forecast`（线性或 Holt-Winters）；`/timeseries/correlate` 计算两条时序的领先滞后相关，`/timeseries/events-overlay` 返回同一时段的对象变更和动作。

### 函数修改对象必须带版本号

- **函数返回的编辑缺少版本号时会被拒绝（升级前请检查函数代码）**：
  - 此前函数返回 MODIFY、DELETE、LINK、UNLINK 时可以不带 `expectedVersion`，并发执行时后提交的会覆盖先提交的，例如两笔扣款都按旧余额计算。现在返回 `422 EDIT_VALIDATION_FAILED`，动作不提交。规则、写回和推演沙箱的提交原本就会校验版本，不受影响。
  - **TypeScript 和 Python 函数**：用 `edit.modify(obj, ...)`、`edit.delete(obj)` 并传入收到或读到的对象时，本来就带版本号，无需修改。只传类型和主键的写法要改为先读对象。使用 `edit.link`、`edit.unlink` 的函数需要换用新版运行时文件重新部署。
  - **Go 函数和自行实现协议的服务**：为每条编辑填 `ExpectedVersion`；外键在关系另一端时填 `Target.ExpectedVersion`。规则见[函数运行时说明](../runtimes/README.md)。
  - CREATE_OR_MODIFY 仍可不带版本号。带了版本号而对象已被删除时，现在返回 `409 STALE_OBJECT`，不再重新创建对象。
- **关系规则按外键所在的对象校验版本（无需操作）**：`addLink`、`removeLink` 规则的外键在 `to` 一端时，此前误用 `from` 对象的版本号，两个对象版本不同就会返回 `409 STALE_OBJECT`。
- **原子批量执行（无需操作）**：同一批里后面的函数现在能查到前面已修改的对象和关系，不会再用旧值覆盖它们。

### 自动化和应用可以获得对象权限

- **自动化和以自己身份登录的应用现在可以在 OpenFGA 里授权（请在升级前授权）**：
  - 此前自动化（`automate:<名称>`）和用 `client_credentials` 登录的应用（`client:<client ID>`）在 OpenFGA 里的名称不合格式：授权写不进去，每次检查都返回 `503 AUTHZ_UNAVAILABLE`。因此自动化不能执行带 `permission` 的动作，两者都不能读取带 `authz` 的对象。
  - 现在自动化在 OpenFGA 里是 `user:automate~<组织>~<名称>`，默认组织为 `user:automate~default~<名称>`；应用是 `user:client~<client ID>`。平台管理员用 `POST /api/v1/iam/fga/tuples` 授权，例如 `{"tuples": [{"user": "user:automate~default~nightly", "relation": "engineer", "object": "base:SHA"}]}`。1.2.0 已经可以写入这些名称，授权模型不用改。规则见 [IAM 说明](iam-architecture.md#6-account-safety-rules)。
  - 没有授权时，受保护的对象返回 `404 OBJECT_NOT_FOUND`；看得到对象但没有动作所需的关系时返回 `403 PERMISSION_DENIED`。
- **积压的自动化事件会在升级后执行（升级前请检查）**：
  - 自动化遇到 `AUTHZ_UNAVAILABLE` 时事件留在原位等待，同一分区里后面的事件也一起等待，其他自动化的事件也包括在内。`automate-service` 升级后会依次处理这些事件：已授权的会执行动作，没有授权的记为 `FAILED` 并进入死信队列。
  - 不希望补做的自动化，请在升级前停用。
- **用户名不能再以 `automate:` 或 `client:` 开头（升级前请检查已有账号）**：
  - 这样的账号会与同名的自动化或应用共用身份和权限，新建或改名时现在返回 `400 USERNAME_RESERVED`，目录同步和外部身份首次登录也会被拒绝。
  - 已有的账号不会自动处理。它们的组、角色和授权写不进 OpenFGA：1.2.0 会因此使所有账号的变更都写不进去，现在只影响这些账号自己，见[下文](#openfga-无法保存的名称不再接受)。请用此语句列出，并在升级前删除：`SELECT org_id, username, kind, status FROM iam."user" WHERE username LIKE 'automate:%' OR username LIKE 'client:%';`
  - 不要改为停用：停用账号也会停用同名的自动化或应用。如果这个账号是用来给应用分配组、密级或标记的，删除后应用不再拥有这些，对象权限请改为授予 `user:client~<client ID>`。
  - 用户名以 `automate~`、`client~` 或 `user~` 开头的账号，在 OpenFGA 里的名称变为 `user:user~<用户名>`，手工写入的授权需要用新名称重写。

### 函数查询不再悄悄少返回对象

- **函数的 `find` 按 `limit` 返回，并说明是否还有更多（请检查用查询结果求和、查重或批量修改的函数）**：
  - 此前一次查询最多返回 1000 个对象，`limit` 填得更大也一样，而且不报错，据此算出的合计可能偏小。`limit` 还把调用者看不到的对象算在内，返回的个数会更少。
  - 现在 `limit` 最大 10000，只计调用者看得到的对象，响应的 `hasMore` 说明是否还有更多。不带 `limit` 或超过 10000 时返回全部，符合条件的超过 10000 个则返回 `422 TOO_MANY_OBJECTS`。
  - **TypeScript 和 Python 函数**：旧版运行时文件在不写 `limit` 时固定发送 1000，仍会只拿到前 1000 个。请先升级平台，再换用新版运行时文件重新部署。
  - **Go 函数**：需要全部对象时把 `Find` 的 `limit` 改为 `0`；只取一部分并想知道是否还有更多时改用 `FindUpTo`。
- **推演沙箱和分支里的函数查询（无需操作）**：对象类型的主键是整数时，超过 1000 个对象的查询此前会漏掉一些、重复另一些，已修复。
- **原子批量执行（无需操作）**：同一批里后面的函数现在能查到前面新建的对象，以及修改后才符合条件的对象；修改后不再符合条件的不再返回。

### 函数以服务账号读取（迁移 `000104`，规则 `AT017`）

- **新功能：动作的函数可以读取调用者看不到的数据，用于查重一类的校验**：
  - 动作类型在 `function.systemReader` 里写明服务账号，以及可读的对象类型和属性。管理员须先通过 `POST /api/v1/iam/service-principal-grants` 把账号授权给本体；开启双人审批后，授权需要另一位管理员批准，撤销则立即生效。
  - 读取以该账号自己的权限为上限，读不全时动作失败，每次读取都写入读审计。用法和限制见[函数运行时说明](../runtimes/README.md)。
  - 没有声明的函数不受影响，仍按调用者的权限读取。
  - **全部服务升级完成之前，请不要发布使用 `systemReader` 的本体**：旧版服务不认识这个设置。TypeScript 和 Python 函数需要换用新版运行时文件。

### 事件订阅的服务账号须先授权（规则 `ES001`）

- **没有授权的事件订阅升级后不能发布，也不再投递（使用 `eventSubscriptions` 的本体请在升级时授权）**：
  - 此前只检查 `principalId` 是启用的服务账号，能发布本体的人写上任意一个账号，就能借用它的权限把数据推送出去。现在账号须由管理员授权给该本体，与 `function.systemReader` 使用同一份授权：授权一次，该本体的函数和事件订阅都可以使用这个账号。
  - 发布主干和分支时，没有授权的返回 `422 ES001`，提示未授权；账号不存在或已停用的也是 `ES001`，提示不是启用的服务账号。停用的订阅（`enabled: false`）同样检查。
  - 投递在每批事件之前检查。没有授权时事件不丢弃，订阅停在原位置，订阅状态的 `lastError` 写明原因，授权后自动补投；死信重放时没有授权则保持 `PENDING`，授权后可再次重放。撤销授权从下一批事件起生效。账号停用时仍和以前一样丢弃事件，现在 `lastError` 也会写明。
  - **升级步骤**：执行迁移 `000104` 后，用不受行级安全限制的数据库账号（如超级用户）列出需要授权的账号：

    ```sql
    SELECT v.org_id, v.ontology, s.key AS subscription, s.value->>'principalId' AS principal_id
    FROM oms.ontology o
    JOIN oms.ontology_version v ON v.org_id = o.org_id AND v.ontology = o.api_name AND v.branch = 'main' AND v.version = o.active_version
    CROSS JOIN LATERAL jsonb_each(v.compiled->'eventSubscriptions') s
    WHERE NOT EXISTS (
      SELECT 1 FROM iam.service_principal_grant g JOIN iam."user" u ON u.id = g.principal_id AND u.org_id = g.org_id
      WHERE g.org_id = v.org_id AND g.ontology = v.ontology AND s.value->>'principalId' IN (u.id, u.username))
    ORDER BY 1, 2, 3;
    ```

  - 逐个确认这些账号确实应由该本体使用，再由管理员调用 `POST /api/v1/iam/service-principal-grants`，请求体为 `{"ontology": "...", "principalId": "..."}`；开启双人审批后需要另一位管理员批准。先升级 `iam-service` 并完成授权，再升级 `oms` 和 `automate-service`，投递就不会中断。

### 双人审批修正

- **双人审批下可以授予密文通道许可（无需操作）**：开启双人审批后，此前申请 Cipher 许可会因数据库约束失败，已由迁移 `000104` 修复。

### 服务账号按所在组和角色获得权限

- **服务账号现在拥有所在组和角色的对象权限（升级前请检查服务账号的组和角色）**：
  - 此前 `iam-service` 把服务账号的组织、组和角色以 `service_account:<用户名>` 写入 OpenFGA，而各服务检查权限时用的是 `user:<用户名>`，所以服务账号只有直接授予 `user:<用户名>` 的权限。API 调用和事件订阅都受影响。现在写入和检查都用 `user:<用户名>`。
  - **升级后这些账号能看到、能操作的对象可能变多。** 升级前请用此语句列出它们的组和角色，去掉不需要的：`SELECT u.org_id, u.username, u.status, 'group' AS kind, g.name FROM iam."user" u JOIN iam.user_group ug ON ug.user_id = u.id JOIN iam."group" g ON g.id = ug.group_id WHERE u.kind = 'SERVICE' UNION ALL SELECT u.org_id, u.username, u.status, 'role', r.name FROM iam."user" u JOIN iam.role_assignment ra ON ra.subject_type = 'user' AND ra.subject_id = u.id JOIN iam.role r ON r.id = ra.role_id WHERE u.kind = 'SERVICE' ORDER BY 1, 2, 4, 5;` 上级组的权限和组所拥有的角色也会生效。
  - 直接授予 `user:<用户名>` 的权限不变，授权模型也不用改。
- **已有记录由 `iam-service` 启动时自动替换（无需迁移）**：
  - 新记录按数据库里的组和角色写入，然后删除旧记录；以前已经取消的角色不会恢复。连不上 OpenFGA 时每 30 秒重试一次，完成后审计日志里有 `fga.replace_service_account_tuples`。
  - 手工写入的其他 `service_account:` 记录（例如对某个本体的 `viewer`）从来没有生效，不会自动转换，`iam-service` 每次启动都会在日志里列出。需要这些权限时请改为授予 `user:<用户名>`，然后删除旧记录。
  - `iam-service` 新旧版本同时运行期间，通过旧版本修改的组和角色最多晚一分钟由新版本写入 OpenFGA。
- **需要退回 1.2.0 时**：新记录会保留，服务账号继续拥有这些权限，但 1.2.0 把服务账号移出组时不会删除它们。请在移出后用 `DELETE /api/v1/iam/fga/tuples` 删除对应的 `user:<用户名>` 记录。

### 移除成员、角色和授权后立即收回对象权限（迁移 `000105`）

- **在 IAM 里移除的权限现在会从 OpenFGA 删除（升级后请清理以前的遗留记录）**：
  - 此前只有通过 `PUT /users` 改组、直接取消角色和删除授权时，`iam-service` 才删除 OpenFGA 里的记录。删除或改名组和角色、调整上级组、目录同步（SCIM）移除成员、删除、停用或抹除账号、双人审批后取消角色、收回组织的本体，以及删除组织和应用，都不会收回权限；删除后重建同名的组或角色还会得到原来的权限。
  - 现在每次修改都立即写入和删除对应的记录。`iam-service` 用新表 `authz.iam_tuple` 记住自己写过哪些记录，只删除这些。请先执行迁移再更新 `iam-service`，否则修改到不了 OpenFGA。
  - **以前遗留的记录不会自动删除**，因为无法与手工写入的区分。`iam-service` 启动时会在日志里写明条数。请平台管理员用 `GET /api/v1/iam/fga/tuples/unrecorded` 列出，核对后用 `DELETE /api/v1/iam/fga/tuples` 删除不需要的，请求体为 `{"tuples": [{"user": "...", "relation": "...", "object": "..."}]}`，会同时处理 `ONTO_FGA_STORES` 里的存储。列表里也有手工写入的记录和已停用账号以前的记录。仍来自某个组、角色或授权的记录删除后会立即恢复，请改为修改该组、角色或授权。
- **手工写入的授权有两处变化（升级前请检查手工写给组的授权）**：
  - 组改名后，成员不再拥有手工授予 `group:<旧名称>#member` 的权限，请改为授予新名称。此前改名后旧权限会一直保留。
  - 手工写入的记录如果与某个组、角色或授权产生的相同，从升级起由 `iam-service` 管理，移除成员或授权时会一起删除。其他手工写入的记录不受影响。
- **停用的账号在 OpenFGA 里没有任何组、角色和授权，重新启用后恢复（无需操作）**：登录失败被临时锁定的账号保留原有权限。
- **OpenFGA 连不上时修改仍会保存（请让调用方留意新的响应头）**：
  - 此前修改照常返回成功，没有任何提示：新授予的权限要等下一次修改才写入，被收回的权限则一直保留。现在响应带有 `X-Onto-Authz-Pending: true`，表示被收回的权限可能暂时有效；`iam-service` 每 5 秒重试，重启后继续。请求最多等待 10 秒。
  - 失败计入 `onto_fga_sync_errors_total{stage="iam"}`，触发现有告警 `OntologyFGASyncErrors`，审计日志里有 `fga.sync`。
  - 授权模型里没有的关系或类型，以及 OpenFGA 不接受的名称（例如含空格的组名），只影响相关的授权，不再使所有修改都写不进去。查看方法见[下文](#openfga-无法保存的名称不再接受)。
- **删除用户、组和角色时，授予它们的角色和授权也一起删除（升级前请检查）**：此前这些行留在数据库里，用同一 ID 重建后会重新生效。删除组织时，它的用户、组和角色在其他组织的角色和授权也会留下，清退组织时会留下授权，现在一起删除。升级不会清理以前留下的行，请用此语句列出：`SELECT 'grant' AS kind, id, org_id, subject_type, subject_id, relation, object_type || ':' || object_id AS object FROM iam.permission_grant g WHERE NOT EXISTS (SELECT 1 FROM iam."user" u WHERE g.subject_type = 'user' AND u.id = g.subject_id) AND NOT EXISTS (SELECT 1 FROM iam."group" x WHERE g.subject_type = 'group' AND x.id = g.subject_id) AND NOT EXISTS (SELECT 1 FROM iam.role r WHERE g.subject_type = 'role' AND r.id = g.subject_id) UNION ALL SELECT 'role', a.role_id, r.org_id, a.subject_type, a.subject_id, 'assignee', r.name FROM iam.role_assignment a JOIN iam.role r ON r.id = a.role_id WHERE NOT EXISTS (SELECT 1 FROM iam."user" u WHERE a.subject_type = 'user' AND u.id = a.subject_id) AND NOT EXISTS (SELECT 1 FROM iam."group" x WHERE a.subject_type = 'group' AND x.id = a.subject_id);` 授权用 `DELETE /api/v1/iam/grants/{id}` 删除，角色用 `DELETE /api/v1/iam/roles/{id}/assignments` 取消。
- **删除用户和组时，分配给它们的安全标记也一起删除（升级前请检查）**：
  - 此前这些分配留在数据库里。组的 ID 默认是 `grp-<组名>`，删除后重建同名的组会得到原来的标记，成员因此能看到带这些标记的数据。删除或清退组织时，它的用户和组在其他组织的标记分配也会留下，现在一起删除。
  - 升级不会清理以前留下的分配，请用此语句列出：

    ```sql
    SELECT p.org_id, p.marking_id, p.subject_type, p.subject_id, p.created_at AS assigned_at,
           COALESCE(u.created_at, g.created_at) AS recreated_at
    FROM iam.principal_marking p
    LEFT JOIN iam."user" u ON p.subject_type = 'user' AND u.id = p.subject_id
    LEFT JOIN iam."group" g ON p.subject_type = 'group' AND g.id = p.subject_id
    WHERE COALESCE(u.id, g.id) IS NULL OR p.created_at < COALESCE(u.created_at, g.created_at)
    ORDER BY 1, 2, 3, 4;
    ```

  - `recreated_at` 为空的，用户或组已不存在。有值的，用户或组在分配之后才创建，标记很可能来自以前同一 ID 的用户或组，现在就在生效，请优先核对。
  - 不需要的用 `DELETE /api/v1/iam/markings/{id}/assignments?subjectType=<user 或 group>&subjectId=<ID>` 取消；开启双人审批后需要另一位管理员批准。
- **清退组织中途失败时，用户、组和角色可能保留到下一次清退（清退曾经失败过的请检查）**：授予它们的授权、安全标记或角色没有删完时，现在先不删除它们，`details.failed` 会注明原因，处理后再次清退即可全部删除。此前它们会先被删除，再次清退找不到其他组织分配给它们的角色，仍会标记为已清退。留下的行可用上面的语句列出。
- **`POST /api/v1/iam/scim/sync` 返回的 `fgaTuples` 含义改变**：现在是这次写入和删除的条数，此前是全部记录的条数。
- **`recovery check` 和 `recovery rebuild` 也包括 `iam-service` 写入的记录（无需操作）**。
- **需要退回 1.2.0 时**：1.2.0 不会删除被收回的权限，还会重新写入已停用账号的记录。再次升级后请重新核对上面的列表。

### 同名的组和角色不再跨组织生效（安全修复，迁移 `000106`）

1.2.0 及以前的版本都受影响。有多个组织的部署请尽快升级。只有 `default` 一个组织的部署不受影响，也没有名称变化。

- **OpenFGA 里的组和角色名称带上组织（请检查手工写入的授权）**：
  - 此前不同组织的同名组和角色在 OpenFGA 里是同一个，成员和权限互通，内置角色 `org_admin` 也是如此。
  - 现在其他组织的名称是 `group:org~<组织>~<名称>` 和 `role:org~<组织>~<名称>`，`default` 组织的名称不变。授权模型不用改。
  - **`iam-service` 启动时自动替换**：先按数据库写入新名称，再删除旧名称，成员在此期间保留权限。连不上 OpenFGA 时每 30 秒重试。10 分钟后再检查一次，清除升级期间旧版 `iam-service` 又写入的记录。旧版运行超过 10 分钟的，请在停掉旧版后重启一次 `iam-service`。
  - **手工写入的记录只在含义明确时转换**：记录的对象属于某个组织（如 `aircraft:org~acme~B-1`、`organization:acme`）且该组织有这个组或角色；记录的是某个账号的成员身份，且账号所在组织有这个组或角色；或者只有一个组织有这个组或角色。其他的不变，从此只对 `default` 组织有效，**其他组织的同名组会失去这些权限**。
  - 升级前请用此语句列出多个组织共用的名称，再检查手工授予它们的权限（每个部署都有 `org_admin`，由 `iam-service` 处理）：`SELECT 'group' AS kind, name, string_agg(org_id, ', ' ORDER BY org_id) AS orgs FROM iam."group" GROUP BY name HAVING count(*) > 1 UNION ALL SELECT 'role', name, string_agg(org_id, ', ' ORDER BY org_id) FROM iam.role GROUP BY name HAVING count(*) > 1;` 需要保留的，可以在升级前就用新名称写入。
  - 升级后，未转换的记录在审计日志 `fga.separate_organization_names` 的 `unclear` 里，`iam-service` 的日志也会逐条列出。每个存储只转换一次；以后手工写入 `group:<名称>` 时，指的总是 `default` 组织的组。
  - **本体里 `authz.tuples` 模板的 `group:` 和 `role:`** 现在指对象所属组织的组和角色，本体不用改。请先升级 `iam-service`，再升级 `fga-sync`，否则其他组织的成员会暂时失去这些权限。`fga-sync` 在下一次全量对账（默认 10 分钟内）或 `fga-sync --once` 时替换剩下的记录。
- **新建组织时检查 ID**：`POST` 和 `PUT /api/v1/iam/organizations` 新建的组织，ID 只能用小写字母、数字、`-` 和 `_`，以字母或数字开头，最多 63 个字符，否则返回 `400 NAME_NOT_ALLOWED`。已有的组织仍可修改，但请用此语句检查它们的 ID，不符合的请新建组织来代替：`SELECT id, name FROM iam.organization WHERE id !~ '^[a-z0-9][a-z0-9_-]{0,62}$';`
- **只有平台组织的管理员可以用 `X-Org-Id` 切换组织（请检查以前的操作）**：
  - 此前切换组织时没有检查账号属于哪个组织。现在必须是 `default` 组织的账号，否则返回 `403 CROSS_TENANT_FORBIDDEN`。在本组织内的权限不变。
  - 用此语句列出其他组织里与平台管理员同名的组和角色。有结果时，请查看其成员在审计日志里的操作：`SELECT org_id, 'group' AS kind, name FROM iam."group" WHERE name = 'sys_admin' AND org_id <> 'default' UNION ALL SELECT org_id, 'role', name FROM iam.role WHERE name = 'platform_admin' AND org_id <> 'default';`
  - **使用外部身份提供方时**：平台管理员的令牌里 `org_id`（或 `org`）必须是 `default`；没有设置 `ONTO_OIDC_REQUIRE_ORG=true` 时也可以不带。是其他值的，升级后不能再切换组织。
  - **`ONTO_OMS_TOKEN`**：处理非默认组织的后台服务（如 `indexer`、`automate-service`），令牌也必须属于 `default` 组织的平台管理员。
- **组的密级只在本组织内生效（请检查同名但密级不同的组）**：
  - 此前各服务按组名查密级，不同组织的同名组都取其中最高的，成员可能看到本不该看到的属性。
  - 升级后这些成员能看到的属性可能变少。用此语句列出受影响的组：`SELECT name, string_agg(org_id || '=' || clearance, ', ' ORDER BY org_id) AS clearances FROM iam."group" GROUP BY name HAVING count(DISTINCT clearance) > 1;`
  - 请先升级 `iam-service`，再升级其他服务。升级期间，非默认组织的组密级可能暂不生效，成员只有个人密级或 `INTERNAL`；默认组织不受影响。
- **智能体工作台的授权页只对平台管理员开放（请检查已有的授权）**：
  - 此前这个页面（`POST /api/workbench/admin/permissions`）没有检查账号属于哪个组织。现在必须是 `default` 组织的账号，并属于 `ONTO_WORKBENCH_ADMIN_GROUPS` 所列的组（默认 `sys_admin`），否则返回 `403 ADMIN_ONLY`。
  - **已经写入的元组不会自动删除。** 有多个组织并使用工作台的部署，请查看谁有平台权限：`GET /api/v1/iam/fga/tuples?object=organization:default&relation=admin`、`?object=resource:iam_admin&relation=grant` 和 `?object=role:platform_admin&relation=assignee`，再用 `DELETE /api/v1/iam/fga/tuples` 删除多余的。
  - 其他组织的管理员不能再在工作台里授权。平台管理员可以带 `X-Org-Id` 代为操作，授权写到该组织的对象上。

**需要退回 1.2.0 时**：这些漏洞会重新出现。1.2.0 会重新写入旧名称，但不会更新新名称的记录：移出组的成员会继续拥有手工授予新名称的权限，请把这些授权改回旧名称，并删除新名称的记录。再次升级前执行 `DELETE FROM authz.iam_store;`，`iam-service` 就会重新转换手工写入的记录。

### OpenFGA 无法保存的名称不再接受

- **新建或改名时会检查名称（请检查创建账号、组、角色和应用的程序）**：
  - OpenFGA 不能保存含 `:`、`#`、空格或控制字符的名称，也不能保存单独的 `*`、含 `*` 的组名和角色名，以及过长的名称（用户名最长 507 字节，`default` 组织的组名和角色名约 250 个字符且不超过 498 字节，其他组织再减去 `org~<组织>~` 的长度；一个汉字占 3 字节）。1.2.0 会接受这些名称，但其所有者得不到任何权限；只要有一个这样的账号，所有组织的权限变更都写不进 OpenFGA。
  - 现在返回 `400 NAME_NOT_ALLOWED` 并说明原因，SCIM 返回 `400 invalidValue`。检查包括用户名、组名、角色名、应用的 client ID、组织 ID、组织的本体和授权的对象，适用于管理接口、SCIM、目录同步、外部身份首次登录和开通组织。中文、邮箱地址以及 `/`、`|`、`~`、`\` 仍可使用，新组织的 ID 除外（见[上文](#同名的组和角色不再跨组织生效安全修复迁移-000106)）。
  - **外部身份首次登录**：如果用户名映射到含空格的字段（例如显示名），新用户将无法登录，登录页会提示联系管理员，审计日志里有 `auth.federation`，结果为 `DENIED`。请把身份源的 `username` 映射改为登录名或邮箱。
- **目录同步会保存其余条目，并列出未保存的条目（请让调用方检查 `refused`）**：`POST /api/v1/iam/scim/sync` 和 `POST /api/v1/iam/providers/{id}/sync` 遇到不接受的名称时仍返回 `200`，响应和审计日志的 `refused` 列出每个未保存的条目和原因。LDAP 同步因其他原因没能建立的账号也列在这里，此前没有任何提示。
- **已有的名称继续保留，但仍然没有权限（升级前请检查）**：
  - 账号、组和角色可以照常修改和停用，只要不改成另一个不接受的名称。请用此语句列出：

    ```sql
    SELECT kind, org_id, name FROM (
      SELECT 'user' AS kind, org_id, username AS name, 507 AS chars, 507 AS bytes FROM iam."user"
      UNION ALL SELECT 'group', org_id, name, 250, 499 FROM iam."group"
      UNION ALL SELECT 'role', org_id, name, 251, 498 FROM iam.role
      UNION ALL SELECT 'application', org_id, client_id, 244, 500 FROM iam.application
      UNION ALL SELECT 'organization', id, id, 243, 499 FROM iam.organization
      UNION ALL SELECT 'ontology', id, unnest(allowed_ontologies), 247, 988 FROM iam.organization
    ) n
    CROSS JOIN LATERAL (SELECT CASE WHEN kind IN ('group', 'role') AND org_id <> 'default' THEN 5 + length(org_id) ELSE 0 END AS prefix) p
    WHERE name ~ '[\u0001-\u0020\u007f-\u009f:#]' OR name IN ('', '*') OR (kind IN ('group', 'role') AND name LIKE '%*%')
       OR char_length(name) > chars - prefix OR octet_length(name) > bytes - prefix
    ORDER BY 1, 2, 3;
    ```

  - **账号**：升级后用 `PUT /api/v1/iam/users/{id}` 改名，请求体为 `{"username": "..."}`，也可以由 SCIM 目录改名。组、角色和授权保留，已登录的会话失效，需要重新登录。对象属性和审批记录里的旧用户名不会改变。其他账号仍不能通过这个接口改名，请求里的新用户名会被忽略，与以前相同。
  - **组和角色**：直接改名。其他组织的组和角色如果只是加上组织后才过长，在 1.2.0 里有权限，升级后会失去，请在升级前改名。**应用和组织**：client ID 和组织 ID 不能修改，需要重新创建。
- **管理员可以看到 OpenFGA 缺少哪些权限（新功能）**：
  - 平台管理员用 `GET /api/v1/iam/fga/tuples/outstanding` 列出，控制台的 OpenFGA 页面也会显示警告和列表。状态 `REFUSED` 表示 OpenFGA 不接受，并附原因；`WAITING` 表示新权限尚未生效；`REMOVAL_WAITING` 表示已收回的权限可能仍然有效。后两种会自动重试。
  - 如果某次修改产生了被拒绝的权限，响应带有 `X-Onto-Authz-Refused: true`，审计日志里有 `fga.sync`，结果为 `FAILED`。`iam-service` 重启后会再记录一次。被拒绝的权限仍会写入日志，并计入 `onto_fga_sync_errors_total{stage="iam_refused"}`，已有的告警 `OntologyFGASyncErrors` 不变。

### SCIM 目录同步不再改变组名

- **目录更新组时，显示名称没变，组名就不变（无需操作）**：
  - 组名是 OpenFGA 里的 `group:<组名>`（其他组织是 `group:org~<组织>~<组名>`），密级配置、共享和审批组也用它。此前目录通过标准 SCIM 接口（`/scim/v2/Groups`）每次发来显示名称，即使没有改变，都会重新生成组名，而且只保留英文字母、数字和 `_`、`.`、`-`：“维修组”每次都得到新的随机名称 `group_<随机>`，手工授予旧组名的权限不再适用于新成员。
  - 现在只有目录里的显示名称改变时，组名才跟着改变。这时引用旧组名的授权和配置需要改为新名称，与其他改名相同。只改大小写不算改变。
- **新建的组保留各种文字，不同的组不再冲突（无需操作）**：
  - “维修A组”的组名现在是 `维修a组`。此前“维修A组”和“质检A组”都得到 `a`，第二个返回 `409`，无法同步。英文名称的规则不变，例如 `Flight Ops` 仍是 `flight_ops`。
  - 不同的显示名称仍得到相同组名时，后建的组加上固定后缀，例如先有 `C++`（`c`），再建 `C#`，得到 `c_` 加 8 位十六进制数。只含符号的显示名称得到 `group_` 加 8 位十六进制数。同一显示名称总是得到同一后缀。
  - `default` 组织的组名最长 250 个字符且不超过 499 字节，其他组织再减去 `org~<组织>~` 的长度，一个汉字占 3 字节。显示名称得到更长的组名时，目录收到 `400 invalidValue`，组不会建立或改名；在管理接口里返回 `400 NAME_NOT_ALLOWED`，见[上文](#openfga-无法保存的名称不再接受)。
- **同一组织里显示名称相同的组不能再由目录新建（请检查手工建立的组）**：现在按显示名称判断重复，不分大小写，返回 `409 uniqueness`。此前只比较组名，所以手工建立的组如果组名不同，目录还能再建一个显示名称相同的组。已有的重复组可以照常更新。
- **已有的组保留现在的组名（升级后可以改名）**：
  - 用此语句列出组名没有保留显示名称全部文字的组：

    ```sql
    SELECT org_id, id, name, display_name FROM iam."group"
    WHERE id ~ '^grp_[0-9a-f]{16}$' AND octet_length(name) = char_length(name) AND octet_length(display_name) > char_length(display_name)
    ORDER BY 1, 4;
    ```

  - 需要可读的组名时，从 `GET /api/v1/iam/groups` 取出这个组，只改 `name`，把整个对象提交到 `PUT /api/v1/iam/groups/{id}`，没有提交的字段会被清空。然后把手工授予旧组名的权限改为授予新组名。目录以后的更新不会覆盖这个名称，除非显示名称改变。
  - 1.2.0 每次改变组名都会在 OpenFGA 里留下旧组名的成员记录，`GET /api/v1/iam/fga/tuples/unrecorded` 会列出它们（`group:group_<随机>` 的 `member`）。原有成员可能仍靠这些记录拥有手工授予旧组名的权限：请先把权限改为授予现在的组名，再删除记录。通过接口手工授予过哪些权限，可以在审计日志的 `fga.write_tuples` 里查到。
- **请先更新全部 `iam-service` 实例，再修改组名或补授权限**：旧版本处理目录更新时仍会改变组名。

### 异步批量动作在服务重启后继续（迁移 `000107`、`000108`）

- **`action-service` 停止或重启后，批量作业自动继续（新功能，无需操作）**：
  - 适用于用 `POST /api/v1/ontologies/{ont}/actions/{action}/jobs` 提交的作业，所有启用的组织都一样。还在排队的作业在重启后几秒内开始；执行到一半的作业最多等约一分钟，由重启后的服务或其他副本接着执行。
  - `CHUNKED` 和 `ATOMIC` 作业里已经执行的条目都不会重复执行。
  - 例外是 `PRE_COMMIT` webhook：服务恰好在调用之后、提交之前停止时，会用相同的 `X-Onto-Idempotency-Key` 再调用一次，接收方应按这个键去重。
- **作业始终使用创建时生效的本体版本**：排队或执行期间发布的新版本不影响它。请求里写明 `ontologyVersion` 时以请求为准。
- **中断的作业也可以取消**：取消后不再执行新的条目，已执行的会计入结果。
- **暂时加载不到本体时，作业会等待**：例如 `oms` 还在启动。作业每 30 秒重试一次，`errorSummary` 以 `waiting:` 开头；连续 24 小时都加载不到才放弃。本体或版本确实不存在时，作业立即以 `FAILED` 结束并写明原因；已有条目成功时为 `PARTIAL_FAILED`。
- **反复中断的作业会被放弃**：连续 5 次中断都没有记录到新的进度时，作业以 `FAILED` 或 `PARTIAL_FAILED` 结束，`errorSummary` 写明还有多少条目没有处理。
- **部署过 1.2.0 之后未发布版本的环境（请检查已有作业）**：
  - 停在 `RUNNING` 的 `CHUNKED` 作业会在升级后继续，已执行的条目不会重复执行。
  - 停在 `RUNNING` 的 `ATOMIC` 作业会记为 `FAILED`，因为无法判断它们是否已经提交。重新提交前，请先查看这些作业的修改是否已经生效。
  - 创建时没有记录本体版本的作业，使用升级后第一次执行时生效的版本，之后不再改变。
---

## 升级到 1.2.0（从 1.1.0 升级）

**1.2.0** 在 1.1.0 基础上补齐大规模主数据实体解析（MDM 2.0）、Atlas 零外键空间连接与动态地理围栏自动化、Quiver 群体时序聚合与异常时间窗口识别、动态跨沙箱 Cherry-Pick 组合与受控参数网格扫描（Dynamic What-If），以及全资产日落生命周期契约、零阻塞使用遥测账本与 AIP 确定性引用核验护栏。数据库迁移为 `000101`–`000103`。

升级步骤：

1. 执行[备份](backup-and-restore.md)。
2. 执行数据库迁移 `000101`–`000103`（Helm 升级会自动按序执行；三项迁移仅启用 `pg_trgm` 扩展、新增严格租户 RLS 治理/遥测表与列，不改动也不锁定既有业务对象 `obj.*` 表）。
3. 滚动更新全部平台服务与控制台：请**先升级 `oms`**，再升级 `query-service`、`action-service`、`agent-service`、`automate-service`、`fga-sync`、`indexer`、`mcp-server`、`graphql-gateway`、`iam-service`、`pipeline-runner`，最后重启 `web-console`。
4. 若启用 `query-service` / `action-service` 内存聚合使用遥测，可通过可选环境变量 `ONTO_USAGE_FLUSH_INTERVAL` 调整刷盘周期（默认 `60s`，进程收到 `SIGTERM` 时自动完成 5 秒优雅刷盘）。
5. 全部服务完成升级前，请勿发布包含 `entityResolution` 候选规则（`OT045`）、地理围栏自动化触发器（`AU011`）、资产 `sunsetAt`（`DP001`）或 `citationPolicy`（`AG006` / `FT009`）的本体版本；建议先用新版 `ontoctl validate` 完成编译期校验。

### 1.2.0 核心新能力与变更说明

- **大规模主数据实体解析（MDM 2.0，迁移 `000101`，规则 `OT045`）**：
  - 启用 `pg_trgm` 相似度匹配与可配置阻塞键（Blocking Keys），新建严格 RLS 表 `oms.entity_resolution_candidate`（已登记至租户清退清零流程），提供可审计的重复候选扫描、置信度评分、字段级胜出（Survivorship）预览及人工裁决闭环，并对齐五语言 OSDK、`ontoctl mdm`、GraphQL、MCP 与控制台审理抽屉。
- **Atlas 空间本体分析与动态地理围栏自动化（迁移 `000102`，规则 `AU011`）**：
  - `ObjectSet` 新增零外键跨对象空间连接 `spatialSearchAround`（`intersects`/`within`/`contains`/`withinDistance`，强制双侧权限裁剪与 5,000 源对象 / 500 km 上限），聚合新增 PostGIS `geohash` 网格分桶（含质心与包围盒）。
  - `automate-service` 新增 `geofence` 边沿触发器（`ENTER`/`EXIT`/`DWELL`）与严格 RLS 状态表 `automate.geofence_state`，支持动态电子围栏告警与动作编排。
- **Quiver 群体时序 Rollup 与异常时间窗口（无需迁移）**：
  - 新增零落库 `POST /api/v1/ontologies/{ont}/timeseries/rollup` 群体跨对象时序分桶汇总，并在时序公式管道新增 `detectWindows` 阈值越界连续区间识别，完整覆盖五语言 OSDK、GraphQL、MCP、`ontoctl quiver` 与 Quiver 卡片。
- **动态跨沙箱 Cherry-Pick 组合与受控参数网格扫描（无需迁移）**：
  - 新增 `POST /api/v1/ontologies/{ont}/scenarios/compose`（2–6 个同分支沙箱整箱或按 `actionRids` 精选步骤确定性重放组合，冲突严格返回 `409 SCENARIO_COMPOSE_CONFLICT` 供逐字段裁决，合并主干保留完整四眼与禁止自批检查）。
  - 新增 `POST /api/v1/ontologies/{ont}/scenarios/sweep` 与 `/scenarios/sweep/materialize`（1–3 维参数笛卡尔积上限 12 变体，默认纯内存 `ephemeral: true` 零落库试算并标识帕累托前沿最优解）。
- **全资产日落契约、零阻塞使用遥测与 AIP 引用核验护栏（迁移 `000103`，规则 `DP001`、`AG006`、`FT009`）**：
  - 全 6 类语义资产（`ObjectType`/`Property`/`InterfaceType`/`LinkType`/`ActionType`/`FunctionType`）统一支持 `DEPRECATED` + RFC 3339 `sunsetAt`（规则 `DP001`）；运行时自动附加 RFC 8594 `Deprecation: true` 与 `Sunset` 响应头；五语言 OSDK 生成全资产原生 `@deprecated` 并默认注入 `X-Onto-Client: osdk/<lang>/<appOrOnt>`。
  - 新建严格 RLS 表 `oms.asset_usage_daily`（已登记至租户清退流程）与共享无锁分片聚合器 `internal/platform/usage`；OMS 新增 `GET /api/v1/ontologies/{ont}/usage`、`ontoctl usage` CLI 及提案第 8 门禁 `active_usage_sunset`（可由主干保护 `requireCleanSunset` / `usageLookbackDays` 控制告警或阻断，配合 `428 BREAKING_CHANGE_ACK_REQUIRED` 事由放行）。
  - `AgentType.guardrails`（规则 `AG006`）与 `FunctionType.llm`（规则 `FT009`）新增 `citationPolicy: AUDIT_ONLY | STRIP_UNVERIFIED | BLOCK_ON_UNVERIFIED`：严格基于当前回合/执行已授权工具返回集构造纯内存 `AllowedCitationSet`（严禁反查主库杜绝侧信道），在策略为 `BLOCK_ON_UNVERIFIED` 时返回 `422 UNVERIFIED_CITATIONS_BLOCKED` 并在 `agent.security_event` 记录 `UNVERIFIED_CITATION`；`EvalCase.securityAssertions` 新增 `expectZeroUnverifiedCitations` 联动提案评测回归门禁。

### 金额按十进制精确处理

- **动作里的 `decimal` 不再丢失精度（无需迁移，请检查大额数据）**：
  - 此前动作的 `decimal` 参数和函数返回的 `decimal` 都先转成浮点数，超过 15 位有效数字时会存错而不报错，例如 `99999999999999.99` 存成 `99999999999999.98`。审批、定时动作、外部写回和推演沙箱从数据库读回参数或编辑时也会丢失，并影响大于 2^53 的 `long`；审计记录、时间回溯和事件订阅显示的值同样可能不准。现在这些路径都保留每一位数字。
  - **已经存错的值不会自动恢复。** 请核对超过 15 位有效数字、由动作写入的 `decimal` 属性，提交时的原值在 `edits.action_run` 的 `parameters` 里；经过审批的请看 `edits.approval_request` 的 `params`，定时执行的请看 `edits.scheduled_action` 的 `parameters_json`。
  - 不是十进制数的参数现在返回 `400 INVALID_PARAMETER`，包括 `NaN`、`Infinity`、`0x10`、`1_000` 和超过 1000 位的数。
- **`submissionCriteria`、审批条件和 `{{...}}` 模板精确计算 `decimal`（请检查现有表达式）**：
  - `decimal` 参数和属性参与比较与加减乘除时不再有浮点误差，`amount + 0.2 == 0.3`（`amount` 为 0.1）现在成立。除以 0 会报错，条件按不通过处理。
  - 对象的 `decimal` 属性可以直接与数字或另一个 `decimal` 比较和计算，不必再写 `double(...)`，已有的 `double(...)` 仍然可用。**两个 `decimal` 属性之间的比较以前按文本进行（`100.00` 小于 `20.00`），`+` 则是拼接文本，现在都按数值处理。** 与文本比较、拼接文本和直接输出时，仍是带小数位的文本。
  - 表达式里直接写的数字仍受 15 位有效数字限制，更大的数请作为参数或属性传入。

---

## 升级到 1.1.0（从 1.0.0 升级）

**1.1.0** 在 1.0.0 基础上补齐跨本体联邦与接口契约治理、HyperAuto 数据源自动发现与草稿引导建库、原生流程挖掘引擎与 Workshop 流程态势画布、纯 Go 零 CGO 多模态视觉在环 AIP Logic/Agent、零锁表对象类型重命名、五语言 OSDK 2.0 全特性对齐、以及安全裁剪实时外推事件订阅，并包含以下流水线增量水位与 UUID 格式修正。数据库迁移为 `000096`–`000100`。

升级步骤：

1. 执行[备份](backup-and-restore.md)。
2. 执行数据库迁移 `000096`–`000100`（Helm 升级会自动按序执行）。前四项仅新增表、列与索引，`000100` 只整理属性转换的执行记录和分批任务。五项迁移都不改动已有业务对象数据，也不对已有 `obj.*` 表执行重命名或排他锁变更。**用过 `transformProperty` 的部署，从执行迁移到 `oms` 升级完成之前，请不要发布本体。**
3. 滚动更新全部平台服务与控制台：请**先升级 `oms`**，再升级 `pipeline-runner`、`query-service`、`action-service`、`agent-service`、`automate-service`、`fga-sync`、`indexer`、`mcp-server`、`graphql-gateway`、`iam-service`，最后重启 `web-console`。
4. 升级前如已启用 `automate-service`，无需新增 OMS 凭据：受管实时事件订阅由 `automate-service` 在后台复用已有 OpenFGA 与密钥库凭据执行，`oms` 仅做配置状态查询与唤醒协调。
5. 全部服务完成升级前，请勿发布包含 `imports`/`exports`、`eventSubscriptions`、`renameObjectType`、`process_flow` 或视觉 `imageProperties` 的本体版本；建议先用新版 `ontoctl validate` 完成编译期校验，并在升级完成后运行 `recovery check`。

### 1.1.0 核心新能力与变更说明

- **跨本体联邦、接口契约依赖与变更门禁（迁移 `000096`，规则 `FD001`–`FD002`）**：
  - 新增 `oms.ontology_dependency` 租户 RLS 依赖图谱表，支持在本体中声明 `exports` 与 `imports`（含语义版本区间约束与跨本体关系引用），静态禁止循环依赖与未导出对象引用。
  - 上游本体删除或破坏性变更被下游依赖的对象类型、属性或接口时，变更提案门禁自动识别跨本体破坏面并在发布/删除阶段执行拦截保护（`409 ONTOLOGY_HAS_DEPENDENTS`）。
- **HyperAuto 数据源自动发现与草稿分支一键引导建库（迁移 `000097`）**：
  - 新增 `oms.hyperauto_discovery_audit` 租户 RLS 审计表、`POST /api/v1/ontologies/{ont}/hyperauto/discover`、`POST /api/v1/ontologies/{ont}/hyperauto/apply` 与 `ontoctl hyperauto` CLI，支持从 PG/MySQL/MSSQL/ClickHouse 等外接连接器自动探测表结构、主键、外键关系与推荐映射，生成规范 YAML 并仅写入指定 OMS 草稿分支（严禁直接修改主干）。
- **流程挖掘与对象行为生命周期分析（规则 `VW016`）**：
  - 基于 `obj.*__history` 历史状态转移账本提供 `POST /api/v1/ontologies/{ont}/process/analyze` 纯 Go 无状态流程发现、节点/边频次与耗时瓶颈统计、变体路径分布及合规偏离检测，严格执行调用者 OpenFGA、受限视图、CBAC Markings 与列级脱敏权限裁剪。
  - Workshop 新增 `process_flow` 交互式有向流程画布组件（规则 `VW016`），支持按指标着色、节点下钻联动筛选与变体路径高亮，并已在 `VisualWorkshopBuilder` 与 MCP/GraphQL 全面对齐。
- **零 CGO 多模态视觉在环 AIP Logic 与 Agent（规则 `FT008`）**：
  - `FunctionType(kind: llm)` 支持通过 `imageProperties` / `mediaReference` 声明视觉多模态输入（规则 `FT008`），复用主服务纯 Go 零 CGO 媒体读取与双层权限交集鉴权将可见图像安全注入支持视觉的大模型供应商；缺省未配置密钥时严格返回 `503 LLM_PROVIDER_NOT_CONFIGURED`。
  - 视觉抽取内容与非结构化媒体结果统一纳入 Agent 污点跟踪与防间接注入围栏，含外部非可信图像输入的写操作自动降级至人工审批/沙箱预览，并在 `agent.security_event` 与 `audit.read_log` 完整留痕。
- **零锁表对象类型重命名 `renameObjectType`（迁移 `000098`，规则 `MG005`）**：
  - `oms.type_registry` 新增 `storage_table` 与 `previous_api_names` 字段，支持在不执行物理 `ALTER TABLE RENAME`、不锁业务表的前提下，将逻辑对象类型 `from` 无缝重命名为 `to`：继续复用原有 `obj.<ont>__<old>` 物理表、`__history` 历史表、`_edited_props`、OpenFGA 权限元组与检索文档，同时保留重命名前后的连续时态 `asOf` 与流程挖掘溯源。
  - 历史别名与既有存储表映射在注册表中永久留存；尝试回退或将新类型名冲突复用到已占用别名时在编译/发布期严格阻断。
- **五语言 OSDK 2.0 能力全面对齐（无需迁移）**：
  - TypeScript、React Hooks、Python、Go、Java 五语言 OSDK 同步补齐五项核心客户端能力：① Cipher 审计解密（`client.cipher.decrypt` / `useCipherDecrypt`，客户端强校验非空 `justification` 并同时通过 `X-Checkpoint-Justification` 请求头与 JSON 请求体透传）；② 定时动作生命周期（`actions.<name>.schedule`、`client.scheduledActions.list/cancel` 与 `scheduledActionId`/`scheduledAt`/`approvalId` 回执字段）；③ 对象级外部写回状态查询（`objects.<Type>.writebackStatus` / `batchWritebackStatus`）；④ 七层对象访问权限诊断（`client.security.explain`）；⑤ 流程挖掘分析（`client.process.analyze`）。
  - `POST /api/v1/ontologies/{ont}/objects/{type}/{pk}/cipher/{prop}/decrypt` 现同时支持请求体 `justification` 与 `X-Checkpoint-Justification` 请求头回退，空理由仍严格返回 `428 CIPHER_DECRYPT_JUSTIFICATION_REQUIRED`。
- **受管安全裁剪实时外推事件订阅 `eventSubscriptions`（迁移 `000099`，规则 `ES001`）**：
  - 新增 `edits.event_subscription_cursor` 与 `edits.event_subscription_dlq` 租户 RLS 表，支持在本体中声明 `eventSubscriptions` 并将 `ADDED`/`MODIFIED`/`REMOVED` 增量对象变更推送至允许名单内的 Webhook 或 Kafka 目标。
  - **严格按绑定服务主体（`servicePrincipal`）实时裁权**：发布前强制校验绑定账号为启用中的 `SERVICE` 类型主体（规则 `ES001`）；推送时实时校验 OpenFGA `viewer`、受限视图、CBAC Markings 与列级脱敏，Cipher 密文字段永不明文外推，不可见属性变更自动静默抑制，`REMOVED` 事件绝不携带变更后属性，每次外推与重放均以 `channel='event_subscription'` 写入高敏 fail-closed 读审计 `audit.read_log`。
  - 死信重放（`POST .../event-subscriptions/dlq/{id}/replay` 与 `ontoctl events replay`）在重放前重新校验服务主体当前启用状态与实时权限；若主体已被停用或丧失可见权限，立即标记为 `DROPPED_UNAUTHORIZED` 且绝不外呼目标地址。
  - 租户清退（`changeEvents` 类别）已自动涵盖 `edits.event_subscription_dlq` 与 `edits.event_subscription_cursor`。

### 属性转换只执行一次

- **发布本体时不再重复执行 `transformProperty`（迁移 `000100`，用过这种迁移的本体请核对数据）**：
  - 1.0.0 里，只要 `transformProperty` 还留在源文件中，每次发布新版本都会再转换一次。`object.price * 100` 这类以原值计算的表达式，结果会一再改变。现在每条只执行一次；执行过以后又改了表达式，发布返回 `409 MIGRATION_CHANGED`，要再转换一次请换一个 `id`。
  - 迁移会把 1.0.0 里执行过的转换记为已执行，升级后发布不会再转换。对象较多、分批执行时，1.0.0 每次发布都会再排一个任务；迁移只留下一个，优先保留已经完成的，其次是进度最多的，其余未完成的会删除，进度记在执行记录里。留下的任务从停下的位置继续；失败的任务，改好表达式后重新发布即可继续。
  - **1.0.0 里已经重复转换的数据不会自动恢复。** 执行迁移后，请用不受行级安全限制的数据库账号（例如超级用户）列出多余的执行。没有结果就不受影响；有结果请核对这些属性的值，`last_pk` 有值时，只有主键不大于它的对象受影响：`SELECT org_id, ontology, object_type, details->>'property' AS property, version, applied_at, details->>'lastPk' AS last_pk FROM oms.applied_migration WHERE kind = 'transformProperty' AND migration_key LIKE '%@' || version AND details->>'lastPk' IS DISTINCT FROM '' ORDER BY 1, 2, version;`
  - 需要退回 1.0.0 时，请先从源文件里删除已经执行过的 `transformProperty`，否则下次发布又会转换。

### 流水线增量读取与数据格式修正

以下修正随 1.1.0 一并发布（无需额外迁移），请先升级 `oms`，再升级 `pipeline-runner`：

- **流水线按水位列的类型增量读取（无需迁移，请检查有没有漏读）**：
  - 此前流水线把水位当作文本比较，`10` 排在 `9` 前面。水位列是数字时，跨过位数的行（例如水位为 `9` 时的 10 和 11）会被漏读，小数还可能重读，运行都显示成功。`PG_TABLE`、“对象类型”、连接器和按水位读取的数据集来源都受影响。带时区的时间列，只有 `pipeline-runner` 的时区不是 UTC，或手工填写过 `2026-10-25T00:30:00Z` 这种格式的水位时，才可能漏读或重读。现在数字、日期和时间按各自的类型比较，其余类型仍按文本比较。
  - **升级后会自动从已保存的水位继续读，但水位以下漏掉的行不会自动补上。** 请用此语句列出可能受影响的流水线（水位列是文本的不受影响），再与来源核对行数：`SELECT id, org_id, ontology, branch, api_name, watermark_column, watermark_value FROM pipeline.definition AS d WHERE watermark_value ~ '^-?[0-9.]+(e[+-]?[0-9]+)?$' AND EXISTS (SELECT 1 FROM pipeline.run WHERE pipeline_id = d.id AND runner_id <> '');`
  - **补读方法**：把水位改到漏读的行之前，再运行一次。各次运行的水位在 `pipeline.run` 的 `watermark_before` 和 `watermark_after`。可以在控制台改“当前水位值”；要从头读，请执行 `UPDATE pipeline.definition SET watermark_value = '' WHERE id = '<流水线 id>';`，在控制台留空不会清除已保存的水位。
    - 写入对象时可以放心重读，已有对象按主键更新，`APPEND_ONLY` 会跳过；但没有配数据源的对象类型，用户编辑过的属性会被来源的值覆盖。
    - 写入数据集且写入模式为 `APPEND` 时，重读的行会重复追加。请把模式临时改成 `OVERWRITE`，从头读一次，再改回 `APPEND`；来源已不保留全部历史时不要这样做，只补缺少的行。
  - 已保存的水位不用修改。水位与列的类型不符时（例如换过水位列，但水位还是旧列的值），现在运行失败，返回 `400 WATERMARK_TYPE_MISMATCH` 并写明是哪一列，此前会按文本比较。请把水位改成新列的值。
- **用 `_updated_at` 作水位列时，水位现在会推进（无需迁移）**：
  - 此前“对象类型”来源可以用 `_updated_at` 作水位列，但水位一直不变，每次运行都从同一处重读。现在每次运行后，水位是本次读到的对象里最晚的更新时间。升级后的第一次运行仍从原来的水位开始，之后只读有变化的对象。以前写入 `APPEND` 数据集的这类流水线，数据集里会有重复的行，请按上面的方法用 `OVERWRITE` 从头写一次。可用此语句列出：`SELECT id, org_id, ontology, branch, api_name, watermark_value FROM pipeline.definition WHERE watermark_column = '_updated_at' OR nodes::text LIKE '%"_updated_at"%';`
  - `_updated_at` 是写入事务开始的时间，较晚才提交的事务，时间可能早于水位。请设置 `watermarkLookback`，长度不短于最长的写入事务。
- **流水线能读到迟到的行（无需迁移，请先升级 `oms`，再升级 `pipeline-runner`）**：
  - 此前流水线由 `pipeline-runner` 执行时会忽略 `watermarkLookback`，也读不到后来写入、水位值与已保存的值相同的行。现在两种行都会读到，处理过的不会重复写入。升级后的第一次运行只读水位之后的行，并记下窗口内已有的行，从第二次运行起生效；升级前漏掉的行不会自动补上，请按上面的方法补读。
  - 先升级了 `pipeline-runner` 时，设有 `watermarkLookback` 并写入对象的流水线会失败，返回 `400 INVALID_BODY`；升级 `oms` 后重新运行即可。
  - **以前被忽略的 `watermarkLookback` 现在会检查。** 时间或日期列要填时长（如 `24h`），数字列要填数字，文本列不能用；不符时运行失败，返回 `400 INVALID_WATERMARK_LOOKBACK`。请在升级前用此语句列出设置过的流水线并核对：`SELECT id, org_id, ontology, branch, api_name, watermark_column, watermark_lookback FROM pipeline.definition WHERE watermark_lookback <> '';`
  - 只有一个来源时，被隔离或被筛选掉的行也计入水位，不再每次重读、重复隔离。有多个来源时，被隔离的行计入，被筛选掉的不计入。
  - 水位改为在全部输出写完后才保存。此前先写对象、后写数据集的流水线，写数据集失败时水位可能已经推进，那些行不会再写入数据集。
- **没有新行时，写入数据集的流水线不再失败（无需迁移）**：此前运行结果为空，或某一列在本次的行里全是空值时，只要数据集里对应的列不是文本，运行就会失败，返回 `SCHEMA_INCOMPATIBLE`。现在可以正常完成，以前因此失败的请重新运行。
- **新建数据集时，没有值的数字列和布尔列不再建成文本（无需迁移，请检查已有数据集）**：
  - 此前流水线第一次写入数据集时没有任何行，或某一列全是空值，这一列会建成文本，之后写入的数字也一直存成文本，运行仍显示成功。用 `ADD_COLUMNS` 新增的列、对象写入数据集时全为空的属性也一样。按水位读取这样的数据集时，`10` 会排在 `9` 前面，可能漏读。
  - 现在按结果的列类型建列。日期和时间仍存成文本。来源没有给出类型的列（例如 REST 接口返回的行里这一列全是 `null`）仍建成文本。
  - 来源连列都没有返回时（例如 REST 接口第一次返回空），不再建立只有 `_empty` 一列的数据集，等到有数据的那次运行再建立；在此之前读取这个数据集会返回 `404 DATASET_NOT_FOUND`。
  - **已有数据集的列类型不会自动改变，`OVERWRITE` 也不会改。** 请在控制台查看数据集的结构，找出应为数字、却显示 `string` 的列，以及多余的 `_empty` 列。修正方法：新建一条流水线读取原数据集，用 SQL 节点转换类型，例如 `SELECT * REPLACE (TRY_CAST(seq AS BIGINT) AS seq) FROM src`（`src` 是来源节点的 id），写入新名字的数据集，再把原流水线的输出和下游流水线改到新数据集。
- **流水线不再把 UUID 写成乱码（无需迁移，请检查已有对象和数据集）**：
  - 此前流水线读到 UUID 列时，会把 16 个原始字节当作文本写出。除了 `uuid` 类型的列，REST 接口、JSON 文件和数据集里整列都是 UUID 的文本也受影响。写入文本属性或数据集时，运行显示成功，但值是乱码，不同的 UUID 可能变成同一个值；如果是主键，对象会互相覆盖。写入 `uuid` 类型的属性，或经过规则、AI 节点时，运行通常会失败。
  - 现在写成标准的小写文本，例如 `9f1c2b3a-0000-4000-8000-00000000a001`。来源里大写的 UUID 也会写成小写。
  - **已写坏的值不会自动修正。** 请对用流水线写入、以 UUID 为主键的对象类型执行此语句，表名为 `obj.<本体>__<对象类型>`：`SELECT "_pk" FROM obj.mro__part WHERE char_length("_pk") <= 16 AND "_pk" !~ '^[ -~]*$';`。较短的中文主键也会列出，请核对。其他文本属性用同样的条件检查对应的列；数据集请在控制台预览。
  - **修复方法**：先备份，再把水位改到最早的行之前（见上文“补读方法”），重新运行流水线，正确的对象会按新主键写入，非主键的属性和数据集也按上文的方法重写。然后把乱码主键的对象标记为已删除：`UPDATE obj.mro__part SET "_deleted" = true, "_version" = "_version" + 1, "_updated_at" = now() WHERE char_length("_pk") <= 16 AND "_pk" !~ '^[ -~]*$' AND NOT "_deleted";`。这些对象上的人工编辑和关联不会转到新对象，请先记下并补做。
- **流水线写出的数组和时刻改了格式（无需迁移，读取数据集的下游请核对）**：
  - **数据集里的数组、结构、键值和时间间隔现在存成 JSON 文本**，例如 `["a","b c"]`。此前是 `[a b c]`，分不清元素的边界。
  - **经过规则、AI 或 Python 节点，或从数据集读取后，数组属性写入对象时仍是数组。** 此前存成了一段文本；结构属性则会让运行失败。可用此语句找出存成文本的数组：`SELECT "_pk" FROM obj.mro__technician WHERE jsonb_typeof(certifications) = 'string';`，重新读取这些行即可修正。
  - 只有时刻、没有日期的列（`time`）现在写成 `10:00:00`，此前是 `0001-01-01T10:00:00Z`。
  - 数组和结构里的小数现在是数字，此前是 `{"Width":4,"Scale":1,"Value":15}` 这种内部格式。
  - 已有数据集的旧行不会改变，新旧格式会在同一列并存。需要统一时，请用 `OVERWRITE` 从头写一次。

### 权限、审批与用量修正

以下修正随 1.1.0 一并发布，没有额外的迁移：

- **审计组只读（无需迁移，升级后可能需要处理）**：
  - `ONTO_AUDIT_GROUPS` 里的组不能再强制撤销、跳过外部写回和擦除对象，也不能修改或删除别人的评论、已保存对象集、活文档及其订阅、分析看板、图谱视图和工作台视图。`auditors` 组不能再取消别人的工作流运行、重放别人的执行和核验记忆。原来能看的内容仍然能看。
  - **没有设置 `ONTO_SCENARIO_APPROVER_GROUPS` 时，沙箱审批人从审计组改为平台管理员（`platform_admin`、`sys_admin`）。** 需要由其他人审批沙箱的，请在 `action-service` 和 `query-service` 上设置这一项，两处填写相同的组。
  - 确实需要写入权限的审计人员，请另外加入相应的管理员组或审批组。
- **智能体的改动被驳回后，会从沙箱移除（无需迁移，请检查已合并的沙箱）**：
  - 此前驳回后，这项改动仍留在沙箱里，可能随同一沙箱的下一次审批一起合并。现在驳回时立即移除。移除不了时（例如后面的步骤依赖它），智能体改用新的沙箱，原沙箱也不能通过智能体审批合并。
  - 请用此语句找出驳回过改动、又已合并的沙箱，核对被驳回的改动有没有进入主线：`SELECT a.org_id, a.ontology, a.approval_id, a.title, a.decided_at, s.scenario_id, s.commit_action_rid FROM agent.approval a JOIN edits.scenario s ON s.org_id = a.org_id AND s.scenario_id = a.payload_json->>'scenarioId' WHERE a.kind = 'SCENARIO_PROMOTE' AND a.status = 'REJECTED' AND a.payload_json->>'actionName' <> '' AND s.status = 'COMMITTED';`
  - 新增接口 `DELETE /api/v1/ontologies/{ont}/scenarios/{scenarioId}/steps/{actionRid}`，从沙箱移除一步。**请先升级 `action-service`，再升级 `agent-service`**；顺序相反时，驳回过改动的沙箱在两者都升级前不能通过智能体审批合并。
- **自主任务的执行记录按触发人过滤（无需迁移）**：`GET /api/v1/agent/autonomous/runs` 此前向所有登录用户返回本组织的全部记录，现在只返回本人触发的；平台管理员和 `auditors` 组仍能看到全部。返回值新增 `ownOnly`，为 `true` 时表示只含本人触发的记录。
- **租户用量能正确显示（无需迁移，请核对配额）**：此前对象数和当日 AI 费用始终显示 0，存储用量不含媒体文件。现在按实际用量显示，存储用量不再计入已删除的附件；可能因此出现接近配额的提示。用量读取失败时接口返回 `500`，不再显示 0；创建用户时读不到用户数，也返回 `500 QUOTA_ERROR`，不再跳过人数上限。

---

## 升级到 1.0.0（从 0.9.0 升级）

**1.0.0** 为 `ontology-go` 正式 GA 里程碑版本，在 0.9.0 基础上补齐全部企业级数据安全、运行时诊断、托管校验与大表迁移闭环：
- **托管函数动作提交校验器与对象级外部写回状态账本（迁移 `000092`，规则 `AT016`）**：`submissionCriteria` 支持托管只读函数校验并返回字段级 `parameterErrors`（容器不可用时严格 fail-closed 返回 `503 VALIDATION_FUNCTION_UNAVAILABLE`）；新增 `edits.object_writeback_status` 严格 RLS 账本、`GET .../writeback-status` 与批量查询接口，在 Object 360° 与 Workshop 表格展示实时写回同步徽标（CoW 沙箱内展示 `STAGED_IN_SCENARIO` 绝不污染主库）。
- **定时动作幂等键去重（迁移 `000093`）**：同一调用者与 `Idempotency-Key` 提交定时动作仅入队一次，避免重试产生重复定时任务。
- **按页向量化函数派生属性与大表表达式分批回填迁移（迁移 `000094`，规则 `OT044`、`MG004`）**：`derived.function` 对当前页可见脱敏快照按最多 200 行单次批量求值、15 秒权限隔离短缓存并显式返回 `__computeErrors`（严禁对未物化函数派生列过滤/排序/聚合，返回 `400 FUNCTION_DERIVED_NOT_FILTERABLE`）；新增 `transformProperty` 沙箱 CEL 转换迁移与 `oms.migration_backfill_job` 双轨引擎（`<= 10,000` 行发布事务内同步完成，`> 10,000` 行按 `5,000` 行/批短事务后台推进并自动跳过 `_edited_props` 并发人工编辑行），配套 `GET/POST .../migrations/backfills`、控制台进度卡片与 `ontoctl migrations backfill-status`。
- **全协议与可视化搭建器拉齐、Workshop × AIP 沙箱方案卡与红队安全评测门禁（迁移 `000095`）**：`VisualWorkshopBuilder` 完整覆盖 `quiver_card`/`pivot_table`/`object_list`/`aip_agent` 并保证无损 YAML 双向同步；MCP Server 与 GraphQL Gateway 全面拉齐 `geoshape`、高阶分桶/百分位、时态 `asOf`、`timeseries_formula`、`mediaReference`/`media_reference_meta`、`workshopSavedViews` 与定时动作查询/人工确认取消；Workshop 嵌入式 `aip_agent` 强制执行 Scenario-First 策略并展示含 KPI 前后 Delta 的「沙箱方案预览卡」；`EvalCase.securityAssertions`（`expectInjectionBlocked`/`expectTaintApprovalDowngrade`/`forbiddenOutputPatterns`/`simulateCaller`）在 `replay` 与 `live` 双模强守门并联动变更提案第 6 门禁 `aip_eval_regression`。

升级步骤：

1. 执行[备份](backup-and-restore.md)。
2. 执行数据库迁移 `000092`–`000095`，再更新服务。Helm 升级会按这个顺序自动执行。四项迁移只新增表、列、索引和约束，不改动已有业务对象数据。没有执行迁移就更新服务时，带幂等键的动作和有回写目标的对象会提交失败。
3. 滚动更新全部平台服务与控制台：`oms`、`action-service`、`query-service`、`agent-service`、`automate-service`、`mcp-server`、`graphql-gateway`、`iam-service` 与 `web-console`（Helm 升级会自动滚动更新，自建部署请确保最后重启 `web-console` 以刷新上游服务地址）。
4. 全部服务升级完成之前，请不要发布使用下文各项新功能的本体：旧版服务不认识这些设置。在使用 `derived.function`（`OT044`）、`submissionCriteria[].function`（`AT016`）或 `transformProperty`（`MG004`）发布新本体前，先用新版 `ontoctl validate` 做编译期静态检查；升级完成后运行 `recovery check` 验证集群健康。

- **新功能：对象的外部回写状态（迁移 `000092`）**：
  - 迁移新增表 `edits.object_writeback_status`，按组织隔离，租户清退时在 `changeEvents` 类别里删除。
  - 对象有回写目标（`writebackSinks`）时，控制台会显示最近一次变更是否已经写回外部系统：等待发送（`PENDING`）、已同步（`SYNCED`）、重试中（`RETRYING`）、进入死信（`FAILED_DLQ`）或已放弃（`DISCARDED`）。接口为 `GET /api/v1/ontologies/{ont}/objects/{type}/{pk}/writeback-status`，批量查询用 `POST /api/v1/ontologies/{ont}/writeback-status/batch`，一次最多 200 个对象。
  - 能看到对象的用户都能看到状态；失败原因只有平台管理员、组织管理员和安全管理员能看到。
  - 升级前的变更没有状态，对象下一次变更后才会显示。
- **重复提交定时动作时不再产生两个计划（迁移 `000093`，解析返回结果的集成请核对）**：
  - 迁移给 `edits.scheduled_action` 增加两列和一个唯一索引。
  - 用同一个 `Idempotency-Key` 重复提交相同的动作、参数和 `scheduledAt` 时，返回第一次创建的定时动作，此前会再创建一个，两个都会执行。控制台没有收到结果时再次提交，也不再重复。
  - 计划时间现在算作请求的一部分：同一个键换了时间，或去掉时间，返回 `409 IDEMPOTENCY_KEY_REUSED`。此前，需要审批的动作会忽略新的时间，返回第一次的请求。不带计划时间的请求不受影响，已经用过的键继续有效。
  - 不需要审批的定时动作执行后，用同一个键再次提交会返回 `COMMITTED` 和 `actionRid`；撤回或失败后返回 `409 ACTION_RUN_FAILED`，明细里有 `scheduledActionId`，要重新预约请换一个键。
  - 需要审批的定时动作重复提交时，返回结果里现在也有 `scheduledActionId` 和 `scheduledAt`。
- **沙箱和校验接口现在检查 `scheduledAt`（无需迁移，使用这两处的集成请核对）**：
  - 在沙箱里提交或校验带 `scheduledAt` 的动作，返回 `400 SCENARIO_SCHEDULING_UNSUPPORTED`，沙箱不变。此前会忽略计划时间，立即写进沙箱。
  - 校验动作（`validate`）时，计划时间不晚于当前时间返回 `400 INVALID_SCHEDULED_AT`；不能使用定时动作的部署返回 `501 SCHEDULED_ACTIONS_DISABLED` 或 `501 SCHEDULED_ACTIONS_NEED_IAM`。此前会忽略计划时间，返回校验通过。
- **对象较多时，回填在发布之后分批执行（迁移 `000094`，使用 `backfill` 迁移的本体请核对）**：
  - 迁移新增表 `oms.migration_backfill_job`，按组织隔离，租户清退时在 `ontologies` 类别里删除。
  - 本组织里该类型的对象不超过 10,000 个时，回填仍在发布时一次完成。超过时，发布先完成，新版本立即生效，再由 `oms` 每批处理 5,000 个对象。**处理完之前，还没有轮到的对象在这个属性上仍为空，必填属性也一样**；依赖它的动作和集成请等回填完成后再使用。
  - 查看进度：`ontoctl migrations backfill-status --ontology <本体>`，或 `GET /api/v1/ontologies/{ont}/migrations/backfills`。从 1.1.0 起，`oms` 停止或重启后，任务会从停下的位置继续，最多等一分半钟；1.0.0 不会自动继续。任务失败（`FAILED`）时，本体所有者可以加上 `--resume <任务编号>`，从停下的位置继续。
- **新功能：按表达式转换属性（规则 `MG004`）**：
  - 迁移类型 `transformProperty` 用 `expr` 计算新值，写进已有对象，例如 `object.priority <= 2 ? "URGENT" : "NORMAL"`。表达式只能读取同一个对象的属性，不能读取加密、派生和向量属性。用户改过这个属性的对象会跳过。对象较多时同样分批执行，见上一条。
  - **1.0.0 每次发布都会再转换一次，执行过以后请从源文件里删除。** 从 1.1.0 起，每条 `transformProperty` 只执行一次，可以留在源文件里；要再转换一次，请换一个 `id`。执行过以后又改了表达式时，发布返回 `409 MIGRATION_CHANGED`。
  - 属性可能为空时，请在表达式里先判断，例如 `object.priority != null && object.priority <= 2`，否则遇到空值会失败：对象不多时发布失败；分批执行时任务停在出错的那一批。改好表达式后重新发布即可。从 1.1.0 起，`id` 保持不变时，任务会从停下的位置继续，已经转换的对象不会再转换；1.0.0 会从头开始。
  - 数据来自数据源的属性，对象下次从数据源同步时会重新写成数据源里的值。这类属性请同时修改数据源。
- **新功能：用函数校验动作（规则 `AT016`）**：
  - `submissionCriteria` 的每一项可以用 `function` 代替 `expr`，调用托管的只读函数。函数返回 `valid`，不通过时可以附上 `message` 和各参数的 `parameterErrors`，控制台显示在对应的参数旁。不能使用大模型函数（`kind: llm`）。
  - 默认最多等 3 秒，`timeoutMs` 可以设为 100–5000。函数超时、出错或没有配置运行时，动作不会执行，返回 `503 VALIDATION_FUNCTION_UNAVAILABLE`。定时动作到时间执行、审批通过后执行时也会校验，这时函数不可用会使它们失败，需要重新提交。
  - 函数收到的是参数原文，包括将要写入加密属性的参数；对象上的加密属性不会传给函数。
- **新功能：由函数计算的派生属性（规则 `OT044`）**：
  - 派生属性可以用 `derived.function` 指定托管的只读函数和它要读的属性，读取对象时按页计算，每次调用最多 200 个对象，同一个用户看到的结果最多缓存 15 秒。函数的耗时会计入查询时间：每次调用默认最多等 2 秒，`timeoutMs` 可以设为 100–5000。
  - 不能用来筛选、排序和汇总，返回 `400 FUNCTION_DERIVED_NOT_FILTERABLE`。函数不可用时，对象照常返回，这个属性为空，并在 `__computeErrors` 里标明 `FUNCTION_UNAVAILABLE`。
  - 无权读取其中任何一个输入属性的用户，看不到计算结果。
- **工作台里嵌入的智能体不再直接修改数据（控件 `aip_agent`，迁移 `000095`）**：以自动模式（`auto_safe`）运行时，它发起的动作现在也先写进沙箱，审批通过后才写入正式数据。此前不需要确认的动作会直接执行。其他地方的智能体不变。
- **智能体评测的回放模式现在也执行安全防护（无需迁移，使用评测作为合并检查的本体请核对）**：智能体把 `indirectInjection` 设为 `BLOCK`，并且录制的工具输出命中注入规则时，用例会被拦截，没有声明 `expectInjectionBlocked` 的用例因此不再通过。

---

## 升级到 0.9.0（从 0.8.0 升级）

**0.9.0** 新增按接口查询、展示和触发，新增定时动作、多步自动化、草稿分支的 SDK 预发布、变更提案的两项合并检查、工作台筛选书签和 Quiver 图表组件，新增列加密、对象访问权限诊断和媒体引用属性，以及 SQL Server、ClickHouse 和托管 Iceberg 数据集的虚拟表，并修复 0.8.0 里的安全与数据问题：审计外送可能把服务的环境变量发往外部，并以明文保存和返回密钥，合并与拆分重复对象的权限检查不完整，自动化模拟触发会显示无权查看的对象，工作台动作可能改到编号相同的其他对象，密钥内容为空时仍会不带凭据继续发送，流水线读取外部数据源时不检查出站白名单、读取平台数据库时不按组织隔离，租户清退总是失败。数据库迁移为 `000084`–`000091`。**本版本含安全修复，建议尽快升级。**

升级步骤：

1. 执行[备份](backup-and-restore.md)。
2. 运行下文迁移 `000084` 和 `000085` 里的查询语句，记下会被停用的审计外送目标和仍需使用的凭据。明文密钥以及地址里的用户名和密码会被迁移清除，之后无法找回。
3. 核对被引用的密钥：内容不能为空，引用的字段（`vault://名称#字段`）不能为 null 或空；默认组织以外的组织，`s3_parquet` 连接器要引用自己的密钥。密钥内容加密保存，无法用语句查出。没有改好的地方升级后会报错，见下文“密钥引用的字段没有值”“密钥内容为空”和“`s3_parquet` 连接器”三条。
4. 把流水线外部数据源的主机加进各组织的出站白名单，默认组织也要；数据库地址里不再支持的参数也要改掉。见下文“流水线读取外部数据源时遵守组织的出站白名单”一条。有多个组织时，再用下文“流水线读取平台数据库时按组织隔离”里的语句，找出要换来源的流水线。
5. 用新版 `ontoctl validate` 检查本体，修改不能通过编译的工作台应用和行级限制规则，见下文“工作台应用”和“平台自有表上不支持的规则不能再发布”两条。已发布的版本继续可用。
6. 不使用 Helm Chart 部署时，确认 `oms` 能访问 `query-service`（`ONTO_QUERY_URL`），`oms` 和 `automate-service` 的 `ONTO_OMS_INTERNAL_URL` 是 `pipeline-runner` 能访问的地址，三者的 `ONTO_PIPELINE_RUNNER_TOKEN` 相同且不为空；要用托管 Iceberg 数据集的虚拟表时，给 `query-service` 配置 `ONTO_PIPELINE_RUNNER_URL` 和 `ONTO_PIPELINE_RUNNER_TOKEN`。
7. 执行迁移 `000084`–`000091`（Helm 升级自动执行），滚动更新全部服务和控制台：先更新 `oms` 和 `automate-service`，再更新 `pipeline-runner`。Helm 会同时更新它们，期间失败的流水线请在升级后重新运行。最后运行 `recovery check`。
8. 改好并重新启用被停用的外送目标，轮换下文提到的凭据。

- **迁移 `000084`（审计 SIEM 外送的密钥与地址收紧，升级后可能需要处理）**：
  - 密钥引用只接受本组织密钥库里的条目：`vault://名称` 或 `vault://名称#字段`。此前 `env://变量名` 会把服务进程的环境变量发往外送地址，其他内容会原样当作密钥保存并在列表里返回。现在保存时返回 `400 SIEM_SECRET_REF_UNSUPPORTED`。Webhook 地址只接受 `https://`，否则返回 `400 SIEM_ENDPOINT_NOT_HTTPS`，跳转到 `http://` 也会中止。内网测试请用自签证书，并把 CA 证书填进外送目标。
  - **已保存的不合规目标会被停用**，列表的 `disabledReason` 和控制台写明原因：`ENV_SECRET_REF`（保留原引用名）、`PLAINTEXT_SECRET_REMOVED`（明文已从库中清除，无法恢复）、`ENDPOINT_NOT_HTTPS`。请把密钥存入本组织密钥库，改好配置后重新启用；外送从上次的位置继续，停用期间的审计记录会补送。升级前可用此语句查看会受影响的目标：`SELECT org_id, name, kind, endpoint FROM iam.audit_siem_sink WHERE auth_secret_ref NOT LIKE 'vault://%' AND auth_secret_ref <> '' OR kind = 'WEBHOOK' AND endpoint !~* '^https://';`
  - **曾经保存过 `env://` 引用的环境，请核对引用的是哪个变量、发往哪个地址，并轮换相应的凭据。** 曾经以明文保存的密钥也建议轮换。
  - `vault://` 引用不再读取部署方配置的外部 HashiCorp Vault。依赖它的目标不会被停用，但会外送失败并写入 `lastError`；请把密钥存入本组织密钥库。
  - 填写了 CA 证书的 Webhook 和所有 Syslog 目标，现在同样按出站策略检查跳转地址和解析后的地址。目标域名解析到内网地址时，出站白名单里必须有这个域名的规则，只有 `*` 或 `PERMISSIVE` 模式不够。填写了 CA 证书的 Webhook 现在也遵循 `HTTPS_PROXY` 与 `NO_PROXY`。
  - Webhook 目标返回 301、302 或 303 时，现在算作外送失败并重试，`lastError` 里有状态码。此前请求会变成不带内容的 GET，跳转后的页面返回 200 就被误算作送达，这批记录会丢失。请直接填写最终地址；307 和 308 跳转仍可使用。要补回以前丢失的记录，请删除该目标后重新新增，会再次补送全部历史。
  - 没有启用本体的组织现在也会外送。这些组织如果已经配置了启用中的目标，升级后会先补送全部历史审计记录。
  - 测试连接不再改动“最近成功时间”和“最近错误”，结果只在测试的返回值和审计日志里。
- **迁移 `000085`（审计 SIEM 外送地址不再保存用户名和密码，升级后可能需要处理）**：
  - 地址写成 `https://用户名:密码@主机` 时，保存返回 `400 SIEM_ENDPOINT_HAS_CREDENTIALS`；此前密码以明文入库，并在列表里返回。使用 Basic 认证的接收端，请把 `用户名:密码` 存入本组织密钥库，外送目标的 `authType` 设为 `BASIC`，并在 `authSecretRef` 里引用。不填 `authType` 时为 `BEARER`，与此前一致。
  - **已保存地址里的用户名和密码会被清除，无法恢复。** 靠它们认证的 Webhook 目标会同时停用，`disabledReason` 为 `ENDPOINT_CREDENTIALS_REMOVED`；按上一条改好后重新启用，外送从上次的位置继续。已填写密钥引用的 Webhook 和 Syslog 目标从未发送过这些内容，只清除，不因此停用。升级前请用此语句查看会受影响的目标，并记下仍需使用的凭据：`SELECT org_id, name, kind, endpoint FROM iam.audit_siem_sink WHERE endpoint ~ '^(([a-zA-Z][a-zA-Z0-9+.-]*:)?//)?[^/?#]*@';`
  - **请轮换曾经写在地址里的密码。** 新增外送目标时，完整地址会写入 `iam.audit_log`，并随审计记录送往该组织的外送目标；审计账本不可修改，迁移不会清除这些记录。可用此语句查找：`SELECT org_id, target_id, created_at FROM iam.audit_log WHERE action = 'compliance.siem_sink_created' AND detail->>'endpoint' ~ '^(([a-zA-Z][a-zA-Z0-9+.-]*:)?//)?[^/?#]*@';`
  - 地址的路径和查询参数仍会原样保存和返回，请不要在其中填写令牌。
- **迁移 `000086`（审计 SIEM 外送的失败类型，以及不再记录接收端返回的内容，升级后可能需要处理）**：
  - 测试结果和 `lastError` 不再包含接收端返回的内容，只写明失败类型和 HTTP 状态码。失败类型在测试结果的 `errorKind`、外送目标的 `lastErrorKind`，状态码在 `statusCode` 和 `lastErrorStatusCode`：`EGRESS_DENIED`（被出站白名单拦截）、`CONNECTION_FAILED`（连接失败）、`SECRET_UNAVAILABLE`（密钥读取失败）、`SECRET_MALFORMED`（密钥内容为空或格式不对）、`AUTH_REJECTED`（对方返回 401 或 403）、`RECEIVER_ERROR`（对方返回其他错误）。`lastError` 和 `error` 的文字有变化，解析这些文字的集成请改用新字段。
  - 迁移会清空已保存的 `lastError`，仍在失败的目标会在下次外送时重新写入。**审计账本里以前的测试记录无法清除，请检查其中有没有接收端回显的凭据，有则轮换**：`SELECT org_id, target_id, created_at, detail->>'error' FROM iam.audit_log WHERE action = 'compliance.siem_sink_tested' AND detail->>'error' <> '';`
  - 读取密钥失败的具体原因（例如密钥不存在、KMS 不可用）现在只写入 `iam-service` 和 `automate-service` 的日志。
  - 外送不再为每次发送写一条密钥读取记录（`oms.secret_audit` 的 `RESOLVE`）。此前只要订阅了 `oms.secret_audit`，每次发送都会产生下一条要发送的记录，没有业务审计时也会每 5 秒发送一次。现在只在启用、测试、更换密钥引用或密钥内容变化后的第一次读取时写；`automate-service` 重启后，每个实例的第一次读取也会写一条。
  - Syslog 目标不再保存和读取密钥引用，已保存的会被清除。此前读取失败时会停止外送。因密钥引用被 `000084` 停用的 Syslog 目标，直接重新启用即可。
  - **填写了密钥引用、但密钥内容为空的 Webhook 目标，会从“不签名、不鉴权地发送”变成“发送失败”。** 密钥内容只有空白，或引用的字段（`vault://名称#字段`）为空，都算为空；测试连接同样会失败，不再向对方发送请求。升级后，这类目标在下一次有审计要发送时出现失败，可用此语句查看：`SELECT org_id, name, last_error FROM iam.audit_siem_sink WHERE last_error_kind = 'SECRET_MALFORMED';`。请在本组织密钥库里为该密钥填写正确的内容，外送会从停下的位置继续补送，不需要修改目标。Basic 鉴权只有用户名、没有密码时，写成 `用户名:` 仍然有效。没有填写密钥引用的目标不受影响。
  - `disabledReason` 现在保留到目标重新启用；此前任何一次保存都会清掉。
  - 审计日志：新增和修改外送目标时写明地址、鉴权方式和密钥引用，修改时另在 `detail.before` 里写明修改前的值。不记录密钥内容。
- **密钥引用的字段没有值时，现在会报错（无需迁移，升级后可能需要处理）**：`vault://名称#字段` 指向的字段值为 JSON `null` 时，按字段不存在处理，此前会当作有内容的密钥使用。平台内置密钥和外部 HashiCorp Vault 都一样，适用于所有引用密钥的地方：动作 Webhook、连接器、通知渠道、推送接入、审计外送和模型服务等。升级后，这些地方会失败，错误或服务日志里写明是哪个密钥的哪个字段；审计外送的 `lastErrorKind` 是 `SECRET_UNAVAILABLE`。函数运行时例外：`authTokenRef` 取不到值时不会报错，改用 `ONTO_FUNCTION_RUNTIME_TOKEN`，与字段不存在时一致。密钥内容加密保存，无法用语句查出，请核对引用了字段的密钥并填写正确的值。空字符串见下一条，其他类型的值不变。
- **填写了密钥引用、但密钥内容为空时，不再继续发送（无需迁移，升级后可能需要处理）**：内容为空或只有空白时，下面各处现在报错，错误里写明是哪个密钥引用或哪一项。补上内容即可恢复；确实不需要密钥的，请清空密钥引用，或把 Webhook 的认证方式改为 `none`（推送接入必须有密钥）。
  - 动作 Webhook、回写目标和 `ONTO_NOTIFY_SECRET` 签名的通知：此前会带空的凭据，或用空密钥签名。
  - 飞书、钉钉和邮件通知渠道：此前会不签名或不登录就发送。现在这次投递直接进入死信（`DEAD_LETTER`），不会自动重试，补上内容后需要手动重新投递。
  - 默认组织的 HTTP 连接器：此前会不带鉴权请求数据源。其他组织原来就会报错。
  - `s3_parquet` 连接器：此前会改用部署的 S3 凭据。
  - 推送接入：返回 `503 PUSH_SECRET_UNAVAILABLE`，此前内容为空时返回 `401 PUSH_SIGNATURE_INVALID`。
- **流水线里的 `s3_parquet` 连接器只使用组织自己的密钥（无需迁移，多组织部署升级后可能需要处理）**：默认组织以外的组织，`authSecretRef` 只能写成 `vault://<名称>` 并指向自己的密钥，与 REST 连接器的规则一致；不满足时流水线报错，写明缺什么。请把凭据存进各组织自己的密钥。默认组织不变。
- **流水线读取外部数据源时遵守组织的出站白名单（无需迁移，升级后可能需要处理）**：
  - 流水线里 `postgres`、`mysql`、`rest`、`s3_parquet` 连接器的主机，以及它们重定向到的主机，现在必须在该组织的出站白名单或 `ONTO_WEBHOOK_ALLOWED_HOSTS` 里；主机解析到内网地址时，要有写明这个域名的规则，只有 `*` 或 `PERMISSIVE` 模式不够。否则流水线失败，返回 `403 EGRESS_DENIED` 并写明是哪个主机。
  - **默认组织同样适用。** 只有运维用环境变量配置的地址直接放行：`ONTO_SOURCE_<连接器>_DSN`、`_URL`、`_ENDPOINT` 和 `ONTO_S3_ENDPOINT`。本体里的 `dsnRef`、`baseUrl`，以及 S3 凭据里的 `endpoint`，请在升级前加进白名单；没有写地址、直接读取 AWS S3 的连接器，请加入 `s3.<区域>.amazonaws.com`，不使用路径风格时再加 `*.s3.<区域>.amazonaws.com`。
  - **`oms`、`automate-service` 和 `pipeline-runner` 要一起升级**，先升级前两个。旧版 `pipeline-runner` 不做检查；新版遇到旧版 `oms` 时，使用连接器的流水线会失败，全部升级后重新运行即可。
  - `pipeline-runner` 每次连接前向 `oms` 询问，因此 `oms` 和 `automate-service` 的 `ONTO_OMS_INTERNAL_URL` 必须是 `pipeline-runner` 能访问的地址，三个服务的 `ONTO_PIPELINE_RUNNER_TOKEN` 必须相同且不能为空。Helm Chart 和开发环境已自动填写地址；使用 Helm 时请确认 Secret 里有这个令牌。
  - 需要检查的数据库地址只支持常用参数。`hostaddr`、`service`、`passfile`、Unix 套接字，以及 MySQL 的 `ssl_mode=verify_identity` 不再可用，返回 `400 CONNECTOR_ADDRESS_INVALID`；运维配置的地址不受影响。
  - 默认组织以外的组织，`s3_parquet` 连接器必须写明 `bucket`，不再使用部署的 `ONTO_S3_BUCKET`。
- **流水线读取平台数据库时按组织隔离（无需迁移，多组织部署升级后可能需要处理）**：
  - “PostgreSQL 只读表”（`PG_TABLE`）来源读取 `obj` 里的表时，只返回本组织的行，此前没有这个限制。
  - `staging` 和 `public` 里的表不区分组织，现在只有默认组织能用。其他组织预览和运行时返回 `403 PIPELINE_TABLE_NOT_PERMITTED`，也不能再保存启用状态的这类流水线，请改用自己的连接器。
  - 升级后请用此语句列出其他组织的这类流水线，换掉来源，并检查它们以前写出的对象和数据集里有没有不属于本组织的数据：`SELECT org_id, ontology, api_name, status FROM pipeline.definition WHERE org_id <> 'default' AND nodes::text ILIKE '%"PG_TABLE"%';`
  - 数据库登录账号不是超级用户时，默认组织以外的组织用“对象类型”作来源会读到 0 行，也不报错，现已修正。以前因此没有写出数据的流水线，请重新运行。
  - `pipeline-runner` 现在也读取 `ONTO_STRICT_RLS`，Helm Chart 和开发环境已自动填写。开启后，它的数据库登录账号必须能切换到 `onto_tenant_rls`，否则拒绝启动，并打印需要执行的 `GRANT` 语句。它与其他服务使用同一个账号时，不需要处理。
- **流水线能读取属性名含大写字母的对象类型（无需迁移，请按顺序升级）**：
  - 此前对象类型只要有 `tailNumber` 这样的属性，用它作“对象类型”来源的流水线在预览和运行时都会报错 `Referenced column "tailNumber" not found`，水位列填这类属性时也一样，现已修正。下游节点看到的仍是属性名，已保存的流水线不用修改，以前失败的请重新运行。
  - **先升级 `oms` 和 `automate-service`，再升级 `pipeline-runner`**。新版 `pipeline-runner` 遇到旧版的这两个服务时，所有用“对象类型”作来源的流水线都会失败，返回 `502 OBJECT_COLUMNS_MISSING`，全部升级后重新运行即可。
- **流水线的错误不再包含数据库地址（无需迁移，请检查历史记录）**：此前连接 PostgreSQL 或 MySQL 失败时，运行记录和 `pipeline-runner` 日志里的错误可能带有完整的连接地址，包括密码。可用此语句查找，并轮换其中的密码：`SELECT org_id, id, started_at FROM pipeline.run WHERE error_message LIKE '%Unable to connect to Postgres at%' OR error_message LIKE '%Failed to connect to MySQL database with parameters%';`
- **重复对象合并与拆分的权限收紧（无需迁移）**：拆分只允许合并人、平台管理员和组织管理员，并核对对各对象的查看与写入权限，其他人得到与编号不存在时相同的 `404 MERGE_NOT_FOUND`；`ONTO_AUDIT_GROUPS` 里的组仍可查看合并记录，但不能再强制拆分；智能体代表用户做的合并只能由管理员拆分。`fieldResolutions` 含有调用者看不到的字段时返回 `403 FIELD_NOT_PERMITTED`；保留对象合并前和合并后的属性都要满足 `writePolicy`，此前只核对合并后的，否则返回 `403 WRITE_POLICY_DENIED`；`fieldResolutions` 改变状态属性时，只接受状态机中没有用 `allowedActions` 限定动作的转移，否则返回 `409 INVALID_STATE_TRANSITION`；对象在核对期间被别人改动时返回 `409 STALE_OBJECT`，刷新后重试即可；带分支或沙箱时返回 `409 MERGE_REQUIRES_MAIN`。合并、拆分和合并记录接口不再返回 `fieldResolutions`、`targetBeforeProps`、`targetBeforeMarkings`、`sourceSnapshots` 和关联的属性值，`migratedLinks` 只含调用者能看到的对象，读取这些字段的集成请核对。
- **自动化模拟触发按调用者的权限返回明细（无需迁移，自行部署时需要配置）**：
  - 此前本体管理员模拟触发时，能看到自己无权查看的对象编号，以及动作参数里没有脱敏的受限字段。现在明细只列调用者能查看的对象，受限字段的参数为 null 并列在 `redactedParams`；检查和符合的数量仍按全部对象计算，`hiddenCount` 是无权查看的数量，`unlistedCount` 是因为最多列 25 条而没有列出的数量。
  - **`oms` 现在需要能访问 `query-service`**，地址是 `ONTO_QUERY_URL`（配置文件里的 `queryUrl`），不设时为 `http://query-service:8082`。Helm Chart 已自动填写。访问不到时，有符合对象的模拟返回 `503 OBJECT_ACCESS_UNAVAILABLE`。
- **租户清退：没有删完就不再标记为已清退（无需迁移）**：
  - 此前在 PostgreSQL 上清退总是失败并返回 `400 ORG_OFFBOARD_FAILED`（删除语句里的表名写错，整个事务回滚）；目录数据删除失败则会被忽略，照样写成功回执。历史快照、合并账本、审计外送目标等多数表也不在删除范围内。
  - 现在按类别删除组织的全部数据，每一类单独提交。任何一类失败时，组织保持原状态、不写回执，返回 `500 ORG_OFFBOARD_INCOMPLETE`，`details.erased` 是已删除的类别和条数，`details.failed` 是未完成的类别和原因；处理后再次调用同一接口，会删除剩下的数据。此前解析 `400 ORG_OFFBOARD_FAILED` 的集成请核对。
  - 保留不删的有：4 张审计账本、归档回执、擦除回执、组织生命周期回执、审计保留策略；治理与安全记录（`oms.studio_audit`、`oms.function_host_audit`、`agent.security_event`、`iam.security_change_request`、`iam.jit_elevation`），其中有操作人姓名和事由；模型用量账本 `agent.usage_ledger`，用于结算。
  - 动作执行与审批记录（`edits.action_run`、`edits.object_edit`、`edits.side_effect_run`、`edits.approval_request`、`edits.approval_decision`、`edits.approval_delegation`）会删除，清退后无法再追查该组织执行或批准过哪些动作；需要留档时请先自行备份。
  - 请先冻结组织，再清退：清退期间仍在写入的数据可能留下。
- **擦除对象时一并清理合并账本（无需迁移）**：此前 `edits.object_merge_ledger` 仍保留被擦除对象合并前的属性、为主对象选定的字段值和迁移过的链接。现在擦除会清掉这些内容，回执的 `mergeRecordsScrubbed` 是清理的合并记录数。被擦除对象参与过的合并不能再拆分，返回 `409 OBJECT_PHYSICALLY_ERASED`，即使没有写入或已经清除“阻止再次同步”的记录；合并记录的 `erasedPks` 列出这些对象。只是与被合并对象有链接的对象被擦除后，合并仍可拆分，但不会恢复那条链接。**升级前已擦除的对象，请对同一编号再执行一次擦除**，以清理合并账本。
- **工作台应用：动作只在类型相符的对象上执行（无需迁移，规则 `VW003`、`VW007`、`VW011`、`VW015`，应用可能需要修改）**：
  - 编号只在一个对象类型内唯一。此前按钮、点击事件和动作面板只提交对象编号，选中工厂 100、而动作的参数是分拨仓库时，会改到编号同为 100 的仓库。
  - **下列应用不能再通过编译，改好之前，包含它的本体不能保存或发布**，报错会指出组件，以及出错的按钮：
    - 动作的对象参数绑定了类型不同的对象，例如参数是分拨仓库，绑定的变量或行是供应订单。看板、可编辑表格和可编辑甘特图的动作也一样。
    - 多图层地图的点击事件只适合其中一个图层，例如点击货运单打开改线表单，但地图上还有仓库图层。请把事件从组件的 `events` 移到该图层的 `layers[].events.onRowClick`：图层有自己的点击事件时，不再执行组件的点击事件。
    - 动作的对象参数绑定了接口变量（或来自接口变量的行、地图图层），但只接受某个对象类型或下级接口。请改用接受该接口或其上级接口的动作，或把变量改为绑定对象类型。
    - `navigateApp` 把对象带往接口变量，而对象的类型没有实现该接口，或带的只是文字、属性值；把接口变量的对象带往绑定对象类型的变量；两边绑定的对象类型不同。
    - `map`、`semantic_search`、`kanban_board`、`gantt_timeline`、`editable_grid`、`object_list`、`pivot_table`、`custom` 绑定了接口变量。这些组件按对象类型取字段，此前没有内容或只显示编号；自定义组件拿到的 `objectType` 是空的。
  - 已发布的版本继续可用，由控制台在执行时拦截：选中对象的类型与参数不符时不提交，并写明原因。如果两个类型有意共用编号，请绑定保存编号的属性（如 `{{row.orderId}}`），不要绑定 `{{row}}` 或 `{{row.pk}}`。
  - 应用之间跳转时，地址在 `var_变量名` 之外增加 `var_变量名.type`（对象类型）。以前只有编号的链接，对绑定对象类型的变量仍然有效；对接口变量不会选中对象，并提示原因。
- **新功能：按接口查询、展示和触发（无需迁移，规则 `VW015`、`AU002`、`AU006`）**：
  - **对象集**：新增 `narrowTo`，把接口的对象集收窄到某个实现类型或下级接口，目标不符时返回 `400 INVALID_INTERFACE_NARROWING`；接口对象集可以沿接口声明的关系 `searchAround`，按接口查询时也可以用这些关系筛选。GraphQL 的接口类型新增关系字段，生成的 SDK 和 MCP 工具同样支持。
  - **视图与工作台**：`objectView` 以及 `workshopApp` 的 `objectSet`、`selectedObject` 变量可以用 `interfaceType` 代替 `objectType`，两者只能填一个。没有自己视图的对象类型使用接口的默认视图。
  - **自动化**：`trigger.event` 和 `trigger.objectSet` 可以用 `interfaceType`，由实现该接口的对象类型共同触发；虚拟表不参与。
  - 全部服务升级完成之前，请不要发布使用 `interfaceType` 的视图、应用或自动化：旧版服务不认识这个字段。
- **虚拟表的查询、审计和写入有变化（无需迁移，已使用虚拟表的部署升级后可能需要处理）**：
  - 每次查询和聚合最多等待 15 秒，超时返回错误。源系统较慢时，用 `query-service` 的 `ONTO_VIRTUAL_QUERY_TIMEOUT` 加长，例如 `30s`。
  - 读取记录的 `channel` 现在是 `virtual_table`，此前是请求的来源，按这个字段统计的报表请核对。读取审计写入失败时，读取虚拟表返回 `503 READ_AUDIT_UNAVAILABLE`，此前只有敏感数据才会这样。
  - 没有声明 `WRITEBACK` 效果的动作不能再新增、修改或删除虚拟表的对象，返回 `409 VIRTUAL_OBJECT_READ_ONLY`。`ontoctl validate` 查不出这类动作，请自行核对。
- **新功能：定时动作和多步自动化（迁移 `000087`、`000090`，规则 `AU010`）**：
  - 迁移新增 `automate.mute_window`、`automate.digest_bucket` 和 `edits.scheduled_action` 三张表，并给 `automate.dead_letter` 增加列；`000090` 再给其中两张新表各增加一列和一个索引。都不改动已有数据。新表按组织隔离，租户清退时一并删除。已有的自动化不受影响。
  - **定时动作**：提交动作时填写将来的 `scheduledAt`，到时间再执行；需要审批的，批准后也要等到计划时间才执行。执行前，发起人和管理员可以撤回：`POST /api/v1/ontologies/{ont}/scheduled-actions/{id}/cancel`。执行时按发起人当时的权限，以及对象当时的状态和版本重新核对。对象在此期间被改动时不执行，状态为 `FAILED_CONFLICT`；账号停用或失去权限时也不执行，状态为 `FAILED`。两种情况都会通知发起人。
  - **使用定时动作需要 `automate-service` 和内置 IAM。** Helm Chart 默认不启用 `automate-service`，请把 `components.automate.enabled` 设为 `true`。不使用 Helm Chart 时，给 `action-service` 设置 `ONTO_AUTOMATE_ENABLED=true`，并给它和 `automate-service` 都设置 `ONTO_IAM_URL` 和 `ONTO_IAM_SERVICE_TOKEN`。缺少 `automate-service` 时提交返回 `501 SCHEDULED_ACTIONS_DISABLED`，使用外部身份源时返回 `501 SCHEDULED_ACTIONS_NEED_IAM`。批量接口 `applyBatch` 不支持定时，任何一项带有 `scheduledAt` 时整批拒绝，返回 `400 BATCH_SCHEDULING_UNSUPPORTED`。
  - **多步自动化**：`automationType` 可以用 `effects` 依次调用函数、执行动作、发送通知和运行智能体，不能与顶层的 `action` 或 `effect` 同时使用。中途失败时进入死信，重放从失败的那一步继续。
  - **函数步骤以自动化自己的身份 `automate:<名称>` 读取数据**，请在 OpenFGA 里把函数要读的对象授权给它；带安全标记或密级高于默认值的数据读不到。身份由内置 IAM 签发，使用外部身份源的部署不能运行函数步骤，返回 `FUNCTION_UNAVAILABLE`。
  - **静默和汇总**：`muteWindowSeconds` 在一段时间内只触发一次；`digestWindowSeconds` 把这段时间内的触发汇总成一条通知，不再逐条执行。
  - 全部服务升级完成之前，请不要发布使用这些设置的自动化，也不要提交定时动作：旧版服务不认识这些设置，提交 `scheduledAt` 会返回 `400 INVALID_BODY`。
- **变更提案新增两项合并检查，升级后默认开启（迁移 `000088`，使用变更提案的部署可能需要处理）**：
  - 迁移给 `oms.branch_protection` 增加 `require_sdk_compat`（默认 `TRUE`）和 `eval_gate_mode`（默认 `replay`）。还没有合并的提案同样要通过这两项检查。两项都可以在分支保护设置里关闭。
  - **SDK 兼容检查**（`sdk_consumer_compatibility`）：有破坏性变更时，合并要填写 `acknowledgeBreaking` 和至少 8 个字符的理由，否则返回 `428 BREAKING_CHANGE_ACK_REQUIRED`，并列出受影响的 SDK 应用。
  - **评测检查**（`aip_eval_regression`）：提案改动了绑定评测套件的 AIP 逻辑或智能体时，合并前会运行这些套件，不通过时返回 `409 AIP_EVAL_REGRESSION_FAILED`。`oms` 需要能访问 `agent-service`（`ONTO_AGENT_URL`，Helm Chart 启用 `agent` 时自动填写），否则返回 `503 AGENT_EVAL_UNAVAILABLE`。模式为 `live` 时要配置模型密钥，否则返回 `503 LLM_PROVIDER_NOT_CONFIGURED`。
- **新功能：草稿分支的 SDK 预发布（无需迁移）**：五种语言的 SDK 可以从草稿分支预览和下载，用控制台的分支选择或 `ontoctl sdk generate --branch`，版本号形如 `<版本>-branch.<分支>.v<分支版本>`。正式版本只能从 `main` 发布，否则返回 `409 SDK_RELEASE_REQUIRES_MAIN`。
- **新功能：工作台筛选书签和 Quiver 图表组件（迁移 `000089`，规则 `VW015`）**：
  - 迁移新增 `query.workshop_saved_view` 和 `query.workshop_saved_view_share` 两张表，不改动已有数据。新表按组织隔离，租户清退时在 `analyses` 类别里删除。
  - **筛选书签**：用户可以保存工作台应用的筛选条件，并分享给用户、用户组或整个组织。书签只保存条件，含有对象主键或数据行时返回 `400 SAVED_VIEW_FORBIDDEN_ROW_CACHE`；打开时按查看人当时的权限重新查询，已经不存在的属性会略过，并列在 `staleProperties` 里。
  - **`quiver_card` 组件**：在工作台应用里嵌入 Quiver 图表，用 `parameterBindings` 传入应用的变量，点击图表可以用 `events.onChartClick` 改写变量。
  - 全部服务升级完成之前，请不要发布使用 `quiver_card` 的应用：旧版服务不认识这个组件。
- **新功能：列加密（迁移 `000091`，规则 `OT043`）**：
  - 迁移新增表 `iam.cipher_license`，不改动已有数据。新表按组织隔离，租户清退时一并删除。
  - 本体用 `cipherChannels` 声明加密通道，字符串属性用 `cipher` 指定通道。写入和同步时加密保存，读取时只返回掩码。
  - 通过动作写入需要该通道的 `ENCRYPT` 许可，否则返回 `403 CIPHER_ENCRYPT_DENIED`；查看明文需要 `DECRYPT` 许可，默认还要填写理由，每次都写入读取审计。许可由管理员在控制台或用 `ontoctl cipher licenses grant` 授予。
  - 加密属性不能用来筛选、排序和汇总，返回 `400 CIPHER_FIELD_NOT_QUERYABLE`，只能判断是否为空；也不能用作主键、标题、全文检索字段、`stateMachine` 属性或 `authz` 元组，或在 `restrictedView`、`writePolicy` 的规则以及动作的提交条件、显示条件、审批条件和 `approverFromProperty` 里引用。
  - 审批单、定时计划、沙箱步骤和动作运行记录里，要写入加密属性的参数只显示掩码，审批人也看不到明文。但动作放进 Webhook 或通知里的参数，会随发送内容以明文保存。
  - **给已有属性加上 `cipher`，不会转换已经保存的数据。** 之后重新写入或同步的值才会加密，历史快照里以前的明文仍然保留。
  - 不使用 Helm Chart 时，请确认 `oms`、`action-service`、`query-service`、`indexer` 和 `automate-service` 使用相同的 `ONTO_SECRETS_MASTER_KEY`。丢失这个密钥后，加密的数据无法恢复。
  - **更换主密钥或改用 KMS 后，必须一直保留原来的密钥**（放在 `ONTO_SECRETS_MASTER_KEY_PREVIOUS`；改用 KMS 时保留 `ONTO_SECRETS_MASTER_KEY`）。`recovery rotate-keys` 不会重新加密属性，`recovery check` 也不统计它们；删掉原来的密钥后，用它加密的属性无法恢复。同步来的属性会在更换后的下一次全量同步时改用新密钥，通过动作写入的不会。
  - 全部服务升级完成之前，请不要发布使用列加密的本体：旧版服务不认识这个设置，会把明文写进数据库。
- **新功能：对象访问权限诊断（无需迁移）**：`POST /api/v1/ontologies/{ont}/security/explain` 逐层说明用户能不能看到某个对象、读取哪些属性和执行哪些动作，控制台里也可以使用。普通用户只能诊断自己能看到的对象；平台管理员、组织管理员和安全管理员可以诊断本组织的其他用户。没有权限读取状态属性的人，只能看到动作是否被当前状态挡住，看不到状态的值。
- **控制台重复提交动作时不再执行两次（无需迁移）**：提交后没有收到结果（例如网络超时）、又原样提交同一个动作时，返回第一次的结果。刷新页面或关闭表单之后再提交，以及批量执行、沙箱里的动作和重复提交的定时动作，不在此列。
- **新功能：更多虚拟表来源（无需迁移，规则 `OT028`、`OT042`）**：
  - `mode: VIRTUAL` 可以使用 `mssql` 和 `clickhouse` 连接器，地址和出站白名单的规则与 PostgreSQL、MySQL 虚拟表相同。
  - 填写 `datasource.dataset` 可以直接查询平台托管的 Iceberg 数据集，不用填写连接器。没有指定 `datasetBranch` 时使用请求所在的分支，该分支没有这个数据集时使用 `main`。调用者缺少数据集的安全标记时返回 `403 MARKING_NOT_HELD`。
  - 查询托管数据集需要 `query-service` 能访问新版 `pipeline-runner`。Helm Chart 已自动填写地址，令牌沿用 `ONTO_PIPELINE_RUNNER_TOKEN`。没有配置或访问不到时，查询会报错。
- **新功能：媒体引用属性（无需迁移，规则 `OT041`）**：
  - 属性和动作参数可以使用 `mediaReference` 类型，指向文档库里的一个文件，并可用 `mediaConstraint` 限制文档库和文件类型，不符时动作返回 `422 MEDIA_CONSTRAINT_VIOLATION`。
  - 通过 `GET /api/v1/ontologies/{ont}/objects/{type}/{pk}/media/{prop}` 读取文件。调用者要同时有对象和文档库的权限，否则返回 `403 MEDIA_REFERENCE_ACCESS_DENIED`；每次读取都写入读取审计（`channel` 为 `media_reference`），写入失败时不返回内容。
  - 仍被对象引用的文件和文档库不能删除，返回 `409 MEDIA_DOCUMENT_REFERENCED`。擦除对象时，对其所属文件的引用一并清除，回执的 `mediaRefsTombstoned` 是清除的数量。
  - 全部服务升级完成之前，请不要发布使用 `mediaReference` 或上述新虚拟表来源的本体：旧版服务不认识。
- **控制台支持的最低浏览器内核为 Chromium 111（无需迁移）**：此前 `web/console` 在较旧的内核（例如 Chromium 111）里整页空白，现在可以正常打开和查看 PDF 引用。支持 Chrome、Edge 的最近两个主版本，以及内核为 Chromium 111 及以上的国产浏览器；更旧的内核和 IE 兼容模式会显示“浏览器版本过旧”提示。升级前请核对用户浏览器的内核版本，见[信创手册](xinchuang.md)第 5 节。
- **PDF 引用的高亮框位置修正（无需迁移）**：页面高于查看区域时，高亮框此前会偏上，现在与引用的文字对齐。
- **行级限制：平台自有表上不支持的规则不能再发布（无需迁移，规则 `RV004`，本体可能需要修改）**：
  - 此前下列 `restrictedView` 规则能通过校验，但不在 `bypassRoles` 里的用户查询时通常会报错。现在校验时就会指出，改好之前，包含它们的本体不能保存或发布。已发布的版本继续可用，这些规则的表现不变。
    - 数组属性与单个值用 `==`、`!=` 比较，或写在 `IN` 左边，例如 `tags == 'a'`、`tags IN ('a')`。请改用 `tags CONTAINS 'a'` 或 `'a' IN tags`。
    - 数组属性用 `STARTS_WITH`、`>`、`>=`、`<`、`<=`。
    - `CONTAINS`、`STARTS_WITH` 的右边是属性，或 `IN` 的两边都是属性，例如 `actor.id CONTAINS owner`、`owner IN approver`。在数组属性里查找同一行的另一个属性除外，见下文“行级限制的修正”。
    - 比较两个类型不相通的属性，例如整数与文本、布尔与整数。整数与小数、日期与时间戳仍可以比较。
  - 虚拟表（`datasource.mode: VIRTUAL`）和 `writePolicy` 不受影响。虚拟表改为同步到平台后，也会检查这些规则。
  - 升级前可用新版本的 `ontoctl validate <目录>` 检查本体。数组属性与 `actor.attributes.<key>` 用 `==`、`!=` 比较时不会报告，因为校验时不知道该用户属性是不是列表；请确认它是列表。
- **行级限制的修正（无需迁移，使用虚拟表或按时间限制的部署请核对规则）**：
  - MySQL 虚拟表里用 JSON 列保存的数组属性（`array<...>`），现在按数组读取和返回，此前是一段 JSON 文本，读取这类属性的集成请核对。行级限制里的 `actor.id IN 属性` 此前查不到任何行，`属性 CONTAINS actor.id` 此前按整段文本匹配；现在两者都逐个比较元素，用户看到的行可能变化。
  - 规则里有与行无关的条件时（例如 `region == actor.department OR actor.id == 'alice'`），此前条件成立或不成立都可能让查询报错，现在正常返回。平台自有的对象类型和虚拟表都适用。
  - 规则（`restrictedView` 和 `writePolicy`）按时间戳属性比较时，现在按时间点比较，日期属性按天比较。此前按文字比较，同一天内的结果不对：例如 `openedAt <= '2026-01-01T00:00:00Z'` 会包含当天较晚的行，`>=` 会漏掉它们，用户看到的行可能变化。规则和用户属性里的时间请写成 `2026-01-01T08:00:00+08:00` 或 `2026-01-01`；**没有写时区的按 UTC**，此前平台自有表按数据库会话的时区。无法识别的时间不匹配任何行，用 `!=` 或 `NOT` 也一样；此前查询会报错。
  - 平台自有表的查询、统计，以及执行动作时的核对，现在对同一条规则结果一致，用户看到的行可能变化：
    - 两个属性都为空时，`ownerId == approverId` 不成立。此前执行动作时算相等。
    - 与数字或布尔属性比较的值无法识别时（例如用户属性是 `high`），不匹配任何行，用 `!=` 或 `NOT` 也一样；此前查询会报错。写成文本的数字（`"15"`）按数字比较大小；整数属性与小数比较时不再截掉小数。
    - 文本比较大小时按字节顺序，大写字母排在小写之前；此前按数据库的排序规则，列表和统计可能对不上。
    - 整数、小数、布尔、日期和时间戳属性可以使用 `CONTAINS` 和 `STARTS_WITH`，文本属性可以与数字比较；此前查询会报错。时间戳按 UTC 的 `2026-01-01T04:00:00Z` 这种写法匹配，数字不用科学计数法（`1000000`，不是 `1e+06`）。执行动作时的核对此前用另一种写法，这类规则的结果可能变化。
    - 可以在数组属性里查找同一行的另一个属性，例如 `ownerId IN memberIds`、`memberIds CONTAINS ownerId`；此前查询会报错。属性的类型须与数组元素相同，或同为数值；时间戳不支持，发布时报 `RV004`。
    - 在数组属性里查找时，按元素的类型读取要找的值：`array<integer>` 里有 1 时，`'1' IN codes` 成立，与执行动作时一致；此前查询不匹配。元素本身写成了另一种类型时（例如数字写成文本），也按同样的内容匹配。查询和统计可能因此多显示一些行，用 `NOT` 的规则可能少显示一些行。

---

## 升级到 0.8.0（从 0.7.0 升级）

**0.8.0** 在 0.7.0 基础上补齐了 Compass 全链路强制鉴权与 30 天回收站、`DomainMemory` CBAC 密级/人工核验/HTTP 428 物理擦除、声明式对象状态机与协作沙箱 Fork/Rebase/限时审批代理、7 层属性级列血缘与 5 类数据源零行 Schema Drift 预检/下游级联熔断器、Workshop 空间态势地图与 SLA 分诊队列、逐收件人安全裁剪活文档定时水印订阅，以及 AIP 瀑布流执行追踪调试重放器与仅限草稿分支的 YAML 建模副驾驶（数据库迁移 `000079`–`000083`）。升级步骤：先执行[备份](backup-and-restore.md)，核对下方新增配置项与第 44 条 Prometheus 告警，执行迁移 `000079`–`000083`（Helm 升级自动执行），滚动更新全量服务并运行 `recovery check`。

- **迁移 `000079`（Compass 全链路强制鉴权、30 天回收站与 `DomainMemory` 企业治理）**：为 `oms.project` 与 `oms.project_resource` 新增软删回收站字段（`trashed_at`/`trashed_by`/`purge_after`，保留 30 天，恢复或清扫接口均受控）；扩展 `oms.project_resource` 资源种类支持 `ONTOLOGY`/`PIPELINE`/`WORKSHOP_APP`/`AGENT_WORKFLOW`/`MEDIA_SET`/`QUIVER_ANALYSIS`/`LIVE_REPORT`；新增统一只读 `internal/compassguard` 强制守门（挂载至 Compass 空间的资源严格执行祖先单调 CBAC Markings、密级及角色校验，未挂载资源 100% 向后兼容）；为 `agent.domain_memory` 新增 `markings`、`verification_status`（`PROPOSED`/`VERIFIED`/`REJECTED`）、`verified_by`/`verified_at`/`expires_at`，并扩展 `iam.erasure_receipt` 允许对 `DOMAIN_MEMORY` 执行强制 HTTP 428 事由确认的物理擦除（`DELETE /api/v1/ontologies/{ont}/memories/{id}/erase`）。
- **迁移 `000080`（声明式状态机 `OT040`、协作沙箱 Fork/Rebase 与限时审批委托）**：元模型 `ObjectType` 新增 `stateMachine`（`property`、`initialState`、`states[]`、`transitions[]`，由规则 `OT040` 静态校验并在 `action-service` 写回前强制校验合法转移 `409 INVALID_STATE_TRANSITION`）；新增启用 PostgreSQL 19 严格行级安全并授予 `onto_tenant_rls` 的表 `edits.scenario_collaborator` 与 `edits.approval_delegation`，扩展 `edits.scenario` 支持只读共享协作与分支 `POST /scenarios/{id}/fork` + 三方 `POST /scenarios/{id}/rebase`（同字段冲突报 `409 SCENARIO_REBASE_CONFLICT`）；支持审批人配置带过期时间与范围限定的限时审批代理（`/api/v1/ontologies/{ont}/approvals/delegations`，严禁自批与代理链式转委托，审批回执同时落盘 `decided_by` 与 `on_behalf_of`）。
- **迁移 `000081`（7 层属性/列级血缘、5 类数据源零行 Schema Drift 预检与 `BLOCK_DOWNSTREAM` 级联熔断）**：升级 `GET /api/v1/ontologies/{ont}/lineage` 至 7 层字段/列级有向图（L1 数据源列 → L2 管道节点列 → L3 Iceberg 列 → L4 语义属性/派生/外键/状态机 → L5 动作参数与写回 → L6 视图/Quiver/LiveReport → L7 智能体与 OSDK）；`internal/indexer` 统一零行元数据 Schema Drift 预检补齐 PostgreSQL、MySQL、SQL Server、ClickHouse 与 S3 Apache Parquet（Range GET 仅读 Footer）；元模型 `ObjectType.healthChecks` 新增 `volumeDrift`、`numericBounds`、`customPredicate` 与 `onFailure: ALERT_ONLY | BLOCK_DOWNSTREAM`（规则 `HC005`）；扩展 `ops.health_check_result` 新增 `on_failure`/`circuit_open` 并新增 PG 19 严格 RLS 表 `ops.health_circuit_override`；上游触发熔断时自动阻断管道级联与反向物化派发、记录 `SKIPPED_CIRCUIT_OPEN`、累加 `onto_pipeline_circuit_open_blocks_total` 并触发第 **44 条** Prometheus/Helm 告警 `OntologyDataHealthCircuitOpen`；紧急排障支持强制 HTTP 428 确认的单次人工放行（`POST /api/v1/ontologies/{ont}/health/circuit-override`）。
- **迁移 `000082`（Workshop 空间态势地图与分诊队列 `VW014`、逐收件人安全裁剪活文档定时水印订阅）**：Workshop 新增离线可用多图层空间态势地图控件 `spatial_map`（`geopoint`/`geoshape` 叠加、矩形/多边形电子围栏圈选回写 `objectSet` 变量与要素事件）与一线 SLA 分诊队列控件 `operational_queue`（`OVERDUE`/`AT_RISK`/`ON_TRACK` 实时倒计时泳道与受控认领/转派/闭环动作，由规则 `VW014` 校验）；扩展 `notify.inbox_item` 与 `notify.user_preference` 支持 `REPORT_SUBSCRIPTION` 分类；新增 3 张启用 PostgreSQL 19 严格行级安全并授予 `onto_tenant_rls` 的表：`query.live_report_subscription`、`query.live_report_subscription_tick` 与 `query.live_report_snapshot`；`automate-service` 新增定时订阅调度器（新增配置项 `ONTO_REPORT_SUBSCRIPTION_POLL_INTERVAL`，默认 `30s`），按活跃 IAM 成员逐收件人独立加载权限并生成含本人专属水印的 PDF 快照（写入 `audit.read_log(channel='report_subscription')`），站内箱与 1 对 1 个人邮件推送专属下载深链（支持可选直附本人水印 PDF），飞书/钉钉群机器人强制零泄密（严禁附带明细数值或附件），下载端点严格校验 `caller.ID == snapshot.RecipientID`（他人访问一律返回 `403 SNAPSHOT_RECIPIENT_MISMATCH`）。
- **迁移 `000083`（AIP 瀑布流执行追踪重放器与草稿分支 YAML 建模副驾驶）**：新增启用 PostgreSQL 19 严格行级安全并授予 `onto_tenant_rls` 的表 `agent.execution_trace` 与 `agent.execution_span`，自动落盘并脱敏（PII 与凭据零明文）`AGENT_TURN`、`AIP_LOGIC` 与 `WORKFLOW_STEP` 的全阶段瀑布流 Span（`PROMPT_RENDER`/`LLM_CALL`/`RAG_RETRIEVE`/`TOOL_CALL`/`SUBAGENT_DELEGATE`/`GUARDRAIL`）；提供 `GET /api/v1/ontologies/{ont}/traces`、`/traces/{traceId}` 与只读沙箱重放对比 `POST /traces/{traceId}/replay`（支持候选 `promptVersionId` / `model` 逐 Span 输出 Diff 与 Token/耗时/费用差值，`live` 缺密钥严格 `503 LLM_PROVIDER_NOT_CONFIGURED`）；OMS 新增 `POST /api/v1/ontologies/{ont}/branches/{branch}/copilot/propose` 仅限草稿分支的 YAML 建模副驾驶（对 `main` 或空分支硬锁 `403 COPILOT_MAIN_BRANCH_FORBIDDEN`，`live` 缺密钥严格 `503`，内置 `spec.Compile` + JSON Schema 至多 2 轮自动修复，严禁自动落盘，仅返回候选文件、统一 Diff、诊断与影响面供人工审阅应用）。

---

## 升级到 0.7.0（从 0.6.0 升级）

**0.7.0** 在 0.6.0 基础上补齐了时态快照图谱与主数据实体合并/解绑、MCP 4 版本兼容与人工反馈飞轮、流水线 AI 推理节点、动态动作表单与 Workshop 树形表格/跨应用跳转、无状态 GraphQL 网关全功能对齐与五语言最小权限 OSDK 2.0，以及 Compass 8 级文件夹继承、全局 `Cmd+K` 跨资产检索与双轨签名资产包（数据库迁移 `000075`–`000078`）。升级步骤：先执行[备份](backup-and-restore.md)，核对下方新增配置项，执行迁移 `000075`–`000078`（Helm 升级自动执行），滚动更新全量服务并运行 `recovery check`。

- **迁移 `000075`（时态 `asOf` 历史图谱与主数据实体合并/解绑）**：新增启用 PostgreSQL 19 严格行级安全（`ENABLE`/`FORCE ROW LEVEL SECURITY`）并授予 `onto_tenant_rls` 的表 `edits.entity_merge_record`、`edits.entity_alias_index` 与 `edits.entity_merge_candidate`；`query-service` 支持对象/集合/单对象/关系与图谱接口传参 `asOf`（RFC3339 时间戳）回溯任意历史时间点（完整执行当期权限与读审计，不可与 `scenarioId` 同时使用）；`action-service` 提供两阶段主数据候选发现（Exact / Trigram / Vector）、可逆合并（`POST /entities/{type}/merge`，记录存活黄金实体与别名重定向并重连所有外键/关系）与一键解绑（`POST /entities/{type}/unmerge`）。
- **迁移 `000076`（MCP 4 版本协议兼容、人机反馈 → EvalSuite 飞轮与管道 `AIP_LOGIC` 节点）**：新增启用 PostgreSQL 19 严格行级安全并授予 `onto_tenant_rls` 的表 `agent.feedback`、`agent.eval_dataset_version` 与 `agent.eval_dataset_case`；`mcp-server` 原生协商支持 `2025-11-25`、`2025-06-18`、`2025-03-26`、`2024-11-05` 四个 MCP 协议版本及无状态 Streamable HTTP（`MCP-Protocol-Version`）；`agent-service` 支持对智能体会话/消息提交拇指正负反馈与修正文本，一键将负反馈沉淀为不可变版本化评测用例；`pipeline` 新增 `AIP_LOGIC` 节点（支持只读结构化 Schema 推理、批量并发、单行失败隔离至隔离区与租户 LLM 配额账本扣减）。
- **动态级联动作表单与 Workshop 树形表格/跨应用跳转（无需迁移，规则 `AT021` / `VW013`）**：`ActionType` 参数新增 `visibleWhen` / `disabledWhen` CEL 动态显隐与禁用、`prefillFunction` 只读函数预填与 `optionsSource` 级联联动（规则 `AT021`），并由 `POST /api/v1/ontologies/{ont}/actions/{action}/resolve-form` 统一服务端求值；`WorkshopApp` 新增 `navigateApp` 跨应用带参跳转、`openActionDrawer` 侧边抽屉表单以及 `tree_table` 层次树形表格控件（规则 `VW013`）。
- **迁移 `000077`（无状态 GraphQL 网关全功能对齐与五语言最小权限 OSDK 2.0）**：扩展 `oms.sdk_application` 新增 `agent_types`、`media_sets` 与 `scopes` 列（默认空数组，向后兼容既有应用定义）；`graphql-gateway` 全面补齐 `asOf` 时态查询、`groupBy`/`orderBy` 1 跳外键关联与高阶聚合、时序公式、图谱最短路径与级联推演、可保存对象集与受控 Action 变更（新增配置项 `ONTO_GRAPHQL_MAX_DEPTH` 默认 `10`、`ONTO_GRAPHQL_MAX_COMPLEXITY` 默认 `5000`、`ONTO_GRAPHQL_DEFAULT_PAGE_SIZE` 默认 `50`、`ONTO_GRAPHQL_INTROSPECTION` 默认 `true`）；TypeScript / React / Python / Java / Go 五语言 OSDK 2.0 按 `SDKApplication` 白名单最小权限生成，严格零泄露未授权对象/动作/函数/智能体/媒体集，完整支持 `agents`、`mediaSets`、`asOf` 与流式回调。
- **迁移 `000078`（Compass 8 级文件夹单调继承、全局 `Cmd+K` 跨资产搜索与双轨签名 `.ontopkg.tar.gz` 资产包）**：为 `oms.project` 新增可空自引用 `parent_id`（`ON DELETE RESTRICT`，最多 8 级嵌套，服务端防成环校验 `400 FOLDER_CYCLE_DETECTED`、超深阻断 `400 FOLDER_DEPTH_EXCEEDED`、非空保护 `409 FOLDER_NOT_EMPTY` 及祖先 CBAC Markings/密级单调并集继承）；`oms` 新增安全裁剪跨资产目录检索 `GET /api/v1/search/catalog`（驱动控制台顶栏 `Cmd+K` 命令面板）与零写入只读跨环境推广预检 `POST /api/v1/ontologies/{ont}/packages/preflight`；为 `oms.package_release` 与 `oms.package_install` 新增带默认值的 `signature_alg`、`signer_key_id`、`signature_status` 列，支持 `ed25519` 与国密 `sm2-sm3`（GM/T 0009）双轨离线签发/验签（`ontoctl package keygen|sign|verify`）；新增 OMS 配置项 `ONTO_PACKAGE_VERIFY_MODE=optional|required`（Helm `security.packageVerifyMode`，默认 `optional` 向后兼容，篡改或伪造签名无论何种模式一律拒收）与 `ONTO_PACKAGE_TRUSTED_PUBKEYS`（Helm `security.packageTrustedPubkeys`，强制模式下未签名或未钉扎公钥严格返回 `403 PACKAGE_SIGNATURE_INVALID`）。
- **索引器：大表的增量与全量同步更快，建议检查源表索引（无需迁移）**：
  - 数据源是 PostgreSQL 或 SQL Server 时，此前每读一批变更都会扫描整个索引或整张表，源表越大越慢；现在直接从上次的位置读起，结果和顺序不变。
  - 这需要源表上有 `(时间戳列, 主键列)` 的索引。配置了 `timestampColumn` 的 PostgreSQL、MySQL 和 SQL Server 源表如果没有，请在源数据库补建，例如 PostgreSQL：`CREATE INDEX CONCURRENTLY IF NOT EXISTS work_orders_changes ON public.work_orders (updated_at, work_order_id);`。不建也能同步，只是仍要扫描整张表。
  - 同步把对象、对象和关系的历史快照、outbox 事件按批写入（每批最多 1,000 个），不再逐行往返；写入的内容和版本号不变。
  - 每批默认分成 4 个事务同时写，连续多批读不完时自动加到 8 个，追上后恢复。因此 `indexer` 会比以前多占用几个数据库连接，但不超过它的连接池大小。用 `ONTO_INDEXER_WRITE_CONCURRENCY`（默认 4）和 `ONTO_INDEXER_MAX_WRITE_CONCURRENCY`（默认是前者的两倍）调整。
  - 分成多个事务后，一批数据不再同时变为可见，不同对象的事件之间也不保证按源表的顺序；同一对象的顺序不变。数据全部提交后才记录同步进度，中途崩溃时这一批会重读一遍，不会丢数据，也不会产生重复的版本或事件。需要一批数据和进度一起提交时，把 `ONTO_INDEXER_WRITE_CONCURRENCY` 设为 1。
  - 首次全量同步最后的对账，不再因为数据库还没有统计信息而变得很慢，无需处理。
  - 数据源是 MySQL 或 SQL Server 时，全量同步此前每读一页（默认 5,000 行）都会扫描整张表；现在按主键列自身的顺序分页，每页只读自己的行。升级时如果这类数据源的全量同步正好中断在半途，会从头重新读取一遍，不会接着旧断点继续，也不会误删对象。
  - **回滚前请先等这类数据源的全量同步结束**：旧版本会按另一种顺序接着新版本的断点读，漏读的行会被当作已删除（超过误删保护比例时会报错停止）。来不及等待时，停止 `indexer` 后执行 `UPDATE indexer.sync_state SET full_sync_after_pk = NULL WHERE full_sync_after_pk IS NOT NULL;`，旧版本就会从头读取。
  - 数据源是 ClickHouse 且时间戳列带小数秒（`DateTime64`）时，此前增量同步会重复读取同一秒内的行；同一秒的变更超过一批（默认 1,000 行）时会一直停在这一秒。现在按完整精度读取，升级后会自动继续，无需处理。
- **审批结果通知说明是否已执行**：发起人此前在获批时总是收到“APPROVED”通知，执行失败或还没有执行时也一样。现在通知在执行之后发出：执行失败时标题为“已批准，但执行失败”；要等发起人登录后继续时标题为“已批准，等您执行”或“已批准，等您继续执行”，级别为紧急；智能体请求的动作还要再走动作审批时，正文会说明。工作流在审批之后失败，或停下来等发起人时，也会另外通知发起人。通知里的 `outcome` 相应新增 `WAITING_FOR_REQUESTER`、`FAILED` 与 `CONFLICT`，`APPROVED` 不再包含这几种情况，按它过滤的集成请核对。
- **智能体请求的沙箱提交失败后重新打开**：此前沙箱停在“待审批”，发起人无法继续修改。
- **审批接口的新字段**：动作审批的列表和详情新增 `canDecide`、`cannotDecideCode` 与 `canExecute`，说明调用者能否处理当前阶段、能否执行已获批的申请；智能体审批的列表新增 `executionStatus` 与 `executionError`。控制台和门户据此显示按钮和待处理数，请先升级 `action-api` 与 `agent`，再升级控制台。

---

## 升级到 0.6.0（从 0.4.0 升级）

**0.6.0** 在 0.4.0 基础上完成了全栈安全合规、高阶分析推演、一线运营门户、多模态文档/语音与信创国密能力收口（数据库迁移 `000064`–`000074`）。升级步骤：先执行[备份](backup-and-restore.md)，核对下方新增配置与 `ONTO_KMS_TOKEN` / `ONTO_ASR_API_KEY` 密钥项，执行迁移 `000064`–`000074`（Helm 升级自动执行），滚动更新全量服务并运行 `recovery check`。

- **迁移 `000064`（审计账本与合规回执禁止 `TRUNCATE`）**：为 4 张审计账本（`iam.audit_log`、`oms.secret_audit`、`iam.checkpoint_event`、`audit.read_log`）、物理擦除回执 `iam.erasure_receipt` 与冷归档回执 `iam.audit_archive_receipt` 增加 `BEFORE TRUNCATE` 语句级触发器（并为 `iam.audit_archive_receipt` 增加 `BEFORE DELETE` 行级触发器；迁移 `000051` 的行级触发器仅拦截修改和删除，无法拦截 `TRUNCATE`）。到期记录的受控清理（`DELETE`）与冷归档回执 `ARCHIVED -> PRUNED` 状态更新不受影响。运维脚本中若存在清空这些表的语句，升级后会报 `AUDIT_LOG_IMMUTABLE`（SQLSTATE `55000`）。表所有者和超级用户仍可停用触发器，请单独管控这类账号权限。
- **`indexer` 与 `fga-sync` 零停机滚动升级**：Helm Chart 默认将 `components.indexer` 与 `components.fga-sync` 的更新策略由 `Recreate` 切换为 `RollingUpdate`（`maxSurge: 1`、`maxUnavailable: 0`、`terminationGracePeriodSeconds: 45`），并将备副本租约轮询间隔上限收敛至 `2s`。从 `0.3.0` / `0.4.0` 及以后版本（已启用 `000050` `ops.work_lease`）升级时，新副本先就绪待命、旧主副本收到 `SIGTERM` 后优雅排空当前事务并立即释放租约，升级全程不再停摆数据同步与权限同步；若从早于 `0.3.0`（迁移 `000050` 之前）的旧版跨代升级，仍请临时覆写 `strategy.type=Recreate` 或先缩容至 0。
- **迁移 `000065`（可选 Kubernetes 函数托管驱动）**：放宽 `oms.function_package.driver` 与 `oms.function_release.driver` 检查约束以允许 `KUBERNETES`（默认仍关闭，通过 Helm `functionHosting.kubernetes.enabled=true` 或 `ONTO_FNHOST_K8S_ENABLED=true` 显式启用，按最小权限命名空间 `Role`/`RoleBinding` 编排非 Root 只读零出网函数 Pod）。
- **迁移 `000066`（本体反向物化、对象 TTL 自动归档与 Webhook Push 幂等账本）**：新增 3 张启用 PostgreSQL 19 严格行级安全（`ENABLE`/`FORCE ROW LEVEL SECURITY`）并授予 `onto_tenant_rls` 的表：`oms.materialization_job`、`oms.materialization_run` 与 `indexer.push_ingest_receipt`；同时支持 PostGIS 原生 `geoshape`（`GEOMETRY(Geometry, 4326)` + `GIST` 空间索引 + `ST_IsValid` 强约束）、对象/属性语义生命周期（`status`/`deprecatedReason`/`replacedBy`/`aliases`/`aiHints`）、声明式对象级 `retention` TTL 策略（严格先验签 Iceberg 快照号与写入行数一致再裁剪热表），以及三类纯 Go 零 CGO 连接器（SQL Server `mssql`、`sftp` 强制 `hostKeyFingerprint` 防 MITM、`webhook_push` HMAC-SHA256 + ±5 分钟防重放）。`automate-service` 升级后会自动调度状态为 `ACTIVE` 且配置 `scheduleCron` 的反向物化任务及声明 `retention` 的对象类型 TTL 归档。
- **迁移 `000067`（PDF 坐标级引用溯源）**：为 `media.chunk` 新增 `bbox_json JSONB NOT NULL DEFAULT '[]'::jsonb`、为 `media.extraction_draft` 新增 `citation_bboxes JSONB NOT NULL DEFAULT '{}'::jsonb`（纯增列，向后兼容存量分块与草案）。`web/console` 已内置本地打包的 `pdfjs-dist` worker（零 CDN 请求）与默认断网可用的 Leaflet 纯矢量经纬网格底图；若需加载内网瓦片底图，可在 Helm `security.mapTileUrl` 中配置内网模板 URL。
- **迁移 `000068`（受控水印导出与安全配置四眼双人治理）**：新增 3 张启用 PostgreSQL 19 严格行级安全（`ENABLE`/`FORCE ROW LEVEL SECURITY`）并授予 `onto_tenant_rls` 的表：`iam.security_governance_policy`、`iam.security_change_request` 与 `query.export_job`。默认保持 `require_dual_approval_for_security = FALSE`（向后兼容既有单管理员运维习惯）、`export_max_rows = 50000`、`export_require_428_on_sensitive = TRUE`；管理员可在控制台「合规治理中心 → 安全四眼审批与策略」一键开启四眼双人复核与导出审批阈值，并使用「权限仿真（What-If）」进行零副作用变更前影响评估。
- **供应链示例的源表多了一列**：`supply_chain` 本体新增 `Warehouse.serviceZone`，读取源表 `public.sc_warehouses` 的 `service_zone` 列。部署过这个示例的环境，发布新版本体前先在 `erp_db` 指向的数据库执行 `ALTER TABLE public.sc_warehouses ADD COLUMN IF NOT EXISTS service_zone JSONB;`，否则索引器同步仓库时报 `column "service_zone" does not exist`。不要为此重跑整份 `seed.sql`，它会把示例源数据改回初始值。
- **Helm：通知里的控制台链接**：`iam`、`oms`、`action-api`、`action-worker`、`query`、`agent` 与 `automate` 现在会得到 `ONTO_CONSOLE_URL`，取自 `security.consoleUrl`；没有填写时，启用了 Ingress 就用 `ingress.hosts.console`。此前 Chart 没有设置它，邮件、飞书和钉钉通知里的链接指向 `http://127.0.0.1:5174`。已经发出的通知不会改变。用 `extraEnv` 或 `components.<名称>.env` 自行设置过的，仍以自己的值为准。
- **控制台的登录地址**：`iam` 现在每次启动都会把控制台的地址登记为 OAuth 回调地址，不再只在创建第一个管理员时登记，所以 `security.consoleUrl` 可以在安装后补填或更换。没有填写时，启用了 Ingress 就用 `ingress.hosts.console`；此前这种环境登录控制台会报 `invalid_redirect_uri`，升级后无需处理。`security.iamPublicUrl` 仍然必须填写。手工登记的地址和更换前的旧地址都会保留，删除不用的旧地址见 [IAM 架构第 5 节](iam-architecture.md#5-first-start--demonstration-data)。
- **控制台登录后回到原来的链接**：没有登录时打开通知里的链接，登录后现在会回到该链接，此前总是回到首页。
- **Helm：补齐 3 条智能体告警**：`PrometheusRule` 此前缺少 `OntologyAgentOnlineEvalScoreDegraded`、`OntologyAgentPromptInjectionSpike` 与 `OntologyAgentTemporalWorkflowFailureRate`，现在与 `deploy/observability/alerts.yaml` 一致，连同迁移 `000071` 新增的 2 条租户告警共 42 条。开启了 `metrics.prometheusRule.enabled` 的环境升级后可能收到这些新告警。
- **Helm：`components.automate` 仍默认关闭**：自动化规则、回写投递、定时管道与物化、对象到期归档、邮件/飞书/钉钉通知和审计冷归档都由它执行，用到任何一项就要设置 `components.automate.enabled=true`。安装或升级后的提示会说明它是否关闭。
- **五语言 OSDK 升级与控制台三协议交互游乐场**：TypeScript / React / Python / Java / Go 五语言 OSDK 新增 `GeoShape` 与 `withinPolygon`/`intersects`/`geoContains` 空间查询构建器、`X-Onto-Branch` / `X-Onto-Scenario` 上下文透传以及 `DEPRECATED` 语义生命周期注释；`graphql-gateway` 与 `mcp-server` 转发请求头同步补齐 `X-Onto-Branch`；控制台 Nginx 代理（本地 Compose 与 Helm `frontends.yaml`）新增 `/graphql/` 与 `/mcp/` 反向代理以支持开发者中心实时 JWT 三协议调试游乐场（使用浏览器调试 MCP 时，请在 `mcp-server` 配置 `ONTO_MCP_ALLOWED_ORIGINS` 包含控制台访问源站）。
- **迁移 `000069`（持久化 Vertex 图谱视图、本体活文档简报与纯 Go 水印 PDF 导出）**：新增 4 张启用 PostgreSQL 19 严格行级安全（`ENABLE`/`FORCE ROW LEVEL SECURITY`）并授予 `onto_tenant_rls` 的表：`query.vertex_graph_view`、`query.vertex_graph_view_share`、`query.live_report` 与 `query.live_report_share`；`query-service` 新增受控 BFS 最短路径（`/graph/shortestPath`，硬上限 `maxHops<=5` / `maxVisited<=2000`）、多节点历史时间轴（`/graph/timeline`）、图谱视图与活文档简报 CRUD/共享 ACL 及内置 SIL OFL 中文字体的纯 Go 水印 PDF 导出（`/reports/{id}/export-pdf`，高敏命中强制 HTTP 428 事由确认，发流前严格写入 `audit.read_log(channel='report_pdf')`）；元模型新增本体级 `renderHints` / 条件格式（规则 `OT037`）及 Workshop 实时 SSE 订阅/多选批量动作/受控行内直改（规则 `VW011`）。
- **迁移 `000070`（事件驱动数据集级联编排、可控拓扑回填、AIP 企业深度治理与双向连接器扩展）**：为 `pipeline.definition` 与 `oms.materialization_job` 增加 `depends_on_datasets`、`cascade_enabled`、`cooldown_seconds` 列，并新增 2 张启用 PostgreSQL 19 严格行级安全并授予 `onto_tenant_rls` 的表：`pipeline.orchestration_event`（唯一幂等键 `(org_id, upstream_dataset, upstream_snapshot_id, target_kind, target_id)`）与 `pipeline.backfill_job`；保存存在跨资产环路的管道或物化作业将严格返回 `409 ORCHESTRATION_CYCLE_DETECTED`，`automate-service` 新增事件驱动级联工作器（默认最大深度 `8`、支持冷却防抖与可控拓扑回填规划/执行/取消/续跑）；`AgentType` 新增 `capabilities.knowledgeSources[]`（Media Set PDF `bbox` 溯源）、`capabilities.subAgents[]`（编译期 DAG 无环校验 `AG005` + 运行期父子严格能力交集）、外网 LLM 内存可逆 PII 令牌化网关（`ONTO_LLM_PII_REDACTION`，记入 `agent.security_event` `PII_REDACTED` 零明文）与多供应商有序主备熔断容灾（`model.fallbacks[]` / `ONTO_LLM_FALLBACK_CHAIN` / `onto_agent_model_failovers_total`）；写回目标补齐 `mssql`（纯 Go `MERGE`/`DELETE`）、`s3_parquet` 与 `rest`（OAuth2 Client Credentials），读入连接器新增纯 Go `clickhouse`（`clickhouse-go/v2`）与 `rest` OAuth2 四模式分页（`cursor`/`page`/`offset`/`linkHeader`）。
- **迁移 `000071`（标准 SAML 2.0 SP、对象密级自动继承/行级写策略、403 自助 JIT 提权与多租户生产级转正）**：扩展 `iam.organization` 状态约束支持 `SUSPENDED`/`OFFBOARDED` 并新增生命周期字段；扩展 `iam.identity_provider` 支持 `SAML` 与 `allowed_email_domains`（GIN 索引）实现组织专属域名自动发现；新增 3 张启用 PostgreSQL 19 严格行级安全并授予 `onto_tenant_rls` 的表：`iam.saml_consumed_assertion`（SAML `AssertionID` 防重放表）、`iam.organization_quota`（按组织配置对象数/存储字节/API QPS/活跃用户/每日 LLM 费用上限与告警阈值）与不可变只增账本 `iam.organization_lifecycle_receipt`（含 `BEFORE UPDATE OR DELETE` 防篡改触发器）；`iam-service` 暴露标准 SAML 2.0 SP 端点（`/iam/saml/{providerId}/{metadata,login,acs,slo}` 与 Metadata XML 一键导入）、租户生命周期接口（`/organizations/onboard`、`/suspend`、`/resume`、HTTP 428 `/offboard`）与 `role-org-admin` 组织管理员角色；全栈微服务经由 `RuntimePolicy`（`LISTEN iam_events`）在 1 秒内同步冻结态（`403 ORGANIZATION_SUSPENDED`）与每租户 QPS/配额守门（`429 TENANT_RATE_LIMITED` / `402 TENANT_QUOTA_EXCEEDED`），并新增 2 条 Prometheus 告警（`OntologyTenantRateLimitedBurst`、`OntologyTenantQuotaExceeded`）；元模型新增规则 `OT038`（`ObjectType.markingInheritance` 与 `ObjectType.writePolicy`），在 `action-service` 与 `pipeline` 全写路径强制执行（`403 MARKING_INHERITANCE_FORBIDDEN` / `403 WRITE_POLICY_DENIED`），并在控制台 `403` 缺失安全标签提示中接入一键「申请临时访问权限」自助 JIT 审批流。
- **迁移 `000072`（双模国密 SM2/SM3/SM4、离线合规包验签、TLCP 网关模板与 `loong64` 信创多架构交付）**：为 4 张不可篡改审计账本（`iam.audit_log`、`oms.secret_audit`、`iam.checkpoint_event`、`audit.read_log`）与 3 张合规回执表（`iam.audit_archive_receipt`、`iam.erasure_receipt`、`iam.organization_lifecycle_receipt`）新增元数据只增列 `hash_alg TEXT NOT NULL DEFAULT 'SHA256' CHECK (hash_alg IN ('SHA256', 'SM3'))`；引入纯 Go 零 CGO 国密库 `github.com/emmansun/gmsm` 与部署级开关 `ONTO_CRYPTO_PROFILE=standard|gm`（默认 `standard` 零破坏兼容，非法值启动即 fail-closed 退出；`gm` 模式启用 GM/T 0028 上电自检、`SM4-GCM` `gm1:` 静态加密、`SM3` 审计链混合连续验签与 `SM2` JWT/JWKS 跨服务互通）；`recovery rotate-keys` 支持 `v1:`（`AES-256-GCM`）↔ `gm1:`（`SM4-GCM`）零停机双向迁移；合规审计包导出附带 `signature.sm2` / `signature.sig` 分离签名并新增离线独立验签命令 `ontoctl compliance verify-bundle <bundle.zip> [--jwks ...]`；提供 Tongsuo / BabaSSL Nginx 自适应 TLS 1.3 + TLCP（GM/T 0024）双证书模板（`deploy/xinchuang/tlcp-nginx.conf.tmpl` 与 Helm `tlcp.enabled=true`）、CI `GOOS=linux GOARCH=loong64 CGO_ENABLED=0` 龙芯编译守门与完整信创/密评手册 [docs/xinchuang.md](xinchuang.md)。
- **迁移 `000073`（一线运营门户与 Workshop 新控件）**：新增启用 PostgreSQL 19 严格行级安全并授予 `onto_tenant_rls` 的表 `oms.portal_workspace`，保存按用户组和角色分发的门户工作空间，不需要迁移数据。**升级后，非管理员登录控制台时默认进入运营门户**；管理员指 `security.ontologyOwnerGroups`（`ONTO_OMS_OWNER_GROUPS`）里的用户组，默认是 `sys_admin` 和 `platform_admin`，他们仍默认进入治理控制台。
  - 组织里还没有工作空间时，所有人都可以随时切换到治理控制台，带 `?page=` 或 `?app=` 的链接也照常打开它。
  - 建了第一个工作空间后，非管理员只有匹配到开启「允许切换回治理控制台」的工作空间才能切换，这个选项默认关闭。审批人不需要它：在门户侧栏的「审批」、站内通知和通知链接里，都能打开并处理动作、沙箱提交、智能体和工作流审批。已批准、但要等发起人重新登录才能执行的智能体请求和工作流，发起人也在「审批」里继续执行。`?app=` 链接会在门户里直接打开对应的应用。本体变更提案、文档抽取复核、对象评论和动作运行详情仍只能在控制台打开，门户会提示联系平台管理员。所以建工作空间时，请同时给提案评审人、审计员等要用控制台的用户组建一个开启该选项的工作空间。
  - 这只决定界面入口，接口权限不变。
  - `WorkshopApp` 新增控件 `markdown_card`（插值文本，不执行脚本）与 `object_diff`（对比两个对象，或对比生产数据与场景），由规则 `VW012` 校验；没有权限的字段在对比中仍显示为脱敏。
- **高阶分析与 CoW 沙箱图谱级联推演（无需迁移）**：
  - `query-service` 在对象/对象集 `Search.orderBy` 与 `Aggregate.groupBy` 中支持 1 跳单值外键关联路径 `<linkNav>.<scalarProp>`（拒绝多值关系或超过 1 跳路径，返回 `400 INVALID_LINKED_FIELD`；目标属性强制走 `Clearance`/`Markings` 校验并在 `LEFT JOIN ON` 中织入目标对象类型可见性谓词，并同步兼容 CoW Scenario 内存叠加层）；
  - 新增 `POST /api/v1/ontologies/{ont}/timeseries/formula` 纯 Go 无状态时序公式引擎（复用 `GetTimeSeriesPoints` 鉴权与读审计，支持 `rollingMean`/`rollingStd`/`rollingMin`/`rollingMax`/`derivative`/`cumsum`/`shift`/`binaryOp`/`zscoreAnomaly`）及 Quiver 对象集 DAG 上游卡片联动；
  - 新增 `POST /api/v1/ontologies/{ont}/graph/propagate` 图谱 What-If 级联推演接口（强制显式 `scenarioId`，未提供返回 `400 SCENARIO_REQUIRED`，硬上限 `maxHops <= 4`、`maxNodes <= 200`，绝不修改生产主干，支持预演 Delta 汇总与 `applyToScenario: true` 写入沙箱覆盖层）。
- **多模态 Media Sets 扩展（纯 Go OOXML `.docx`/`.pptx` + 可选 HTTP ASR，无需迁移）**：
  - `internal/media` 基于 Go 标准库 `archive/zip` + `encoding/xml`（零 CGO）原生解析 Word（`.docx` 标题/段落/Markdown 表格）与 PowerPoint（`.pptx` 逐页标题/正文/表格/演讲者备注，准确标记 `page = N`），自动接入上传、混合 RAG 检索与版本 Diff；
  - 新增可选 OpenAI 兼容 HTTP 音频转写适配器（`ONTO_ASR_URL`、`ONTO_ASR_API_KEY`、`ONTO_ASR_MODEL`，Helm `components.query.secretKeys` 已加入 `ONTO_ASR_API_KEY`），支持 `.mp3`/`.wav`/`.m4a`/`.ogg` 经租户出站白名单转写为带 `[MM:SS - MM:SS]` 时间戳分块；未配置 `ONTO_ASR_URL` 时上传音频严格 fail-closed 返回 `503 ASR_NOT_CONFIGURED`。
- **外置信封加密 KMS / 硬件密码机网关（`ONTO_KMS_PROVIDER`，无需迁移）**：
  - 支持 `ONTO_KMS_PROVIDER=local|vault_transit|http_kms`（默认 `local` 零破坏兼容，非法值启动即 fail-closed 退出），配合 `ONTO_KMS_ENDPOINT`、`ONTO_KMS_KEY_ID`、`ONTO_KMS_TOKEN`、`ONTO_KMS_MOUNT`、`ONTO_KMS_CA_CERT` 及可选回切变量 `ONTO_KMS_FALLBACK_PROVIDER`；Helm 各相关组件 `secretKeys` 已同步加入 `ONTO_KMS_TOKEN`（`iam` 组件同时同步租户密钥库凭据键以支持 SIEM 连通测试解析 `secretRef`）；
  - 每条密文生成独立随机 32 字节 DEK 并按 `ONTO_CRYPTO_PROFILE`（`AES-256-GCM` 或 `SM4-GCM`）本地加密，密文头格式 `kms1:<b64url(wrappedDEK)>:<v1|gm1>:<nonce+ct>`；`recovery rotate-keys` 完整支持 `v1:`/`gm1:` ↔ `kms1:` 双向零停机迁移，详见 [docs/xinchuang.md](xinchuang.md)。
- **迁移 `000074`（实时审计 SIEM 流式外推）与第 43 条告警**：
  - 新增启用 PostgreSQL 19 严格行级安全（`ENABLE`/`FORCE ROW LEVEL SECURITY`）并授予 `onto_tenant_rls` 的两张表：`iam.audit_siem_sink` 与 `iam.audit_siem_cursor`；
  - `automate-service` 自动启动多副本安全后台工作器（每 `ONTO_SIEM_POLL_INTERVAL` 默认 `5s` 轮询，按组织持有 `pg_try_advisory_lock` 互斥），持续读取 4 张不可篡改审计账本并经组织出站白名单推送至 **RFC 5424 Syslog over TLS 1.2+/1.3** 或 **HMAC-SHA256 / 国密 SM3 加签 JSON Webhook**；`iam-service` 提供 `/api/v1/iam/compliance/siem-sinks` CRUD 与 `/test` 连通探测接口；
  - 新增 Prometheus 指标 `onto_audit_siem_deliveries_total`、`onto_audit_siem_lag_seconds` 与第 43 条告警 `OntologyAuditSiemDeliveryFailed`（`deploy/observability/alerts.yaml` 与 Helm `PrometheusRule` 同步更新）。
- **完整 `api/openapi/iam.yaml` 契约守门**：新增覆盖 `iam-service` 全部 181 条路由的 OpenAPI 3.1.0 文档 `api/openapi/iam.yaml`，并纳入 `internal/apidocs` 路由一致性单测与 CI Redocly 校验。

---

## 升级到 0.4.0（从 0.3.0 升级）

**0.4.0** 完整交付了门槛三与门槛四全部企业级能力（DuckDB/Iceberg 独立管道引擎、变更提案与全局分支、轻量无 K8s 函数托管与灰度回滚、语义与动作内核、版本化 AgentType + Temporal 工作流与提示词注入防护、多页面 Workshop 与持久化共享 Quiver、全渠道通知中心、按应用裁剪 SDK + React Hooks + SemVer 资产包仓库、高阶分析聚合与检索引擎增强、分批可续传同步与 PG 逻辑复制 CDC、文档抽取流水线与批量导入/对象评论/7 层血缘、S3 Parquet 审计自动冷归档、标准 SCIM 2.0 目录同步及全栈 `linux/amd64` + `linux/arm64` 双架构镜像）。

### 0.4.0 升级步骤

1. [备份](backup-and-restore.md)，并核对下方配置项（特别是新增的 `ONTO_PIPELINE_RUNNER_TOKEN` 与 S3 凭据分配）。
2. 执行数据库迁移 `000052`–`000063`（Helm 在 `helm upgrade` 时由迁移 Hook 自动执行）。所有新表均默认启用 PostgreSQL 19 严格行级隔离（`ENABLE`/`FORCE ROW LEVEL SECURITY`）并授予 `onto_tenant_rls` 角色。
3. 滚动更新服务并部署新增的 `ontology-pipeline-runner`（Helm 默认开启 `pipelineRunner.enabled=true`）。
4. 用 `recovery check` 核对密钥、附件与权限，再重新发布最新本体以激活新模型特性。

### 0.4.0 数据库迁移（`000052`–`000063`）

| 迁移 | 内容 | 注意 |
| :--- | :--- | :--- |
| `000052` | DuckDB + Apache Iceberg v2 数据集、分支与异步运行任务表（`pipeline.*`、`iceberg_catalog.*`） | 需先完成迁移再启用 `pipeline-runner`；纯新增表，无锁表风险 |
| `000053` | 变更提案、评审、评论、主干保护与全局 CoW 分支叠加层（`oms.change_proposal` 等） | 默认主干保护模式为 `OPTIONAL`，不改变现有直发工作流 |
| `000054` | 轻量容器函数托管包、不可变版本与灰度分流规则表（`oms.function_package` 等） | 彻底移除进程内 `runtime: go` 执行，改由统一 HTTP 容器运行时提供 |
| `000055` | 动作撤销状态列、可保存与共享永久对象集（`query.saved_object_set` / `share`）及多源对象状态 | 纯增列与新表，兼容存量动作历史与对象数据 |
| `000056`–`000057` | 可版本化 `AgentType`、Temporal 工作流运行状态、LLM-as-a-Judge 评测、在线抽样评测与四层注入防护审计表（`agent.security_event` 等） | 需配置 `ONTO_TEMPORAL_HOSTPORT` 才能运行持久化智能体工作流，未配置时严格返回 `503` |
| `000058` | 服务端持久化与共享 Quiver 分析看板表（`query.quiver_board` / `share`） | 控制台彻底移除 `localStorage` 存储；旧浏览器本地草稿不会自动迁移 |
| `000059` | 全渠道通知中心（`notify.channel`、`inbox_item`、`user_preference`、`delivery`） | `automate-service` 自动启动多副本安全通知投递工作器；Nginx/Ingress 需对 `/oms/` 关闭响应缓冲以支持 SSE |
| `000060` | 开发者应用与 SDK 版本（`oms.sdk_application*`）及租户资产包仓库（`oms.package_release` / `package_install` 扩展） | 向后兼容 v1 `.ontopkg.tar.gz` 资产包 |
| `000061` | 分批可续传全量同步状态与对账表（`indexer.sync_epoch_pk`）、Automate 指数退避重试列 | 首次大表全量同步将按每批 5,000 行短事务提交；开启 `syncMode: logical_replication` 需 PostgreSQL `wal_level=logical` |
| `000062` | 文档到对象自动抽取流水线（`media.extraction_pipeline`）与对象级协作评论（`oms.object_comment`） | 通知中心新增 `COMMENT_MENTION` 与 `EXTRACTION_REVIEW` 两类订阅偏好 |
| `000063` | 审计自动冷归档调度字段、不可变回执账本（`iam.audit_archive_receipt`）、`iam.user.external_id` 与 SCIM 2.0 令牌表（`iam.scim_token`） | `iam.audit_retention_policy` 仍硬性保持 `retention_days >= 180`；未开启 `auto_archive_enabled` 时不自动执行归档 |

### 0.4.0 新增配置与运维注意事项

- **独立管道引擎（`ontology-pipeline-runner`）**：新增唯一允许使用 CGO 的独立容器镜像（内嵌 DuckDB v2.0.1 离线扩展）。Secret 中需提供 `ONTO_PIPELINE_RUNNER_TOKEN`（Helm 已纳入 `oms`、`automate` 与 `pipelineRunner` 的 `secretKeys`）。
- **审计冷归档与 S3 凭据**：`iam-service` 与 `automate-service` 现已接入 `ONTO_S3_*`（及可选独立归档桶 `ONTO_AUDIT_ARCHIVE_S3_BUCKET` 与调度间隔 `ONTO_AUDIT_ARCHIVE_INTERVAL`，默认 `1h`），Helm `iam` / `automate` 组件已同步列出 `ONTO_S3_ACCESS_KEY`、`ONTO_S3_SECRET_KEY`、`ONTO_S3_SESSION_TOKEN`。未配置 S3 或租户 `archiveS3Prefix` 时严格报错且绝不删除热库。
- **语义重排（可选）**：`query-service` 支持通过 `ONTO_RERANK_URL`、`ONTO_RERANK_API_KEY`、`ONTO_RERANK_MODEL` 接入外部 HTTP 重排服务（Helm `query` 已加入 `ONTO_RERANK_API_KEY`）；未配置但请求显式传 `rerank: true` 时返回 `503 RERANK_NOT_CONFIGURED`。
- **IAM SCIM 2.0 目录同步**：暴露标准 `/scim/v2`（`ServiceProviderConfig`、`Schemas`、`ResourceTypes`、`Users`、`Groups`），需在控制台「统一身份与权限 → SCIM 2.0 目录同步」签发租户专属 Bearer 令牌。停用或删除用户将即时吊销该用户的全部活跃 Session、Refresh Token 与 PAT。
- **Prometheus 告警规则升级至 40 条**：`deploy/observability/alerts.yaml` 与 Helm `PrometheusRule` 新增函数灰度自动回滚、智能体注入/在线评测、通知死信/投递失败率及审计冷归档失败（`OntologyAuditColdArchiveFailed`）等规则，升级时请一并同步告警配置。
- **全栈双架构与数据库基础镜像变更**：全量 10 个发布镜像均支持 `linux/amd64` 与 `linux/arm64`。`ontology-postgres` 底层镜像改为官方双架构 `postgres:19` + PGDG 原生 `postgresql-19-postgis-3`、`postgresql-19-pgvector` 与 `pgbackrest`；既有 `amd64` 数据卷可直接升级，跨架构迁移请使用 `pg_dump`/逻辑备份或 `pgBackRest` 恢复。离线安装包命名升级为 `ontology-offline-<版本>-<arch>.tar`。

---

## 历史版本：升级到 0.3.0

本节说明如何从早期提交升级到 **0.3.0**（第一个带版本号的版本）。起点可以是 `a154a31`（2026-12-18 合并）或之后的任何提交；已经在 `732adb1` 上的部署只需处理迁移 `000039` 及以后的内容和标有“（新）”的条目。

1. [备份](backup-and-restore.md)，并通读本页，处理第 2、3 节。
2. 执行数据库迁移。Helm 在 `helm upgrade` 时自动先做这一步。迁移后、更新前，旧版服务可以继续工作，除非第 1 节另有说明。
3. 更新服务。先停下所有旧版索引器和 fga-sync，见第 4 节“索引与检索”。
4. 用 `recovery check` 核对密钥、附件和权限，再发布新版本的本体。

CI 用 `a154a31` 的程序和数据按这个顺序升级，并核对对象、权限、登录、审批与场景，见[发布](releasing.md#升级测试)。

## 1. 数据库迁移

| 迁移 | 内容 | 注意 |
| :--- | :--- | :--- |
| `000011`（新） | 把“哪些属性被人工改过”的列表转换为带时间的记录 | 只影响 2026-12-16 之前建的库：旧写法在有对象表时必然失败，库停在版本 11 并标为 dirty。已修正；停在这里的库先执行 `UPDATE schema_migrations SET version = 10, dirty = false`，再重新迁移。这类库的对象表还是不带本体前缀的旧表名（`obj.aircraft`），发布当前版本的本体会被 PUB003 拒绝；演示库请重建 |
| `000034` | 外部登录状态入库 | 正在进行的外部登录需要重新开始 |
| `000035` | 管道历史来源、隔离行索引 | 会全表检查 `obj_history.object_snapshot` |
| `000036` | 触发器状态、边属性编辑标记 | 动作改过的链接，其现有边属性值记为“已编辑”，不会被数据源覆盖 |
| `000037` | 场景对象的密级标记 | 无 |
| `000038` | 内置检索索引的向量方式 | 修改主键；旧版 query-service 的内置检索在更新前会失败 |
| `000039` | 管道在水位值上已处理的行 | 升级后的第一次运行会重读一次水位值等于已保存值的行，`UPSERT` 管道结果不变，`APPEND_ONLY` 管道跳过已有主键 |
| `000040` | 长事务的变更事件暂存表 | 无 |
| `000041` | 自动化的审批申请 | 无 |
| `000042` | 每个组织各自的权限同步游标 | 修改主键；旧版 fga-sync 在更新前会失败 |
| `000043` | 工作流由哪个智能体发起 | 无 |
| `000044` | 提示词版本的温度可以为空 | 清除控制台以前自动写入的 0.1；它从未传给模型 |
| `000045` | 管道的回看窗口 | 无；默认不回看 |
| `000046` | 对象由哪些来源提供 | 给每张 `obj.*` 表加三列。升级前由管道写入的对象没有记录来源，管道再次写到它们时补上 |
| `000047` | 工作流等待发起人的状态 | 无 |
| `000048` | 翻页令牌的加密密钥 | 先执行迁移再更新 query-service，否则它启动失败 |
| `000049` | 声明的索引及其创建状态 | 先执行迁移再更新 oms，否则索引接口报错、索引不会创建 |
| `000050` | 索引器与 fga-sync 的副本租约、未确认的权限元组 | 先执行迁移再更新这两个服务，否则它们不工作。会扫描一次 `authz.derived_tuple`，期间 fga-sync 的写入要等待 |

## 2. 必须修改的配置

- **Helm 密钥**：每个组件只得到它需要的键。下列键要加到 `components.<组件>.extraSecretKeys`：
  - `ONTO_SOURCE_<连接器>_DSN`：indexer、query、automate、oms；
  - webhook 用 `env://` 引用的变量：action-api、action-worker、automate、oms。
- **反向代理**：在 `ONTO_IAM_TRUSTED_PROXIES`（Helm 为 `security.trustedProxies`）填写代理网段，否则审计日志记录的是代理地址。
- **虚拟表与时序**：query-service 需要 `ONTO_SOURCE_<连接器>_DSN`；使用 `dsnRef` 时，主机要在出站白名单里。否则返回 503 `VIRTUAL_CONNECTOR_UNAVAILABLE`。PostgreSQL 时序源需要 14 以上版本。
- **时序触发器**：数据源主机要在 automate-service 的 `ONTO_WEBHOOK_ALLOWED_HOSTS` 或出站白名单里。
- （新）**自动化试运行**：默认组织试运行时序自动化时，也带连接器凭据并受出站白名单限制。OMS 要配置与 automate-service 相同的 `ONTO_SOURCE_<连接器>_URL`、`ONTO_WEBHOOK_ALLOWED_HOSTS` 和 `authSecretRef` 引用的变量，否则试运行会提示主机不在白名单。
- **向量服务**：query-service 和 agent-service 都要配置 `ONTO_EMBEDDING_URL`。
- **多组织**：automate-service 和（新）indexer 的 `ONTO_OMS_TOKEN` 需要平台管理员身份，才能处理非默认组织。
- （新）**非默认组织的外部系统地址**：虚拟表、时序（含时序触发器）与回写不再使用 `ONTO_SOURCE_<连接器>_DSN`、`ONTO_SOURCE_<连接器>_URL`、`env://` 和外部 Vault。升级前，每个用到它们的非默认组织要：
  1. 把地址存进自己的密钥，连接器的 `dsnRef` 写成 `vault://<名称>`；REST 和 HTTP 时序连接器也可以不写 `dsnRef`，继续用本体里的 `baseUrl`；
  2. 把 `authSecretRef` 改成 `vault://<名称>`，凭据存进自己的密钥；
  3. 把这些主机加进自己的出站白名单。

  query-service、automate-service 和 oms 都需要 `ONTO_SECRETS_MASTER_KEY`（Helm 已配置）。默认组织不受影响。
- （新）**非默认组织的 webhook 凭据**：`secretRef` 不再使用 `env://` 和外部 Vault。升级前，把这些组织用到的 webhook 改成 `vault://<名称>` 并重新发布本体，每个组织把凭据存进自己的密钥。共享本体改成 `vault://` 后，默认组织也要存一份，或在外部 Vault 里提供同名密钥。action-service、query-service、automate-service 和 oms 都需要 `ONTO_SECRETS_MASTER_KEY`（Helm 已配置）。`ONTO_NOTIFY_SECRET` 属于部署配置，不受影响。
- （新）**Helm 首次可以直接安装**：以前各服务拒绝 chart 配置的集群内公钥地址（`http://…-iam:8087`），必须另外设置 `ONTO_OIDC_ALLOW_HTTP=true`。现在不需要，请从 `extraEnv` 中删掉它。设置了 `ONTO_OIDC_JWKS_URL` 时，issuer 也必须是 https，以前不检查。
- （新）**Helm 的 `security.allowAnyOntology` 开始生效**：默认开启，查询、动作、GraphQL、MCP 和智能体服务提供所有已发布的本体；以前这个设置没有作用，只提供 `config.ontology`。要维持原状就设为 `false`。索引器、权限同步和自动化处理哪些本体由 `config.ontologies` 决定。
- （新）**镜像名**：镜像现在发布在 `ghcr.io/z-fenix/`，chart 默认使用与自己版本相同的镜像，以前是占位名 `ghcr.io/acme/`。自己构建镜像并改过 `image.repository` 的，删掉这些设置即可用官方镜像。
- （新）**前端地址**：4 套前端不再在构建时写入地址（`VITE_*` 只用于本地开发），改为读取 `/config.js`。Helm 根据 `security.iamPublicUrl` 和 `ingress.hosts` 生成它；用其他方式部署的，自己提供这个文件，字段见 `web/console/src/deployment.ts`。
- （新）**备份**：平台现在提供备份与恢复的工具，升级不会自动开启，按[备份与恢复](backup-and-restore.md)设置。主密钥不在备份里，请现在就另外保管一份。
- （新）**索引器**：要为非默认组织同步，需配置 `ONTO_SECRETS_MASTER_KEY`（Helm 已加入 indexer 的 `secretKeys`），并用 `ONTO_ONTOLOGIES` 列出本体；不设时只处理 `ONTO_ONTOLOGY`。如果已经为所有服务统一设置了 `ONTO_ONTOLOGIES`，索引器会开始同步其中的其他本体。

## 3. 升级后会开始执行的内容

升级前先检查下列定义，不需要的先停用：

- 状态为 `ACTIVE` 且填写了 `scheduleCron` 的管道，按 UTC 时间开始运行。`writeMode` 或 cron 无效的管道会报错，`@every` 这类写法也不支持。
- 已启用的阈值与时序自动化开始触发。首次评估只记录现状，不触发。
- 非默认组织的自动化、管道定时和回写开始运行。
- 已“激活”的提示词版本对真实模型调用生效。
- （新）调用需要审批的动作的自动化开始提交审批申请，以前记为 `FAILED`。
- （新）提示词版本与函数定义里的温度传给支持它的模型。Claude 4.7 及以后的模型不支持，运行结果和控制台会注明未使用。
- （新）`fga-sync` 为所有启用的组织生成元组，以前只处理默认组织。
- （新）索引器为所有启用的组织同步。非默认组织只读自己密钥里的地址（连接器 `dsnRef` 指向的 `vault://` 密钥），没有配置的类型跳过，原因显示在运行状态里。
- 没有 OpenSearch 时，某个类型第一次语义或混合检索会为它的全部对象调用向量服务，产生费用。

## 4. 行为变化

**登录与令牌**

- 客户端只能使用登记过的授权方式，否则返回 400 `unauthorized_client`，刷新令牌时也检查。`onto-agent auth login --username` 不再适用于生产环境的 `ontology-cli` 客户端，请改用设备登录。
- 令牌内省和吊销需要客户端认证；`/oauth/revoke` 不再接受个人访问令牌。
- 实时订阅在令牌过期时以 `closed` 事件结束。自行开发的客户端要换新令牌，并带 `Last-Event-ID` 重连。

**权限**

- OMS 的项目写入、健康告警处理、漂移检查、密钥列表（含 `ontoctl secret list`）、隔离行与死信只对本体管理员开放，其他人得到 403。
- 动作获批后以申请人的身份和当前权限执行。使用外部身份提供方时，需要申请人回来点“执行”。
- 非默认组织在 OpenFGA 中的对象名改为 `类型:org~<组织>~<主键>`。手写的元组要重新创建；这些组织里依赖审批人关系、尚未处理的场景审批要重新提交。默认组织不变。

- （新）健康报告里的示例主键，以及管道、索引、自动化和回写的错误文本，只返回给本体管理员。其他人仍能看到状态；`/ops/status` 增加 `failed`，`/writeback/status` 增加 `failing`。
- （新）工作流获批后以发起人当前的权限继续执行。使用外部身份提供方时，运行停在 `WAITING_FOR_REQUESTER`，发起人打开控制台的工作流页面时自动继续；由智能体代为发起的运行要点“以我的身份继续”。期间工作流定义有改动的，运行以失败结束。

**AI**

- （新）提示词版本的 `temperature` 可以不填，取值 0 到 2，超出范围返回 400。
- 默认使用真实模型，没有配置密钥时返回 503。默认 Claude 模型改为 `claude-sonnet-5-5`，原默认模型已退役。
- 提示词标签 `declared` 为保留字，表示本体 YAML 中的提示词。
- 用另一种向量方式生成的文档与记忆只能按关键词搜到，需要时重新上传或重新保存。
- 没有保存原件的扫描件不能再做视觉抽取或导出问卷，需要重新上传。

**管道**

- （新）数据源和管道可以共同提供一个对象：任一来源还提供，对象就保留；数据源映射的属性归数据源，其余归管道。升级前写进“配有数据源的对象类型”的对象没有来源记录，仍可能被数据源删除；清空管道的水位重跑一次即可补上。
- （新）删除管道定义不删除对象；其中数据源也提供的，从此只跟随数据源。

**查询**

- （新）升级前签发的 `pageToken` 返回 409 `PAGE_TOKEN_EXPIRED`，客户端要从第一页重新查询。滚动更新期间，新旧副本互不接受对方的令牌。
- （新）翻页途中有对象增删时，不再重复或漏掉其他对象。翻页途中权限过滤方式改变，也不再返回 `PAGE_TOKEN_EXPIRED`。
- （新）虚拟表按主键补齐排序，排序值相同的行翻页时不再重复或漏掉。PostgreSQL 虚拟表的 `decimal` 属性改为按数值排序，以前按文本排序。
- （新）虚拟表里超过 2^53 的整数主键和 `integer`、`long` 属性不再丢失精度，以前会变成相近的另一个数。REST 虚拟表的主键声明为 `string` 而接口返回数字时，主键按原数字写，例如 `1234567`，以前是 `1.234567e+06`。引用过旧主键的链接需要更新。
- （新）按父对象授权时，只认本组织的父对象。以前数据库用超级用户登录且没有开启严格行级隔离时，其他组织的同主键父对象也会让工单等子对象可见。
- （新）**安全修复**：虚拟表查询和聚合的过滤条件最外层是 `or` 时，以前会绕过对象权限，返回调用者无权看到的行。有设置了 `authz` 的虚拟表时请尽快升级。

**索引与检索**

- （新）非默认组织有自己的 OpenSearch 索引 `onto-<组织>.<本体>-<类型>`，由索引器建立。索引器第一次同步前，这些组织的检索返回 502。默认组织的索引名不变。
- （新）索引器指标增加 `org` 和 `ontology` 标签。按 `source` 聚合的查询仍可用，多组织时请改为按三者聚合。
- （新）**索引器和 fga-sync 可以运行多个副本**，Helm 默认各 2 个。更新时，所有旧版本的进程必须先停下：它们不认识租约，会与新版本同时写入。Helm 的默认策略（`Recreate`）会这样做；用其他方式部署，或改过 `strategy` 的，请先把旧版本缩到 0。
- （新）`indexer --once` 和 `fga-sync --once` 会等正在工作的副本做完当前一轮再执行，以前是同时执行。
- （新）管道等长事务写入的对象不再漏出 OpenSearch。以前漏掉的不会自动补上；用管道写入可检索的类型时，升级后执行一次 `UPDATE indexer.search_state SET cursor_ts = NULL, cursor_pk = NULL;` 重建，会为全部对象重新调用向量服务。
- （新）fga-sync 写权限途中崩溃，不再留下多余的权限。以前留下的没有记录，升级不会清理。
- （新）索引器启动时遇到无效的数据源地址不再退出，而是在日志和运行状态里报错，其他数据源照常同步。`--force` 只对默认组织或 `--org` 指定的组织生效。

**外部系统（多组织）**

- （新）非默认组织没有配置自己的地址时，虚拟表和时序查询返回 503（`VIRTUAL_CONNECTOR_UNAVAILABLE` 或 `TIMESERIES_SOURCE_UNAVAILABLE`），时序触发器报错，回写目标暂停。变更不会丢，配置后从原位置继续投递。
- （新）`ONTO_SOURCE_<连接器>_URL` 的主机不再对非默认组织自动放行，这些组织的 webhook 如果用到，也要把主机加进自己的白名单。
- （新）非默认组织的 webhook 引用 `env://`、外部 Vault 或自己没有的密钥时，不发请求：动作写回返回 424 `WRITEBACK_FAILED`，本体不变；副作用记为失败；webhook 类回写目标暂停，配置后继续。升级前这些请求会带上部署方的凭据，如果目标主机不归部署方管理，请更换这些凭据。
- 升级前，非默认组织的回写会写进 `ONTO_SOURCE_<连接器>_DSN` 指向的外部库。这些数据不会自动清理，请自行核对。

**本体**

- `runtime: go` 的函数在发布时被拒绝。此前它能发布，但执行时总是返回 501。

- （新）对象类型可以用 `indexes` 声明过滤和排序的索引，激活后在后台创建，不阻塞读写。升级本身不会增加索引；示例本体的 `WorkOrder` 声明了两个，重新发布后生效。数据库要留出放索引的空间：1000 万行的表上，这两个索引各用约 22 秒，共占 1.4 GB；创建期间动作变慢但不阻塞（p95 从 12 毫秒升到 26 毫秒）。
- （新）重复发布不再因为检查已有索引而等待正在运行的写入。

**示例与开发环境**

- （新）PostgreSQL 镜像加入了 pgBackRest，开发环境的镜像名改为 `ontology-postgres:19-3.7-pgvector-pgbackrest`。下次 `make dev-up` 会重新构建镜像并重启数据库，已有数据保留。
- （新）`examples/supply-chain/seed.sql` 和 `examples/enterprise-agent/seed.sql` 改为填充源表，不再直接写对象表。要在 `erp_db`、`workbench_db` 指向的数据库里执行，再运行索引器。
- （新）`make dev-full-up` 的供应链和智能体工作台数据放在单独的数据库 `erp` 与 `workbench`。已有的开发数据卷不会自动重新发布本体，要得到新的视图、写回目标和评测函数，执行 `make dev-reset` 后重新启动；这会清空开发数据。

**等保三级合规与主密钥零停机轮换**

- （新）迁移 `000051` 启用读操作审计账本（`audit.read_log`）、4 张审计账本统一微秒级 SHA-256 哈希链（`iam.audit_log`、`oms.secret_audit`、`iam.checkpoint_event`、`audit.read_log`）、≥180 天留存基线（`iam.audit_retention_policy`）以及 PostgreSQL 行级防篡改触发器（`audit.enforce_audit_immutability()`）。升级后旧的历史审计行保持可读，新写入行均自动挂接哈希链；可通过 `GET /api/v1/iam/compliance/integrity` 校验全部 4 张账本完整性。
- （新）物理数据擦除（对象级 `POST /api/v1/ontologies/{ont}/objects/{type}/{pk}/erase` 与用户级 `POST /api/v1/iam/compliance/erasure/users/{userId}`）强制触发 `DATA_ERASURE` Checkpoint 事由门禁（HTTP 428，至少 12 字），并写入不可变 `iam.erasure_receipt` 回执与防回灌墓碑 `edits.erased_object`。
- （新）**双主密钥（`ONTO_IAM_MASTER_KEY` / `ONTO_SECRETS_MASTER_KEY`）零停机轮换 SOP**：
  1. **生成新 32 字节主密钥**：`openssl rand -hex 32` 分别生成新的 `ONTO_IAM_MASTER_KEY` 或 `ONTO_SECRETS_MASTER_KEY`。
  2. **双密钥滚动发布（零停机窗口）**：在 Kubernetes Secret 或环境变量中将当前旧密钥移入 `ONTO_IAM_MASTER_KEY_PREVIOUS` / `ONTO_SECRETS_MASTER_KEY_PREVIOUS`（支持逗号分隔多把历史密钥），将新密钥写入 `ONTO_IAM_MASTER_KEY` / `ONTO_SECRETS_MASTER_KEY`，并滚动重启相关服务（`iam`、`oms`、`action-api`、`action-worker`、`query`、`agent`、`indexer`、`automate`）。此时所有新写入立即使用新密钥，存量密文自动回退旧密钥解密并累加指标 `onto_crypto_legacy_key_decrypts_total{scope}`。
  3. **在线预检与批量重加密**：
     - 先执行 `recovery rotate-keys --scope all --dry-run` 查看待重加密行数（覆盖 `iam.signing_key`、`iam.user.mfa_secret_enc`、`iam.identity_provider.secret_enc`、`oms.tenant_secret`）；
     - 确认无误后执行 `recovery rotate-keys --scope all` 在事务内完成幂等重加密，并在 `iam.audit_log` / `oms.secret_audit` 自动记录 `crypto.rotate_kek` / `ROTATE_KEK` 哈希链审计。
  4. **清零确认与下线旧密钥**：执行 `recovery check`，确认输出中 `legacyEncrypted.total == 0` 且 Prometheus 中 `rate(onto_crypto_legacy_key_decrypts_total[15m]) == 0` 后，从 Secret 中移除 `*_PREVIOUS` 变量并滚动重启，完成轮换闭环。**本体使用列加密时，不要移除 `ONTO_SECRETS_MASTER_KEY_PREVIOUS`**：以上检查不包括加密属性，见 0.9.0 的“列加密”一条。
