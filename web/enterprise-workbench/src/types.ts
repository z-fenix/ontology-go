export interface ObjectView<P = Record<string, unknown>> {
  type: string;
  pk: string;
  rid: string;
  version: number;
  properties: P;
  __redacted?: string[];
}

export interface Persona {
  userId: string;
  displayName: string;
  department: string;
  role: "BUSINESS_USER" | "COLLABORATOR" | "REVIEWER" | "KNOWLEDGE_ADMIN" | "APP_ADMIN" | "SYS_ADMIN";
  groups: string;
  canAccessAdmin: boolean;
  summary: string;
  accessToken?: string;
}

export const PERSONAS: Persona[] = [
  {
    userId: "finance_zhang",
    displayName: "张敏 · 财务经办人",
    department: "财务部",
    role: "BUSINESS_USER",
    groups: "finance",
    canAccessAdmin: false,
    summary: "财务核对助手经办人；可发起/查看本人任务、核实差异，不可越级最终锁版或查看他人任务。",
  },
  {
    userId: "sales_li",
    displayName: "李婷 · 问卷经办人",
    department: "美加医康",
    role: "BUSINESS_USER",
    groups: "sales",
    canAccessAdmin: false,
    summary: "P02 典型身份：可引用已批准答案与来源说明，但生产底稿原件受 OpenFGA + RESTRICTED 自动脱敏且禁止下载。",
  },
  {
    userId: "collab_wang",
    displayName: "王磊 · 协作接收人",
    department: "质量管理部",
    role: "COLLABORATOR",
    groups: "qa",
    canAccessAdmin: false,
    summary: "C01/T14 典型身份：仅可见分派给自己的单题 Q02 及必要上下文，严禁浏览整份问卷或其他历史任务。",
  },
  {
    userId: "reviewer_chen",
    displayName: "陈静 · 业务审核人",
    department: "内控与质量审核组",
    role: "REVIEWER",
    groups: "finance,approvers",
    canAccessAdmin: true,
    summary: "授权复核双试点任务、执行 R01 批量确认、正式锁定交付与独立审批知识发布（PROP-001）。",
  },
  {
    userId: "kb_admin_zhao",
    displayName: "赵明 · 知识管理员",
    department: "美加医康质量中心",
    role: "KNOWLEDGE_ADMIN",
    groups: "kb_admin",
    canAccessAdmin: true,
    summary: "维护所辖企业/部门库、查看与下载生产原件底稿（can_view_source），但不可跳过审批直接发布对外口径。",
  },
  {
    userId: "app_admin_sun",
    displayName: "孙浩 · 应用管理员",
    department: "数字化应用组",
    role: "APP_ADMIN",
    groups: "app_admin",
    canAccessAdmin: true,
    summary: "配置应用发布/暂停、模板映射、核对规则与模型绑定；不可查看业务文件正文或更改用户权限。",
  },
  {
    userId: "sys_admin_lin",
    displayName: "林涛 · 系统管理员",
    department: "信息化部",
    role: "SYS_ADMIN",
    groups: "sys_admin,auditors",
    canAccessAdmin: true,
    summary: "P01/T17 典型身份：管理 OpenFGA 实时授/撤权、数据保留策略与审计记录；默认不可读取业务任务正文与生产原件。",
  },
];

export interface WorkbenchAppProps {
  appId: string;
  appName: string;
  category: "FINANCE_RECON" | "QUESTIONNAIRE";
  description: string;
  ownerDept: string;
  ownerName: string;
  versionLabel: string;
  status: "ACTIVE" | "PAUSED" | "TESTING";
  dataClassification: string;
  dataPolicySummary?: string;
  modelBindingId?: string;
  sampleHint?: string;
  favoriteCount?: number;
  taskCount?: number;
}

export interface WorkbenchTaskProps {
  taskId: string;
  title: string;
  appId: string;
  appName?: string;
  taskType: "FINANCE_RECON" | "QUESTIONNAIRE";
  status: "DRAFT" | "QUEUED" | "RUNNING" | "NEEDS_INPUT" | "PENDING_REVIEW" | "COMPLETED" | "FAILED" | "CANCELLED";
  period?: string;
  entityCode?: string;
  targetLang?: string;
  dataClassification: string;
  department: string;
  ownerId: string;
  reviewerId?: string;
  ruleId?: string;
  ruleVersion?: number;
  templateId?: string;
  templateVersion?: number;
  modelBindingId?: string;
  kbIds?: string;
  sourceAttachmentId?: string;
  currentStep?: string;
  processedCount?: number;
  totalCount?: number;
  failureReason?: string;
  recoveryHint?: string;
  sourceTaskId?: string;
  revisionNumber?: number;
  lockedBy?: string;
  lockedAt?: string;
  retentionExpiresAt?: string;
  attachmentExpired?: boolean;
  scopeSummary?: { workshops?: string; missingFiles?: string; environmentNote?: string; externalCallUsed?: boolean };
  costSummary?: { runCount?: number; retryCount?: number; totalCostCny?: number; savedMinutes?: number };
}

export interface ReconItemProps {
  itemId: string;
  taskId: string;
  period: string;
  workshop: string;
  productCode: string;
  batchNo: string;
  inboundQty?: number | null;
  inboundUnit?: string;
  consumptionQty?: number | null;
  consumptionUnit?: string;
  diffQty?: number | null;
  conclusion: "MATCHED" | "QTY_DIFF" | "SUSPECTED_MISSING" | "UNABLE_TO_RECONCILE" | "CONSUMPTION_ONLY";
  reasonDetail: string;
  reviewStatus: "PENDING" | "CONFIRMED" | "RETURNED" | "NEEDS_RECHECK";
  reviewerId?: string;
  dispositionNote?: string;
  ruleVersion: number;
  inboundLineCount?: number;
  consumptionLineCount?: number;
  sourceTrace?: { inboundDetail?: string; consumptionDetail?: string; calcFormula?: string; rawNote?: string };
}

export interface QuestionItemProps {
  itemId: string;
  taskId: string;
  sheetName: string;
  questionNo: string;
  questionCell: string;
  answerCell: string;
  questionText: string;
  targetLang: string;
  entityCode: string;
  existingCellValue?: string;
  hasFormula?: boolean;
  isProtected?: boolean;
  isMerged?: boolean;
  prefillAnswer?: string;
  currentAnswer?: string;
  matchedEntryId?: string;
  matchedEntryVersion?: number;
  sourceCitation?: string;
  matchStatus: string;
  matchReason?: string;
  reviewStatus: string;
  assignedCollaboratorId?: string;
  collaboratorReply?: string;
  collaboratorEvidence?: string;
  reviewerId?: string;
  editedBy?: string;
  editReason?: string;
  writebackMode: string;
}

export interface KnowledgeBaseProps {
  kbId: string;
  kbName: string;
  tier: string;
  ownerDept: string;
  maintainerId: string;
  reviewerId: string;
  visibleScope: string;
  applicableEntities?: string;
  updateCadence?: string;
  entryCount?: number;
  publishedEntryCount?: number;
}

export interface KnowledgeEntryProps {
  entryId: string;
  kbId: string;
  kbName?: string;
  standardQuestion: string;
  aliases?: string;
  entityCode: string;
  productScope: string;
  approvedZh?: string;
  approvedEn?: string;
  sourceSummary: string;
  sourceAttachmentId?: string | null;
  ownerDept: string;
  maintainerId: string;
  reviewerId: string;
  visibleScope: string;
  allowExternal: boolean;
  effectiveFrom: string;
  effectiveTo: string;
  status: string;
  versionNumber: number;
  previousEntryId?: string;
  updateReason?: string;
}

export interface CollaborationProps {
  collabId: string;
  taskId: string;
  questionItemId: string;
  questionNo: string;
  questionSummary: string;
  sharedPreview: string;
  requesterId: string;
  assigneeId: string;
  assigneeDept: string;
  status: string;
  replyText?: string;
  evidenceNote?: string;
  returnReason?: string;
  createdAt?: string;
}

export interface ProposalProps {
  proposalId: string;
  proposalKind: string;
  kbId: string;
  targetEntryId?: string;
  sourceTaskId?: string;
  sourceItemId?: string;
  standardQuestion: string;
  entityCode: string;
  proposedZh?: string;
  proposedEn?: string;
  sourceSummary?: string;
  proposerId: string;
  reviewerId?: string;
  status: string;
  reviewComment?: string;
  createdAt?: string;
}

export interface DeliveryProps {
  deliveryId: string;
  taskId: string;
  versionLabel: string;
  deliveryKind: "DRAFT" | "OFFICIAL";
  fileAttachmentId?: string;
  fileName: string;
  hasUnresolvedGaps: boolean;
  reportBanner: string;
  summaryMetrics?: string;
  confirmedBy?: string;
  createdBy: string;
  createdAt?: string;
  isLocked?: boolean;
  fallbackUsed?: boolean;
}

export interface NotificationProps {
  noticeId: string;
  recipientId: string;
  category: string;
  title: string;
  body: string;
  targetType: string;
  targetPk: string;
  isRead: boolean;
  createdAt?: string;
}

export interface PlatformMetricsOutput {
  totalTasks: number;
  completedTasks: number;
  pendingReviewTasks: number;
  failedOrCancelledTasks: number;
  reconMatchedCount: number;
  reconExceptionCount: number;
  reconUnableCount: number;
  questionnaireTotal: number;
  questionnaireAutoFilled: number;
  questionnaireCoveragePct: number;
  expiredKnowledgeCount: number;
  openProposalsCount: number;
  totalCostCny: number;
  avgCostPerEffectiveTask: number;
  totalRetryRuns: number;
}
