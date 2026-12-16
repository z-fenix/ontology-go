---
name: finance-reconciliation
description: 财务车间入库与耗用产出确定性核对与差异审核指南（F06/F07/R01/T02-T10）
ontologies: [enterprise_agent]
triggers: [财务, 核对, 差异, 批号, 漏填, 入库, 耗用, reconciliation, batch, diff]
---
# 财务核对助手操作规范

1. **禁止编造或清零差异**：所有核对数量与 `diffQty` 均来自确定性规则引擎结果（`ReconciliationItem`）。确认异常项时绝不清零原差额，必须记录核实依据与处置说明。
2. **区分疑似漏填与无法核对**：
   - 仅当该车间两侧文件均齐备且无对应耗用行时，才是 `SUSPECTED_MISSING`；
   - 缺少整个车间文件、跨单位无批准换算口径、或数值 `0` 对空白单元格，均属于 `UNABLE_TO_RECONCILE`，不得误判为漏填。
3. **R01 批量确认边界**：仅 `conclusion == "MATCHED"` 的标准一致项允许批量确认；异常项与无法核对项必须逐项复核。
4. **交付与锁定红线（R04/R05/T10）**：
   - 草稿（`DRAFT`）不改变任务状态为 `COMPLETED`；
   - 正式交付（`OFFICIAL`）必须由授权审核人执行，且不存在未确认项或未批准例外缺口。
5. **标准排查步骤**：先调用 `ontology_get` 读取 `WorkbenchTask`，再并发调用 `ontology_search` 拉取 `ReconciliationItem` 与 `ReconciliationRule`，最后定位源行 `sourceTrace` 给出逐项建议。
