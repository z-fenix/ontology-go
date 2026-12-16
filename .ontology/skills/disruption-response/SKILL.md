---
name: disruption-response
description: 全球供应链中断影响评估、CoW Scenario 推演与备选仓库调拨应急指南
ontologies: [supply_chain]
triggers: [供应链, 断供, 告警, 调拨, 航线, 改道, 推演, disruption, alert, reallocate, reroute, scenario, supply]
---
# 供应链中断应急处置 SOP

1. **先评估再演练**：收到高危告警（`SupplyAlert`）时，优先并行调用：
   - `ontology_search` 查询 `SupplyAlert` / `SupplyOrder` / `InventoryPosition`；
   - `fn_assessDisruptionImpact` 量化收入风险、延迟小时数与推荐调拨仓；
   - `fn_simulateNetworkResilience` 获取当前基线网络履约率 KPI。
2. **强制 CoW Scenario 沙箱推演**：涉及跨仓调拨（`reallocateWarehouseStock`）、改道（`rerouteShipment`）或加急订单（`expediteSupplyOrder`）等写操作时，先在 Copy-on-Write Scenario 中执行模拟并计算 Scenario Diff 与恢复后 KPI，对比基线后再发起审批合并（`scenario_propose` / `scenario_commit`）。
3. **权限与审计边界**：所有写回均以调用方身份与 OpenFGA 策略校验为准，需在审批摘要中明确展示库存扣减量、新增空运单与风险降幅。
