# Ontology Console (`web/console`)

零代码、100% 元数据驱动的通用 Ontology 运行时工作台。导入并发布任意 YAML 本体后，无需编写一行前端业务代码即可使用。基础模块有四个：

1. **Schema 拓扑图与分支 Diff / 迁移查看器**：从 OMS `GET /api/v1/ontologies/{ont}/compiled` 动态渲染对象类型、多态接口与关系拓扑（模型只能在分支里修改，合并后才生效），查看版本间结构 Diff、`PUB002` 未声明迁移预警、草稿分支对比及已执行迁移流水。
2. **通用 Object 360° 搜索、聚合与多跳图谱浏览器**：动态适配任意属性类型（含枚举、`struct` 点号路径、`geopoint` `withinDistance` 空间过滤、BM25/语义/RRF 混合检索）、实时分组聚合分布、360° 属性脱敏/S3 附件预签名下载、交互式多跳关系图谱、`objects_context` Token 预算子图打包预览以及只读 `FunctionType` 在线运行器。
3. **动态 Action 表单与 Scenario 推演对比 / AI 提案审批台**：根据 `actionTypes` 自动生成表单（含 CEL 前置条件提示与 `objectRef` 实时候选选择器），支持仅校验、在 Copy-on-Write `Scenario` 沙箱中连续试跑（拦截外部写回）、主库与沙箱增量逐字段对比，以及对 AI Agent 提交的 `PENDING_APPROVAL` 多步提案一键批准合并或驳回。
4. **Indexer / FGA / Automate / Temporal 写回健康监控面板**：实时探测各微服务健康度，汇总 `edits.outbox` 水位、多源 Indexer / Kafka CDC / OpenSearch 同步游标、OpenFGA 关系派生延迟、Automate 16 分区租约与防环状态，以及 Temporal 外部写回与逆向补偿关注队列。

另有平台概览、模型设计、管道、软件包、文档集、工作台应用（Workshop）、分析（Quiver）、智能体、合规治理和 IAM 管理。

## 本地启动

```bash
make console-build    # 安装依赖并执行 tsc --noEmit + vite build
make console-test     # 运行组件测试（Vitest + jsdom，不需要启动后端）
npm run test:browser -- <浏览器路径>    # 在 web/console 下运行：用真实浏览器打开打包后的控制台和一份 PDF（CI 用 Chromium 111）
make console-dev      # 启动本地开发服务器 http://localhost:5174（自动代理 /oms :8080、/action :8081、/query :8082、/graphql :8084）
```
