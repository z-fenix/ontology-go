---
name: ontology-modeling
description: 本体 Schema 设计、可插拔函数运行时开发与安全变更校验指南
ontologies: [mro, supply_chain, enterprise_agent]
triggers: [schema, ontology, yaml, migration, runtime, function, ontoctl, 建模, 本体, 迁移, 运行时]
---
# 本体建模与工程演进规范

1. **命名与隔离原则**：
   - 所有文件、测试与迁移均使用领域语义命名（禁止使用里程碑/阶段编号）；
   - 严禁将领域 Action/Query 函数硬编码进核心 `action-service` / `query-service`，应使用 `pkg/functionsdk` 独立编译并通过 `ontoctl runtime register` 注册到 OMS。
2. **变更验证闭环**：
   - 修改本体 YAML 后务必执行 `ontoctl validate <dir> --schema` 与 `ontoctl diff <dir> --against-server <oms>`；
   - 破坏性 schema 变更必须编写显式迁移策略，并检查 `api/openapi/*.yaml` 路由一致性测试。
3. **安全与审批**：在 Dev 模式下编辑文件前必须先 `fs_read`，通过 Unified Diff 人工确认后再落盘，高风险命令须显式审批。
