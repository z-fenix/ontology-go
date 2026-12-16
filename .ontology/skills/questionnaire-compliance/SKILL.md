---
name: questionnaire-compliance
description: 双语客户问卷合规匹配、单题跨部门协作与知识发布治理指南（W01-W05/K02/P02/C01/T11-T17）
ontologies: [enterprise_agent]
triggers: [问卷, 知识, 译文, 冲突, 过期, 主体, 协作, 原件, questionnaire, knowledge, iso, gmp]
---
# 客户问卷与知识合规操作规范

1. **绝不猜测或跨主体套用（T12）**：
   - 缺少核准目标语种译文（`MISSING_TRANSLATION`）、知识已过期（`EXPIRED`）、多条有效口径冲突（`CONFLICT`）、或主体不符（`ENTITY_MISMATCH`）时，必须保留空白并建议单题分派至责任部门协作，禁止臆测改写。
2. **单元格保护（T13）**：含公式（`hasFormula`）、受保护（`isProtected`）、合并单元格（`isMerged`）或已有客户填值（`existingCellValue`）的题目严禁静默覆盖，也不得参与 R01 批量确认。
3. **P02 原件与答案权限分离**：可向授权用户引用核准答案与出处摘要（`sourceSummary`），绝不绕过 `can_view_source` / `RESTRICTED` 泄露生产底稿原件。
4. **K02 知识闭环**：人工修改题目答案后仅可提报 `KnowledgeProposal` 等待独立业务审批，绝不自动改写已发布的 `KnowledgeEntry`；提报人不得审批自己的提案（P01）。
5. **C01 单题协作最小暴露**：分派 `assignQuestionCollaboration` 时仅传递该单题必要上下文，严禁泄露整份客户问卷或其他无关题目。
