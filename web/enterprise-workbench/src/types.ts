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
