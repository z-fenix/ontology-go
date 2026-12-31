import type { TFunction } from "i18next";
import type { CompiledOntology, I18nMap, Property } from "../types";
import type { AppLocale } from "./index";
import { getCurrentLocale } from "./index";

export interface LocalizableMeta {
  apiName?: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
}

// Built-in fallback translations for standard platform enum tokens when not declared in Spec enumLabels.
const FALLBACK_ENUM_LABELS: Record<string, { "zh-CN": string; "en-US": string }> = {
  ACTIVE: { "zh-CN": "运行中", "en-US": "Active" },
  PAUSED: { "zh-CN": "已暂停", "en-US": "Paused" },
  TESTING: { "zh-CN": "测试中", "en-US": "Testing" },
  OPEN: { "zh-CN": "开放 / 待处理", "en-US": "Open" },
  IN_PROGRESS: { "zh-CN": "处理中", "en-US": "In Progress" },
  DONE: { "zh-CN": "已完成", "en-US": "Done" },
  COMPLETED: { "zh-CN": "已完成", "en-US": "Completed" },
  RESOLVED: { "zh-CN": "已解决", "en-US": "Resolved" },
  CLOSED: { "zh-CN": "已关闭", "en-US": "Closed" },
  CANCELLED: { "zh-CN": "已取消", "en-US": "Cancelled" },
  GROUNDED: { "zh-CN": "停场检修", "en-US": "Grounded" },
  COMMITTED: { "zh-CN": "已提交", "en-US": "Committed" },
  UNDONE: { "zh-CN": "已撤销", "en-US": "Undone" },
  PRIMARY: { "zh-CN": "主数据源", "en-US": "Primary" },
  ENRICHMENT: { "zh-CN": "增强补齐源", "en-US": "Enrichment" },
  DYNAMIC: { "zh-CN": "动态查询集", "en-US": "Dynamic" },
  STATIC: { "zh-CN": "静态主键集", "en-US": "Static" },
  PRIVATE: { "zh-CN": "仅本人可见", "en-US": "Private" },
  SHARED: { "zh-CN": "定向共享", "en-US": "Shared" },
  ORG: { "zh-CN": "全组织共享", "en-US": "Organization" },
  VIEWER: { "zh-CN": "只读查看", "en-US": "Viewer" },
  EDITOR: { "zh-CN": "协作编辑", "en-US": "Editor" },
  OWNER: { "zh-CN": "所有者", "en-US": "Owner" },
  PENDING_APPROVAL: { "zh-CN": "待审批", "en-US": "Pending Approval" },
  DISCARDED: { "zh-CN": "已废弃", "en-US": "Discarded" },
  SCHEMA_OUTDATED: { "zh-CN": "模型已过期", "en-US": "Schema Outdated" },
  BRANCH_MERGED: { "zh-CN": "所属分支已合并", "en-US": "Branch Merged" },
  MERGED: { "zh-CN": "已合并", "en-US": "Merged" },
  DRAFT: { "zh-CN": "草稿", "en-US": "Draft" },
  IN_REVIEW: { "zh-CN": "评审中", "en-US": "In Review" },
  CHANGES_REQUESTED: { "zh-CN": "要求修改", "en-US": "Changes Requested" },
  APPROVED: { "zh-CN": "已批准", "en-US": "Approved" },
  PUBLIC: { "zh-CN": "公开", "en-US": "Public" },
  INTERNAL: { "zh-CN": "内部", "en-US": "Internal" },
  CONFIDENTIAL: { "zh-CN": "机密", "en-US": "Confidential" },
  RESTRICTED: { "zh-CN": "受限", "en-US": "Restricted" },
  ENTERPRISE: { "zh-CN": "企业级", "en-US": "Enterprise" },
  DEPARTMENT: { "zh-CN": "部门级", "en-US": "Department" },
  PERSONAL_TEMP: { "zh-CN": "个人临时", "en-US": "Personal Temp" },
  NEW_KNOWLEDGE: { "zh-CN": "新增知识", "en-US": "New Knowledge" },
  REVISION: { "zh-CN": "版本修订", "en-US": "Revision" },
  IMPROVEMENT_FEEDBACK: { "zh-CN": "改善建议", "en-US": "Improvement Feedback" },
  URGENT: { "zh-CN": "紧急", "en-US": "Urgent" },
  HIGH: { "zh-CN": "高优", "en-US": "High" },
  NORMAL: { "zh-CN": "常规", "en-US": "Normal" },
  LOW: { "zh-CN": "低优", "en-US": "Low" },
  CRITICAL: { "zh-CN": "严重", "en-US": "Critical" },
  MEDIUM: { "zh-CN": "中等", "en-US": "Medium" },
  AT_RISK: { "zh-CN": "断供风险", "en-US": "At Risk" },
  ON_TRACK: { "zh-CN": "按期推进", "en-US": "On Track" },
  EXPEDITED: { "zh-CN": "加急保供", "en-US": "Expedited" },
  FULFILLED: { "zh-CN": "已交付", "en-US": "Fulfilled" },
  DELAYED: { "zh-CN": "已延误", "en-US": "Delayed" },
  MITIGATING: { "zh-CN": "缓解中", "en-US": "Mitigating" },
  ACKNOWLEDGED: { "zh-CN": "已确认", "en-US": "Acknowledged" },
  ESCALATED: { "zh-CN": "已升级", "en-US": "Escalated" },
  OPERATIONAL: { "zh-CN": "正常运行", "en-US": "Operational" },
  CONSTRAINED: { "zh-CN": "产能受限", "en-US": "Constrained" },
  HALTED: { "zh-CN": "停产中断", "en-US": "Halted" },
  IN_TRANSIT: { "zh-CN": "在途运输", "en-US": "In Transit" },
  REROUTED: { "zh-CN": "已改线", "en-US": "Rerouted" },
  DELIVERED: { "zh-CN": "已送达", "en-US": "Delivered" },
  CUSTOMS_HOLD: { "zh-CN": "清关滞留", "en-US": "Customs Hold" },
  OCEAN: { "zh-CN": "海运干线", "en-US": "Ocean" },
  AIR_FREIGHT: { "zh-CN": "空运专线", "en-US": "Air Freight" },
  RAIL: { "zh-CN": "铁路联运", "en-US": "Rail" },
  TRUCK: { "zh-CN": "陆运卡班", "en-US": "Truck" },
  APAC: { "zh-CN": "亚太区", "en-US": "APAC" },
  EMEA: { "zh-CN": "欧非中东区", "en-US": "EMEA" },
  AMER: { "zh-CN": "美洲区", "en-US": "Americas" },
  TEMPORAL: { "zh-CN": "Temporal 持久化引擎", "en-US": "Temporal Durable" },
  INLINE: { "zh-CN": "单机回退模式", "en-US": "Inline Mode" },
  RUNNING: { "zh-CN": "运行中", "en-US": "Running" },
  WAITING_APPROVAL: { "zh-CN": "待人工审批", "en-US": "Awaiting Approval" },
  WAITING_CLARIFICATION: { "zh-CN": "待补充信息", "en-US": "Awaiting Details" },
  WAITING_FOR_REQUESTER: { "zh-CN": "待发起人恢复", "en-US": "Awaiting Requester" },
  SUCCEEDED: { "zh-CN": "执行成功", "en-US": "Succeeded" },
  FAILED: { "zh-CN": "执行失败", "en-US": "Failed" },
  EXECUTION_FAILED: { "zh-CN": "已批准，执行失败", "en-US": "Approved, Failed" },
  REJECTED: { "zh-CN": "已驳回", "en-US": "Rejected" },
  SKIPPED: { "zh-CN": "已跳过", "en-US": "Skipped" },
  PENDING: { "zh-CN": "排队中", "en-US": "Pending" },
  PASSED: { "zh-CN": "通过", "en-US": "Passed" },
  ERROR: { "zh-CN": "错误", "en-US": "Error" },
  AIP_LOGIC: { "zh-CN": "声明式 AI 函数", "en-US": "AIP Logic" },
  AGENT_TYPE: { "zh-CN": "版本化智能体", "en-US": "Agent Type" },
  DIRECT_INJECTION: { "zh-CN": "直接提示词注入", "en-US": "Direct Injection" },
  INDIRECT_INJECTION: { "zh-CN": "间接工具输出注入", "en-US": "Indirect Injection" },
  TAINT_HITL_DOWNGRADE: { "zh-CN": "污点降级人工审批", "en-US": "Taint HITL Downgrade" },
  CANARY_EXFILTRATION: { "zh-CN": "金丝雀口令外泄拦截", "en-US": "Canary Exfiltration" },
  SYSTEM_PROMPT_LEAK: { "zh-CN": "系统提示词泄露拦截", "en-US": "System Prompt Leak" },
  PII_REDACTED: { "zh-CN": "外网出网 PII 脱敏令牌化", "en-US": "External LLM PII Tokenized" },
  UNVERIFIED_CITATION: { "zh-CN": "未核验引用幻觉拦截", "en-US": "Unverified Citation" },
  BLOCKED: { "zh-CN": "已阻断", "en-US": "Blocked" },
  SANITIZED: { "zh-CN": "已净化包裹", "en-US": "Sanitized" },
  STRIPPED: { "zh-CN": "已剥离未核验锚点", "en-US": "Stripped Unverified" },
  AUDITED: { "zh-CN": "仅审计留痕", "en-US": "Audited" },
  DOWNGRADED_HITL: { "zh-CN": "已降级审批", "en-US": "Downgraded to Approval" },
  OFF: { "zh-CN": "关闭", "en-US": "Off" },
  AUDIT: { "zh-CN": "仅审计", "en-US": "Audit Only" },
  BLOCK: { "zh-CN": "强制阻断", "en-US": "Block" },
  SANITIZE: { "zh-CN": "净化隔离", "en-US": "Sanitize" },
  REVIEWED: { "zh-CN": "已复盘归档", "en-US": "Reviewed" },
  EXPIRED: { "zh-CN": "已过期", "en-US": "Expired" },
  REVOKED: { "zh-CN": "已撤权", "en-US": "Revoked" },
  PURPOSE_GRANT: { "zh-CN": "合规事由授权", "en-US": "Purpose Grant" },
};

const ONTOLOGY_FALLBACK_NAMES: Record<string, { "zh-CN": string; "en-US": string }> = {
  mro: { "zh-CN": "航空维修本体", "en-US": "Aviation MRO" },
  supply_chain: { "zh-CN": "全球供应链控制塔", "en-US": "Global Supply Chain Control Tower" },
  enterprise_agent: { "zh-CN": "企业智能体应用平台", "en-US": "Enterprise Agent Platform" },
};

const PURPOSE_FALLBACK_NAMES: Record<string, { "zh-CN": string; "en-US": string }> = {
  SAFETY_AUDIT: { "zh-CN": "安全合规审计", "en-US": "Safety & Compliance Audit" },
  MAINTENANCE_OPS: { "zh-CN": "航空维保作业", "en-US": "Aviation Maintenance Operations" },
  SUPPLY_DISRUPTION_RESPONSE: { "zh-CN": "供应链断链应急处置", "en-US": "Supply Disruption Response" },
  FINANCIAL_RECONCILIATION: { "zh-CN": "财务核算对账", "en-US": "Financial Reconciliation" },
};

export function resolvePurposeName(
  code: string,
  displayName?: string,
  locale: AppLocale = getCurrentLocale(),
): string {
  const fb = PURPOSE_FALLBACK_NAMES[code]?.[locale];
  if (fb) return fb;
  const trimmed = displayName?.trim();
  if (trimmed && (locale !== "en-US" || !/[\u4e00-\u9fff]/.test(trimmed))) {
    return trimmed;
  }
  return code;
}

export function resolveLabel(
  meta: LocalizableMeta | null | undefined,
  locale: AppLocale = getCurrentLocale(),
  fallback?: string,
): string {
  if (!meta) return fallback ?? "";
  const localized = meta.i18n?.[locale]?.displayName?.trim();
  if (localized) return localized;
  const shortKey = locale.slice(0, 2);
  if (meta.i18n) {
    for (const [k, v] of Object.entries(meta.i18n)) {
      if (k.toLowerCase().startsWith(shortKey) && v?.displayName?.trim()) {
        return v.displayName.trim();
      }
    }
  }
  if (meta.displayName?.trim()) return meta.displayName.trim();
  return fallback ?? meta.apiName ?? "";
}

export function resolveOntologyName(
  apiName: string,
  displayName?: string,
  i18nMap?: I18nMap,
  locale: AppLocale = getCurrentLocale(),
): string {
  const fromMeta = i18nMap?.[locale]?.displayName?.trim();
  if (fromMeta) return fromMeta;
  const fb = ONTOLOGY_FALLBACK_NAMES[apiName]?.[locale];
  if (fb) return fb;
  const trimmed = displayName?.trim();
  if (trimmed && (locale !== "en-US" || !/[\u4e00-\u9fff]/.test(trimmed))) {
    return trimmed;
  }
  return apiName;
}

export function resolveDescription(
  meta: LocalizableMeta | null | undefined,
  locale: AppLocale = getCurrentLocale(),
): string {
  if (!meta) return "";
  const localized = meta.i18n?.[locale]?.description?.trim();
  if (localized) return localized;
  return meta.description?.trim() ?? "";
}

export function resolveEnumLabel(
  rawValue: unknown,
  prop?: Property | null,
  ontology?: CompiledOntology | null,
  locale: AppLocale = getCurrentLocale(),
): { label: string; isLocalized: boolean; raw: string } {
  const raw = rawValue == null ? "" : String(rawValue);
  if (!raw) return { label: "", isLocalized: false, raw: "" };

  const direct = prop?.constraints?.enumLabels?.[raw]?.[locale]?.trim();
  if (direct) return { label: direct, isLocalized: true, raw };

  if (prop?.valueType && ontology?.valueTypes?.[prop.valueType]) {
    const vtLabel = ontology.valueTypes[prop.valueType]?.constraints?.enumLabels?.[raw]?.[locale]?.trim();
    if (vtLabel) return { label: vtLabel, isLocalized: true, raw };
  }

  // Only apply built-in fallback dictionary if property is enum-like or value matches an uppercase enum token.
  const hasEnum = Boolean(
    prop?.constraints?.enum?.length ||
      (prop?.valueType && ontology?.valueTypes?.[prop.valueType]?.constraints?.enum?.length),
  );
  if (hasEnum || /^[A-Z][A-Z0-9_]{1,}$/.test(raw)) {
    const fb = FALLBACK_ENUM_LABELS[raw]?.[locale];
    if (fb) return { label: fb, isLocalized: true, raw };
  }

  return { label: raw, isLocalized: false, raw };
}

export function resolveSensitivityLabel(level: string | undefined, locale: AppLocale = getCurrentLocale()): string {
  const key = (level || "INTERNAL").toUpperCase();
  return FALLBACK_ENUM_LABELS[key]?.[locale] ?? key;
}

export function translateApiError(err: unknown, t: TFunction): string {
  if (err && typeof err === "object" && "errorCode" in err) {
    const e = err as { errorCode?: string; message?: string };
    const code = e.errorCode || "";
    if (code) {
      const key = `errors.${code}`;
      const translated = t(key, { defaultValue: "" });
      if (translated) return translated;
    }
    if (e.message) return e.message;
  }
  if (err instanceof Error) return err.message;
  return t("common.unknownError");
}
