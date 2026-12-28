import { Intent, Tag } from "./LedgerPrimitives";

export function TaskStatusTag({ status }: { status: string }) {
  const map: Record<string, { label: string; intent: Intent }> = {
    DRAFT: { label: "草稿", intent: Intent.NONE },
    QUEUED: { label: "排队中", intent: Intent.PRIMARY },
    RUNNING: { label: "执行中", intent: Intent.PRIMARY },
    NEEDS_INPUT: { label: "待补充", intent: Intent.WARNING },
    PENDING_REVIEW: { label: "待审核", intent: Intent.WARNING },
    COMPLETED: { label: "已完成", intent: Intent.SUCCESS },
    FAILED: { label: "执行失败", intent: Intent.DANGER },
    CANCELLED: { label: "已取消", intent: Intent.NONE },
  };
  const m = map[status] ?? { label: status, intent: Intent.NONE };
  return (
    <Tag minimal intent={m.intent}>
      {m.label}
    </Tag>
  );
}

export function ReconConclusionTag({ conclusion }: { conclusion: string }) {
  const map: Record<string, { label: string; intent: Intent }> = {
    MATCHED: { label: "一致 (MATCHED)", intent: Intent.SUCCESS },
    QTY_DIFF: { label: "数量差异", intent: Intent.DANGER },
    SUSPECTED_MISSING: { label: "疑似漏填", intent: Intent.DANGER },
    UNABLE_TO_RECONCILE: { label: "无法核对", intent: Intent.WARNING },
    CONSUMPTION_ONLY: { label: "仅耗用有记录", intent: Intent.WARNING },
  };
  const m = map[conclusion] ?? { label: conclusion, intent: Intent.NONE };
  return (
    <Tag minimal intent={m.intent}>
      {m.label}
    </Tag>
  );
}

export function ReviewStatusTag({ status }: { status: string }) {
  const map: Record<string, { label: string; intent: Intent }> = {
    PENDING: { label: "待审", intent: Intent.NONE },
    CONFIRMED: { label: "已确认", intent: Intent.SUCCESS },
    MODIFIED: { label: "人工修订", intent: Intent.PRIMARY },
    RETURNED: { label: "已退回", intent: Intent.DANGER },
    NEEDS_RECHECK: { label: "待复核", intent: Intent.WARNING },
  };
  const m = map[status] ?? { label: status, intent: Intent.NONE };
  return (
    <Tag minimal intent={m.intent}>
      {m.label}
    </Tag>
  );
}

export function MatchStatusTag({ status }: { status: string }) {
  const map: Record<string, { label: string; intent: Intent }> = {
    AUTO_FILLED: { label: "已匹配标准答案", intent: Intent.SUCCESS },
    CELL_BLOCKED: { label: "单元格受保护/禁写", intent: Intent.WARNING },
    MISSING_TRANSLATION: { label: "缺核准译文·留空", intent: Intent.WARNING },
    EXPIRED: { label: "命中失效知识·禁填", intent: Intent.DANGER },
    EXPIRED_KNOWLEDGE: { label: "命中失效知识·禁填", intent: Intent.DANGER },
    CONFLICT: { label: "口径冲突·待人工", intent: Intent.DANGER },
    CONFLICT_CANDIDATES: { label: "口径冲突·待人工", intent: Intent.DANGER },
    ENTITY_MISMATCH: { label: "主体不符·禁套用", intent: Intent.DANGER },
    UNMATCHED: { label: "无匹配·待补充", intent: Intent.NONE },
  };
  const m = map[status] ?? { label: status, intent: Intent.NONE };
  return (
    <Tag minimal intent={m.intent}>
      {m.label}
    </Tag>
  );
}

export function DataLevelTag({ level }: { level: string }) {
  const map: Record<string, { label: string; intent: Intent }> = {
    L1_PUBLIC: { label: "L1 公开", intent: Intent.SUCCESS },
    L2_INTERNAL: { label: "L2 内部一般", intent: Intent.PRIMARY },
    L3_SENSITIVE: { label: "L3 敏感·仅内网", intent: Intent.WARNING },
    L4_CORE: { label: "L4 核心机密·禁入智能体", intent: Intent.DANGER },
  };
  const m = map[level] ?? { label: level, intent: Intent.NONE };
  return (
    <Tag minimal intent={m.intent}>
      {m.label}
    </Tag>
  );
}

export function RoleBadge({ role }: { role: string }) {
  const map: Record<string, { label: string; intent: Intent }> = {
    BUSINESS_USER: { label: "业务使用人", intent: Intent.PRIMARY },
    COLLABORATOR: { label: "协作接收人", intent: Intent.WARNING },
    REVIEWER: { label: "业务审核人", intent: Intent.SUCCESS },
    KNOWLEDGE_ADMIN: { label: "知识管理员", intent: Intent.PRIMARY },
    APP_ADMIN: { label: "应用管理员", intent: Intent.NONE },
    SYS_ADMIN: { label: "系统管理员", intent: Intent.DANGER },
  };
  const m = map[role] ?? { label: role, intent: Intent.NONE };
  return (
    <Tag minimal intent={m.intent}>
      {m.label}
    </Tag>
  );
}
