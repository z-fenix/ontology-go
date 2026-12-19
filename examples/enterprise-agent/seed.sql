-- Source data of the Enterprise Agent Workbench (`enterprise_agent` ontology).
-- Creates the `public.ea_*` tables that the connector `workbench_db` reads and the table its write-back sink fills.
-- Run it in that database, then let the indexer synchronize the ontology.
-- Covers PRD V1.0-A (Financial Reconciliation) & V1.0-B (Customer Questionnaire, Bilingual Knowledge,
-- Cross-Dept Collaboration, 6 Roles, 4-Tier Data Classification, Model Bindings, Retention & Audit).

-- 1. Model Bindings (A10 / D01 / T08 / T18)
CREATE TABLE IF NOT EXISTS public.ea_model_bindings (
  binding_id          TEXT PRIMARY KEY,
  display_name        TEXT,
  provider            TEXT,
  model_version       TEXT,
  deployment_env      TEXT,
  endpoint_url        TEXT,
  is_external_service BOOLEAN,
  max_allowed_level   TEXT,
  status              TEXT,
  fallback_behavior   TEXT,
  verified_by         TEXT,
  monthly_budget_cny  DOUBLE PRECISION
);
INSERT INTO public.ea_model_bindings (
  binding_id, display_name, provider, model_version, deployment_env,
  endpoint_url, is_external_service, max_allowed_level, status,
  fallback_behavior, verified_by, monthly_budget_cny
) VALUES
  ('MB-INTRANET-V1', '企业内网私有推理集群 (Qwen-72B-Intranet)', 'Enterprise Private Cloud', 'qwen2.5-72b-instruct-intranet-2026q4',
   '企业可控内网环境（隔离区）', '', false, 'L3_SENSITIVE', 'ACTIVE',
   '模型不可用时自动保留规则核对、原文查看与人工处理（严禁切换未批准外部服务）', 'sys_admin_lin', 12000.00),
  ('MB-EXT-APPROVED', '已批准外部多语种模型（仅限 L1/L2）', 'External Approved Gateway', 'gpt-4o-mini-2026-verified',
   '外部受控网关（L3/L4 硬阻断）', '', true, 'L2_INTERNAL', 'ACTIVE',
   '涉及 L3/L4 数据或服务故障时自动阻断外发并降级为确定性规则与标准库检索', 'sys_admin_lin', 8000.00)
ON CONFLICT (binding_id) DO UPDATE SET status = EXCLUDED.status;

-- 2. Workbench Apps (U03 / U04 / A04)
CREATE TABLE IF NOT EXISTS public.ea_apps (
  app_id              TEXT PRIMARY KEY,
  app_name            TEXT,
  category            TEXT,
  description         TEXT,
  owner_dept          TEXT,
  owner_name          TEXT,
  version_label       TEXT,
  status              TEXT,
  data_classification TEXT,
  data_policy_summary TEXT,
  model_binding_id    TEXT,
  sample_hint         TEXT,
  favorite_count      BIGINT
);
INSERT INTO public.ea_apps (
  app_id, app_name, category, description, owner_dept, owner_name,
  version_label, status, data_classification, data_policy_summary,
  model_binding_id, sample_hint, favorite_count
) VALUES
  ('APP-FIN-RECON', '财务核对助手', 'FINANCE_RECON',
   '逐车间核对入库明细与耗用产出表，确定性识别漏填批号、数量差异、单位冲突与缺失车间文件；仅交付报告文件，不写回勤哲。',
   '财务部', '张敏（财务负责人）', 'v1.0.2', 'ACTIVE', 'L3_SENSITIVE',
   'L3 敏感财务数据：仅企业内网环境处理，禁止未批准外发，原始上传文件默认 30 天归档清理。',
   'MB-INTRANET-V1', '支持下载内置模拟入库明细（含多工作表/前导零/缺批号列）与耗用表一键实测 T01–T10。', 18),
  ('APP-CUST-QST', '客户问卷助手', 'QUESTIONNAIRE',
   '面向多工作表中英文客户 Excel 问卷，按主体/语种/有效期匹配已核准企业标准答案，支持单题跨部门协作与原工作簿副本无损回填。',
   '美加医康', '李婷（问卷业务负责人）', 'v1.0.1', 'ACTIVE', 'L3_SENSITIVE',
   'L3 敏感客户资料：答案与原始底稿权限分离，主体不符/冲突/过期/缺译文均留空转人工，平台不替用户对外发送。',
   'MB-INTRANET-V1', '支持下载 2 工作表中英文客户问卷模板（含公式格/合并格/已有填值）一键实测 T11–T19。', 24)
ON CONFLICT (app_id) DO UPDATE SET status = EXCLUDED.status;

-- 3. Template Mappings (F02 / A05 / U20)
CREATE TABLE IF NOT EXISTS public.ea_template_mappings (
  template_id        TEXT PRIMARY KEY,
  template_name      TEXT,
  app_category       TEXT,
  version_number     BIGINT,
  header_row         BIGINT,
  compatible_pattern TEXT,
  is_default_preset  BOOLEAN,
  maintainer_id      TEXT,
  status             TEXT,
  mapping_spec       JSONB
);
INSERT INTO public.ea_template_mappings (
  template_id, template_name, app_category, version_number, header_row,
  compatible_pattern, is_default_preset, maintainer_id, status, mapping_spec
) VALUES
  ('TPL-FIN-STD-V1', '标准车间入库与耗用月报模板 v1', 'FINANCE_RECON', 1, 1,
   '期间|车间|产品编码|批号|数量|单位', true, 'app_admin_sun', 'PUBLISHED',
   '{"periodCol":"期间","workshopCol":"车间","productCodeCol":"产品编码","batchNoCol":"批号","quantityCol":"入库数量 / 耗用产出","unitCol":"单位"}'::jsonb),
  ('TPL-QST-BILINGUAL-V1', '客户质量与产能双语调查表标准模板 v1', 'QUESTIONNAIRE', 1, 1,
   'No|Question|Answer (多工作表)', true, 'app_admin_sun', 'PUBLISHED',
   '{"periodCol":"No","workshopCol":"Sheet","productCodeCol":"Question","batchNoCol":"Answer","quantityCol":"","unitCol":""}'::jsonb)
ON CONFLICT (template_id) DO UPDATE SET status = EXCLUDED.status;

-- 4. Controlled Reconciliation Rules (F04 / A06 / U07 / T05 / T07)
CREATE TABLE IF NOT EXISTS public.ea_recon_rules (
  rule_id          TEXT PRIMARY KEY,
  rule_name        TEXT,
  version_number   BIGINT,
  status           TEXT,
  match_keys       TEXT,
  allow_line_merge BOOLEAN,
  tolerance        DOUBLE PRECISION,
  diff_direction   TEXT,
  unit_policy      TEXT,
  rounding_policy  TEXT,
  effective_scope  TEXT,
  maintainer_id    TEXT,
  approved_by      TEXT,
  description      TEXT
);
INSERT INTO public.ea_recon_rules (
  rule_id, rule_name, version_number, status, match_keys,
  allow_line_merge, tolerance, diff_direction, unit_policy,
  rounding_policy, effective_scope, maintainer_id, approved_by, description
) VALUES
  ('RULE-FIN-STD-V1', '标准车间月度耗用核对规则（零容差·允许同键汇总）', 1, 'PUBLISHED',
   '期间 + 车间 + 产品编码 + 批号(保留前导零)', true, 0.0, 'INBOUND_MINUS_CONSUMPTION',
   '仅同单位直接核对；跨单位无批准换算口径一律入无法核对', '明细汇总后保留4位小数',
   '一车间、二车间、三车间（2026 财年）', 'app_admin_sun', 'reviewer_chen',
   'PRD F06 基准规则：容差为 0，允许同键多行汇总并保留源行追溯。'),
  ('RULE-FIN-TOL2-V2', '生产损耗容差核对规则（容差=2·允许同键汇总）', 2, 'PUBLISHED',
   '期间 + 车间 + 产品编码 + 批号(保留前导零)', true, 2.0, 'INBOUND_MINUS_CONSUMPTION',
   '仅同单位直接核对；绝对差异严格大于 2 才报数量差异', '明细汇总后保留4位小数',
   '大宗称重车间（用于验证 T07 容差边界）', 'app_admin_sun', 'reviewer_chen',
   'PRD T07 规则：绝对差异 <= 2 判定一致，绝对差异 = 3 判定数量差异。'),
  ('RULE-FIN-NOMERGE-V2', '严格逐行核对规则（禁止同键多行汇总）', 2, 'PUBLISHED',
   '期间 + 车间 + 产品编码 + 批号(保留前导零)', false, 0.0, 'INBOUND_MINUS_CONSUMPTION',
   '同键多行直接标为无法核对并要求人工复核', '逐行比对',
   '专项审计复核（用于验证 T05 切换规则重核）', 'app_admin_sun', 'reviewer_chen',
   'PRD T05 规则：禁止同键合并，P003 两行拆单触发复核。')
ON CONFLICT (rule_id) DO UPDATE SET status = EXCLUDED.status;

-- 5. Knowledge Bases (06 / U15 / A07)
CREATE TABLE IF NOT EXISTS public.ea_knowledge_bases (
  kb_id               TEXT PRIMARY KEY,
  kb_name             TEXT,
  tier                TEXT,
  owner_dept          TEXT,
  maintainer_id       TEXT,
  reviewer_id         TEXT,
  visible_scope       TEXT,
  applicable_entities TEXT,
  update_cadence      TEXT
);
INSERT INTO public.ea_knowledge_bases (
  kb_id, kb_name, tier, owner_dept, maintainer_id, reviewer_id,
  visible_scope, applicable_entities, update_cadence
) VALUES
  ('KB-ENT-01', '集团及子公司对外标准口径企业库', 'ENTERPRISE', '美加医康质量与合规中心',
   'kb_admin_zhao', 'reviewer_chen', '全员授权可引用答案；生产底稿仅限原件授权人访问',
   'MEIJIA_MED, GROUP_HQ', '季度复审 + 到期前 15 天自动提醒'),
  ('KB-DEPT-QA', '质量与供应链部门专业知识库', 'DEPARTMENT', '质量管理部',
   'kb_admin_zhao', 'reviewer_chen', '美加医康与质量审核组授权可见',
   'MEIJIA_MED', '按体系变更随时送审发布')
ON CONFLICT (kb_id) DO UPDATE SET kb_name = EXCLUDED.kb_name;

-- 6. Bilingual Standard Knowledge Entries (K01 / P02 / T11 / T12 / T16)
CREATE TABLE IF NOT EXISTS public.ea_knowledge_entries (
  entry_id             TEXT PRIMARY KEY,
  kb_id                TEXT,
  standard_question    TEXT,
  aliases              TEXT,
  entity_code          TEXT,
  product_scope        TEXT,
  approved_zh          TEXT,
  approved_en          TEXT,
  source_summary       TEXT,
  source_attachment_id TEXT,
  owner_dept           TEXT,
  maintainer_id        TEXT,
  reviewer_id          TEXT,
  visible_scope        TEXT,
  allow_external       BOOLEAN,
  effective_from       TEXT,
  effective_to         TEXT,
  status               TEXT,
  version_number       BIGINT,
  previous_entry_id    TEXT,
  update_reason        TEXT
);
INSERT INTO public.ea_knowledge_entries (
  entry_id, kb_id, standard_question, aliases, entity_code, product_scope,
  approved_zh, approved_en, source_summary, source_attachment_id,
  owner_dept, maintainer_id, reviewer_id, visible_scope, allow_external,
  effective_from, effective_to, status, version_number, previous_entry_id, update_reason
) VALUES
  ('KE-001', 'KB-ENT-01', 'What is your annual GMP production capacity?',
   '年产能;GMP年产能;annual production capacity', 'MEIJIA_MED', '无菌制剂及医疗器械全线',
   '美加医康 2026 年度经核准的 GMP 生产年产能为 12,000 万支（可对外披露口径）。',
   'Meijia Medtech annual approved GMP production capacity is 120 million units (FY2026 externally approved statement).',
   '《2026年生产产能统计核准摘要》§3.2（责任部门：生产运营部，原件底稿受限）', NULL,
   '生产运营部', 'kb_admin_zhao', 'reviewer_chen', '对外答案全员授权可读；生产统计底稿仅原件权限人可下载', true,
   '2026-01-01', '2026-12-31', 'PUBLISHED', 3, '', '2026 年度产线扩产后经质量与生产双签发布'),
  ('KE-002', 'KB-ENT-01', 'Does the facility hold ISO 13485 quality certification?',
   'ISO 13485;质量体系认证', 'MEIJIA_MED', '医疗器械全线',
   '美加医康核心生产基地已通过 ISO 13485:2016 医疗器械质量管理体系认证（证书有效期至 2027-06）。',
   '',
   '《质量体系认证清单 2026》#ISO-13485（缺核准英文译文，用于验证 T12）', NULL,
   '质量管理部', 'kb_admin_zhao', 'reviewer_chen', '仅中文口径已核准，英文译文待补', true,
   '2026-01-01', '2027-06-30', 'PUBLISHED', 1, '', '中文口径先发布，英文译文待法务质量复核'),
  ('KE-003', 'KB-DEPT-QA', 'What is your clinical batch release turnaround time?',
   '临床批次放行周期;batch release turnaround', 'MEIJIA_MED', '临床样品',
   '临床批次常规检验放行周期为 14 个工作日（2025 版旧口径已过期）。',
   'Standard clinical batch release turnaround time is 14 business days (FY2025 expired statement).',
   '《2025 放行周期说明》（已于 2025-12-31 失效，禁止自动预填）', NULL,
   '质量管理部', 'kb_admin_zhao', 'reviewer_chen', '已失效停用', true,
   '2025-01-01', '2025-12-31', 'EXPIRED', 1, '', '已过有效期，系统自动停用并提醒更新'),
  ('KE-004A', 'KB-DEPT-QA', 'What is your raw material dual-sourcing policy?',
   '关键原料双供应商策略;dual-sourcing policy', 'MEIJIA_MED', '关键原料',
   '核心一类原料实行双供应商备份策略。',
   'Tier-1 critical raw materials maintain qualified dual-sourcing suppliers.',
   '《采购供应连续性政策 A》§2.1', NULL,
   '采购部', 'kb_admin_zhao', 'reviewer_chen', '存在与 KE-004B 冲突口径（验证 T12）', true,
   '2026-01-01', '2026-12-31', 'PUBLISHED', 1, '', '采购部提交'),
  ('KE-004B', 'KB-DEPT-QA', 'What is your raw material dual-sourcing policy?',
   '关键原料双供应商策略;dual-sourcing policy', 'MEIJIA_MED', '全部原料',
   '所有在产物料均须建立双源供应。',
   'All active production materials require dual-sourcing qualification.',
   '《质量审计合规手册 B》§5.4', NULL,
   '质量管理部', 'kb_admin_zhao', 'reviewer_chen', '存在与 KE-004A 冲突口径（验证 T12）', true,
   '2026-01-01', '2026-12-31', 'PUBLISHED', 2, '', '质量部提交，待合并裁决'),
  ('KE-005', 'KB-ENT-01', 'Provide the subsidiary tax registration exemption scope.',
   '税务免税口径;tax registration exemption', 'GROUP_HQ', '集团合并',
   '集团母公司高新技术企业税收优惠适用口径（仅限 GROUP_HQ 主体）。',
   'Group HQ hi-tech enterprise tax preference scope (applicable to GROUP_HQ entity only).',
   '《集团税务备忘录 2026》§1.1（主体 GROUP_HQ，不可套用于 MEIJIA_MED）', NULL,
   '财务部', 'kb_admin_zhao', 'reviewer_chen', '仅限 GROUP_HQ 主体', true,
   '2026-01-01', '2026-12-31', 'PUBLISHED', 1, '', '集团税务口径'),
  ('KE-006', 'KB-ENT-01', 'What is your cold-chain excursion response SLA?',
   '冷链超温响应时效;cold-chain excursion', 'MEIJIA_MED', '冷链制剂',
   '发生冷链温度偏离后 24 小时内出具 QA 评估报告与处置结论。',
   'Quality Assurance provides an excursion assessment report and disposition within 24 hours.',
   '《冷链偏差管理 SOP v2》§4.3', NULL,
   '质量管理部', 'kb_admin_zhao', 'reviewer_chen', '全员授权可引用', true,
   '2026-01-01', '2027-12-31', 'PUBLISHED', 2, '', '2026 冷链响应时效升级为 24 小时')
ON CONFLICT (entry_id) DO UPDATE SET status = EXCLUDED.status, approved_en = EXCLUDED.approved_en;

-- 7. Seed Tasks (Finance Reconciliation + Customer Questionnaire + Expired Retention Task)
CREATE TABLE IF NOT EXISTS public.ea_tasks (
  task_id                 TEXT PRIMARY KEY,
  title                   TEXT,
  app_id                  TEXT,
  task_type               TEXT,
  status                  TEXT,
  period                  TEXT,
  entity_code             TEXT,
  target_lang             TEXT,
  data_classification     TEXT,
  department              TEXT,
  owner_id                TEXT,
  reviewer_id             TEXT,
  rule_id                 TEXT,
  rule_version            BIGINT,
  template_id             TEXT,
  template_version        BIGINT,
  model_binding_id        TEXT,
  kb_ids                  TEXT,
  source_attachment_id    TEXT,
  secondary_attachment_id TEXT,
  current_step            TEXT,
  processed_count         BIGINT,
  total_count             BIGINT,
  failure_reason          TEXT,
  recovery_hint           TEXT,
  source_task_id          TEXT,
  revision_number         BIGINT,
  locked_by               TEXT,
  locked_at               TEXT,
  retention_expires_at    TEXT,
  attachment_expired      BOOLEAN,
  scope_summary           JSONB,
  cost_summary            JSONB
);
INSERT INTO public.ea_tasks (
  task_id, title, app_id, task_type, status, period, entity_code,
  target_lang, data_classification, department, owner_id, reviewer_id,
  rule_id, rule_version, template_id, template_version, model_binding_id,
  kb_ids, current_step, processed_count, total_count, revision_number,
  retention_expires_at, attachment_expired, scope_summary, cost_summary
) VALUES
  ('TASK-FIN-202611', '2026年11月 车间入库与耗用产出核对（一/二/三车间）', 'APP-FIN-RECON', 'FINANCE_RECON',
   'PENDING_REVIEW', '2026-11', 'MEIJIA_MED', 'zh', 'L3_SENSITIVE', '财务部',
   'finance_zhang', 'reviewer_chen', 'RULE-FIN-STD-V1', 1, 'TPL-FIN-STD-V1', 1, 'MB-INTRANET-V1', '',
   '确定性核对完成：11 项核对对象中 4 项一致、4 项异常、3 项无法核对，等待授权人复核', 11, 11, 1,
   '2027-01-15', false,
   '{"workshops":"一车间(齐备), 二车间(齐备), 三车间(缺耗用文件)","missingFiles":"三车间耗用表未交","environmentNote":"企业内网隔离环境","externalCallUsed":false}'::jsonb,
   '{"runCount":1,"retryCount":0,"totalCostCny":2.40,"savedMinutes":135}'::jsonb),
  ('TASK-QST-202612', '欧洲大客户 BioNova 质量与产能英文调查表（美加医康）', 'APP-CUST-QST', 'QUESTIONNAIRE',
   'PENDING_REVIEW', '2026-12', 'MEIJIA_MED', 'en', 'L3_SENSITIVE', '美加医康',
   'sales_li', 'reviewer_chen', '', 0, 'TPL-QST-BILINGUAL-V1', 1, 'MB-INTRANET-V1', 'KB-ENT-01,KB-DEPT-QA',
   '双语识别与知识匹配完成：1 题自动预填、3 题单元格阻断/需人工回填、4 题待人工或跨部门补充', 8, 8, 1,
   '2027-01-15', false,
   '{"workshops":"Quality_Compliance, Operations_Details","missingFiles":"","environmentNote":"企业内网隔离环境（L3 禁止外发）","externalCallUsed":false}'::jsonb,
   '{"runCount":1,"retryCount":0,"totalCostCny":3.10,"savedMinutes":95}'::jsonb),
  ('TASK-FIN-EXPIRED', '2026年09月 历史财务核对归档样本（保留期届满演练 T20）', 'APP-FIN-RECON', 'FINANCE_RECON',
   'COMPLETED', '2026-09', 'MEIJIA_MED', 'zh', 'L3_SENSITIVE', '财务部',
   'finance_zhang', 'reviewer_chen', 'RULE-FIN-STD-V1', 1, 'TPL-FIN-STD-V1', 1, 'MB-INTRANET-V1', '',
   '已完成锁定；上传原件已达 30 天保留期，可演练 D03 清理与成本追溯', 5, 5, 1,
   '2026-11-01', false,
   '{"workshops":"一车间(齐备), 二车间(齐备)","missingFiles":"","environmentNote":"企业内网隔离环境","externalCallUsed":false}'::jsonb,
   '{"runCount":2,"retryCount":1,"totalCostCny":4.25,"savedMinutes":110}'::jsonb)
ON CONFLICT (task_id) DO UPDATE SET status = EXCLUDED.status, current_step = EXCLUDED.current_step;

-- 8. Task Runs (T09 / T20 / A11 / A13)
CREATE TABLE IF NOT EXISTS public.ea_task_runs (
  run_id           TEXT PRIMARY KEY,
  task_id          TEXT,
  run_number       BIGINT,
  trigger_kind     TEXT,
  status           TEXT,
  rule_version     BIGINT,
  model_version    TEXT,
  failed_step      TEXT,
  error_detail     TEXT,
  cost_cny         DOUBLE PRECISION,
  operator_id      TEXT,
  started_at       TEXT,
  finished_at      TEXT,
  transparency_log JSONB
);
INSERT INTO public.ea_task_runs (
  run_id, task_id, run_number, trigger_kind, status,
  rule_version, model_version, cost_cny, operator_id, started_at, finished_at, transparency_log
) VALUES
  ('RUN-FIN-001', 'TASK-FIN-202611', 1, 'INITIAL_RUN', 'SUCCEEDED', 1, 'MB-INTRANET-V1', 2.40,
   'finance_zhang', '2026-12-16T09:10:00Z', '2026-12-16T09:10:12Z',
   '{"filesRead":"inbound_2026_11.xlsx(一车间与二车间入库, 12行); consumption_2026_11.xlsx(车间耗用产出表, 9行)","searchScope":"RULE-FIN-STD-V1 v1","citedEntries":"无","modelFields":"未调用外部模型（100% 确定性规则核对）","serviceEnv":"企业内网可控环境"}'::jsonb),
  ('RUN-QST-001', 'TASK-QST-202612', 1, 'INITIAL_RUN', 'SUCCEEDED', 0, 'MB-INTRANET-V1', 3.10,
   'sales_li', '2026-12-16T10:05:00Z', '2026-12-16T10:05:18Z',
   '{"filesRead":"BioNova_Questionnaire.xlsx(Quality_Compliance, Operations_Details)","searchScope":"KB-ENT-01, KB-DEPT-QA (主体=MEIJIA_MED, 语种=en)","citedEntries":"KE-001 v3, KE-006 v2","modelFields":"仅限脱敏问题文本，未上传源底稿","serviceEnv":"企业内网可控环境"}'::jsonb),
  ('RUN-EXP-001', 'TASK-FIN-EXPIRED', 1, 'INITIAL_RUN', 'FAILED', 1, 'MB-INTRANET-V1', 2.40,
   'finance_zhang', '2026-10-02T08:00:00Z', '2026-10-02T08:00:09Z',
   '{"filesRead":"inbound_2026_09.xlsx","searchScope":"RULE-FIN-STD-V1 v1","citedEntries":"","modelFields":"","serviceEnv":"企业内网"}'::jsonb),
  ('RUN-EXP-002', 'TASK-FIN-EXPIRED', 2, 'RETRY', 'SUCCEEDED', 1, 'MB-INTRANET-V1', 1.85,
   'finance_zhang', '2026-10-02T08:15:00Z', '2026-10-02T08:15:11Z',
   '{"filesRead":"inbound_2026_09.xlsx; consumption_2026_09.xlsx","searchScope":"RULE-FIN-STD-V1 v1","citedEntries":"","modelFields":"","serviceEnv":"企业内网（重试成本计入原任务不重复计量）"}'::jsonb)
ON CONFLICT (run_id) DO UPDATE SET status = EXCLUDED.status;

-- 9. Financial Reconciliation Items (PRD F06 + T02–T07 + T10)
CREATE TABLE IF NOT EXISTS public.ea_recon_items (
  item_id                TEXT PRIMARY KEY,
  task_id                TEXT,
  period                 TEXT,
  workshop               TEXT,
  product_code           TEXT,
  batch_no               TEXT,
  inbound_qty            DOUBLE PRECISION,
  inbound_unit           TEXT,
  consumption_qty        DOUBLE PRECISION,
  consumption_unit       TEXT,
  diff_qty               DOUBLE PRECISION,
  conclusion             TEXT,
  reason_detail          TEXT,
  review_status          TEXT,
  reviewer_id            TEXT,
  disposition_note       TEXT,
  rule_version           BIGINT,
  inbound_line_count     BIGINT,
  consumption_line_count BIGINT,
  source_trace           JSONB
);
INSERT INTO public.ea_recon_items (
  item_id, task_id, period, workshop, product_code, batch_no,
  inbound_qty, inbound_unit, consumption_qty, consumption_unit, diff_qty,
  conclusion, reason_detail, review_status, reviewer_id, disposition_note,
  rule_version, inbound_line_count, consumption_line_count, source_trace
) VALUES
  ('REC-P001', 'TASK-FIN-202611', '2026-11', '一车间', 'PRD-100', 'P001',
   1000, 'kg', 980, 'kg', 20, 'QTY_DIFF',
   '入库减耗用产出差额 +20 kg（容差 0），请定位两侧源行核实；审核确认后原差额不得清零。',
   'PENDING', '', '', 1, 1, 1,
   '{"inboundDetail":"inbound_2026_11.xlsx / 一车间与二车间入库 第2行: 1000 kg","consumptionDetail":"consumption_2026_11.xlsx / 车间耗用产出表 第2行: 980 kg","calcFormula":"1000 - 980 = +20 kg (|20| > 0)","rawNote":"T02 数量差异样例"}'::jsonb),
  ('REC-P002', 'TASK-FIN-202611', '2026-11', '一车间', 'PRD-100', 'P002',
   500, 'kg', NULL, '', NULL, 'SUSPECTED_MISSING',
   '一车间耗用范围已核齐，但批号 P002 无对应耗用产出明细，标记为疑似漏填。',
   'PENDING', '', '', 1, 1, 0,
   '{"inboundDetail":"inbound_2026_11.xlsx / 一车间与二车间入库 第3行: 500 kg","consumptionDetail":"无对应行（一车间耗用文件已核齐）","calcFormula":"缺耗用产出明细","rawNote":"T03 疑似漏填样例"}'::jsonb),
  ('REC-P003', 'TASK-FIN-202611', '2026-11', '一车间', 'PRD-100', 'P003',
   800, 'kg', 800, 'kg', 0, 'MATCHED',
   '同键两行（500 + 300 kg）按规则 v1 汇总为 800 kg，与耗用产出一致，保留两行源行可展开。',
   'PENDING', '', '', 1, 2, 1,
   '{"inboundDetail":"第4行: 500 kg + 第5行: 300 kg = 800 kg","consumptionDetail":"车间耗用产出表 第3行: 800 kg","calcFormula":"(500 + 300) - 800 = 0 kg","rawNote":"T05 同键多行汇总样例"}'::jsonb),
  ('REC-P004', 'TASK-FIN-202611', '2026-11', '二车间', 'PRD-200', 'P004',
   600, 'kg', 600, '箱', NULL, 'UNABLE_TO_RECONCILE',
   '单位不一致（入库 kg vs 耗用 箱）且无已批准换算口径，进入无法核对，需补单位或换算规则。',
   'PENDING', '', '', 1, 1, 1,
   '{"inboundDetail":"inbound_2026_11.xlsx 第6行: 600 kg","consumptionDetail":"consumption_2026_11.xlsx 第4行: 600 箱","calcFormula":"单位 kg != 箱（无批准换算）","rawNote":"T06 跨单位无法核对"}'::jsonb),
  ('REC-P005', 'TASK-FIN-202611', '2026-11', '三车间', 'PRD-300', 'P005',
   320, 'kg', NULL, '', NULL, 'UNABLE_TO_RECONCILE',
   '三车间全部耗用文件未上传，补交文件前不得认定整车间或批号 P005 漏填。',
   'PENDING', '', '', 1, 1, 0,
   '{"inboundDetail":"inbound_2026_11.xlsx 第7行: 320 kg","consumptionDetail":"三车间耗用文件缺失","calcFormula":"范围不齐 -> 无法核对","rawNote":"T03 缺车间文件保护"}'::jsonb),
  ('REC-001-W1', 'TASK-FIN-202611', '2026-11', '一车间', 'PRD-100', '001',
   120, 'kg', 120, 'kg', 0, 'MATCHED',
   '按文本严格保留前导零（批号 001 与 1 分开核算，且不跨车间合并），两侧一致。',
   'PENDING', '', '', 1, 1, 1,
   '{"inboundDetail":"inbound_2026_11.xlsx 第8行: 批号=001, 120 kg","consumptionDetail":"consumption_2026_11.xlsx 第5行: 批号=001, 120 kg","calcFormula":"120 - 120 = 0 kg","rawNote":"T04 前导零保护"}'::jsonb),
  ('REC-1-W1', 'TASK-FIN-202611', '2026-11', '一车间', 'PRD-100', '1',
   150, 'kg', 150, 'kg', 0, 'MATCHED',
   '批号 1 与批号 001 严格独立匹配，两侧一致。',
   'PENDING', '', '', 1, 1, 1,
   '{"inboundDetail":"inbound_2026_11.xlsx 第9行: 批号=1, 150 kg","consumptionDetail":"consumption_2026_11.xlsx 第6行: 批号=1, 150 kg","calcFormula":"150 - 150 = 0 kg","rawNote":"T04 与 001 区分"}'::jsonb),
  ('REC-001-W2', 'TASK-FIN-202611', '2026-11', '二车间', 'PRD-100', '001',
   200, 'kg', 200, 'kg', 0, 'MATCHED',
   '二车间批号 001 与一车间批号 001 独立分组核对，不跨车间合并。',
   'PENDING', '', '', 1, 1, 1,
   '{"inboundDetail":"inbound_2026_11.xlsx 第10行: 二车间 001, 200 kg","consumptionDetail":"consumption_2026_11.xlsx 第7行: 二车间 001, 200 kg","calcFormula":"200 - 200 = 0 kg","rawNote":"T04 跨车间不合并"}'::jsonb),
  ('REC-P006', 'TASK-FIN-202611', '2026-11', '二车间', 'PRD-200', 'P006',
   0, 'kg', NULL, 'kg', NULL, 'UNABLE_TO_RECONCILE',
   '入库记录为有效数值 0 kg，耗用侧数量为空白（空白不视作零），标记为无法核对。',
   'PENDING', '', '', 1, 1, 1,
   '{"inboundDetail":"inbound_2026_11.xlsx 第11行: 原始值=0 (有效数值)","consumptionDetail":"consumption_2026_11.xlsx 第8行: 原始值=<空白> (NULL)","calcFormula":"0 vs NULL -> 无法核对","rawNote":"T06 零与空白严格区分"}'::jsonb),
  ('REC-P007', 'TASK-FIN-202611', '2026-11', '一车间', 'PRD-100', 'P007',
   102, 'kg', 100, 'kg', 2, 'QTY_DIFF',
   '当前规则 v1（容差=0）差额 +2 kg 判异常；若切换至 RULE-FIN-TOL2-V2（容差=2），绝对差异等于容差将判为一致。',
   'PENDING', '', '', 1, 1, 1,
   '{"inboundDetail":"inbound_2026_11.xlsx 第12行: 102 kg","consumptionDetail":"consumption_2026_11.xlsx 第9行: 100 kg","calcFormula":"102 - 100 = +2 kg","rawNote":"T07 容差等于边界测试"}'::jsonb),
  ('REC-P008', 'TASK-FIN-202611', '2026-11', '一车间', 'PRD-100', 'P008',
   103, 'kg', 100, 'kg', 3, 'QTY_DIFF',
   '差额 +3 kg，即便切换至容差=2 规则仍因严格大于容差而报数量差异。',
   'PENDING', '', '', 1, 1, 1,
   '{"inboundDetail":"inbound_2026_11.xlsx 第13行: 103 kg","consumptionDetail":"consumption_2026_11.xlsx 第10行: 100 kg","calcFormula":"103 - 100 = +3 kg","rawNote":"T07 严格大于容差测试"}'::jsonb)
ON CONFLICT (item_id) DO UPDATE SET review_status = EXCLUDED.review_status;

-- 10. Customer Questionnaire Items (PRD W01–W05 + T11–T16)
CREATE TABLE IF NOT EXISTS public.ea_question_items (
  item_id                  TEXT PRIMARY KEY,
  task_id                  TEXT,
  sheet_name               TEXT,
  question_no              TEXT,
  question_cell            TEXT,
  answer_cell              TEXT,
  question_text            TEXT,
  target_lang              TEXT,
  entity_code              TEXT,
  existing_cell_value      TEXT,
  has_formula              BOOLEAN,
  is_protected             BOOLEAN,
  is_merged                BOOLEAN,
  prefill_answer           TEXT,
  current_answer           TEXT,
  matched_entry_id         TEXT,
  matched_entry_version    BIGINT,
  source_citation          TEXT,
  match_status             TEXT,
  match_reason             TEXT,
  review_status            TEXT,
  assigned_collaborator_id TEXT,
  collaborator_reply       TEXT,
  collaborator_evidence    TEXT,
  reviewer_id              TEXT,
  edited_by                TEXT,
  edit_reason              TEXT,
  writeback_mode           TEXT
);
INSERT INTO public.ea_question_items (
  item_id, task_id, sheet_name, question_no, question_cell, answer_cell,
  question_text, target_lang, entity_code, existing_cell_value,
  has_formula, is_protected, is_merged,
  prefill_answer, current_answer, matched_entry_id, matched_entry_version,
  source_citation, match_status, match_reason, review_status,
  assigned_collaborator_id, writeback_mode
) VALUES
  ('QIT-001', 'TASK-QST-202612', 'Quality_Compliance', 'Q01', 'B2', 'C2',
   'What is your annual GMP production capacity?', 'en', 'MEIJIA_MED', '', false, false, false,
   'Meijia Medtech annual approved GMP production capacity is 120 million units (FY2026 externally approved statement).',
   'Meijia Medtech annual approved GMP production capacity is 120 million units (FY2026 externally approved statement).',
   'KE-001', 3, 'KE-001 v3 · 《2026年生产产能统计核准摘要》§3.2（维护部门：生产运营部，有效期至 2026-12-31）',
   'AUTO_FILLED', '唯一适用、有效且已批准的标准英文口径已预填（可参与 R01 批量确认）。', 'PENDING', '', 'DIRECT_CELL'),
  ('QIT-002', 'TASK-QST-202612', 'Quality_Compliance', 'Q02', 'B3', 'C3',
   'Does the facility hold ISO 13485 quality certification?', 'en', 'MEIJIA_MED', '', false, false, false,
   '', '', 'KE-002', 1, 'KE-002 v1 · 《质量体系认证清单 2026》#ISO-13485',
   'MISSING_TRANSLATION', 'T12：条目 KE-002 缺少已核准英文译文，按规则保留空白并禁止批量确认，已分派质量协作人补充。', 'COLLABORATING', 'collab_wang', 'DIRECT_CELL'),
  ('QIT-003', 'TASK-QST-202612', 'Quality_Compliance', 'Q03', 'B4', 'C4',
   'What is your clinical batch release turnaround time?', 'en', 'MEIJIA_MED', '', false, false, false,
   '', '', '', 0, '',
   'EXPIRED', 'T12：匹配条目 KE-003 已于 2025-12-31 过期停用，已停止自动填报并保留空白，不得批量确认。', 'PENDING', '', 'DIRECT_CELL'),
  ('QIT-004', 'TASK-QST-202612', 'Quality_Compliance', 'Q04', 'B5', 'C5',
   'What is your raw material dual-sourcing policy?', 'en', 'MEIJIA_MED', '', false, false, false,
   '', '', '', 0, '',
   'CONFLICT', 'T12：检测到 2 条冲突有效口径（KE-004A 与 KE-004B），无法唯一判定，保留空白待人工裁决。', 'PENDING', '', 'DIRECT_CELL'),
  ('QIT-005', 'TASK-QST-202612', 'Quality_Compliance', 'Q05', 'B6', 'C6',
   'Provide the subsidiary tax registration exemption scope.', 'en', 'MEIJIA_MED', '', false, false, false,
   '', '', '', 0, '',
   'ENTITY_MISMATCH', 'T12：仅检索到集团主体 GROUP_HQ 条目 KE-005，与选定主体 MEIJIA_MED 不符，禁止跨主体自动套用。', 'PENDING', '', 'DIRECT_CELL'),
  ('QIT-006', 'TASK-QST-202612', 'Operations_Details', 'Q06', 'B2', 'C2',
   'What is your cold-chain excursion response SLA?', 'en', 'MEIJIA_MED', 'Customer Draft: 48h', false, false, false,
   'Quality Assurance provides an excursion assessment report and disposition within 24 hours.',
   'Customer Draft: 48h', 'KE-006', 2, 'KE-006 v2 · 《冷链偏差管理 SOP v2》§4.3',
   'CELL_BLOCKED', 'T13：目标格 C2 已有客户填值 "Customer Draft: 48h"，禁止静默覆盖，请对比差异后由人工明确处理。', 'PENDING', '', 'DIRECT_CELL'),
  ('QIT-007', 'TASK-QST-202612', 'Operations_Details', 'Q07', 'B3', 'C3',
   'Total validated cleanroom area (sqm)?', 'en', 'MEIJIA_MED', '=SUM(1200,800)', true, false, false,
   '', '', '', 0, '',
   'CELL_BLOCKED', 'T13：目标格 C3 含公式 =SUM(1200,800)，禁止覆盖；导出时自动降级输出带表名和位置索引的问答对照表。', 'PENDING', '', 'MAPPING_SHEET_FALLBACK'),
  ('QIT-008', 'TASK-QST-202612', 'Operations_Details', 'Q08', 'B4', 'C4',
   'Describe your annual GMP production capacity backup plan.', 'en', 'MEIJIA_MED', '', false, false, true,
   'Meijia Medtech annual approved GMP production capacity is 120 million units (FY2026 externally approved statement).',
   '', 'KE-001', 3, 'KE-001 v3 · 《2026年生产产能统计核准摘要》§3.2',
   'CELL_BLOCKED', 'T13：目标格 C4:D4 为复杂合并区域，无法可靠直接回填，已标记采用问答对照表并提示人工回填。', 'PENDING', '', 'MAPPING_SHEET_FALLBACK')
ON CONFLICT (item_id) DO UPDATE SET review_status = EXCLUDED.review_status;

-- 11. Scoped Single-Question Collaboration Request (C01 / T14)
CREATE TABLE IF NOT EXISTS public.ea_collaborations (
  collab_id        TEXT PRIMARY KEY,
  task_id          TEXT,
  question_item_id TEXT,
  question_no      TEXT,
  question_summary TEXT,
  shared_preview   TEXT,
  requester_id     TEXT,
  assignee_id      TEXT,
  assignee_dept    TEXT,
  status           TEXT,
  reply_text       TEXT,
  evidence_note    TEXT,
  return_reason    TEXT,
  created_at       TEXT,
  updated_at       TEXT
);
INSERT INTO public.ea_collaborations (
  collab_id, task_id, question_item_id, question_no, question_summary,
  shared_preview, requester_id, assignee_id, assignee_dept, status, created_at, updated_at
) VALUES
  ('COLLAB-001', 'TASK-QST-202612', 'QIT-002', 'Q02',
   'Does the facility hold ISO 13485 quality certification?',
   '【仅共享单题上下文】客户主体：MEIJIA_MED；目标语言：英文；现有中文核准口径：已通过 ISO 13485:2016 认证，请质量部核对并提供正式英文表述及证书编号依据。（整份客户问卷与其他 7 题对协作人不可见）',
   'sales_li', 'collab_wang', '质量管理部', 'OPEN', '2026-12-16T10:15:00Z', '2026-12-16T10:15:00Z')
ON CONFLICT (collab_id) DO UPDATE SET status = EXCLUDED.status;

-- 12. Pending Knowledge Proposals (K02 / C02 / A09 / A14 / T15)
CREATE TABLE IF NOT EXISTS public.ea_knowledge_proposals (
  proposal_id       TEXT PRIMARY KEY,
  proposal_kind     TEXT,
  kb_id             TEXT,
  target_entry_id   TEXT,
  source_task_id    TEXT,
  source_item_id    TEXT,
  standard_question TEXT,
  entity_code       TEXT,
  proposed_zh       TEXT,
  proposed_en       TEXT,
  source_summary    TEXT,
  effective_from    TEXT,
  effective_to      TEXT,
  proposer_id       TEXT,
  reviewer_id       TEXT,
  status            TEXT,
  review_comment    TEXT,
  created_at        TEXT
);
INSERT INTO public.ea_knowledge_proposals (
  proposal_id, proposal_kind, kb_id, target_entry_id, source_task_id, source_item_id,
  standard_question, entity_code, proposed_zh, proposed_en,
  source_summary, effective_from, effective_to, proposer_id, status, created_at
) VALUES
  ('PROP-001', 'REVISION', 'KB-ENT-01', 'KE-002', 'TASK-QST-202612', 'QIT-002',
   'Does the facility hold ISO 13485 quality certification?', 'MEIJIA_MED',
   '美加医康核心生产基地已通过 ISO 13485:2016 医疗器械质量管理体系认证（证书号 CN-13485-2026）。',
   'Meijia Medtech manufacturing site is certified to ISO 13485:2016 (Certificate No. CN-13485-2026, valid through June 2027).',
   '《ISO 13485 认证证书扫描件摘要 2026》', '2026-12-16', '2027-06-30',
   'kb_admin_zhao', 'PENDING_APPROVAL', '2026-12-16T10:30:00Z')
ON CONFLICT (proposal_id) DO UPDATE SET status = EXCLUDED.status;

-- 13. Retention Policies (D03 / A15 / T20)
CREATE TABLE IF NOT EXISTS public.ea_retention_policies (
  policy_id          TEXT PRIMARY KEY,
  object_category    TEXT,
  retention_days     BIGINT,
  remind_before_days BIGINT,
  cleanup_action     TEXT,
  traceability_note  TEXT,
  enabled            BOOLEAN
);
INSERT INTO public.ea_retention_policies (
  policy_id, object_category, retention_days, remind_before_days,
  cleanup_action, traceability_note, enabled
) VALUES
  ('POL-TEMP-PARSED', '临时解析数据', 7, 2, '到期自动清理（失败/取消/草稿另设清理策略）', '保留规则版本与结论快照', true),
  ('POL-TEMP-UPLOAD', '临时上传文件', 30, 5, '清理前发送归档提醒，到期删除 S3 原件引用', '清理后不再提供已删原件，不承诺复原完整源行', true),
  ('POL-TASK-RESULT', '普通任务结果', 180, 15, '到期前提醒；正式交付物按企业业务归档制度执行', '保留任务号、确认人与成本统计', true),
  ('POL-KB-AUDIT', '正式知识与审计记录', 0, 0, '独立永久管理（知识保留历史版本链，审计独立留存）', '100% 审计可追溯', true)
ON CONFLICT (policy_id) DO UPDATE SET retention_days = EXCLUDED.retention_days;

-- 14. In-App Notifications (02 / U19 / T17)
CREATE TABLE IF NOT EXISTS public.ea_notifications (
  notice_id    TEXT PRIMARY KEY,
  recipient_id TEXT,
  category     TEXT,
  title        TEXT,
  body         TEXT,
  target_type  TEXT,
  target_pk    TEXT,
  is_read      BOOLEAN,
  created_at   TEXT
);
INSERT INTO public.ea_notifications (
  notice_id, recipient_id, category, title, body,
  target_type, target_pk, is_read, created_at
) VALUES
  ('NTC-001', 'finance_zhang', 'TASK_DONE', '财务核对任务 TASK-FIN-202611 处理完成，待审核',
   '共识别 11 项核对对象（一致 4 项、异常 4 项、无法核对 3 项），点击直达差异审核工作区（打开时重新校验权限）。',
   'WorkbenchTask', 'TASK-FIN-202611', false, '2026-12-16T09:10:15Z'),
  ('NTC-002', 'collab_wang', 'COLLAB_ASSIGNED', '收到单题协作分派：Q02 (ISO 13485 英文表述)',
   '经办人 sales_li 仅向您开放了 Q02 单题及必要上下文，请补充英文答复并注明依据或退回。',
   'CollaborationRequest', 'COLLAB-001', false, '2026-12-16T10:15:02Z'),
  ('NTC-003', 'kb_admin_zhao', 'KNOWLEDGE_EXPIRING', '知识条目 KE-003 已过有效期并自动停用',
   '临床批次放行周期（KE-003）已于 2025-12-31 失效，客户问卷已自动拦截引用，请提交新版审核发布。',
   'KnowledgeEntry', 'KE-003', false, '2026-12-16T08:00:00Z'),
  ('NTC-004', 'reviewer_chen', 'TASK_DONE', '待审批事项：知识修订 PROP-001 与双试点任务复核',
   '您有 1 项知识发布申请（PROP-001）与 2 项待复核交付任务，请进入审核工作区逐项确认。',
   'WorkbenchTask', 'TASK-FIN-202611', false, '2026-12-16T10:35:00Z')
ON CONFLICT (notice_id) DO UPDATE SET is_read = EXCLUDED.is_read;

-- 15. Organization & 6-Role User Directory (P01 / A02 / A03 / T17)
CREATE TABLE IF NOT EXISTS public.ea_user_directory (
  user_id          TEXT PRIMARY KEY,
  display_name     TEXT,
  department       TEXT,
  role             TEXT,
  clearance_groups TEXT,
  authorized_apps  TEXT,
  authorized_kbs   TEXT,
  can_view_source  BOOLEAN,
  active           BOOLEAN,
  permission_note  TEXT
);
INSERT INTO public.ea_user_directory (
  user_id, display_name, department, role, clearance_groups,
  authorized_apps, authorized_kbs, can_view_source, active, permission_note
) VALUES
  ('finance_zhang', '张敏（财务经办人）', '财务部', 'BUSINESS_USER', 'finance',
   'APP-FIN-RECON', 'KB-ENT-01', false, true,
   '仅可使用财务核对助手及查看本人任务；无权发布规则、越级确认交付或下载无关源文件。'),
  ('sales_li', '李婷（问卷经办人）', '美加医康', 'BUSINESS_USER', 'sales',
   'APP-CUST-QST', 'KB-ENT-01,KB-DEPT-QA', false, true,
   'P02 典型角色：可引用已核准产能答案及出处摘要，但生产统计原件底稿被 OpenFGA+RESTRICTED 自动屏蔽且禁止下载。'),
  ('collab_wang', '王磊（质量部协作接收人）', '质量管理部', 'COLLABORATOR', 'qa',
   '', '', false, true,
   'C01/T14 典型角色：仅可见分派给自己的单题 Q02 与必要上下文，严禁浏览整份客户问卷或其他历史任务。'),
  ('reviewer_chen', '陈静（业务审核人）', '内控与质量审核组', 'REVIEWER', 'finance,approvers',
   'APP-FIN-RECON,APP-CUST-QST', 'KB-ENT-01,KB-DEPT-QA', true, true,
   '拥有双试点任务复核与最终锁定交付权、知识发布独立审批权（不得替自己完成独立审批）。'),
  ('kb_admin_zhao', '赵明（知识管理员）', '美加医康质量与合规中心', 'KNOWLEDGE_ADMIN', 'kb_admin',
   'APP-CUST-QST', 'KB-ENT-01,KB-DEPT-QA', true, true,
   '维护所辖知识库、创建版本与补充原件底稿（拥有 can_view_source），但不可跳过独立审批直接发布。'),
  ('app_admin_sun', '孙浩（应用管理员）', '数字化应用组', 'APP_ADMIN', 'app_admin',
   'APP-FIN-RECON,APP-CUST-QST', '', false, true,
   '管理模板映射、核对规则、模型绑定、应用发布/暂停；不可查看业务文件正文、不可更改用户权限或代替最终确认。'),
  ('sys_admin_lin', '林涛（系统管理员）', '信息化部', 'SYS_ADMIN', 'sys_admin,auditors',
   '', '', false, true,
   'P01/T17 典型角色：管理组织、角色权限（含 OpenFGA 授/撤权）、数据策略与审计日志；默认不可读取业务任务正文与生产原件！')
ON CONFLICT (user_id) DO UPDATE SET active = EXCLUDED.active;

-- 16. Task Deliveries: none yet, tasks get theirs through the action finalizeTaskDelivery
CREATE TABLE IF NOT EXISTS public.ea_task_deliveries (
  delivery_id         TEXT PRIMARY KEY,
  task_id             TEXT,
  version_label       TEXT,
  delivery_kind       TEXT,
  file_attachment_id  TEXT,
  file_name           TEXT,
  has_unresolved_gaps BOOLEAN,
  report_banner       TEXT,
  summary_metrics     TEXT,
  confirmed_by        TEXT,
  created_by          TEXT,
  created_at          TEXT,
  is_locked           BOOLEAN,
  is_expired          BOOLEAN,
  fallback_used       BOOLEAN
);

-- 17. Target of the write-back sink knowledgePortalSync
CREATE TABLE IF NOT EXISTS public.knowledge_portal_entries (
  entry_id       TEXT PRIMARY KEY,
  question       TEXT,
  entity_code    TEXT,
  answer_zh      TEXT,
  answer_en      TEXT,
  status         TEXT,
  version_number BIGINT,
  effective_to   TEXT
);
