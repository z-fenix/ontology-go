// Metadata-driven Ontology Console types matching Go JSON tags across internal/spec,
// internal/oms, internal/query, and internal/action.

export type BaseType =
  | "string"
  | "uuid"
  | "integer"
  | "long"
  | "double"
  | "decimal"
  | "boolean"
  | "date"
  | "timestamp"
  | "geopoint"
  | "vector"
  | "attachment"
  | "timeseries"
  | "array"
  | "struct";

export interface LocalizedText {
  displayName?: string;
  description?: string;
}

export type I18nMap = Record<string, LocalizedText>;

export type PKStrategyKind = "manual" | "uuidv7" | "ulid" | "snowflake" | "codeRule";

export interface PrimaryKeyStrategy {
  strategy: PKStrategyKind;
  codeRule?: string;
}

export interface CodeSegment {
  kind: "const" | "field" | "date" | "seq" | "rand" | "checksum" | string;
  value?: string;
  field?: string;
  default?: string;
  upper?: boolean;
  maxLen?: number;
  format?: string;
  width?: number;
  step?: number;
  start?: number;
}

export interface CodeRule {
  ontology?: string;
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  resetPolicy: "NEVER" | "DAILY" | "MONTHLY" | "YEARLY" | string;
  timezone?: string;
  scopeFields?: string[];
  segments: CodeSegment[];
  enabled?: boolean;
  source?: string;
  updatedBy?: string;
  updatedAt?: string;
}

export interface CodeRuleUsage {
  objectType: string;
  property: string;
  primaryKey: boolean;
}

export interface SequenceWatermark {
  ontology: string;
  ruleName: string;
  scopeKey: string;
  periodKey: string;
  currentVal: number;
  updatedAt: string;
}

export interface CodeRuleView extends CodeRule {
  usedBy: CodeRuleUsage[];
  watermarks: SequenceWatermark[];
}

export interface CodeAllocateResult {
  code: string;
  ruleName: string;
  scopeKey: string;
  periodKey: string;
  seqVal?: number;
  preview?: boolean;
}

export interface TypeRef {
  base: BaseType;
  dim?: number;
  precision?: number;
  scale?: number;
  elem?: TypeRef;
}

export interface Constraints {
  regex?: string;
  enum?: string[];
  enumLabels?: Record<string, Record<string, string>>;
  min?: number;
  max?: number;
  minLength?: number;
  maxLength?: number;
}

export interface StructField {
  apiName: string;
  type: TypeRef;
  required?: boolean;
  valueType?: string;
  constraints?: Constraints;
  fields?: Record<string, StructField>;
  fieldOrder?: string[];
}

export interface DerivedSpec {
  select?: { link: string; property: string };
  aggregate?: { link: string; op: string; property?: string; where?: { field: string; eq?: unknown; in?: unknown[] } };
  expr?: { op: string; args: unknown[] };
}

export interface Property {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  type: TypeRef;
  required?: boolean;
  unique?: boolean;
  codeRule?: string;
  valueType?: string;
  sharedProperty?: string;
  constraints?: Constraints;
  sensitivity?: "PUBLIC" | "INTERNAL" | "CONFIDENTIAL" | "RESTRICTED" | string;
  markings?: string[];
  visibleToRelation?: string;
  derivedFrom?: string;
  derived?: DerivedSpec;
  fields?: Record<string, StructField>;
  fieldOrder?: string[];
  timeseries?: {
    connector?: string;
    endpoint?: string;
    table?: string;
    functionRef?: string;
    defaultUnit?: string;
    defaultInterval?: string;
  };
}

export interface Datasource {
  connector: string;
  table: string;
  mode?: "MATERIALIZED" | "VIRTUAL" | string;
  endpoint?: string;
  itemsPath?: string;
  timestampColumn?: string;
  conflictStrategy?: string;
  columnMapping?: Record<string, string>;
}

export interface AuthzConfig {
  fgaType: string;
  tuples?: Array<{ relation: string; user: string }>;
}

export interface SearchConfig {
  enabled: boolean;
  textFields?: string[];
}

export interface ObjectType {
  rid?: string;
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  primaryKey: string;
  primaryKeyStrategy?: PrimaryKeyStrategy;
  titleProperty?: string;
  implements?: string[];
  tenantScope?: "TENANT_ISOLATED" | "SHARED" | string;
  markings?: string[];
  properties: Record<string, Property>;
  propertyOrder: string[];
  datasource?: Datasource;
  authz?: AuthzConfig;
  search?: SearchConfig;
  virtual?: { kind: string; actionType?: string };
}

export interface LinkSide {
  objectType: string;
  apiName: string;
  cardinality: "ONE" | "MANY";
}

export interface LinkType {
  rid?: string;
  apiName: string;
  displayName?: string;
  i18n?: I18nMap;
  from: LinkSide;
  to: LinkSide;
  foreignKey?: { on: string; property: string };
  joinTable?: { connector: string; table: string; fromColumn: string; toColumn: string; columnMapping?: Record<string, string> };
  properties?: Record<string, Property>;
  propertyOrder?: string[];
  virtual?: { kind: string; actionType?: string };
}

export interface InterfaceType {
  rid?: string;
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  extends?: string[];
  properties: Record<string, Property>;
  propertyOrder: string[];
  links?: Array<{ apiName: string; target: string; cardinality: string }>;
}

export interface ValueType {
  apiName: string;
  baseType: BaseType;
  constraints?: Constraints;
}

export interface ParamOptionsFrom {
  objectType: string;
  valueField?: string;
  labelField?: string;
  filter?: Record<string, string>;
}

export interface ActionParam {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  type: { kind: "primitive" | "scalar" | "objectRef" | "objectRefList" | string; base?: BaseType; objectType?: string; interface?: string };
  required: boolean;
  default?: unknown;
  valueType?: string;
  constraints?: Constraints;
  visibleWhen?: string;
  optionsFrom?: ParamOptionsFrom;
}

export interface ApprovalStage {
  name: string;
  displayName?: string;
  mode?: "ANY" | "ALL" | string;
  requiredApprovals?: number;
  approverGroups?: string[];
  approverRelation?: string;
  timeoutMinutes?: number;
  onTimeout?: "EXPIRE" | "ESCALATE" | string;
  escalateToGroups?: string[];
}

export interface ActionApproval {
  when?: string;
  stages: ApprovalStage[];
}

export interface ActionType {
  rid?: string;
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  actionLog?: boolean;
  parameters: Record<string, ActionParam>;
  paramOrder: string[];
  permission?: { on: string; relation: string };
  approval?: ActionApproval;
  submissionCriteria?: Array<{ expr: string; message?: string }>;
  rules?: unknown[];
  function?: { runtime: string; ref: string; webhooks?: string[] };
  sideEffects?: Array<{ webhook?: string; mode?: string; notifyTo?: string[] }>;
  ai?: { exposeToAgents?: boolean; requireHumanConfirmation?: boolean; agentHint?: string };
}

export interface FunctionDataType {
  kind: "value" | "objectRef" | "objectRefList" | "objectSet";
  value?: TypeRef;
  objectType?: string;
  interface?: string;
}

export interface FunctionParam {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  type: FunctionDataType;
  required: boolean;
  default?: unknown;
  valueType?: string;
  constraints?: Constraints;
  fields?: Record<string, StructField>;
  fieldOrder?: string[];
}

export interface LLMFunctionSpec {
  model?: { provider?: string; name?: string; temperature?: number; maxTokens?: number };
  prompt: { system?: string; template: string; contextMaxHops?: number; contextMaxTokens?: number };
  allowedTools?: string[];
  outputSchema?: Record<string, unknown>;
  maxRetries?: number;
  promptVersion?: string;
}

export interface FunctionType {
  rid?: string;
  apiName: string;
  kind?: "runtime" | "llm" | string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  parameters: Record<string, FunctionParam>;
  paramOrder: string[];
  output: { type: FunctionDataType; fields?: Record<string, StructField>; fieldOrder?: string[] };
  function?: { runtime: string; ref: string; webhooks?: string[] };
  expression?: string;
  llm?: LLMFunctionSpec;
  webhooks?: string[];
  ai?: { exposeToAgents?: boolean; agentHint?: string };
}

export interface AutomationType {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  enabled: boolean;
  trigger: {
    event?: { objectType: string; on: string; condition?: string; sources?: string[]; includeInitialSync?: boolean };
    schedule?: { cron: string; timezone?: string };
  };
  action: { type: string; parameters?: Record<string, string> };
}

export interface Connector {
  kind: string;
  dsnRef?: string;
  topic?: string;
  group?: string;
  bucket?: string;
  prefix?: string;
  region?: string;
}

export interface CompiledOntology {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  version: number;
  gitCommit?: string;
  checksum?: string;
  actionLogs?: boolean;
  connectors?: Record<string, Connector>;
  codeRules?: Record<string, CodeRule>;
  valueTypes?: Record<string, ValueType>;
  sharedProperties?: Record<string, Property>;
  objectTypes: Record<string, ObjectType>;
  linkTypes: Record<string, LinkType>;
  interfaceTypes?: Record<string, InterfaceType>;
  actionTypes: Record<string, ActionType>;
  functionTypes?: Record<string, FunctionType>;
  automations?: Record<string, AutomationType>;
  webhooks?: Record<string, { name: string; method: string; url: string }>;
}

export interface OntologySummary {
  apiName: string;
  displayName: string;
  activeVersion?: number | null;
  createdAt: string;
}

export interface VersionRecord {
  ontology: string;
  version: number;
  gitCommit: string;
  checksum: string;
  status: string;
  publishedBy: string;
  publishedAt: string;
}

export interface SpecChange {
  kind: string;
  path: string;
  breaking: boolean;
  detail?: string;
}

export interface VersionDiffResult {
  ontology: string;
  baseVersion: number;
  targetVersion: number;
  changeset: { changes?: SpecChange[] | null };
  uncovered?: SpecChange[];
}

export interface BranchRecord {
  ontology: string;
  name: string;
  parentBranch: string;
  baseVersion: number;
  headVersion: number;
  status: "OPEN" | "MERGED" | "CLOSED";
  mergedVersion?: number | null;
  createdBy: string;
  createdAt: string;
}

export interface AppliedMigration {
  key: string;
  type: string;
  objectType?: string;
  version: number;
  status: string;
  appliedBy: string;
  appliedAt: string;
  details?: Record<string, unknown>;
}

export interface ObjectView {
  type: string;
  pk: string;
  rid: string;
  version: number;
  markings?: string[];
  properties: Record<string, unknown>;
  __redacted?: string[];
  linkProperties?: Record<string, unknown>;
  __linkRedacted?: string[];
  score?: number;
}

export interface Page<T = ObjectView> {
  data: T[];
  nextPageToken?: string;
  ontologyVersion: number;
  visibility?: string;
  scanLimited?: boolean;
}

export interface AggregateResult {
  groups: Array<{ group?: Record<string, unknown>; metrics: Record<string, unknown> }>;
  truncated: boolean;
  ontologyVersion: number;
  visibility?: string;
}

export interface ContextResult {
  nodes: Array<{
    type: string;
    pk: string;
    rid: string;
    version: number;
    hop: number;
    title?: string;
    markings?: string[];
    properties: Record<string, unknown>;
    __redacted?: string[];
    logs?: Array<{ rid: string; pk: string; actionType?: string; status?: string; actor?: string; createdAt?: string }>;
    attachments?: Array<{ property: string; attachmentId: string; filename: string; contentType: string; sizeBytes: number; excerpt?: string }>;
  }>;
  edges: Array<{ from: { type: string; pk: string; rid?: string }; link: string; to: { type: string; pk: string; rid?: string } }>;
  citations: Array<{ rid: string; type: string; pk: string; hop: number; title?: string }>;
  markings?: string[];
  markdown: string;
  usedTokens: number;
  maxTokens: number;
  truncated: boolean;
  ontologyVersion: number;
}

export interface ObjectRef {
  type: string;
  pk: string;
}

export interface EditSummary {
  created: ObjectRef[];
  modified: ObjectRef[];
  deleted: ObjectRef[];
  links: Array<{ op: string; linkType: string; from: ObjectRef; to: ObjectRef }>;
}

export interface ApplyResult {
  actionRid?: string;
  approvalId?: string;
  approvalRid?: string;
  currentStage?: number;
  scenarioId?: string;
  status: string;
  ontologyVersion: number;
  validation?: { result: string; criteria: Array<{ index: number; passed: boolean; message?: string }> };
  edits?: EditSummary;
  promotedCodes?: Record<string, string>;
  consistencyToken?: string;
}

// ---------- Governance: Lineage, Impact, Data Health, Action Approvals, Live Watch ----------

export interface LineageNode {
  id: string;
  kind:
    | "DATASOURCE_COLUMN"
    | "OBJECT_TYPE"
    | "PROPERTY"
    | "CODE_RULE"
    | "LINK_TYPE"
    | "LINK_PROPERTY"
    | "INTERFACE_TYPE"
    | "ACTION_TYPE"
    | "FUNCTION_TYPE"
    | "AUTOMATION_TYPE"
    | "WEBHOOK"
    | string;
  label: string;
  objectType?: string;
  property?: string;
  metadata?: Record<string, string>;
}

export interface LineageEdge {
  from: string;
  to: string;
  relation: string;
}

export interface LineageResponse {
  ontology: string;
  version: number;
  node?: string;
  direction?: string;
  depth?: number;
  nodes: LineageNode[];
  edges: LineageEdge[];
}

export interface ImpactReport {
  ontology: string;
  fromVersion: number;
  toVersion?: number;
  riskLevel: "LOW" | "MEDIUM" | "HIGH" | "CRITICAL" | string;
  breakingCount: number;
  changes: SpecChange[];
  seedNodes: string[];
  impacted: Array<{ node: LineageNode; depth: number; via: string[]; sourcePath: string }>;
  impactedByKind: Record<string, string[]>;
  subgraph: { nodes: LineageNode[]; edges: LineageEdge[] };
}

export interface HealthCheckResult {
  id?: number;
  orgId: string;
  ontology: string;
  objectType: string;
  checkName: string;
  checkKind: "FRESHNESS" | "COMPLETENESS" | "REFERENTIAL_INTEGRITY" | "UNIQUENESS" | string;
  status: "HEALTHY" | "WARNING" | "UNHEALTHY" | "ERROR" | string;
  severity: "INFO" | "WARNING" | "CRITICAL" | string;
  message: string;
  observedValue?: number | null;
  thresholdValue?: number | null;
  sampleCount: number;
  details?: Record<string, unknown>;
  checkedAt: string;
}

export interface HealthAlert {
  id: string;
  orgId: string;
  ontology: string;
  objectType: string;
  checkName: string;
  checkKind: string;
  severity: string;
  status: "OPEN" | "ACKNOWLEDGED" | "RESOLVED" | string;
  message: string;
  details?: Record<string, unknown>;
  createdAt: string;
  updatedAt: string;
  resolvedAt?: string | null;
}

export interface ObjectHealthSummary {
  objectType: string;
  displayName: string;
  status: string;
  healthyCount: number;
  warningCount: number;
  unhealthyCount: number;
  checks: HealthCheckResult[];
}

export interface OntologyHealthReport {
  ontology: string;
  orgId: string;
  overallStatus: string;
  evaluatedAt: string;
  totalChecks: number;
  healthyCount: number;
  warningCount: number;
  unhealthyCount: number;
  objects: ObjectHealthSummary[];
  alerts: HealthAlert[];
}

export interface ApprovalDecision {
  id?: number;
  requestId: string;
  stageIndex: number;
  approverId: string;
  approverName?: string;
  decision: "APPROVE" | "REJECT" | "ESCALATE" | string;
  comment?: string;
  createdAt: string;
}

export interface ApprovalRequest {
  id: string;
  rid: string;
  orgId: string;
  ontology: string;
  ontologyVersion: number;
  actionType: string;
  status: "PENDING_APPROVAL" | "APPROVED" | "REJECTED" | "EXPIRED" | "APPLIED" | "CONFLICT" | "FAILED" | string;
  currentStage: number;
  stages: ApprovalStage[];
  parameters: Record<string, unknown>;
  actor: { ID?: string; id?: string; OrgID?: string; Kind?: string; Groups?: string[] };
  baselineVersions?: Record<string, number>;
  summary?: string;
  appliedActionRid?: string;
  errorMessage?: string;
  expiresAt?: string | null;
  createdAt: string;
  updatedAt: string;
  decisions: ApprovalDecision[];
}

export interface WatchDeltaEvent {
  seq: number;
  op: "CREATED" | "UPDATED" | "DELETED" | string;
  type: string;
  pk: string;
  object?: ObjectView;
}

export type ScenarioStatus = "OPEN" | "PENDING_APPROVAL" | "COMMITTED" | "DISCARDED" | "SCHEMA_OUTDATED";

export interface ScenarioMeta {
  scenarioId: string;
  ontology: string;
  baseOntologyVersion: number;
  name: string;
  description?: string;
  status: ScenarioStatus;
  createdBy: string;
  approvedBy?: string;
  commitActionRid?: string;
  createdAt: string;
  updatedAt: string;
  committedAt?: string;
}

export interface PlannedEffect {
  kind: string;
  name: string;
  mode: string;
  method?: string;
  url?: string;
  notifyTo?: string | string[];
}

export interface ScenarioStepView {
  seq: number;
  actionRid: string;
  actionType: string;
  actorId: string;
  parameters: Record<string, unknown>;
  edits: EditSummary;
  plannedEffects?: PlannedEffect[];
  createdAt: string;
}

export interface ScenarioObjectOverlay {
  objectType: string;
  objectPk: string;
  baseVersion: number;
  simVersion: number;
  op: "CREATE" | "MODIFY" | "DELETE";
  propsDelta?: Record<string, unknown>;
  fullProps?: Record<string, unknown>;
  deleted: boolean;
}

export interface ScenarioLinkOverlay {
  linkType: string;
  fromPk: string;
  toPk: string;
  op: "LINK" | "UNLINK";
}

export interface ScenarioDetail extends ScenarioMeta {
  steps: ScenarioStepView[];
  objects: ScenarioObjectOverlay[];
  links: ScenarioLinkOverlay[];
  summary: EditSummary;
  pendingEffects?: PlannedEffect[];
}

export interface OpsStatus {
  ontology: string;
  generatedAt: string;
  outbox: { headId: number; totalEvents: number };
  indexer: {
    sources: Array<{
      source: string;
      cursorTs?: string;
      cursorPk?: string;
      lastFullSync?: string;
      lastRunAt?: string;
      lastError?: string;
      stats?: Record<string, unknown>;
    }>;
    search: Array<{
      objectType: string;
      cursorTs?: string;
      lastRunAt?: string;
      lastError?: string;
      mappingHash?: string;
    }>;
    kafkaOffsets: Array<{
      connector: string;
      topic: string;
      partition: number;
      nextOffset: number;
      updatedAt: string;
    }>;
  };
  fga: {
    cursors: Array<{ name: string; lastId: number; lag: number; updatedAt: string }>;
    derivedTuples: Record<string, number>;
    totalTuples: number;
  };
  automate: {
    partitions: Array<{
      partitionId: number;
      lastOutboxId: number;
      lag: number;
      leaseOwner?: string;
      leaseUntil?: string;
      updatedAt: string;
    }>;
    statusCounts: Record<string, number>;
    recentRuns: Array<{
      id: number;
      automation: string;
      trigger: string;
      actionRid?: string;
      status: string;
      error?: string;
      ranAt: string;
    }>;
  };
  writebacks: {
    actionStatusCounts: Record<string, number>;
    sideEffectCounts: Record<string, number>;
    recentAttention: Array<{
      actionRid: string;
      actionType: string;
      actorId: string;
      status: string;
      workflowId?: string;
      updatedAt: string;
    }>;
  };
  scenarios: Record<string, number>;
}

export interface ActionRunRecord {
  actionRid: string;
  actionType: string;
  actorId: string;
  actorKind: string;
  onBehalfOf?: string;
  status: string;
  ontologyVersion?: number;
  createdAt: string;
  updatedAt?: string;
}

// ---------- AIP Logic, AIP Evals, Quotas & External Timeseries Federation ----------

export interface LogicToolTrace {
  tool: string;
  input?: Record<string, unknown>;
  output?: unknown;
  isError?: boolean;
}

export interface LogicExecuteResult {
  function: string;
  ontology: string;
  ontologyVersion: number;
  providerMode: "live" | "replay" | string;
  provider: string;
  model: string;
  promptVersion?: string;
  output: unknown;
  toolTrace?: LogicToolTrace[];
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens?: number;
  costCny: number;
  latencyMs: number;
  attempts: number;
}

export interface EvalCaseResult {
  caseId: string;
  description?: string;
  passed: boolean;
  score: number;
  latencyMs: number;
  inputTokens: number;
  outputTokens: number;
  costCny: number;
  providerMode: string;
  output?: unknown;
  toolTrace?: LogicToolTrace[];
  failures?: string[];
  rubricDetails?: Array<{ name: string; passed: boolean; weight: number; reason?: string }>;
}

export interface EvalSuite {
  id: string;
  orgId?: string;
  ontology: string;
  name: string;
  description?: string;
  targetKind: string;
  targetName: string;
  promptVersion?: string;
  cases: Array<{ id: string; description?: string; parameters?: Record<string, unknown> }>;
}

export interface EvalRun {
  id: string;
  orgId?: string;
  suiteId?: string;
  suiteName: string;
  ontology: string;
  targetName: string;
  providerMode: string;
  model?: string;
  promptVersion?: string;
  status: "PASSED" | "FAILED" | "ERROR" | string;
  totalCases: number;
  passedCases: number;
  passRate: number;
  avgScore: number;
  p95LatencyMs: number;
  totalTokens: number;
  totalCostCny: number;
  results: EvalCaseResult[];
  triggeredBy?: string;
  createdAt: string;
}

export interface QuotaPolicy {
  id: string;
  orgId?: string;
  scopeKind: "ORG" | "USER" | "LOGIC_FUNCTION";
  scopeId: string;
  dailyTokenLimit: number;
  monthlyTokenLimit: number;
  dailyCostLimitCny: number;
  monthlyCostLimitCny: number;
  enabled: boolean;
  updatedAt?: string;
}

export interface UsageBucket {
  key: string;
  calls: number;
  totalTokens: number;
  inputTokens: number;
  outputTokens: number;
  costCny: number;
}

export interface UsageRecord {
  id: number;
  actorId: string;
  ontology?: string;
  sourceKind: string;
  logicFunction?: string;
  provider: string;
  model: string;
  providerMode: string;
  inputTokens: number;
  outputTokens: number;
  costCny: number;
  latencyMs: number;
  createdAt: string;
}

export interface UsageSummary {
  orgId: string;
  windowDays: number;
  totalCalls: number;
  totalTokens: number;
  totalCostCny: number;
  byActor: UsageBucket[];
  byFunction: UsageBucket[];
  recent: UsageRecord[];
}

export interface TimeSeriesPoint {
  ts: string;
  value: number;
  quality?: string;
}

export interface TimeSeriesPointsResult {
  objectType: string;
  pk: string;
  property: string;
  seriesId: string;
  source: string;
  unit?: string;
  interval?: string;
  agg?: string;
  ontologyVersion: number;
  points: TimeSeriesPoint[];
}
