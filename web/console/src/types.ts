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
  | "geoshape"
  | "vector"
  | "attachment"
  | "mediaReference"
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
  function?: { ref: string; inputProperties: string[]; timeoutMs?: number };
}

export type SemanticStatus = "EXPERIMENTAL" | "ACTIVE" | "DEPRECATED";

export interface ObjectRetentionPolicy {
  ttlDays: number;
  filterExpr?: string;
  archiveDataset: string;
  mode?: "SOFT_DELETE" | "HARD_DELETE" | string;
}

export interface ConditionalFormatRule {
  op: "eq" | "ne" | "gt" | "gte" | "lt" | "lte" | "in" | "contains" | "isEmpty" | "isNotEmpty" | string;
  value?: unknown;
  tone: "neutral" | "info" | "success" | "warning" | "danger" | string;
  badgeText?: string;
  i18n?: I18nMap;
  icon?: string;
  bold?: boolean;
}

export interface PropertyRenderHints {
  format?: "text" | "number" | "percent" | "currency" | "badge" | "datetime" | "duration" | string;
  unit?: string;
  precision?: number;
  thousandsSeparator?: boolean;
  currencyCode?: string;
  conditionalFormatting?: ConditionalFormatRule[];
}

export interface MediaConstraint {
  allowedMediaSets?: string[];
  acceptMimeTypes?: string[];
}

export interface MediaReferenceValue {
  mediaSet?: string;
  documentId?: string;
  versionNum?: number;
  page?: number;
  mimeType?: string;
  filename?: string;
  sha256?: string;
  locator?: string;
  bbox?: Record<string, unknown>;
  _erased?: boolean;
}

export interface MediaReferenceMetaResponse {
  objectType: string;
  pk: string;
  property: string;
  reference: MediaReferenceValue;
  mediaSet: {
    id: string;
    apiName: string;
    displayName?: string;
    markings?: string[];
  };
  document: {
    id: string;
    filename: string;
    contentType?: string;
    versionNum?: number;
    pageCount?: number;
    chunkCount?: number;
    sha256?: string;
    byteSize?: number;
    markings?: string[];
  };
  chunks: Array<{
    id: string;
    chunkIndex: number;
    content: string;
    pageNumber?: number;
    sheetName?: string;
    rowRange?: string;
    sourceLocator?: string;
    bboxes?: Array<{ page?: number; x?: number; y?: number; w?: number; h?: number; text?: string }>;
  }>;
  contentUrl: string;
}

export interface CipherChannel {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  defaultMaskPattern?: "full" | "last4" | "email" | string;
  requireJustification?: boolean;
}

export interface PropertyCipherConfig {
  channel: string;
  maskPattern?: "full" | "last4" | "email" | string;
}

export interface CipherFieldMeta {
  channel: string;
  masked: boolean;
  canDecrypt: boolean;
}

export interface CipherLicense {
  id: string;
  orgId: string;
  ontology: string;
  channel: string;
  principalKind: "USER" | "GROUP" | string;
  principalId: string;
  permissions: ("ENCRYPT" | "DECRYPT" | string)[];
  expiresAt?: string | null;
  grantedBy: string;
  justification?: string;
  createdAt: string;
}

export interface CipherDecryptResponse {
  objectType: string;
  pk: string;
  property: string;
  channel: string;
  value: unknown;
  maskedValue?: string;
  auditEventId: string;
}

export interface SecurityExplainRequest {
  userId?: string;
  objectType: string;
  pk: string;
  actionType?: string;
  purpose?: string;
  ontologyVersion?: number;
}

export interface SecurityExplainLayer {
  layer: string;
  name: string;
  status: "ALLOW" | "DENY" | "PARTIAL" | "NOT_APPLICABLE" | string;
  summary: string;
  remediation?: string;
  details?: Record<string, unknown>;
}

export interface SecurityExplainProperty {
  property: string;
  status: "READABLE" | "MASKED_CIPHER" | "MASKED_ABAC" | "REDACTED_SENSITIVITY" | "REDACTED_MARKINGS" | "REDACTED_PURPOSE" | string;
  sensitivity?: string;
  requiredMarkings?: string[];
  missingMarkings?: string[];
  visibleToRelation?: string;
  unlockedByRelation?: boolean;
  cipherChannel?: string;
  canEncrypt?: boolean;
  canDecrypt?: boolean;
  maskMode?: "NULL" | "LAST4" | "EMAIL" | "SHA256_PREFIX" | string;
  maskedByPolicy?: string;
  maskBypassedBy?: string;
  reason?: string;
  remediation?: string;
}

export interface PropertyMaskingPolicy {
  combine?: "ANY" | "ALL" | string;
  maskMode?: "NULL" | "LAST4" | "EMAIL" | "SHA256_PREFIX" | string;
  bypassRoles?: string[];
  rules?: Array<string | { expr?: string; when?: string; description?: string }>;
}

export interface PropertyProvenance {
  source: "ACTION" | "DATASOURCE" | "PIPELINE" | string;
  actor?: string;
  actionRid?: string;
  sourceId?: string;
  pipelineId?: string;
  version?: number;
  updatedAt?: string;
}

export interface ObjectProvenanceResponse {
  ontology: string;
  ontologyVersion: number;
  objectType: string;
  pk: string;
  version: number;
  properties: Record<string, PropertyProvenance>;
}

export interface MultiObjectHybridSearchRequest {
  query: string;
  objectTypes?: string[];
  interfaceType?: string;
  mode?: "hybrid" | "text" | "semantic";
  highlight?: boolean;
  k?: number;
  pageSize?: number;
  pageToken?: string;
  textWeight?: number;
  vectorWeight?: number;
}

export interface SecurityExplainAction {
  actionType: string;
  allowed: boolean;
  permissionOk: boolean;
  writePolicyOk: boolean;
  stateMachineOk: boolean;
  cipherEncryptOk: boolean;
  requiredRelation?: string;
  currentState?: string;
  allowedTargets?: string[];
  reasons?: string[];
  remediation?: string;
}

export interface SecurityExplainResult {
  mode: "ADMIN_TRACE" | "SELF_DIAGNOSIS" | string;
  ontology: string;
  ontologyVersion: number;
  orgId: string;
  subjectUserId: string;
  subjectGroups?: string[];
  subjectRoles?: string[];
  subjectClearance?: string;
  subjectMarkings?: string[];
  objectType: string;
  pk: string;
  objectExists: boolean;
  visible: boolean;
  layers: SecurityExplainLayer[];
  properties: SecurityExplainProperty[];
  actions: SecurityExplainAction[];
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
  mediaConstraint?: MediaConstraint;
  cipher?: PropertyCipherConfig;
  maskingPolicy?: PropertyMaskingPolicy;
  sensitivity?: "PUBLIC" | "INTERNAL" | "CONFIDENTIAL" | "RESTRICTED" | string;
  markings?: string[];
  visibleToRelation?: string;
  status?: SemanticStatus | string;
  deprecatedReason?: string;
  replacedBy?: string;
  sunsetAt?: string;
  aliases?: string[];
  aiHints?: string;
  derivedFrom?: string;
  derived?: DerivedSpec;
  renderHints?: PropertyRenderHints;
  inheritedFrom?: string;
  fields?: Record<string, StructField>;
  fieldOrder?: string[];
  timeseries?: {
    connector?: string;
    dataset?: string;
    datasetBranch?: string;
    endpoint?: string;
    table?: string;
    functionRef?: string;
    defaultUnit?: string;
    defaultInterval?: string;
    formula?: {
      inputs?: Record<string, string>;
      expression?: string;
      pipeline?: Array<Record<string, unknown>>;
    };
  };
}

export interface Datasource {
  id?: string;
  connector?: string;
  table?: string;
  dataset?: string;
  datasetBranch?: string;
  primaryKeyColumn?: string;
  lifecycle?: "PRIMARY" | "ENRICHMENT" | string;
  priority?: number;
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

export interface EntityBlockingKey {
  kind: "EXACT" | "NORMALIZED_PREFIX" | "TRIGRAM" | string;
  property: string;
  prefixLength?: number;
  minSimilarity?: number;
}

export interface EntityPropertySurvivorship {
  strategy: "TARGET_PREFERRED" | "MOST_RECENT_EDIT" | "SOURCE_PRIORITY" | "NON_NULL" | string;
}

export interface EntitySurvivorshipPolicy {
  defaultStrategy?: "TARGET_PREFERRED" | "MOST_RECENT_EDIT" | "SOURCE_PRIORITY" | "NON_NULL" | string;
  sourcePriority?: string[];
  properties?: Record<string, EntityPropertySurvivorship>;
}

export interface EntityMatchField {
  property: string;
  weight: number;
  matcher?: "exact" | "trigram" | "levenshtein" | "jaro_winkler" | string;
}

export interface EntityResolutionPolicy {
  enabled: boolean;
  threshold?: number;
  autoProposeThreshold?: number;
  blockingKeys?: EntityBlockingKey[];
  matchFields?: EntityMatchField[];
  survivorship?: EntitySurvivorshipPolicy;
}

export interface ProposedMergePair {
  targetPk: string;
  sourcePk: string;
  score: number;
  fieldResolutions?: Record<string, unknown>;
  mergedMarkings?: string[];
}

export interface SkippedMergeProposal {
  leftPk: string;
  rightPk: string;
  score: number;
  reason: string;
}

export interface ProposeEntityMergesResult {
  objectType: string;
  ontologyVersion: number;
  threshold: number;
  scenarioId?: string;
  scenarioName?: string;
  scenarioStatus?: string;
  approvalId?: string;
  approvalRid?: string;
  stagedPairs: number;
  pairs: ProposedMergePair[];
  skipped?: SkippedMergeProposal[];
}

export interface DuplicateFieldScore {
  property: string;
  matcher: string;
  weight: number;
  score: number;
  leftValue?: unknown;
  rightValue?: unknown;
}

export interface DuplicateCandidate {
  left: ObjectView;
  right: ObjectView;
  score: number;
  fieldScores: DuplicateFieldScore[];
}

export interface DuplicateSearchResult {
  objectType: string;
  ontologyVersion: number;
  threshold: number;
  scannedObjects: number;
  candidates: DuplicateCandidate[];
}

export interface DuplicateScanResult {
  objectType: string;
  ontologyVersion: number;
  threshold: number;
  scannedObjects: number;
  candidatePairsEvaluated: number;
  matchedPairs: number;
  newlyCreated: number;
  updatedPending: number;
  reactivated: number;
  suppressedDismissed: number;
  skippedMerged: number;
  prunedStale: number;
  truncated?: boolean;
}

export interface DuplicateCandidateRecord {
  left: ObjectView;
  right: ObjectView;
  score: number;
  fieldScores: DuplicateFieldScore[];
  status: "PENDING_REVIEW" | "DISMISSED" | "MERGED" | string;
  pairFingerprint: string;
  decidedBy?: string;
  decidedAt?: string;
  decisionReason?: string;
  mergeId?: string;
  scannedAt: string;
  updatedAt: string;
}

export interface DuplicateCandidateListResult {
  objectType: string;
  ontologyVersion: number;
  status: string;
  candidates: DuplicateCandidateRecord[];
  nextOffset?: number;
}

export interface DismissDuplicateCandidateResult {
  objectType: string;
  ontologyVersion: number;
  leftPk: string;
  rightPk: string;
  status: string;
  pairFingerprint: string;
  decidedBy: string;
  decidedAt?: string;
  decisionReason?: string;
}

export interface MergePreviewField {
  property: string;
  strategy: string;
  winnerPk?: string;
  sourceId?: string;
  resolvedValue: unknown;
  cipher?: boolean;
  redacted?: boolean;
  explanation: string;
}

export interface DuplicateMergePreviewResult {
  objectType: string;
  ontologyVersion: number;
  target: ObjectView;
  sources: ObjectView[];
  fields: MergePreviewField[];
  mergedMarkings?: string[];
  warnings?: string[];
}

export interface MigratedLinkRecord {
  kind: "FK" | "VIA" | "M2M" | string;
  linkType: string;
  holderType?: string;
  holderPk?: string;
  fkProperty?: string;
  oldValue?: string;
  newValue?: string;
  oldFrom?: string;
  oldTo?: string;
  newFrom?: string;
  newTo?: string;
  targetAlreadyExisted?: boolean;
}

export interface MergeLedgerRecord {
  id: string;
  orgId: string;
  ontology: string;
  objectType: string;
  targetPk: string;
  sourcePks: string[];
  status: "ACTIVE" | "UNMERGED" | string;
  targetAfterVersion: number;
  migratedLinks?: MigratedLinkRecord[];
  actor: string;
  reason: string;
  mergedAt: string;
  unmergedAt?: string;
  unmergedBy?: string;
  unmergeReason?: string;
}

export interface StateTransition {
  from: string[];
  to: string;
  allowedActions?: string[];
  description?: string;
}

export interface StateMachineSpec {
  property: string;
  initial: string;
  terminalStates?: string[];
  enforceOnSync?: "WARN" | "BLOCK" | string;
  transitions: StateTransition[];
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
  directImplements?: string[];
  tenantScope?: "TENANT_ISOLATED" | "SHARED" | string;
  markings?: string[];
  status?: SemanticStatus | string;
  deprecatedReason?: string;
  replacedBy?: string;
  sunsetAt?: string;
  aliases?: string[];
  aiHints?: string;
  retention?: ObjectRetentionPolicy;
  properties: Record<string, Property>;
  propertyOrder: string[];
  datasource?: Datasource;
  datasources?: Datasource[];
  authz?: AuthzConfig;
  restrictedView?: RestrictedViewPolicy;
  entityResolution?: EntityResolutionPolicy;
  stateMachine?: StateMachineSpec;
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
  status?: SemanticStatus | string;
  deprecatedReason?: string;
  replacedBy?: string;
  sunsetAt?: string;
  targetOntology?: string;
  from: LinkSide;
  to: LinkSide;
  foreignKey?: { on: string; property: string };
  joinTable?: { connector: string; table: string; fromColumn: string; toColumn: string; columnMapping?: Record<string, string> };
  viaObjectType?: { objectType: string; fromProperty: string; toProperty: string };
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
  status?: SemanticStatus | string;
  deprecatedReason?: string;
  replacedBy?: string;
  sunsetAt?: string;
  extends?: string[];
  ancestors?: string[];
  properties: Record<string, Property>;
  propertyOrder: string[];
  links?: Array<{ apiName: string; target: string; cardinality: string; inheritedFrom?: string }>;
}

export interface ValueType {
  apiName: string;
  baseType: BaseType;
  dimension?: string;
  unit?: string;
  constraints?: Constraints;
}

export interface ParamOptionsFrom {
  objectType: string;
  valueField?: string;
  labelField?: string;
  filter?: Record<string, string>;
}

export interface ParamDefaultFromFunction {
  function: string;
  params?: Record<string, string>;
  field?: string;
}

export interface ActionFormSection {
  id: string;
  title: string;
  description?: string;
  i18n?: I18nMap;
  parameters: string[];
}

export interface ActionParam {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  type: {
    kind: "primitive" | "scalar" | "objectRef" | "objectRefList" | "objectSet" | string;
    base?: BaseType;
    elem?: TypeRef;
    precision?: number;
    scale?: number;
    objectType?: string;
    interface?: string;
  };
  required: boolean;
  default?: unknown;
  defaultFromFunction?: ParamDefaultFromFunction;
  valueType?: string;
  constraints?: Constraints;
  fields?: Record<string, StructField>;
  fieldOrder?: string[];
  visibleWhen?: string;
  optionsFrom?: ParamOptionsFrom;
}

export interface ApprovalStage {
  name: string;
  displayName?: string;
  mode?: "ANY" | "ALL" | string;
  requiredApprovals?: number;
  approverGroups?: string[];
  approverUsers?: string[];
  approverRelation?: string;
  approverFromProperty?: string;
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
  status?: SemanticStatus | string;
  deprecatedReason?: string;
  replacedBy?: string;
  sunsetAt?: string;
  actionLog?: boolean;
  undoable?: boolean;
  parameters: Record<string, ActionParam>;
  paramOrder: string[];
  sections?: ActionFormSection[];
  permission?: { on: string; relation: string };
  approval?: ActionApproval;
  submissionCriteria?: Array<{
    expr?: string;
    function?: { ref: string; params?: Record<string, string>; timeoutMs?: number };
    message?: string;
  }>;
  rules?: unknown[];
  function?: { runtime: string; ref: string; webhooks?: string[]; editRelations?: Record<string, string>; systemReader?: { principalId: string; objectTypes: Record<string, string[]> } };
  sideEffects?: Array<{ webhook?: string; mode?: string; webhookMode?: string; notifyTo?: string[] }>;
  ai?: { exposeToAgents?: boolean; requireHumanConfirmation?: boolean; agentHint?: string };
  sourceOntology?: string;
  importAlias?: string;
  remoteApiName?: string;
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

export interface LLMMediaInputSpec {
  param: string;
  property: string;
  maxPages?: number;
}

export interface LogicBlockSpec {
  id: string;
  kind: "query_objects" | "call_function" | "cel_compute" | "llm_structured" | "conditional" | string;
  displayName?: string;
  dependsOn?: string[];
  description?: string;
  objectType?: string;
  interfaceType?: string;
  where?: Record<string, unknown>;
  orderBy?: string;
  limit?: number;
  functionType?: string;
  functionName?: string;
  arguments?: Record<string, unknown>;
  parameters?: Record<string, unknown>;
  expression?: string;
  condition?: string;
  then?: unknown;
  else?: unknown;
  thenBlock?: string;
  elseBlock?: string;
}

export interface LLMFunctionSpec {
  model?: { provider?: string; name?: string; temperature?: number; maxTokens?: number };
  prompt?: { system?: string; template: string; contextMaxHops?: number; contextMaxTokens?: number };
  blocks?: LogicBlockSpec[];
  resultBlock?: string;
  mediaInputs?: LLMMediaInputSpec[];
  allowedTools?: string[];
  outputSchema?: Record<string, unknown>;
  maxRetries?: number;
  promptVersion?: string;
  citationPolicy?: "AUDIT_ONLY" | "STRIP_UNVERIFIED" | "BLOCK_ON_UNVERIFIED" | string;
}

export interface FunctionType {
  rid?: string;
  apiName: string;
  kind?: "runtime" | "llm" | string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  status?: SemanticStatus | string;
  deprecatedReason?: string;
  replacedBy?: string;
  sunsetAt?: string;
  parameters: Record<string, FunctionParam>;
  paramOrder: string[];
  output: { type: FunctionDataType; fields?: Record<string, StructField>; fieldOrder?: string[] };
  function?: { runtime: string; ref: string; webhooks?: string[] };
  expression?: string;
  llm?: LLMFunctionSpec;
  webhooks?: string[];
  ai?: { exposeToAgents?: boolean; agentHint?: string };
  sourceOntology?: string;
  importAlias?: string;
  remoteApiName?: string;
}

/** An object type that a trigger covers although its objects cannot trigger anything. */
export interface ExcludedObjectType {
  objectType: string;
  reason: "VIRTUAL_TABLE" | "ACTION_LOG" | string;
}

export interface AutomationFunctionStep {
  function: string;
  parameters?: Record<string, string>;
}

export interface AutomationNotifyStep {
  channel?: string;
  recipients?: string[];
  subject?: string;
  body?: string;
}

export interface AutomationEffectStep {
  id: string;
  kind: "functionCall" | "action" | "notify" | "agentTask" | string;
  when?: string;
  onError?: "ABORT" | "CONTINUE" | string;
  functionCall?: AutomationFunctionStep;
  action?: { type?: string; parameters?: Record<string, string> };
  notify?: AutomationNotifyStep;
  agentTask?: { agentType?: string; prompt?: string; guardrailMode?: string };
}

export interface AutomationType {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  enabled: boolean;
  trigger: {
    event?: { objectType?: string; interfaceType?: string; on: string; condition?: string; sources?: string[]; includeInitialSync?: boolean };
    schedule?: {
      cron: string;
      timezone?: string;
      objectSet?: {
        objectType?: string;
        interfaceType?: string;
        savedObjectSetId?: string;
        where?: Record<string, unknown>;
        condition?: string;
      };
      executionMode?: "ONCE" | "FOR_EACH_OBJECT" | "ATOMIC_BATCH" | string;
      maxObjectsPerRun?: number;
    };
    objectSet?: {
      objectType?: string;
      interfaceType?: string;
      mode: "ADDED" | "REMOVED" | "THRESHOLD" | string;
      condition?: string;
      thresholdOp?: string;
      thresholdValue?: number;
      pollIntervalSeconds?: number;
    };
    timeseries?: {
      objectType: string;
      property: string;
      agg?: string;
      interval?: string;
      windowMinutes?: number;
      op: string;
      threshold: number;
      cooldownMinutes?: number;
    };
    geofence?: {
      objectType: string;
      geometryProperty: string;
      transition: "ENTER" | "EXIT" | "BOTH" | string;
      zoneObjectType: string;
      zoneGeometryProperty: string;
      zoneWhere?: Record<string, unknown>;
      condition?: string;
      bufferMeters?: number;
      includeInitialSync?: boolean;
    };
    platformEvent?: {
      kinds: string[];
      minSeverity?: string;
      objectType?: string;
      pipeline?: string;
      quarantineThreshold?: number;
      condition?: string;
    };
  };
  action?: { type?: string; parameters?: Record<string, string> };
  effect?: { agentTask?: { agentType?: string; prompt?: string; guardrailMode?: string } };
  effects?: AutomationEffectStep[];
  muteWindowSeconds?: number;
  muteScope?: "OBJECT" | "AUTOMATION" | string;
  digestWindowSeconds?: number;
  digestNotify?: AutomationNotifyStep;
  retryPolicy?: {
    maxAttempts?: number;
    initialBackoffSeconds?: number;
    maxBackoffSeconds?: number;
    backoffMultiplier?: number;
  };
  /** The object types that can trigger the automation; empty for a schedule. */
  participatingObjectTypes?: string[];
  excludedObjectTypes?: ExcludedObjectType[];
}

export interface WritebackSinkSpec {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  enabled: boolean;
  objectType: string;
  connector?: string;
  targetTable?: string;
  topic?: string;
  prefix?: string;
  endpoint?: string;
  method?: string;
  webhook?: string;
  hmacSecretRef?: string;
  reconcile?: {
    endpoint?: string;
    method?: string;
    mode?: string;
    responseItemsPath?: string;
    pkField?: string;
  };
  operations?: string[];
  columnMapping?: Record<string, string>;
  batchSize?: number;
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

export interface AgentModelFallback {
  provider?: string;
  name?: string;
}

export interface AgentModelConfig {
  provider?: string;
  name?: string;
  temperature?: number;
  maxTokens?: number;
  fallbacks?: AgentModelFallback[];
}

export interface AgentKnowledgeSource {
  mediaSet: string;
  topK?: number;
  minScore?: number;
  mode?: "hybrid" | "semantic" | "keyword" | string;
}

export interface AgentTypeCapabilities {
  objectTypes?: string[];
  linkTypes?: string[];
  actionTypes?: string[];
  functionTypes?: string[];
  skills?: string[];
  savedObjectSets?: string[];
  mcpServers?: string[];
  knowledgeSources?: AgentKnowledgeSource[];
  subAgents?: string[];
  allowReadTools?: boolean;
}

export interface SkillStep {
  id: string;
  title: string;
  instruction: string;
  actionType?: string;
  functionType?: string;
}

export interface SkillType {
  apiName: string;
  displayName?: string;
  description: string;
  i18n?: I18nMap;
  triggers?: string[];
  when?: string;
  steps?: SkillStep[];
  body?: string;
  actionTypes?: string[];
  functionTypes?: string[];
  tags?: string[];
}

export interface ModelEndpointHealth {
  provider: string;
  model: string;
  state: "CLOSED" | "OPEN" | "HALF_OPEN" | string;
  consecutiveErrors: number;
  lastError?: string;
  cooldownRemainingSec?: number;
  lastFailureAt?: string;
}

export interface ProviderFailoverHealth {
  fallbackChain: AgentModelFallback[];
  endpoints: ModelEndpointHealth[];
}

export interface AgentBudgetConfig {
  maxTurns?: number;
  maxCostCny?: number;
}

export interface AgentGuardrailConfig {
  directInjection?: "OFF" | "AUDIT" | "BLOCK" | string;
  indirectInjection?: "OFF" | "AUDIT" | "SANITIZE" | "BLOCK" | string;
  taintDowngradeToApproval?: boolean;
  canaryProtection?: boolean;
  maxPromptLeakChars?: number;
  citationPolicy?: "AUDIT_ONLY" | "STRIP_UNVERIFIED" | "BLOCK_ON_UNVERIFIED" | string;
}

export interface AgentType {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  systemPrompt?: string;
  promptVersionRef?: string;
  permissionMode?: "plan" | "default" | "auto_safe" | string;
  model?: AgentModelConfig;
  capabilities?: AgentTypeCapabilities;
  budgets?: AgentBudgetConfig;
  guardrails?: AgentGuardrailConfig;
  tags?: string[];
}

export interface OntologyExports {
  valueTypes?: string[];
  sharedProperties?: string[];
  interfaceTypes?: string[];
  objectTypes?: string[];
}

export interface OntologyImport {
  alias: string;
  ontology: string;
  minVersion?: number;
  resolvedVersion?: number;
}

export interface ImportedObjectType {
  ontology: string;
  alias?: string;
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  primaryKey: string;
  titleProperty?: string;
  properties?: Record<string, Property>;
  propertyOrder?: string[];
}

export interface ReverseFederationLink {
  linkType: string;
  consumerOntology?: string;
  consumerObjectType: string;
  consumerNavName: string;
  fkProperty: string;
  providerObjectType: string;
  reverseNavName: string;
  cardinality: "ONE" | "MANY";
}

export interface CrossOntologyDerivedRef {
  localType: string;
  localProperty: string;
  localFkField: string;
  linkName: string;
  targetOntology: string;
  targetType: string;
  targetField: string;
}

export interface ReferencedExportAssets {
  valueTypes?: string[];
  sharedProperties?: string[];
  interfaceTypes?: string[];
  objectTypes?: string[];
  linkTypes?: string[];
  reverseLinks?: ReverseFederationLink[];
  interfaceImplementations?: Record<string, string[]>;
  derivedDependencies?: CrossOntologyDerivedRef[];
}

export interface OntologyImportRef {
  consumerOntology: string;
  consumerVersion: number;
  providerOntology: string;
  alias: string;
  minVersion?: number;
  referencedAssets?: ReferencedExportAssets;
  updatedAt?: string;
}

export interface FederationDependenciesResponse {
  ontology: string;
  version: number;
  exports?: OntologyExports | null;
  imports?: OntologyImport[];
  importedObjectTypes?: Record<string, ImportedObjectType>;
  upstreamProviders: OntologyImportRef[];
  downstreamConsumers: OntologyImportRef[];
}

export interface CrossOntologyConsumerImpact {
  consumerOntology: string;
  consumerVersion: number;
  alias: string;
  minVersion?: number;
  reasons: string[];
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
  exports?: OntologyExports;
  imports?: OntologyImport[];
  importedObjectTypes?: Record<string, ImportedObjectType>;
  connectors?: Record<string, Connector>;
  cipherChannels?: Record<string, CipherChannel>;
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
  objectViews?: Record<string, ObjectViewSpec>;
  workshopApps?: Record<string, WorkshopAppSpec>;
  writebackSinks?: Record<string, WritebackSinkSpec>;
  skillTypes?: Record<string, SkillType>;
  agentTypes?: Record<string, AgentType>;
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

export interface MigrationBackfillJob {
  id: string;
  orgId?: string;
  ontology: string;
  ontologyVersion: number;
  migrationKey: string;
  objectType: string;
  property: string;
  mode: "TRANSFORM_EXPR" | "DEFAULT_VALUE" | string;
  expr?: string;
  defaultValue?: unknown;
  status: "PENDING" | "RUNNING" | "SUCCEEDED" | "FAILED" | string;
  totalEstimated: number;
  processedRows: number;
  skippedEditedRows: number;
  lastPk?: string;
  lastError?: string;
  createdBy?: string;
  startedAt?: string;
  finishedAt?: string;
  createdAt: string;
  updatedAt: string;
}

export interface ObjectView {
  ontology?: string;
  type: string;
  pk: string;
  rid: string;
  version: number;
  markings?: string[];
  properties: Record<string, unknown>;
  __redacted?: string[];
  __cipherFields?: Record<string, CipherFieldMeta>;
  __computeErrors?: Record<string, string>;
  linkProperties?: Record<string, unknown>;
  __linkRedacted?: string[];
  mergedFromPk?: string;
  score?: number;
  highlights?: Record<string, string[]>;
}

export interface FacetBucket {
  value: string;
  count: number;
}

export interface RangeBucket {
  label?: string;
  from?: number;
  to?: number;
}

export interface FacetRequest {
  field: string;
  size?: number;
  ranges?: RangeBucket[];
}

export interface GeoBoundingBox {
  minLat: number;
  minLon: number;
  maxLat: number;
  maxLon: number;
}

export interface GroupBucket {
  field: string;
  kind?: "exact" | "dateHistogram" | "range" | "geohash";
  name?: string;
  interval?: "hour" | "day" | "week" | "month" | "quarter" | "year";
  timeZone?: string;
  ranges?: RangeBucket[];
  precision?: number;
}

export type AggregateMetricOp =
  | "count"
  | "countDistinct"
  | "sum"
  | "avg"
  | "min"
  | "max"
  | "p50"
  | "p90"
  | "p95"
  | "p99"
  | "percentile";

export interface Page<T = ObjectView> {
  data: T[];
  nextPageToken?: string;
  totalCount?: number;
  facets?: Record<string, FacetBucket[]>;
  reranked?: boolean;
  indexIncomplete?: boolean;
  ontologyVersion: number;
  visibility?: string;
  scanLimited?: boolean;
}

export interface AggregateResult {
  groups: Array<{
    group?: Record<string, unknown>;
    metrics: Record<string, unknown>;
    centroid?: { lat: number; lon: number };
    bbox?: GeoBoundingBox;
  }>;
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

export interface ReturnedObject {
  ontology?: string;
  type: string;
  pk: string;
  version: number;
  properties: Record<string, unknown>;
  __redacted?: string[];
}

export interface ApplyResult {
  actionRid?: string;
  approvalId?: string;
  approvalRid?: string;
  currentStage?: number;
  scenarioId?: string;
  scheduledActionId?: string;
  scheduledAt?: string;
  status: string;
  ontologyVersion: number;
  validation?: {
    result: string;
    criteria: Array<{
      index: number;
      passed: boolean;
      message?: string;
      parameterErrors?: Record<string, string>;
    }>;
    parameterErrors?: Record<string, string>;
  };
  edits?: EditSummary;
  createdObjects?: ReturnedObject[];
  modifiedObjects?: ReturnedObject[];
  deletedObjectKeys?: ObjectRef[];
  hiddenEditCount?: number;
  simulatedWebhook?: boolean;
  promotedCodes?: Record<string, string>;
  consistencyToken?: string;
}

export interface ActionJob {
  id: string;
  orgId?: string;
  ontology: string;
  branch?: string;
  actionType: string;
  actorId: string;
  mode: "CHUNKED" | "ATOMIC" | string;
  chunkSize: number;
  status: "QUEUED" | "RUNNING" | "SUCCEEDED" | "PARTIAL_FAILED" | "FAILED" | "CANCELLED" | string;
  totalItems: number;
  processedItems: number;
  succeededItems: number;
  failedItems: number;
  actionRids?: string[];
  errorSummary?: string;
  notificationId?: string;
  cancelRequested?: boolean;
  importFilename?: string;
  sourceFormat?: string;
  scenarioId?: string;
  startedAt?: string;
  finishedAt?: string;
  createdAt: string;
  updatedAt?: string;
}

export interface SubmitActionJobRequest {
  mode?: "CHUNKED" | "ATOMIC";
  chunkSize?: number;
  items?: Array<Record<string, unknown>>;
  objectSetParam?: string;
  objectSet?: Record<string, unknown>;
  parameters?: Record<string, unknown>;
  ontologyVersion?: number;
  notifyOnComplete?: boolean;
}

export interface ScheduledAction {
  id: string;
  orgId?: string;
  ontology: string;
  actionType: string;
  parameters: Record<string, unknown>;
  targetVersions?: Record<string, number>;
  actorId: string;
  approvalId?: string;
  scheduledAt: string;
  status:
    | "PENDING_APPROVAL"
    | "SCHEDULED"
    | "EXECUTING"
    | "COMMITTED"
    | "CANCELLED"
    | "FAILED_CONFLICT"
    | "FAILED"
    | string;
  cancelReason?: string;
  cancelledBy?: string;
  cancelledAt?: string;
  actionRunId?: string;
  errorCode?: string;
  errorMessage?: string;
  createdAt: string;
  updatedAt: string;
}

// ---------- Governance: Lineage, Impact, Data Health, Action Approvals, Live Watch ----------

export interface LineageNode {
  id: string;
  kind:
    | "CONNECTOR"
    | "DATASOURCE_COLUMN"
    | "PIPELINE"
    | "ICEBERG_DATASET"
    | "OBJECT_TYPE"
    | "PROPERTY"
    | "CODE_RULE"
    | "LINK_TYPE"
    | "PIPELINE_COLUMN"
    | "MATERIALIZATION"
    | "DATASET_COLUMN"
    | "SHARED_PROPERTY"
    | "LINK_PROPERTY"
    | "INTERFACE_TYPE"
    | "ACTION_TYPE"
    | "ACTION_PARAMETER"
    | "ACTION_WRITE"
    | "FUNCTION_TYPE"
    | "AUTOMATION_TYPE"
    | "WRITEBACK_SINK"
    | "WEBHOOK"
    | "OBJECT_VIEW"
    | "WORKSHOP_APP"
    | "WORKSHOP_WIDGET"
    | "QUIVER_BOARD"
    | "LIVE_REPORT"
    | "AGENT_TYPE"
    | "SDK_APPLICATION"
    | string;
  layer?: number;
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
  scope?: "static" | "full" | string;
  granularity?: "asset" | "property" | string;
  node?: string;
  direction?: string;
  depth?: number;
  layerCounts?: Record<string, number>;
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
  checkKind:
    | "FRESHNESS"
    | "COMPLETENESS"
    | "REFERENTIAL_INTEGRITY"
    | "UNIQUENESS"
    | "VOLUME_DRIFT"
    | "NUMERIC_BOUNDS"
    | "DISTRIBUTION"
    | "CUSTOM_PREDICATE"
    | "CROSS_OBJECT_INVARIANT"
    | string;
  status: "HEALTHY" | "WARNING" | "UNHEALTHY" | "ERROR" | string;
  severity: "INFO" | "WARNING" | "CRITICAL" | string;
  onFailure?: "ALERT_ONLY" | "BLOCK_DOWNSTREAM" | string;
  circuitOpen?: boolean;
  message: string;
  observedValue?: number | null;
  thresholdValue?: number | null;
  sampleCount: number;
  details?: Record<string, unknown>;
  checkedAt: string;
}

export interface HealthCircuitOverride {
  id: string;
  orgId?: string;
  ontology: string;
  objectType: string;
  checkName?: string;
  targetKind?: "PIPELINE" | "MATERIALIZATION" | "" | string;
  targetId?: string;
  justification: string;
  checkpointId?: string;
  overriddenBy: string;
  consumedAt?: string | null;
  consumedByRun?: string;
  expiresAt: string;
  createdAt: string;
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
  circuitOpen?: boolean;
  healthyCount: number;
  warningCount: number;
  unhealthyCount: number;
  checks: HealthCheckResult[];
}

export interface OntologyHealthReport {
  ontology: string;
  orgId: string;
  overallStatus: string;
  circuitOpen?: boolean;
  evaluatedAt: string;
  totalChecks: number;
  healthyCount: number;
  warningCount: number;
  unhealthyCount: number;
  objects: ObjectHealthSummary[];
  alerts: HealthAlert[];
  activeOverrides?: HealthCircuitOverride[];
}

export interface ApprovalDecision {
  id?: number;
  requestId: string;
  stageIndex: number;
  approverId: string;
  approverName?: string;
  delegatedFrom?: string;
  decision: "APPROVE" | "REJECT" | "ESCALATE" | string;
  comment?: string;
  createdAt: string;
}

export interface ApprovalDelegation {
  id: string;
  orgId?: string;
  delegatorId: string;
  delegatorGroups?: string[];
  delegateId: string;
  ontologies?: string[];
  actionTypes?: string[];
  startsAt: string;
  endsAt: string;
  reason?: string;
  status: "ACTIVE" | "REVOKED" | string;
  effectiveStatus?: "UPCOMING" | "ACTIVE" | "EXPIRED" | "REVOKED" | string;
  createdAt: string;
  revokedAt?: string | null;
}

export interface CreateApprovalDelegationRequest {
  delegatorId?: string;
  delegateId: string;
  ontologies?: string[];
  actionTypes?: string[];
  startsAt?: string;
  endsAt: string;
  reason?: string;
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
  /** Whether the user may approve or reject the current stage. */
  canDecide?: boolean;
  /** The error that a decision of the user on a pending request would be refused with. */
  cannotDecideCode?: string;
  /** All blocking reasons preventing the current user from deciding. */
  cannotDecideReasons?: string[];
  /** Groups or roles responsible for the current approval stage. */
  currentStageAssignees?: string[];
  /** Delegator username when the current user can act via delegation. */
  actingFor?: string;
  /** Whether the approved request waits for the user to have it carried out. */
  canExecute?: boolean;
}

export interface WatchDeltaEvent {
  seq: number;
  op: "CREATED" | "UPDATED" | "DELETED" | string;
  type: string;
  pk: string;
  object?: ObjectView;
}

export type ScenarioStatus = "OPEN" | "PENDING_APPROVAL" | "COMMITTED" | "DISCARDED" | "SCHEMA_OUTDATED" | "BRANCH_MERGED";

export type ScenarioVisibility = "PRIVATE" | "SHARED" | "ORG";
export type ScenarioShareRole = "VIEWER" | "CONTRIBUTOR" | "OWNER";

export interface ScenarioShare {
  id: string;
  orgId?: string;
  scenarioId: string;
  subjectType: "USER" | "GROUP";
  subjectId: string;
  role: ScenarioShareRole;
  grantedBy: string;
  createdAt: string;
}

export interface ScenarioMeta {
  scenarioId: string;
  ontology: string;
  branchName?: string;
  parentScenarioId?: string;
  parentOntology?: string;
  isCrossOntologyChild?: boolean;
  visibility?: ScenarioVisibility | string;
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

export interface RebaseConflict {
  objectType: string;
  objectPk: string;
  property: string;
  kind: string;
  baseVersion: number;
  liveVersion: number;
  baseValue?: unknown;
  baselineValue?: unknown;
  scenarioValue?: unknown;
}

export interface RebaseResolution {
  objectType: string;
  objectPk: string;
  property?: string;
  strategy: "KEEP_SCENARIO" | "TAKE_BASELINE" | "SET_VALUE";
  value?: unknown;
}

export interface RebaseScenarioResult {
  scenario: ScenarioDetail;
  rebasedObjects: number;
  fastForwardedProperties: number;
  resolvedConflicts: number;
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
  sourceScenarioId?: string;
  sourceActionRid?: string;
  requiresApproval?: boolean;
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
  callerRole?: ScenarioShareRole | string;
  shares?: ScenarioShare[];
  steps: ScenarioStepView[];
  objects: ScenarioObjectOverlay[];
  links: ScenarioLinkOverlay[];
  summary: EditSummary;
  pendingEffects?: PlannedEffect[];
  linkedScenarios?: ScenarioMeta[];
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
      /** The last run ended with an error; its text is for ontology owners. */
      failed?: boolean;
      lastError?: string;
      stats?: Record<string, unknown>;
      fullSyncEpoch?: number;
      fullSyncAfterPk?: string;
      fullSyncStartedAt?: string;
      fullSyncSeen?: number;
      cdcLsn?: string;
      cdcSlot?: string;
    }>;
    search: Array<{
      objectType: string;
      cursorTs?: string;
      lastRunAt?: string;
      /** The last run ended with an error; its text is for ontology owners. */
      failed?: boolean;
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
    deadLetterCounts?: Record<string, number>;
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
  revertedActionRid?: string;
  undoneByRid?: string;
  undoReason?: string;
  createdAt: string;
  updatedAt?: string;
}

export interface UndoConflict {
  objectType: string;
  pk: string;
  expectedVersion: number;
  currentVersion: number;
  currentDeleted: boolean;
  reason: string;
}

export interface UndoActionRequest {
  reason?: string;
  force?: boolean;
  skipWriteback?: boolean;
}

export interface UndoActionResult {
  undoActionRid: string;
  revertedActionRid: string;
  status: string;
  ontologyVersion: number;
  consistencyToken?: string;
  compensatedWritebacks?: string[];
  notices?: string[];
}

export interface SavedObjectSetShare {
  principalKind: "USER" | "GROUP";
  principalId: string;
  role: "VIEWER" | "EDITOR" | "OWNER";
  grantedBy?: string;
  createdAt?: string;
}

export interface SavedObjectSet {
  objectSetId: string;
  orgId?: string;
  ontology: string;
  name: string;
  description?: string;
  tags: string[];
  projectId?: string;
  kind: "DYNAMIC" | "STATIC";
  objectSet?: Record<string, unknown>;
  staticTargetType?: string;
  staticPks?: string[];
  staticCount?: number;
  resultKind: string;
  resultType: string;
  visibility: "PRIVATE" | "SHARED" | "ORG";
  createdBy: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
  myRole?: "VIEWER" | "EDITOR" | "OWNER";
  shares?: SavedObjectSetShare[];
}

export interface CreateSavedObjectSetRequest {
  name: string;
  description?: string;
  tags?: string[];
  projectId?: string;
  kind?: "DYNAMIC" | "STATIC";
  objectSet?: Record<string, unknown>;
  staticTargetType?: string;
  staticPks?: string[];
  visibility?: "PRIVATE" | "SHARED" | "ORG";
  shares?: SavedObjectSetShare[];
}

export interface UpdateSavedObjectSetRequest {
  name?: string;
  description?: string;
  tags?: string[];
  projectId?: string;
  objectSet?: Record<string, unknown>;
  staticTargetType?: string;
  staticPks?: string[];
  addPks?: string[];
  removePks?: string[];
  visibility?: "PRIVATE" | "SHARED" | "ORG";
}

export type QuiverBoardShare = SavedObjectSetShare;

export interface QuiverBoard {
  boardId: string;
  orgId?: string;
  ontology: string;
  name: string;
  description?: string;
  tags: string[];
  visibility: "PRIVATE" | "SHARED" | "ORG";
  cards: Array<Record<string, unknown>>;
  createdBy: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
  myRole?: "VIEWER" | "EDITOR" | "OWNER";
  shares?: QuiverBoardShare[];
}

export interface CreateQuiverBoardRequest {
  name: string;
  description?: string;
  tags?: string[];
  visibility?: "PRIVATE" | "SHARED" | "ORG";
  cards: Array<Record<string, unknown>>;
  shares?: QuiverBoardShare[];
}

export interface UpdateQuiverBoardRequest {
  name?: string;
  description?: string;
  tags?: string[];
  visibility?: "PRIVATE" | "SHARED" | "ORG";
  cards?: Array<Record<string, unknown>>;
}

// ---------- AIP Logic, AIP Evals, Quotas & External Timeseries Federation ----------

export interface LogicToolTrace {
  tool: string;
  input?: Record<string, unknown>;
  output?: unknown;
  isError?: boolean;
}

export interface LogicBlockTrace {
  blockId: string;
  kind: string;
  dependsOn?: string[];
  status: "SUCCEEDED" | "SKIPPED" | "FAILED" | string;
  durationMs: number;
  inputTokens?: number;
  outputTokens?: number;
  costCny?: number;
  input?: unknown;
  output?: unknown;
  error?: string;
  errorMessage?: string;
}

export interface LogicExecuteResult {
  function: string;
  ontology: string;
  ontologyVersion: number;
  providerMode: "live" | "replay" | string;
  provider: string;
  model: string;
  promptVersion?: string;
  temperature?: number;
  /** The model takes no temperature: the configured one had no effect. */
  temperatureUnused?: boolean;
  output: unknown;
  mediaInputs?: Array<Record<string, unknown>>;
  toolTrace?: LogicToolTrace[];
  blockTrace?: LogicBlockTrace[];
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
  judgeResult?: LLMJudgeOutcome;
  judgeCostCny?: number;
  temperatureUnused?: boolean;
}

export interface LLMJudgeCriterion {
  name: string;
  description: string;
  weight?: number;
}

export interface LLMJudgeReplayFixture {
  scores: Record<string, number>;
  rationale?: string;
}

export interface LLMJudgeConfig {
  provider?: string;
  model?: string;
  minScore?: number;
  criteria: LLMJudgeCriterion[];
  replayFixture?: LLMJudgeReplayFixture;
}

export interface JudgeCriterionScore {
  name: string;
  score: number;
  weight: number;
  reason?: string;
}

export interface LLMJudgeOutcome {
  provider: string;
  model: string;
  providerMode: string;
  score: number;
  passed: boolean;
  criteria: JudgeCriterionScore[];
  rationale?: string;
  inputTokens: number;
  outputTokens: number;
  costCny: number;
  latencyMs: number;
}

export interface OnlineEvalPolicy {
  id: string;
  orgId?: string;
  ontology: string;
  name: string;
  targetKind: "AIP_LOGIC" | "AGENT_TYPE" | string;
  targetName: string;
  enabled: boolean;
  sampleRate: number;
  dailyMaxSamples: number;
  dailyMaxCostCny: number;
  judgeProvider?: string;
  judgeModel?: string;
  providerMode: "live" | "replay" | string;
  criteria: LLMJudgeCriterion[];
  minScore: number;
  alertWindowSize: number;
  alertMinAvgScore: number;
  createdBy?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface OnlineEvalResult {
  id: string;
  orgId?: string;
  policyId: string;
  ontology: string;
  targetKind: string;
  targetName: string;
  sourceId?: string;
  actorId?: string;
  judgeModel?: string;
  providerMode: string;
  score: number;
  passed: boolean;
  criteriaScores?: JudgeCriterionScore[];
  rationale?: string;
  inputExcerpt?: string;
  outputExcerpt?: string;
  judgeTokens: number;
  judgeCostCny: number;
  latencyMs: number;
  errorMessage?: string;
  createdAt: string;
}

export interface OnlineEvalSummary {
  totalSamples: number;
  passedSamples: number;
  passRate: number;
  avgScore: number;
  totalCostCny: number;
  alertTriggered: boolean;
}

export interface SecurityEvent {
  id: string;
  orgId?: string;
  ontology: string;
  sessionId?: string;
  agentType?: string;
  actorId?: string;
  category: string;
  severity: string;
  actionTaken: string;
  detectorRule: string;
  sourceTool?: string;
  excerptRedacted?: string;
  details?: Record<string, unknown>;
  createdAt: string;
}

export interface InjectionDetection {
  matched: boolean;
  rule?: string;
  severity?: string;
  excerpt?: string;
  decoded?: boolean;
}

export interface PromptInjectionProbeResult {
  mode: "direct" | "indirect" | string;
  detection: InjectionDetection;
  actionTaken: string;
  tainted?: boolean;
  wrappedOutput?: string;
  policy: AgentGuardrailConfig;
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
  llmJudge?: LLMJudgeConfig;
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

// ---------- Declarative Views & Workshop Apps ----------

export interface ViewHeaderKpiSpec {
  label: string;
  i18n?: I18nMap;
  property: string;
  unit?: string;
  format?: "text" | "number" | "currency" | "badge" | "datetime" | string;
}

export interface ViewPropertyGroupSpec {
  title: string;
  i18n?: I18nMap;
  columns?: number;
  properties: string[];
}

export interface ViewLinkedTableSpec {
  title?: string;
  i18n?: I18nMap;
  link: string;
  columns?: string[];
  showEdgeProperties?: boolean;
}

export interface ViewTimeSeriesSlotSpec {
  title?: string;
  i18n?: I18nMap;
  property: string;
  defaultInterval?: string;
  defaultAgg?: string;
}

export interface ObjectViewVisibilityRuleSpec {
  property: string;
  op: "eq" | "ne" | "neq" | "gt" | "gte" | "lt" | "lte" | "in" | "contains" | "isEmpty" | "isNotEmpty" | "truthy" | "falsy" | string;
  value?: unknown;
}

export interface ObjectViewSpatialMapSlot {
  title?: string;
  i18n?: I18nMap;
  geoProperty: string;
  fenceProperty?: string;
  zoom?: number;
}

export interface ObjectViewProcessFlowSlot {
  title?: string;
  i18n?: I18nMap;
  stateProperty?: string;
  slaThresholdSeconds?: number;
  windowDays?: number;
}

export interface ObjectViewMediaPreviewSlot {
  title?: string;
  i18n?: I18nMap;
  property?: string;
  mediaSet?: string;
}

export interface ObjectViewQuiverCardSlot {
  title?: string;
  i18n?: I18nMap;
  boardId?: string;
  cardId?: string;
  cardKind?: "aggregate_chart" | "metric" | "timeseries_formula" | string;
  chartType?: "bar" | "line" | "area" | "pie" | "donut" | string;
  groupBy?: string;
  metricOp?: string;
  metricField?: string;
  formula?: string;
  link?: string;
  unit?: string;
}

export interface ObjectViewTabSpec {
  id: string;
  title: string;
  i18n?: I18nMap;
  icon?: string;
  access?: WorkshopAccessPolicy;
  visibleWhen?: ObjectViewVisibilityRuleSpec;
  propertyGroups?: ViewPropertyGroupSpec[];
  linkedTables?: ViewLinkedTableSpec[];
  timeseriesCharts?: ViewTimeSeriesSlotSpec[];
  spatialMaps?: ObjectViewSpatialMapSlot[];
  processFlows?: ObjectViewProcessFlowSlot[];
  mediaPreviews?: ObjectViewMediaPreviewSlot[];
  quiverCards?: ObjectViewQuiverCardSlot[];
  actions?: string[];
  includeActionLogs?: boolean;
}

export interface ObjectViewSpec {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  objectType?: string;
  interfaceType?: string;
  isDefault?: boolean;
  headerKpis?: ViewHeaderKpiSpec[];
  propertyGroups?: ViewPropertyGroupSpec[];
  linkedTables?: ViewLinkedTableSpec[];
  actions?: string[];
  includeActionLogs?: boolean;
  timeseriesCharts?: ViewTimeSeriesSlotSpec[];
  tabs?: ObjectViewTabSpec[];
}

export interface WorkshopAccessPolicy {
  allowedGroups?: string[];
  allowedRoles?: string[];
  requiredMarkings?: string[];
}

export interface WorkshopVariableAggregation {
  op: AggregateMetricOp | string;
  field?: string;
  percentile?: number;
}

export interface WorkshopVisibilityRule {
  variable: string;
  op?: "eq" | "neq" | "gt" | "gte" | "lt" | "lte" | "in" | "contains" | "isEmpty" | "isNotEmpty" | "truthy" | "falsy" | string;
  value?: unknown;
}

export interface WorkshopPivotConfig {
  rowProperty: string;
  columnProperty: string;
  metricOp?: AggregateMetricOp | string;
  metricField?: string;
  percentile?: number;
  unit?: string;
  limit?: number;
}

export interface WorkshopVariableSpec {
  name: string;
  kind: "objectSet" | "selectedObject" | "scalar" | "function" | "aggregation" | string;
  objectType?: string;
  interfaceType?: string;
  defaultValue?: unknown;
  live?: boolean;
  debounceMs?: number;
  syncToUrl?: boolean;
  urlParam?: string;
  function?: string;
  params?: Record<string, string>;
  sourceVariable?: string;
  aggregation?: WorkshopVariableAggregation;
}

export interface ScenarioInvariantCheckResult {
  checkName: string;
  objectType: string;
  kind: string;
  link: string;
  severity: string;
  totalEvaluated: number;
  violationCount: number;
  samplePks?: string[];
  passed: boolean;
}

export interface ValidateScenarioInvariantsResult {
  scenarioId: string;
  ontology: string;
  ontologyVersion: number;
  valid: boolean;
  totalChecks: number;
  criticalViolations: number;
  warningViolations: number;
  checks: ScenarioInvariantCheckResult[];
}

export interface WorkshopCartItemRecord {
  id: string;
  actionType: string;
  stepId?: string;
  label?: string;
  parameters: Record<string, unknown>;
  addedBy?: string;
  addedAt?: string;
}

export interface WorkshopActionCartRecord {
  id: string;
  orgId?: string;
  ontology: string;
  branch: string;
  appApiName: string;
  scenarioId: string;
  ownerId: string;
  collaborators: string[];
  items: WorkshopCartItemRecord[];
  version: number;
  createdAt?: string;
  updatedAt?: string;
}

export interface WorkshopCartSummary {
  id: string;
  ownerId: string;
  collaborators: string[];
  itemCount: number;
  version: number;
  updatedAt?: string;
}

export interface WorkshopCartResponse {
  cart: WorkshopActionCartRecord;
  sharedCarts: WorkshopCartSummary[];
}

export interface WorkshopBulkActionSpec {
  id: string;
  label: string;
  i18n?: I18nMap;
  actionType: string;
  objectParam: string;
  atomic?: boolean;
  variant?: "default" | "primary" | "danger" | "ghost" | "success" | "warning" | string;
  paramBindings?: Record<string, string>;
}

export interface WorkshopInlineEditColumnSpec {
  property: string;
  actionType: string;
  objectParam: string;
  valueParam: string;
  paramBindings?: Record<string, string>;
}

export interface WorkshopMetricConfigSpec {
  op?: AggregateMetricOp | string;
  field?: string;
  percentile?: number;
  unit?: string;
  tone?: "neutral" | "blue" | "green" | "amber" | "red" | "ai" | string;
}

export interface WorkshopChartConfigSpec {
  chartType: "bar" | "line" | "area" | "pie" | "donut" | string;
  groupBy: string;
  dateInterval?: "hour" | "day" | "week" | "month" | "quarter" | "year" | string;
  timeZone?: string;
  metricOp?: AggregateMetricOp | string;
  metricField?: string;
  percentile?: number;
  limit?: number;
  sortDesc?: boolean;
  unit?: string;
  tone?: "neutral" | "blue" | "green" | "amber" | "red" | "ai" | string;
}

export interface WorkshopEventActionSpec {
  kind:
    | "navigatePage"
    | "navigateApp"
    | "setVariable"
    | "openDrawer"
    | "openActionDrawer"
    | "closeDrawer"
    | "runAction"
    | "stageAction"
    | "generateDossier"
    | "refreshObjectSet"
    | "resetFilters"
    | string;
  targetApp?: string;
  pageId?: string;
  variableBindings?: Record<string, string>;
  targetVariable?: string;
  value?: string;
  filterField?: string;
  objectView?: string;
  actionType?: string;
  reportId?: string;
  paramBindings?: Record<string, string>;
  title?: string;
  i18n?: I18nMap;
}

export interface WorkshopWidgetEventsSpec {
  onRowClick?: WorkshopEventActionSpec[];
  onChartClick?: WorkshopEventActionSpec[];
  onCardClick?: WorkshopEventActionSpec[];
  onNodeClick?: WorkshopEventActionSpec[];
  onEdgeClick?: WorkshopEventActionSpec[];
  onActionSuccess?: WorkshopEventActionSpec[];
}

export interface WorkshopButtonSpec {
  id: string;
  label: string;
  i18n?: I18nMap;
  variant?: "default" | "primary" | "danger" | "ghost" | "success" | "warning" | string;
  icon?: string;
  events: WorkshopEventActionSpec[];
}

export interface WorkshopMapLayerSpec {
  id: string;
  label?: string;
  i18n?: I18nMap;
  inputVariable: string;
  geoProperty?: string;
  colorProperty?: string;
  color?: string;
  opacity?: number;
  clusterMode?: "none" | "geohash";
  geohashPrecision?: number;
  /** A click on an object of this layer runs these events instead of those of the widget. */
  events?: { onRowClick?: WorkshopEventActionSpec[] };
}

export interface WorkshopQueueActionSpec {
  actionType: string;
  objectParam: string;
  assigneeParam?: string;
  paramBindings?: Record<string, string>;
  label?: string;
  i18n?: I18nMap;
}

export interface WorkshopOperationalQueueSpec {
  priorityProperty?: string;
  slaDueProperty: string;
  assigneeProperty?: string;
  statusProperty?: string;
  atRiskMinutes?: number;
  completedValues?: string[];
  claimAction?: WorkshopQueueActionSpec;
  reassignAction?: WorkshopQueueActionSpec;
  resolveAction?: WorkshopQueueActionSpec;
}

export interface WorkshopQuiverCardConfig {
  boardId?: string;
  cardId?: string;
  cardKind?: "aggregate_chart" | "metric" | "timeseries_formula" | string;
  objectType?: string;
  interfaceType?: string;
  chartType?: "bar" | "line" | "area" | "pie" | "donut" | string;
  groupBy?: string;
  metricOp?: AggregateMetricOp | string;
  metricField?: string;
  formula?: string;
  unit?: string;
  parameterBindings?: Record<string, string>;
}

export interface WorkshopProcessFlowConfig {
  stateProperty?: string;
  slaThresholdSeconds?: number;
  windowDays?: number;
  topVariantsLimit?: number;
  targetVariable?: string;
}

export interface ProcessFlowNode {
  state: string;
  enteredCount: number;
  currentWipCount: number;
  avgDwellSeconds: number;
  p50DwellSeconds: number;
  p90DwellSeconds: number;
  p95DwellSeconds: number;
  slaBreachCount: number;
  slaBreachRate: number;
  isTerminal: boolean;
}

export interface ProcessStageSpec {
  objectType: string;
  stateProperty?: string;
  linkFromPrev?: string;
  terminalStates?: string[];
}

export interface ProcessStageFunnelStep {
  stageIndex: number;
  objectType: string;
  stateProperty?: string;
  linkFromPrev?: string;
  reachedCases: number;
  conversionFromStart: number;
  conversionFromPrev: number;
  medianHandoffWaitSeconds: number;
  p90HandoffWaitSeconds: number;
  p95HandoffWaitSeconds: number;
  medianStageDwellSeconds: number;
}

export interface ProcessRootCauseAttribution {
  dimension: string;
  value: string;
  supportCount: number;
  supportShare: number;
  violatedCount: number;
  violationRate: number;
  baselineViolationRate: number;
  liftRatio: number;
  medianCycleSeconds: number;
}

export interface ProcessFlowEdge {
  fromState: string;
  toState: string;
  count: number;
  ratio: number;
  medianTransitionSeconds: number;
  isRework: boolean;
  isCrossObject?: boolean;
}

export interface ProcessFlowVariant {
  path: string[];
  caseCount: number;
  share: number;
  medianEndToEndSeconds: number;
  samplePks: string[];
}

export interface ProcessFlowSummary {
  totalCases: number;
  totalTransitions: number;
  reworkRate: number;
  medianCycleSeconds: number;
  p50CycleSeconds?: number;
  p90CycleSeconds?: number;
  p95CycleSeconds?: number;
  violatedCases?: number;
  violationRate?: number;
  scenarioId?: string;
}

export interface ProcessAnalyzeRequest {
  objectType?: string;
  objectSet?: Record<string, unknown>;
  where?: Record<string, unknown>;
  stateProperty?: string;
  stages?: ProcessStageSpec[];
  rootCauseDimensions?: string[];
  from?: string;
  to?: string;
  slaThresholdSeconds?: number;
  topVariants?: number;
  maxCases?: number;
  maxEvents?: number;
  terminalStates?: string[];
  ontologyVersion?: number;
}

export interface ProcessAnalyzeResponse {
  objectType: string;
  stateProperty: string;
  from: string;
  to: string;
  slaThresholdSeconds?: number;
  nodes: ProcessFlowNode[];
  edges: ProcessFlowEdge[];
  topVariants: ProcessFlowVariant[];
  stageFunnel?: ProcessStageFunnelStep[];
  rootCauseAttributions?: ProcessRootCauseAttribution[];
  summary: ProcessFlowSummary;
  ontologyVersion: number;
  visibility: string;
}

export interface WorkshopSavedViewShare {
  granteeKind: "USER" | "GROUP";
  granteeId: string;
  role: "VIEWER" | "EDITOR";
  createdAt?: string;
}

export interface WorkshopSavedViewState {
  filters?: Record<string, Record<string, string>>;
  searchTexts?: Record<string, string>;
  geofences?: Record<string, Record<string, unknown>>;
  queueFilter?: Record<string, unknown>;
  scalarVariables?: Record<string, unknown>;
}

export interface WorkshopSavedView {
  viewId: string;
  orgId?: string;
  ontology: string;
  appName: string;
  pageId?: string;
  name: string;
  description?: string;
  visibility: "PRIVATE" | "SHARED" | "ORG";
  ownerId: string;
  isDefault: boolean;
  ontologyVersion: number;
  currentOntologyVersion?: number;
  state: WorkshopSavedViewState;
  staleProperties?: string[];
  schemaOutdated?: boolean;
  myRole?: "VIEWER" | "EDITOR" | "OWNER" | string;
  shares?: WorkshopSavedViewShare[];
  createdAt: string;
  updatedAt: string;
}

export interface CreateWorkshopSavedViewRequest {
  appName: string;
  pageId?: string;
  name: string;
  description?: string;
  visibility?: "PRIVATE" | "SHARED" | "ORG";
  isDefault?: boolean;
  state: WorkshopSavedViewState;
  shares?: WorkshopSavedViewShare[];
}

export interface UpdateWorkshopSavedViewRequest {
  name?: string;
  description?: string;
  visibility?: "PRIVATE" | "SHARED" | "ORG";
  isDefault?: boolean;
  state?: WorkshopSavedViewState;
}

export interface WorkshopEmbeddedModuleConfig {
  targetApp: string;
  pageId?: string;
  inputBindings?: Record<string, string>;
  outputBindings?: Record<string, string>;
}

export interface WorkshopScenarioMetricSpec {
  id: string;
  label: string;
  i18n?: I18nMap;
  op: "count" | "sum" | "avg" | "min" | "max" | "countDistinct" | string;
  field?: string;
  unit?: string;
  direction?: "maximize" | "minimize" | "neutral" | string;
  weight?: number;
  constraintOp?: "eq" | "ne" | "gt" | "gte" | "lt" | "lte" | string;
  constraintValue?: number;
}

export interface WorkshopScenarioMatrixConfig {
  objectSetVariable?: string;
  maxScenarios?: number;
  metrics: WorkshopScenarioMetricSpec[];
  allowSubmitBest?: boolean;
}

export interface WorkshopCustomIframeConfig {
  iframeUrl: string;
  height?: number;
  inputVariables?: string[];
  writableVariables?: string[];
  allowedActions?: string[];
  allowQueryObjects?: boolean;
  allowStageAction?: boolean;
}

export interface WorkshopWidgetSpec {
  id: string;
  kind:
    | "scenario_bar"
    | "scenario_matrix"
    | "filter_bar"
    | "metric_card"
    | "chart"
    | "quiver_card"
    | "process_flow"
    | "object_table"
    | "tree_table"
    | "object_list"
    | "object_view"
    | "pivot_table"
    | "map"
    | "spatial_map"
    | "operational_queue"
    | "action_panel"
    | "timeseries_chart"
    | "kanban_board"
    | "gantt_timeline"
    | "editable_grid"
    | "document_preview"
    | "button_group"
    | "semantic_search"
    | "aip_agent"
    | "markdown_card"
    | "object_diff"
    | "embedded_module"
    | "custom"
    | string;
  title?: string;
  i18n?: I18nMap;
  colSpan?: number;
  visibleWhen?: WorkshopVisibilityRule;
  objectType?: string;
  objectView?: string;
  inputVariable?: string;
  outputVariable?: string;
  parentProperty?: string;
  maxDepth?: number;
  markdownTemplate?: string;
  diffMode?: "objects" | "scenario";
  compareVariable?: string;
  diffProperties?: string[];
  columns?: string[];
  editableColumns?: string[];
  multiSelect?: boolean;
  bulkActions?: WorkshopBulkActionSpec[];
  inlineEdit?: WorkshopInlineEditColumnSpec[];
  filterFields?: string[];
  groupByProperty?: string;
  startProperty?: string;
  endProperty?: string;
  startParam?: string;
  endParam?: string;
  laneParam?: string;
  editable?: boolean;
  stepHours?: number;
  statusParam?: string;
  objectParam?: string;
  attachmentProperty?: string;
  mediaSet?: string;
  geoProperty?: string;
  geofenceTargetVariable?: string;
  layers?: WorkshopMapLayerSpec[];
  queue?: WorkshopOperationalQueueSpec;
  agentType?: string;
  contextVariables?: string[];
  metric?: WorkshopMetricConfigSpec;
  chart?: WorkshopChartConfigSpec;
  quiverCard?: WorkshopQuiverCardConfig;
  processFlow?: WorkshopProcessFlowConfig;
  embeddedModule?: WorkshopEmbeddedModuleConfig;
  scenarioMatrix?: WorkshopScenarioMatrixConfig;
  customIframe?: WorkshopCustomIframeConfig;
  pivot?: WorkshopPivotConfig;
  events?: WorkshopWidgetEventsSpec;
  buttons?: WorkshopButtonSpec[];
  actionType?: string;
  paramBindings?: Record<string, string>;
  timeseriesProperty?: string;
  customComponent?: string;
  config?: Record<string, unknown>;
}

export interface WorkshopPageSpec {
  id: string;
  title: string;
  description?: string;
  i18n?: I18nMap;
  icon?: string;
  access?: WorkshopAccessPolicy;
  visibleWhen?: WorkshopVisibilityRule;
  widgets: WorkshopWidgetSpec[];
}

export interface WorkshopAppSpec {
  apiName: string;
  displayName?: string;
  description?: string;
  i18n?: I18nMap;
  icon?: string;
  navigation?: "tabs" | "sidebar" | string;
  enableActionCart?: boolean;
  access?: WorkshopAccessPolicy;
  variables?: WorkshopVariableSpec[];
  pages?: WorkshopPageSpec[];
  widgets?: WorkshopWidgetSpec[];
}

// ---------- Branch-Only Model Studio ----------

export interface SourceFile {
  path: string;
  content: string;
}

export interface BranchFilesResponse {
  ontology: string;
  branch: string;
  status: "OPEN" | "MERGED" | "CLOSED" | string;
  baseVersion: number;
  headVersion: number;
  files: SourceFile[];
}

export interface SpecDiagnostic {
  code: string;
  severity: "error" | "warning" | string;
  message: string;
  path?: string;
  pos?: { file?: string; line?: number; col?: number };
}

export interface BranchValidateResult {
  valid: boolean;
  diagnostics?: SpecDiagnostic[];
  changeset?: { changes?: SpecChange[] | null };
  impact?: ImpactReport;
  summary?: Record<string, number>;
}

export interface MergeConflict {
  path: string;
  base?: string;
  ours?: string;
  theirs?: string;
}

export interface MergeBranchResult {
  conflicts?: MergeConflict[];
  publish?: { version: number; status: string; reused?: boolean; changeset?: { changes?: SpecChange[] | null } };
}

export interface BranchSyncResult {
  ontology: string;
  branch: string;
  mainVersion: number;
  baseVersion: number;
  headVersion: number;
  alreadyUpToDate?: boolean;
  conflicts?: MergeConflict[];
  changeset?: { changes?: SpecChange[] | null };
  diagnostics?: SpecDiagnostic[];
}

export type BranchProtectionMode = "OPTIONAL" | "PROTECTED";
export type EvalGateMode = "replay" | "live" | "off";
export type FunctionTestGateMode = "OFF" | "WARN" | "BLOCK";
export type PersistedAssetGateMode = "OFF" | "WARN" | "BLOCK";

export interface PersistedAssetBreakage {
  assetKind: "PIPELINE" | "LIVE_REPORT" | "QUIVER_BOARD" | "SAVED_OBJECT_SET" | "MEDIA_EXTRACTION_PIPELINE" | string;
  assetId: string;
  assetName: string;
  reference: string;
  reason: string;
  objectType?: string;
  property?: string;
  actionType?: string;
}

export interface MigrationSampleRow {
  pk: string;
  before: unknown;
  after: unknown;
  error?: string;
}

export interface MigrationStepPreview {
  key: string;
  type: string;
  objectType?: string;
  property?: string;
  from?: string;
  to?: string;
  expr?: string;
  sampledRows: number;
  changedRows: number;
  errorRows: number;
  truncated?: boolean;
  skipped?: boolean;
  skipReason?: string;
  samples: MigrationSampleRow[];
}

export interface MigrationPreviewRequest {
  branch?: string;
  proposalId?: string;
  sampleLimit?: number;
  files?: SourceFile[];
}

export interface MigrationPreviewResult {
  ontology: string;
  branch?: string;
  proposalId?: string;
  baseVersion: number;
  sampleLimit: number;
  zeroSideEffects: boolean;
  steps: MigrationStepPreview[];
  diagnostics?: SpecDiagnostic[];
}

export type GitOpsProvider = "GITHUB" | "GITLAB" | "GITEA";

export interface GitOpsConfig {
  ontology?: string;
  enabled: boolean;
  provider: GitOpsProvider | string;
  webhookSecretRef: string;
  statusCallbackUrl?: string;
  statusTokenSecretRef?: string;
  autoCreateProposal: boolean;
  updatedBy?: string;
  updatedAt?: string;
}

export interface BranchProtection {
  orgId?: string;
  ontology: string;
  mode: BranchProtectionMode;
  minApprovals: number;
  minApprovalsForBreaking: number;
  requireBreakingAck: boolean;
  disallowSelfApproval: boolean;
  dismissStaleApprovals: boolean;
  requireSdkCompat?: boolean;
  requireCleanSunset?: boolean;
  usageLookbackDays?: number;
  evalGateMode?: EvalGateMode;
  functionTestGateMode?: FunctionTestGateMode;
  persistedAssetGateMode?: PersistedAssetGateMode;
  contributorGroups: string[];
  reviewerGroups: string[];
  mergerGroups: string[];
  bypassGroups: string[];
  updatedBy?: string;
  updatedAt?: string;
}

export interface AssetBranchChange {
  assetKind: "PIPELINE" | "FUNCTION_RUNTIME" | "CODE_RULE" | string;
  name: string;
  displayName?: string;
  changeKind: "ADDED" | "MODIFIED" | "DELETED" | string;
  summary?: string;
  conflict?: boolean;
  conflictReason?: string;
}

export interface CrossAssetConflict {
  assetKind: string;
  name: string;
  reason: string;
  baseHash?: string;
  mainHash?: string;
}

export interface GlobalBranchDiff {
  ontology: string;
  branch: string;
  baseVersion: number;
  headVersion: number;
  mainVersion: number;
  changeset: { changes?: SpecChange[] | null };
  pipelines: AssetBranchChange[];
  runtimes: AssetBranchChange[];
  codeRules: AssetBranchChange[];
  linkedIcebergDatasets: string[];
  conflicts?: CrossAssetConflict[];
}

export type ProposalStatus = "DRAFT" | "IN_REVIEW" | "CHANGES_REQUESTED" | "APPROVED" | "MERGED" | "CLOSED";
export type ReviewDecision = "APPROVE" | "REQUEST_CHANGES" | "COMMENT";
export type CommentAnchorKind = "GENERAL" | "FILE" | "ASSET";

export interface ChangeProposal {
  id: string;
  orgId?: string;
  ontology: string;
  number: number;
  title: string;
  description?: string;
  sourceBranch: string;
  targetBranch: string;
  sourceHeadVersion: number;
  baseMainVersion: number;
  status: ProposalStatus;
  promoteIcebergBranches: boolean;
  linkedIcebergDatasets: string[];
  authorId: string;
  mergedBy?: string;
  mergedVersion?: number;
  mergedAt?: string;
  breakingAcknowledged?: boolean;
  justification?: string;
  createdAt: string;
  updatedAt: string;
}

export interface ProposalReview {
  id: string;
  proposalId: string;
  branchHeadVersion: number;
  reviewerId: string;
  decision: ReviewDecision;
  body?: string;
  dismissed: boolean;
  dismissedBy?: string;
  dismissedReason?: string;
  stale: boolean;
  createdAt: string;
}

export interface ProposalComment {
  id: string;
  proposalId: string;
  parentCommentId?: string;
  anchorKind: CommentAnchorKind;
  filePath?: string;
  lineNumber?: number;
  assetRef?: string;
  authorId: string;
  body: string;
  status: "OPEN" | "RESOLVED" | string;
  resolvedBy?: string;
  resolvedAt?: string;
  createdAt: string;
}

export interface ProposalCheck {
  name:
    | "compile_diagnostics"
    | "merge_conflicts"
    | "blast_radius"
    | "sdk_consumer_compatibility"
    | "aip_eval_regression"
    | "cross_ontology_consumers"
    | "active_usage_sunset"
    | "approvals"
    | string;
  status: "PASS" | "WARN" | "FAIL" | string;
  summary: string;
  details?: Record<string, unknown>;
}

export interface AssetUsageConsumerBreakdown {
  consumerId: string;
  readCount: number;
  writeCount: number;
  errorCount: number;
  totalCalls: number;
  lastSeenAt: string;
}

export interface AssetUsageItem {
  assetKind: string;
  assetName: string;
  propertyName?: string;
  status?: SemanticStatus | string;
  deprecatedReason?: string;
  replacedBy?: string;
  sunsetAt?: string;
  readCount: number;
  writeCount: number;
  errorCount: number;
  totalCalls: number;
  lastSeenAt: string;
  consumers: AssetUsageConsumerBreakdown[];
}

export interface AssetUsageResponse {
  ontology: string;
  days: number;
  sinceDate: string;
  totalReads: number;
  totalWrites: number;
  totalErrors: number;
  activeConsumers: number;
  deprecatedActiveAssets: number;
  items: AssetUsageItem[];
}

export interface ActiveUsageSunsetViolation {
  assetKind: string;
  assetName: string;
  propertyName?: string;
  changeKind: string;
  violationType: "SUNSET_NOT_REACHED" | "ACTIVE_USAGE" | string;
  status?: string;
  sunsetAt?: string;
  totalCalls?: number;
  consumers?: AssetUsageConsumerBreakdown[];
}

export interface CitationRef {
  kind: "object" | "document" | string;
  raw: string;
  objectType?: string;
  pk?: string;
  mediaSet?: string;
  documentId?: string;
  filename?: string;
  page?: number;
  reason?: string;
}

export interface CitationVerification {
  policy: "AUDIT_ONLY" | "STRIP_UNVERIFIED" | "BLOCK_ON_UNVERIFIED" | string;
  totalCount: number;
  verified: CitationRef[];
  unverified: CitationRef[];
  verifiedRatio: number;
  strippedCount?: number;
}

export interface ProposalDetail {
  proposal: ChangeProposal;
  protection: BranchProtection;
  checks: ProposalCheck[];
  canMerge: boolean;
  blockingReasons: string[];
  changeset: { changes?: SpecChange[] | null };
  globalDiff?: GlobalBranchDiff;
  impact?: ImpactReport;
  conflicts?: MergeConflict[];
  diagnostics?: SpecDiagnostic[];
  reviews: ProposalReview[];
  comments: ProposalComment[];
  approvalsCount: number;
  requiredApprovals: number;
  staleApprovalsCount: number;
  hasBreakingChanges: boolean;
}

export interface ProposalMergeOutcome {
  proposal: ChangeProposal;
  publish?: { version: number; status: string; reused?: boolean };
  checkpointId?: string;
  partialWarnings?: string[];
}

export interface StudioAuditEntry {
  id: number;
  ontology: string;
  branch: string;
  action: "BRANCH_CREATE" | "BRANCH_SAVE" | "BRANCH_EXPORT" | "BRANCH_MERGE" | "BRANCH_CLOSE" | string;
  actor: string;
  summary: string;
  details?: Record<string, unknown>;
  createdAt: string;
}

// ---------- Ontology Package Marketplace ----------

export interface PackageFileChecksum {
  path: string;
  sha256: string;
  size: number;
}

export interface PackageBindingSlot {
  key: string;
  kind: "template" | "connector" | "runtime" | "approver" | "marking" | string;
  label: string;
  description?: string;
  defaultValue?: string;
  required: boolean;
}

export interface PackageRuntimeSlot {
  name: string;
  endpoint?: string;
  description?: string;
}

export interface PackageDependency {
  name: string;
  versionRange: string;
  optional?: boolean;
}

export interface PackageAssetOwnership {
  objectTypes?: string[];
  interfaces?: string[];
  sharedProperties?: string[];
  linkTypes?: string[];
  actionTypes?: string[];
  functionTypes?: string[];
  objectViews?: string[];
  workshopApps?: string[];
  agentTypes?: string[];
  skillTypes?: string[];
  automations?: string[];
  eventSubscriptions?: string[];
  writebackSinks?: string[];
  codeRules?: string[];
  files?: string[];
}

export interface PackageOwnershipConflict {
  assetKind: string;
  assetName: string;
  ownerPackage: string;
}

export interface PackageInstallPlanStep {
  packageName: string;
  version: string;
  action: "INSTALL" | "UPGRADE" | "SATISFIED" | string;
  currentVersion?: string;
  requiredBy?: string;
  source: "ARCHIVE" | "REGISTRY" | "INSTALLED" | string;
}

export interface PackageManifest {
  formatVersion: string;
  name: string;
  version: string;
  sourceOntology: string;
  displayName?: string;
  description?: string;
  minPlatformVersion?: string;
  createdAt: string;
  createdBy?: string;
  checksumSha256: string;
  files: PackageFileChecksum[];
  bindings?: PackageBindingSlot[];
  runtimes?: PackageRuntimeSlot[];
  dependencies?: PackageDependency[];
  ownedAssets?: PackageAssetOwnership;
  counts?: Record<string, number>;
}

export interface PackageSignatureVerification {
  status: "VERIFIED" | "UNSIGNED" | "UNTRUSTED" | "INVALID" | string;
  algorithm?: string;
  keyId?: string;
  signedBy?: string;
  signedAt?: string;
  trusted: boolean;
  verifyMode: "optional" | "required" | string;
  allowed: boolean;
  reason?: string;
}

export interface PackageInstallRecord {
  id: string;
  orgId: string;
  packageName: string;
  packageVersion: string;
  sourceOntology: string;
  targetOntology: string;
  installedVersion: number;
  checksumSha256: string;
  signatureAlg?: string;
  signerKeyId?: string;
  signatureStatus?: string;
  manifest: PackageManifest;
  bindings?: Record<string, string>;
  installedBy: string;
  installedAt: string;
  status?: "ACTIVE" | "SUPERSEDED" | "ROLLED_BACK" | "UNINSTALLED" | string;
  previousInstallId?: string;
  resolvedDependencies?: PackageInstallPlanStep[];
  ownedAssets?: PackageAssetOwnership;
}

export interface PackageReleaseRecord {
  id: string;
  orgId: string;
  packageName: string;
  packageVersion: string;
  sourceOntology: string;
  formatVersion: string;
  description?: string;
  checksumSha256: string;
  signatureAlg?: string;
  signerKeyId?: string;
  signatureStatus?: string;
  archiveSize: number;
  manifest: PackageManifest;
  dependencies: PackageDependency[];
  ownedAssets: PackageAssetOwnership;
  yanked: boolean;
  publishedBy: string;
  publishedAt: string;
}

export interface PackagePlanResult {
  packageName: string;
  packageVersion: string;
  targetOntology: string;
  steps: PackageInstallPlanStep[];
  ownershipConflicts: PackageOwnershipConflict[];
  bindings: PackageBindingSlot[];
  manifest: PackageManifest;
  signature?: PackageSignatureVerification;
}

export interface PreflightConnectorRequirement {
  name: string;
  kind: string;
  dsnRef?: string;
  baseUrl?: string;
  secretRefs?: string[];
}

export interface PreflightWebhookRequirement {
  name: string;
  method: string;
  url: string;
  authType?: string;
  secretRef?: string;
}

export interface PreflightSDKAppImpact {
  appId: string;
  apiName: string;
  displayName: string;
  latestSdkVersion: string;
  driftCount: number;
  issues: Array<{ kind: string; asset?: string; detail?: string; message?: string }>;
}

export interface PreflightFederatedConsumerImpact {
  consumerOntology: string;
  consumerVersion: number;
  alias: string;
  minVersion: number;
  reasons: string[];
}

export interface PreflightDiffSummary {
  totalChanges: number;
  breakingChanges: number;
  nonBreakingChanges: number;
  addedObjectTypes: string[];
  removedObjectTypes: string[];
  addedLinkTypes: string[];
  removedLinkTypes: string[];
  addedActionTypes: string[];
  removedActionTypes: string[];
  addedFunctionTypes: string[];
  removedFunctionTypes: string[];
  addedSkillTypes: string[];
  removedSkillTypes: string[];
  addedAgentTypes: string[];
  removedAgentTypes: string[];
}

export interface PackagePreflightResult {
  targetOntology: string;
  targetExists: boolean;
  existingVersion?: number;
  checksumVerified: boolean;
  signature: PackageSignatureVerification;
  manifest: PackageManifest;
  steps: PackageInstallPlanStep[];
  missingDependencies: string[];
  dependencyError?: string;
  bindings: PackageBindingSlot[];
  missingRequiredBindings: string[];
  ownershipConflicts: PackageOwnershipConflict[];
  requiredConnectors?: PreflightConnectorRequirement[];
  requiredSecretRefs?: string[];
  missingSecrets?: string[];
  requiredWebhooks?: PreflightWebhookRequirement[];
  impactedSdkApps?: PreflightSDKAppImpact[];
  impactedFederatedConsumers?: PreflightFederatedConsumerImpact[];
  sdkCompatible?: boolean;
  federationCompatible?: boolean;
  semanticDiffSummary?: PreflightDiffSummary;
  changeset?: { changes?: SpecChange[] | null };
  breakingChanges: SpecChange[];
  compileErrors: string[];
  promotionWarnings?: string[];
  promotionBlockers?: string[];
  readyToInstall: boolean;
}

export interface PackageLifecycleResult {
  action: "UPGRADE" | "ROLLBACK" | "UNINSTALL" | string;
  packageName: string;
  fromVersion: string;
  toVersion?: string;
  targetOntology: string;
  install?: PackageInstallRecord;
  installedSteps?: PackageInstallRecord[];
  publish?: { version: number; status: string; reused?: boolean };
  remainingActive: number;
}

export interface InspectPackageResult {
  checksumVerified: boolean;
  signature?: PackageSignatureVerification;
  manifest: PackageManifest;
  targetOntology: string;
  targetExists: boolean;
  existingVersion?: number;
  changeset?: { changes?: SpecChange[] | null };
  bindings: PackageBindingSlot[];
  filePaths: string[];
  dependencyPlan?: PackageInstallPlanStep[];
  dependencyError?: string;
  ownershipConflicts?: PackageOwnershipConflict[];
}

export interface InstallPackageResult {
  install?: PackageInstallRecord;
  installedSteps?: PackageInstallRecord[];
  plan?: PackageInstallPlanStep[];
  publish: { version: number; status: string; reused?: boolean };
  manifest: PackageManifest;
  runtimes?: string[];
}

// ---------- Time-Travel History, Scenario Compare & Pipeline/Automate Ops ----------

export interface ObjectHistorySnapshot {
  id: number;
  version: number;
  op: "CREATE" | "MODIFY" | "DELETE" | "SYNC" | string;
  source: "ACTION" | "DATASOURCE" | "SCENARIO_COMMIT" | "MIGRATION" | string;
  actor: string;
  actionRid?: string;
  beforeProps?: Record<string, unknown>;
  afterProps?: Record<string, unknown>;
  changedFields: string[];
  __redacted?: string[];
  recordedAt: string;
}

export interface ObjectHistoryResult {
  objectType: string;
  pk: string;
  ontologyVersion: number;
  snapshots: ObjectHistorySnapshot[];
}

export interface ScenarioCompareMetricSpec {
  id?: string;
  label?: string;
  objectType: string;
  property: string;
  op: "sum" | "avg" | "min" | "max" | "count" | string;
}

export interface ScenarioMetricValue {
  metricId: string;
  label: string;
  objectType: string;
  property: string;
  op: string;
  baseline: number;
  scenarioValue: number;
  delta: number;
  deltaPercent?: number | null;
}

export interface ScenarioCompareColumn {
  scenarioId: string;
  name: string;
  status: string;
  baseOntologyVersion: number;
  stepCount: number;
  summary: EditSummary;
  impactedByType: Record<string, number>;
  pendingEffectCount: number;
  metrics: ScenarioMetricValue[];
}

export interface ScenarioObjectDiffRow {
  objectType: string;
  pk: string;
  touchedFields: string[];
  baselineProps?: Record<string, unknown>;
  byScenario: Record<
    string,
    {
      op: string;
      changedFields?: string[];
      props?: Record<string, unknown>;
    }
  >;
}

export interface CompareScenariosResult {
  ontology: string;
  ontologyVersion: number;
  metrics: ScenarioCompareMetricSpec[];
  scenarios: ScenarioCompareColumn[];
  objectDiffs: ScenarioObjectDiffRow[];
}

export interface ComposeScenarioSource {
  scenarioId: string;
  actionRids?: string[];
}

export interface ComposeConflictResolution {
  objectType: string;
  pk: string;
  property?: string;
  winnerScenarioId: string;
}

export interface ComposeConflictCandidate {
  scenarioId: string;
  scenarioName: string;
  op: string;
  value?: unknown;
}

export interface ComposeConflictItem {
  objectType: string;
  pk: string;
  property?: string;
  kind: "PROPERTY_VALUE" | "DELETE_VS_MODIFY" | "DUPLICATE_CREATE" | "LINK_CONFLICT" | string;
  baseline?: unknown;
  candidates: ComposeConflictCandidate[];
}

export interface ComposeScenariosRequest {
  name?: string;
  description?: string;
  visibility?: "PRIVATE" | "SHARED" | "ORG";
  sources: ComposeScenarioSource[];
  conflictResolutions?: ComposeConflictResolution[];
}

export interface ComposeScenariosResult {
  scenario: ScenarioDetail;
  sourceScenarioIds: string[];
  replayedSteps: number;
  resolvedConflicts: number;
}

export interface ScenarioSweepAxis {
  parameter: string;
  values: unknown[];
}

export interface ScenarioSweepObjective {
  metricId: string;
  direction: "maximize" | "minimize";
}

export interface ScenarioSweepRequest {
  namePrefix?: string;
  baseScenarioId?: string;
  actionType: string;
  fixedParameters?: Record<string, unknown>;
  gridParameters: ScenarioSweepAxis[];
  metrics?: ScenarioCompareMetricSpec[];
  objectives?: ScenarioSweepObjective[];
  ephemeral?: boolean;
  persistTopK?: number;
}

export interface ScenarioSweepVariant {
  variantIndex: number;
  name: string;
  gridValues: Record<string, unknown>;
  parameters: Record<string, unknown>;
  valid: boolean;
  violatedCode?: string;
  errorMessage?: string;
  scenarioId?: string;
  status: string;
  stepCount: number;
  summary: EditSummary;
  impactedByType: Record<string, number>;
  pendingEffectCount: number;
  metrics: ScenarioMetricValue[];
  isParetoOptimal: boolean;
}

export interface ScenarioSweepResult {
  ontology: string;
  ontologyVersion: number;
  baseScenarioId?: string;
  actionType: string;
  ephemeral: boolean;
  totalVariants: number;
  validVariants: number;
  metrics: ScenarioCompareMetricSpec[];
  variants: ScenarioSweepVariant[];
  scenarios: ScenarioCompareColumn[];
  objectDiffs: ScenarioObjectDiffRow[];
}

export interface MaterializeScenarioSweepRequest {
  name?: string;
  description?: string;
  visibility?: "PRIVATE" | "SHARED" | "ORG";
  baseScenarioId?: string;
  actionType: string;
  parameters: Record<string, unknown>;
}

export interface PipelineConfigSummary {
  objectType: string;
  sourceId?: string;
  connector: string;
  connectorKind?: string;
  table: string;
  mode: string;
  transformSql?: string;
  schemaDriftPolicy: string;
}

export interface SchemaDriftReport {
  detected: boolean;
  connectorKind?: string;
  policy: string;
  missingColumns?: string[];
  extraColumns?: string[];
  sourceColumns?: string[];
  sourceColumnTypes?: Record<string, string>;
}

export interface SyncRunRecord {
  id: string;
  ontology: string;
  objectType: string;
  connector: string;
  mode: string;
  status: string;
  rowsSynced: number;
  rowsDeleted: number;
  schemaDrift?: SchemaDriftReport;
  errorMessage?: string;
  triggeredBy: string;
  startedAt: string;
  finishedAt?: string;
}

export interface WritebackSinkStatus {
  sink: WritebackSinkSpec;
  lastOutboxId: number;
  deliveredCount: number;
  failedCount: number;
  pendingDlq: number;
  /** The last delivery ended with an error; its text is for ontology owners. */
  failing?: boolean;
  lastError?: string;
  startedAt?: string;
  updatedAt?: string;
}

export interface WritebackFlushResult {
  ontology: string;
  processed: number;
  delivered: number;
  failed: number;
  held?: { sinkName: string; reason: string }[];
  more?: boolean;
}

export interface WritebackDLQEntry {
  id: string;
  ontology: string;
  sinkName: string;
  outboxId: number;
  objectType: string;
  pk: string;
  op: string;
  payload: Record<string, unknown>;
  errorMessage: string;
  attempts: number;
  status: string;
  createdAt: string;
  updatedAt: string;
}

export interface WritebackDriftDiff {
  column: string;
  ontologyValue: unknown;
  externalValue: unknown;
}

export interface WritebackDriftItem {
  pk: string;
  kind: "FIELD_MISMATCH" | "MISSING_EXTERNAL" | string;
  diffs?: WritebackDriftDiff[];
}

export interface WritebackDriftReport {
  id: string;
  orgId?: string;
  ontology: string;
  sinkName: string;
  objectType: string;
  checkedCount: number;
  matchedCount: number;
  driftedCount: number;
  missingExternalCount: number;
  status: "CLEAN" | "DRIFT_DETECTED" | "ERROR" | string;
  drifts?: WritebackDriftItem[];
  errorMessage?: string;
  triggeredBy?: string;
  createdAt: string;
}

export interface EventSubscriptionPartitionCursor {
  partitionId: number;
  lastOutboxId: number;
  deliveredCount: number;
  droppedCount: number;
  dlqCount: number;
  lastError?: string;
  updatedAt: string;
}

export interface EventSubscriptionStatus {
  apiName: string;
  displayName: string;
  description?: string;
  enabled: boolean;
  objectType: string;
  principalId: string;
  events: string[];
  targetKind: "webhook" | "kafka" | "stream" | string;
  targetRef: string;
  partitions: number;
  lastOutboxId: number;
  latestOutboxId: number;
  lag: number;
  deliveredCount: number;
  droppedCount: number;
  pendingDlq: number;
  lastError?: string;
  cursors?: EventSubscriptionPartitionCursor[];
}

export interface EventSubscriptionDLQEntry {
  id: number;
  orgId: string;
  ontology: string;
  subscriptionName: string;
  partitionId: number;
  outboxId: number;
  objectType: string;
  pk: string;
  principalId: string;
  attempts: number;
  status: "PENDING" | "REPLAY_REQUESTED" | "REPLAYED" | "DROPPED_UNAUTHORIZED" | "DISCARDED" | string;
  lastError?: string;
  createdAt: string;
  updatedAt: string;
  replayedAt?: string;
}

export interface EventSubscriptionRunResult {
  ontology: string;
  targetOutboxId?: number;
  caughtUp: boolean;
  delivered?: number;
  dropped?: number;
  deadLettered?: number;
  subscriptions: EventSubscriptionStatus[];
}

export interface AutomationRunHistoryEntry {
  id: string;
  ontology: string;
  automationName: string;
  triggerKind: string;
  status: string;
  objectType?: string;
  pk?: string;
  actionType?: string;
  actionRid?: string;
  summary?: string;
  errorMessage?: string;
  causalDepth: number;
  durationMs: number;
  executedAt: string;
}

export interface AutomationDeadLetterEntry {
  id: string;
  ontology: string;
  automationName: string;
  triggerKind: string;
  objectType?: string;
  pk?: string;
  actionType: string;
  renderedParams: Record<string, unknown>;
  errorMessage: string;
  attempts: number;
  maxAttempts?: number;
  status: string;
  nextRetryAt?: string;
  lastErrorCode?: string;
  retryable?: boolean;
  failedStepIndex?: number;
  stepOutputs?: Record<string, unknown>;
  createdAt: string;
  replayedAt?: string;
}

export interface AutomationDryRunMatch {
  objectType?: string;
  pk?: string;
  /** Missing when the caller may not read the time series. */
  metricValue?: number;
  renderedParams?: Record<string, unknown>;
  /** Parameters that are null because they use a property that the caller may not read. */
  redactedParams?: string[];
  note?: string;
}

/** Counts of one object type, whatever the caller may view. */
export interface AutomationDryRunObjectType {
  objectType: string;
  evaluatedCount: number;
  matchedCount: number;
  hiddenCount: number;
  partial: boolean;
}

export interface AutomationDryRunResult {
  ontology: string;
  automationName: string;
  triggerKind: string;
  interfaceType?: string;
  actionType: string;
  evaluationMode?: "SQL_AGGREGATE" | "CEL_SCAN" | string;
  evaluatedCount: number;
  matchedCount: number;
  /** Matches that the caller may not view. */
  hiddenCount?: number;
  /** Matches that are neither listed nor in hiddenCount, because at most 25 are listed. */
  unlistedCount?: number;
  partial?: boolean;
  wouldTrigger: boolean;
  objectTypes?: AutomationDryRunObjectType[];
  excludedObjectTypes?: ExcludedObjectType[];
  matches: AutomationDryRunMatch[];
  summary: string;
  nextFireTimes?: string[];
}

export interface RestrictedViewRule {
  expr: string;
  description?: string;
}

export interface RestrictedViewPolicy {
  combine?: "ALL" | "ANY" | string;
  rules: RestrictedViewRule[];
  bypassRoles?: string[];
}

export interface RestrictedViewSimulateResult {
  objectType: string;
  hasPolicy: boolean;
  combine?: string;
  rules?: RestrictedViewRule[];
  bypassRoles?: string[];
  bypassed: boolean;
  matchedBypassRole?: string;
  compiledSql: string;
  sqlArgs: unknown[];
  totalEvaluated: number;
  visibleCount: number;
  hiddenCount: number;
  sampleVisible: Array<{ pk: string; title?: string; properties: Record<string, unknown> }>;
  sampleHidden: Array<{ pk: string; title?: string; properties: Record<string, unknown> }>;
}

export interface SecretMeta {
  id: string;
  orgId: string;
  name: string;
  description?: string;
  scope: "GLOBAL" | "CONNECTOR" | "WEBHOOK" | "LLM" | string;
  keyVersion: number;
  maskedPreview: string;
  createdBy?: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface SecretAuditEntry {
  id: number;
  orgId: string;
  secretName: string;
  action: "SET" | "ROTATE" | "DELETE" | "RESOLVE" | "DENIED" | string;
  actor: string;
  consumer: string;
  detail?: string;
  recordedAt: string;
}

export interface EgressPolicy {
  orgId?: string;
  mode: "PERMISSIVE" | "ALLOW_LIST" | string;
  allowedHosts: string[];
  blockPrivateIps: boolean;
  requireHttps: boolean;
  /** Allowed in addition by the deployment configuration (read-only). */
  operatorHosts?: string[];
  updatedBy?: string;
  updatedAt?: string;
}

export interface EgressCheckResult {
  allowed: boolean;
  url: string;
  host: string;
  mode: string;
  matchedRule?: string;
  reason: string;
}

export interface MediaCustomRedactor {
  name: string;
  pattern: string;
  replacement?: string;
}

export interface MediaRedactionPolicy {
  builtInDetectors?: string[];
  customRegexes?: MediaCustomRedactor[];
}

export interface MediaS3WatchConfig {
  enabled: boolean;
  connector?: string;
  endpoint?: string;
  bucket: string;
  prefix?: string;
  region?: string;
  pathStyle?: boolean;
  accessKeySecretRef?: string;
  secretKeySecretRef?: string;
  pollIntervalSeconds?: number;
  embeddingMode?: string;
}

export interface MediaS3WatchCursor {
  id: string;
  orgId: string;
  ontology: string;
  mediaSetId: string;
  objectKey: string;
  etag: string;
  byteSize: number;
  documentId?: string;
  lastSeenAt: string;
}

export interface MediaS3WatchSyncResult {
  mediaSetId: string;
  ontology: string;
  bucket: string;
  prefix: string;
  scannedObjects: number;
  ingestedCount: number;
  skippedCount: number;
  errorCount: number;
  ingestedDocuments?: string[];
  errors?: string[];
  pipelineResults?: MediaPipelineRunResult[];
}

export interface TraceExportEvalResult {
  suite: EvalSuite;
  case: { id: string; description?: string; prompt?: string; parameters?: Record<string, unknown> };
  redactedPiiCount: number;
  strippedSpanCount: number;
  extractedCitedPks?: string[];
}

export interface MediaSet {
  id: string;
  orgId: string;
  ontology: string;
  apiName: string;
  displayName: string;
  description?: string;
  markings?: string[];
  embeddingDim: number;
  documentCount: number;
  chunkCount: number;
  s3Watch?: MediaS3WatchConfig;
  redactionPolicy?: MediaRedactionPolicy;
  s3WatchCursorCount?: number;
  createdBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface MediaDocument {
  id: string;
  orgId: string;
  mediaSetId: string;
  ontology: string;
  filename: string;
  logicalDocKey?: string;
  versionNum?: number;
  contentType: string;
  fileExt: string;
  byteSize: number;
  sha256: string;
  objectType?: string;
  objectPk?: string;
  markings?: string[];
  pageCount: number;
  chunkCount: number;
  embeddingMode: string;
  status: string;
  errorMessage?: string;
  metadata?: Record<string, unknown>;
  uploadedBy?: string;
  hasRawContent?: boolean;
  createdAt: string;
  updatedAt: string;
}

export interface CitationBBox {
  page: number;
  x: number;
  y: number;
  w: number;
  h: number;
}

export interface MediaFieldCitation {
  field: string;
  value?: unknown;
  pageNumber?: number;
  sourceLocator: string;
  quote?: string;
  confidence: number;
  boundingBox?: number[];
  bboxes?: CitationBBox[];
}

export interface SubgraphChildSpec {
  stepPrefix?: string;
  relationName?: string;
  targetObjectType?: string;
  targetActionType: string;
  parentBindings?: Record<string, string>;
  instructions?: string;
}

export interface SubgraphBlueprint {
  rootStepId?: string;
  childExtractions: SubgraphChildSpec[];
}

export interface ExtractedChildRecord {
  relationName?: string;
  stepId: string;
  rowIndex: number;
  targetObjectType?: string;
  targetActionType: string;
  fields: Record<string, unknown>;
  fieldCitations?: MediaFieldCitation[];
  rowBboxes?: CitationBBox[];
  citationBboxes?: Record<string, CitationBBox[]>;
  minConfidence: number;
}

export interface SubgraphExtractionPayload {
  rootStepId: string;
  children: ExtractedChildRecord[];
}

export interface ChildCitationBBoxEntry {
  stepId: string;
  relationName?: string;
  rowIndex: number;
  targetActionType: string;
  targetObjectType?: string;
  page: number;
  rowBboxes?: CitationBBox[];
  fieldBboxes?: Record<string, CitationBBox[]>;
  minConfidence: number;
}

export interface MediaExtractionDraft {
  id: string;
  orgId: string;
  ontology: string;
  mediaSetId: string;
  documentId: string;
  documentVersion: number;
  pipelineId?: string;
  targetObjectType?: string;
  targetActionType: string;
  extractionMode?: "SINGLE" | "SUBGRAPH" | string;
  providerMode: "live" | "replay" | string;
  providerName?: string;
  modelName?: string;
  instructions?: string;
  extractedFields: Record<string, unknown>;
  fieldCitations: MediaFieldCitation[];
  citationBboxes?: Record<string, CitationBBox[]>;
  subgraphPayload?: SubgraphExtractionPayload;
  childCitationBboxes?: ChildCitationBBoxEntry[];
  minConfidence?: number;
  warnings: string[];
  status: "PENDING_REVIEW" | "AUTO_COMMITTED" | "SUBMITTED" | "REJECTED" | string;
  boundAttachmentId?: string;
  submittedActionRid?: string;
  actionResponse?: Record<string, unknown>;
  createdBy?: string;
  reviewer?: string;
  reviewNotes?: string;
  createdAt: string;
  updatedAt: string;
  submittedAt?: string;
}

export interface MediaExtractionPipeline {
  id: string;
  orgId: string;
  ontology: string;
  mediaSetId: string;
  name: string;
  enabled: boolean;
  triggerOnIngest: boolean;
  targetObjectType?: string;
  targetActionType: string;
  extractionMode?: "SINGLE" | "SUBGRAPH" | string;
  subgraphBlueprint?: SubgraphBlueprint;
  attachmentParam?: string;
  providerMode: "live" | "replay" | string;
  modelName?: string;
  instructions?: string;
  autoCommitEnabled: boolean;
  autoCommitThreshold: number;
  minEvalF1?: number;
  evalSuiteId?: string;
  reviewerGroups: string[];
  reviewerUsers: string[];
  createdBy?: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface MediaExtractionPipelineInput {
  name: string;
  enabled?: boolean;
  triggerOnIngest?: boolean;
  targetObjectType?: string;
  targetActionType: string;
  extractionMode?: "SINGLE" | "SUBGRAPH";
  subgraphBlueprint?: SubgraphBlueprint;
  attachmentParam?: string;
  providerMode?: "live" | "replay";
  modelName?: string;
  instructions?: string;
  autoCommitEnabled?: boolean;
  autoCommitThreshold?: number;
  minEvalF1?: number;
  evalSuiteId?: string;
  reviewerGroups?: string[];
  reviewerUsers?: string[];
}

export interface MediaPipelineRunResult {
  pipelineId: string;
  pipelineName: string;
  documentId: string;
  outcome: "AUTO_COMMITTED" | "PENDING_REVIEW" | "ERROR" | string;
  minConfidence: number;
  threshold: number;
  evalGateBlocked?: boolean;
  latestEvalF1?: number;
  minEvalF1?: number;
  boundAttachmentId?: string;
  draft?: MediaExtractionDraft;
  actionResult?: Record<string, unknown>;
  notifiedCount?: number;
  error?: string;
}

export interface MediaExtractionEvalSuite {
  id: string;
  orgId: string;
  ontology: string;
  mediaSetId: string;
  pipelineId?: string;
  name: string;
  description?: string;
  extractionMode: "SINGLE" | "SUBGRAPH" | string;
  targetActionType: string;
  subgraphBlueprint?: SubgraphBlueprint;
  numericTolerance: number;
  childMatchKeys?: Record<string, string[]>;
  createdBy?: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface MediaExtractionEvalCase {
  id: string;
  orgId: string;
  suiteId: string;
  mediaSetId: string;
  documentId: string;
  name: string;
  expectedFields: Record<string, unknown>;
  expectedChildren?: Array<{
    targetActionType?: string;
    fields: Record<string, unknown>;
  }>;
  replayFixture?: Record<string, unknown>;
  createdAt: string;
}

export interface MediaExtractionEvalMatrixCell {
  model: string;
  promptVariant: string;
  casesTotal: number;
  precision: number;
  recall: number;
  f1: number;
  rootF1?: number;
  childRowF1?: number;
}

export interface MediaExtractionEvalCaseScore {
  caseId: string;
  caseName: string;
  documentId: string;
  model: string;
  promptVariant: string;
  rootPrecision: number;
  rootRecall: number;
  rootF1: number;
  childPrecision?: number;
  childRecall?: number;
  childF1?: number;
  overallF1: number;
  mismatches?: string[];
}

export interface MediaExtractionEvalRun {
  id: string;
  orgId: string;
  ontology: string;
  mediaSetId: string;
  suiteId: string;
  pipelineId?: string;
  providerMode: "live" | "replay" | string;
  models: string[];
  promptVariants: Array<{ name: string; instructions?: string }>;
  matrixCells: MediaExtractionEvalMatrixCell[];
  caseResults?: MediaExtractionEvalCaseScore[];
  overallPrecision: number;
  overallRecall: number;
  overallF1: number;
  bestModel?: string;
  bestPromptVariant?: string;
  status: string;
  errorMessage?: string;
  triggeredBy?: string;
  createdAt: string;
}

export interface BulkImportRowError {
  rowNumber: number;
  code: string;
  message: string;
}

export interface BulkImportPreviewRow {
  rowNumber: number;
  raw: Record<string, string>;
  parameters: Record<string, unknown>;
  valid: boolean;
  errorCode?: string;
  errorMessage?: string;
}

export interface BulkImportPreviewResponse {
  actionType: string;
  filename: string;
  format: "xlsx" | "csv" | string;
  sheets: string[];
  selectedSheet?: string;
  headerRow: number;
  headers: string[];
  suggestedMapping: Record<string, string>;
  appliedMapping: Record<string, string>;
  totalRows: number;
  validRows: number;
  invalidRows: number;
  previewRows: BulkImportPreviewRow[];
  rowErrors: BulkImportRowError[];
  errorCsv?: string;
}

export interface BulkImportCommitRowResult {
  rowNumber: number;
  result?: Record<string, unknown>;
  error?: { errorCode?: string; code?: string; message?: string };
}

export interface BulkImportCommitResponse {
  actionType: string;
  atomic: boolean;
  scenarioId?: string;
  totalRows: number;
  committed: number;
  pendingApproval: number;
  failed: number;
  results: BulkImportCommitRowResult[];
  rowErrors: BulkImportRowError[];
  errorCsv?: string;
}

export interface ObjectComment {
  id: string;
  orgId?: string;
  ontology: string;
  objectType: string;
  objectPk: string;
  parentId?: string;
  authorId: string;
  authorName?: string;
  body: string;
  mentions: string[];
  createdAt: string;
  updatedAt: string;
  editedAt?: string;
}

export interface ObjectCommentMutationResult {
  comment: ObjectComment;
  notifiedCount: number;
}

/** An action of a draft that the scenario did not take. */
export interface MediaStagingFailedStep {
  index: number;
  stepId?: string;
  actionType?: string;
  errorCode: string;
  message: string;
  details?: Record<string, unknown>;
}

export interface MediaCommitDraftResult {
  draft: MediaExtractionDraft;
  actionResult?: Record<string, unknown>;
  batchResult?: Record<string, unknown>;
  stagedInScenario?: boolean;
  /** Set with stagedInScenario. PARTIAL_FAILED: the scenario lacks the actions in failedSteps. */
  stagingStatus?: "SUCCEEDED" | "PARTIAL_FAILED";
  failedSteps?: MediaStagingFailedStep[];
  scenarioId?: string;
  scenario?: Record<string, unknown>;
}

export interface ClarificationOptionsSource {
  objectType: string;
  valueProperty?: string;
  labelProperty?: string;
  where?: Record<string, unknown>;
  limit?: number;
}

export interface ClarificationOption {
  value: string;
  label: string;
}

export interface ClarificationField {
  name: string;
  label: string;
  description?: string;
  type: "string" | "integer" | "number" | "boolean" | "date" | "timestamp" | "enum" | "objectRef" | string;
  required: boolean;
  default?: unknown;
  enum?: string[];
  optionsFrom?: ClarificationOptionsSource;
  options?: ClarificationOption[];
  min?: number;
  max?: number;
  pattern?: string;
}

export interface PendingClarification {
  clarificationId: string;
  sessionId: string;
  turnId: string;
  callId: string;
  targetActionType?: string;
  targetToolName?: string;
  question: string;
  fields: ClarificationField[];
  createdAt: string;
}

export interface EvalMatrixModelSpec {
  provider?: string;
  model: string;
  label?: string;
}

export interface EvalMatrixPromptSpec {
  id?: string;
  versionTag?: string;
  systemPrompt?: string;
  promptTemplate?: string;
  temperature?: number;
}

export interface EvalMatrixCell {
  cellId: string;
  provider?: string;
  model: string;
  promptVersionId?: string;
  promptVersionTag: string;
  evalRunId: string;
  status: "PASSED" | "FAILED" | string;
  totalCases: number;
  passedCases: number;
  passRate: number;
  avgScore: number;
  securityCases: number;
  securityPassed: number;
  securityPassRate: number;
  citationCheckedCases: number;
  zeroUnverifiedCitationRate: number;
  p95LatencyMs: number;
  totalTokens: number;
  totalCostCny: number;
  isParetoOptimal: boolean;
}

export interface EvalMatrixRun {
  id: string;
  orgId: string;
  suiteId?: string;
  suiteName: string;
  ontology: string;
  targetKind: string;
  targetName: string;
  providerMode: "live" | "replay" | string;
  models: EvalMatrixModelSpec[];
  promptVersions: EvalMatrixPromptSpec[];
  cells: EvalMatrixCell[];
  paretoFrontier: string[];
  recommendedCell?: EvalMatrixCell;
  status: "COMPLETED" | "FAILED" | string;
  triggeredBy?: string;
  createdAt: string;
}

export interface MediaDocumentVersion {
  id: string;
  orgId: string;
  mediaSetId: string;
  documentId: string;
  ontology: string;
  logicalDocKey: string;
  versionNum: number;
  filename: string;
  contentType: string;
  fileExt: string;
  byteSize: number;
  sha256: string;
  pageCount: number;
  chunkCount: number;
  changeSummary?: string;
  uploadedBy?: string;
  createdAt: string;
}

export interface MediaDiffLine {
  op: "EQUAL" | "ADDED" | "REMOVED" | string;
  oldLine?: number;
  newLine?: number;
  text: string;
}

export interface MediaChunkDiff {
  status: "UNCHANGED" | "ADDED" | "REMOVED" | "MODIFIED" | string;
  sourceLocator: string;
  pageNumber?: number;
  beforeContent?: string;
  afterContent?: string;
}

export interface MediaDiffStats {
  addedLines: number;
  removedLines: number;
  unchangedLines: number;
  addedChunks: number;
  removedChunks: number;
  modifiedChunks: number;
  unchangedChunks: number;
}

export interface MediaDocumentDiffResult {
  documentId: string;
  logicalDocKey: string;
  fromVersion: MediaDocumentVersion;
  toVersion: MediaDocumentVersion;
  identical: boolean;
  stats: MediaDiffStats;
  lines: MediaDiffLine[];
  chunks: MediaChunkDiff[];
}

export interface MediaChunk {
  id: string;
  mediaSetId: string;
  documentId: string;
  chunkIndex: number;
  content: string;
  tokenEstimate: number;
  pageNumber?: number;
  sheetName?: string;
  rowRange?: string;
  sourceLocator: string;
  bboxes?: CitationBBox[];
  objectType?: string;
  objectPk?: string;
  markings?: string[];
  createdAt: string;
}

export interface MediaChunkHit {
  chunkId: string;
  mediaSetId: string;
  mediaSetName: string;
  documentId: string;
  filename: string;
  chunkIndex: number;
  content: string;
  pageNumber?: number;
  sheetName?: string;
  rowRange?: string;
  sourceLocator: string;
  citation: string;
  bboxes?: CitationBBox[];
  objectType?: string;
  objectPk?: string;
  markings?: string[];
  score: number;
  vectorScore?: number;
  textScore?: number;
}

export interface NL2QueryRequest {
  ontology?: string;
  objectType?: string;
  interfaceType?: string;
  query: string;
  mode?: "live" | "deterministic";
  provider?: string;
  model?: string;
  locale?: string;
}

export interface NL2QueryFilterChip {
  id: string;
  field: string;
  fieldLabel: string;
  op: string;
  value?: unknown;
  summary: string;
}

export interface NL2QueryHopChip {
  id: string;
  link: string;
  linkLabel: string;
  targetType: string;
  targetLabel: string;
  edgeChips?: NL2QueryFilterChip[];
  targetChips?: NL2QueryFilterChip[];
  summary: string;
}

export interface NL2QueryAggregate {
  groupBy?: string[];
  metrics?: Array<{
    op: string;
    field?: string;
    alias?: string;
    percentile?: number;
  }>;
}

export interface NL2QueryResult {
  ontology: string;
  objectType?: string;
  interfaceType?: string;
  mode: string;
  provider?: string;
  model?: string;
  where?: Record<string, unknown>;
  objectSet?: Record<string, unknown>;
  hops?: NL2QueryHopChip[];
  aggregate?: NL2QueryAggregate;
  sort?: string[];
  limit?: number;
  explanation: string;
  chips: NL2QueryFilterChip[];
  warnings?: string[];
}

export interface MediaSearchResponse {
  query: string;
  mode: string;
  embeddingMode?: string;
  hits: MediaChunkHit[];
}

// ---------- Domain Memory, Prompt A/B Eval & Autonomous Agent ----------

export interface DomainMemory {
  id: string;
  orgId: string;
  ontology: string;
  scope: "ONTOLOGY" | "OBJECT" | "ORG" | string;
  objectType?: string;
  objectPk?: string;
  title: string;
  content: string;
  tags?: string[];
  markings?: string[];
  verificationStatus?: "PROPOSED" | "VERIFIED" | "REJECTED" | string;
  verifiedBy?: string;
  verifiedAt?: string;
  expiresAt?: string;
  confidence: number;
  sourceSessionId?: string;
  embeddingMode: string;
  createdBy?: string;
  createdAt: string;
  updatedAt: string;
  score?: number;
}

export interface EpisodicMemory {
  id: string;
  orgId: string;
  userId: string;
  ontology: string;
  scope?: "USER" | "OBJECT" | string;
  sourceSessionId?: string;
  anchorObjectType?: string;
  anchorObjectPk?: string;
  summary: string;
  content: string;
  tags?: string[];
  markings: string[];
  importance: number;
  expiresAt?: string;
  createdAt: string;
  updatedAt: string;
}

export interface PromptVersion {
  id: string;
  orgId: string;
  ontology: string;
  functionName: string;
  versionTag: string;
  description?: string;
  systemPrompt?: string;
  promptTemplate: string;
  model?: string;
  /** Empty: the temperature of the function. */
  temperature?: number;
  isActive: boolean;
  evalSummary?: Record<string, unknown>;
  createdBy?: string;
  createdAt: string;
}

export interface PromptABCaseDiff {
  caseId: string;
  description?: string;
  passedA: boolean;
  passedB: boolean;
  scoreA: number;
  scoreB: number;
  scoreDelta: number;
  tokensA: number;
  tokensB: number;
  latencyMsA: number;
  latencyMsB: number;
  regressionState: "IMPROVED" | "REGRESSED" | "TIED" | string;
}

export interface PromptABCompareResult {
  suiteName: string;
  ontology: string;
  functionName: string;
  providerMode: string;
  versionA: PromptVersion;
  versionB: PromptVersion;
  runA?: {
    id: string;
    totalCases: number;
    passedCases: number;
    passRate: number;
    avgScore: number;
    totalTokens: number;
    totalCostCny: number;
    durationMs: number;
    results?: EvalCaseResult[];
  };
  runB?: {
    id: string;
    totalCases: number;
    passedCases: number;
    passRate: number;
    avgScore: number;
    totalTokens: number;
    totalCostCny: number;
    durationMs: number;
    results?: EvalCaseResult[];
  };
  passRateDelta: number;
  avgScoreDelta: number;
  tokenDelta: number;
  costCnyDelta: number;
  latencyMsDelta: number;
  winner: "A" | "B" | "TIE" | string;
  caseDiffs: PromptABCaseDiff[];
}

export interface AutonomousRun {
  id: string;
  orgId: string;
  ontology: string;
  automationName: string;
  triggerKind: string;
  objectType?: string;
  objectPk?: string;
  guardrailMode: "READ_ONLY" | "APPROVAL_REQUIRED" | string;
  prompt: string;
  status: "RUNNING" | "SUCCEEDED" | "PENDING_APPROVAL" | "FAILED" | string;
  sessionId?: string;
  answer?: string;
  toolTrace?: Array<Record<string, unknown>>;
  approvalIds?: string[];
  inputTokens: number;
  outputTokens: number;
  costCny: number;
  durationMs: number;
  errorMessage?: string;
  triggeredBy: string;
  createdAt: string;
  finishedAt?: string;
}

// ---------- Visual Multi-Source Pipeline Builder & Data Quality ----------

export type PipelineNodeKind =
  | "SOURCE"
  | "FILTER"
  | "JOIN"
  | "UNION"
  | "DERIVE"
  | "AGGREGATE"
  | "WINDOW"
  | "PIVOT"
  | "UNPIVOT"
  | "SQL"
  | "PYTHON"
  | "TRANSFORM"
  | "AIP_LOGIC"
  | "EXPECTATIONS"
  | "OUTPUT";

export type PipelineQualitySeverity = "WARN" | "QUARANTINE" | "FAIL";
export type PipelineRuleKind = "NOT_NULL" | "UNIQUE" | "RANGE" | "REGEX" | "ENUM" | "REF_INTEGRITY";

export interface PipelineDeriveExpr {
  outputField: string;
  op: "COALESCE" | "CONCAT" | "UPPER" | "LOWER" | "ADD" | "SUB" | "MUL" | "DIV" | "LITERAL" | "RENAME" | "CAST_TEXT" | "CAST_NUM" | string;
  leftField?: string;
  rightField?: string;
  literal?: string;
}

export interface PipelineAggregateExpr {
  outputField: string;
  op: "COUNT" | "SUM" | "AVG" | "MIN" | "MAX" | "COUNT_DISTINCT" | "PERCENTILE" | string;
  field?: string;
  percentile?: number;
}

export interface PipelineWindowOrderField {
  field: string;
  direction?: "ASC" | "DESC" | string;
}

export interface PipelineWindowExpr {
  outputField: string;
  fn: "DEDUPLICATE" | "ROW_NUMBER" | "RANK" | "DENSE_RANK" | "LAG" | "LEAD" | "SUM" | "AVG" | "MIN" | "MAX" | "COUNT" | string;
  field?: string;
  offset?: number;
  defaultValue?: string;
  framePreceding?: number;
  frameFollowing?: number;
}

export interface PipelineQualityRule {
  name: string;
  kind: PipelineRuleKind;
  field: string;
  min?: number;
  max?: number;
  pattern?: string;
  allowedValues?: string[];
  refObjectType?: string;
  severity: PipelineQualitySeverity;
  message?: string;
}

export interface PipelineNodeConfig {
  sourceKind?: "OBJECT_TYPE" | "PG_TABLE" | "INLINE" | "CONNECTOR" | "ICEBERG_DATASET" | string;
  objectType?: string;
  tableName?: string;
  columns?: string[];
  inlineRows?: Array<Record<string, unknown>>;
  watermarkColumn?: string;
  connectorName?: string;
  connectorFormat?: "parquet" | "csv" | "json" | string;
  resourcePath?: string;
  datasetName?: string;
  datasetBranch?: string;
  datasetSnapshotId?: string;
  incrementalMode?: "FULL" | "WATERMARK" | "SNAPSHOT" | string;
  field?: string;
  op?: string;
  value?: string;
  values?: string[];
  joinType?: "INNER" | "LEFT" | "RIGHT" | "FULL" | "SEMI" | "ANTI" | string;
  leftNodeId?: string;
  rightNodeId?: string;
  leftKey?: string;
  rightKey?: string;
  rightPrefix?: string;
  selectRightColumns?: string[];
  unionMode?: "UNION_ALL" | "UNION" | string;
  expressions?: PipelineDeriveExpr[];
  groupBy?: string[];
  aggregations?: PipelineAggregateExpr[];
  windowMode?: "DEDUPLICATE" | "COMPUTE" | string;
  partitionBy?: string[];
  windowOrderBy?: PipelineWindowOrderField[];
  windows?: PipelineWindowExpr[];
  pivotMode?: "PIVOT" | "UNPIVOT" | string;
  pivotGroupBy?: string[];
  pivotOnField?: string;
  pivotValueField?: string;
  pivotValues?: string[];
  pivotAgg?: "SUM" | "AVG" | "MIN" | "MAX" | "COUNT" | "FIRST" | string;
  unpivotKeepColumns?: string[];
  unpivotValueColumns?: string[];
  unpivotNameColumn?: string;
  unpivotValueColumn?: string;
  sql?: string;
  inputAliases?: Record<string, string>;
  runtimeName?: string;
  functionRef?: string;
  transferMode?: "AUTO" | "JSON_BATCH" | "S3_PARQUET" | string;
  batchSize?: number;
  timeoutSeconds?: number;
  params?: Record<string, unknown>;
  logicFunction?: string;
  inputMapping?: Record<string, string>;
  outputColumns?: Record<string, string>;
  providerMode?: "live" | "replay" | string;
  promptVersion?: string;
  maxRows?: number;
  concurrency?: number;
  onError?: "FAIL" | "QUARANTINE" | string;
  rules?: PipelineQualityRule[];
  targetKind?: "OBJECT_TYPE" | "ICEBERG_DATASET" | string;
  targetObjectType?: string;
  pkField?: string;
  columnMapping?: Record<string, string>;
  writeMode?: string;
  datasetWriteMode?: "APPEND" | "OVERWRITE" | "MERGE" | "SCD_TYPE_2" | string;
  mergeKeys?: string[];
  deleteWhen?: string;
  partialUpdate?: boolean;
  businessKeys?: string[];
  orderByColumn?: string;
  closeDeletedRows?: boolean;
  expectedParentSnapshotId?: string;
  schemaEvolution?: "STRICT" | "ADD_COLUMNS" | string;
  datasetMarkings?: string[];
}

export interface PipelineUpstreamTrigger {
  kind: "ICEBERG_DATASET" | "OBJECT_TYPE" | string;
  name: string;
  branch?: string;
  debounceSeconds?: number;
}

export interface PipelineTriggers {
  upstreams?: PipelineUpstreamTrigger[];
}

export interface PipelineNodeSpec {
  id: string;
  kind: PipelineNodeKind;
  label: string;
  position: { x: number; y: number };
  config: PipelineNodeConfig;
}

export interface PipelineEdgeSpec {
  id: string;
  source: string;
  target: string;
}

export interface PipelineDefinition {
  id: string;
  orgId?: string;
  ontology: string;
  apiName: string;
  displayName: string;
  description?: string;
  targetObjectType?: string;
  nodes: PipelineNodeSpec[];
  edges: PipelineEdgeSpec[];
  scheduleCron?: string;
  watermarkColumn?: string;
  watermarkValue?: string;
  /** How far below the watermark a run looks for late rows: "24h" for timestamps and dates, "1000" for numbers. */
  watermarkLookback?: string;
  snapshotCursors?: Record<string, number>;
  dependsOnDatasets?: string[];
  cascadeEnabled?: boolean;
  cooldownSeconds?: number;
  triggers?: PipelineTriggers;
  status: "ACTIVE" | "PAUSED" | "DRAFT" | string;
  createdBy?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface OrchestrationNode {
  id: string;
  kind: "DATASET" | "PIPELINE" | "OBJECT_TYPE" | "MATERIALIZATION" | string;
  name: string;
  label: string;
  status?: string;
  cascadeEnabled?: boolean;
  cooldownSeconds?: number;
  lastSnapshotId?: number;
  dependsOn?: string[];
}

export interface OrchestrationEdge {
  from: string;
  to: string;
  kind: "READS" | "DEPENDS_ON" | "WRITES" | "MATERIALIZES" | string;
}

export interface OrchestrationGraph {
  ontology: string;
  maxCascadeDepth: number;
  nodes: OrchestrationNode[];
  edges: OrchestrationEdge[];
}

export interface OrchestrationEventRecord {
  id: string;
  orgId?: string;
  ontology: string;
  upstreamDataset: string;
  upstreamSnapshotId: string;
  targetKind: "PIPELINE" | "MATERIALIZATION" | string;
  targetId: string;
  targetName: string;
  cascadeDepth: number;
  status: "PENDING" | "DISPATCHED" | "SKIPPED_COOLDOWN" | "SKIPPED_MAX_DEPTH" | "FAILED" | string;
  triggeredRunId?: string;
  reason?: string;
  createdAt: string;
  processedAt?: string;
}

export interface BackfillNodePlan {
  order: number;
  targetKind: "PIPELINE" | "MATERIALIZATION" | string;
  targetId: string;
  targetName: string;
  inputs?: string[];
  outputs?: string[];
  runId?: string;
  status?: string;
  errorMessage?: string;
}

export interface BackfillPlan {
  ontology: string;
  rootDataset?: string;
  targetPipelineId?: string;
  fromSnapshotId?: string;
  toSnapshotId?: string;
  fromTime?: string;
  toTime?: string;
  estimatedTasks: number;
  nodes: BackfillNodePlan[];
}

export interface BackfillJobRecord {
  id: string;
  orgId?: string;
  ontology: string;
  rootDataset?: string;
  targetPipelineId?: string;
  fromSnapshotId?: string;
  toSnapshotId?: string;
  fromTime?: string;
  toTime?: string;
  planNodes: BackfillNodePlan[];
  completedNodes: string[];
  failedNode?: string;
  status: "PLANNED" | "RUNNING" | "SUCCEEDED" | "FAILED" | "CANCELLED" | string;
  progressPct: number;
  triggeredBy?: string;
  errorMessage?: string;
  createdAt: string;
  updatedAt: string;
  finishedAt?: string;
}

export interface PipelineNodeMetric {
  nodeId: string;
  kind: PipelineNodeKind;
  label: string;
  inputRows: number;
  outputRows: number;
  warningRows?: number;
  quarantinedRows?: number;
  failedRows?: number;
  durationMs: number;
  status: "OK" | "WARN" | "QUARANTINE" | "BLOCKED" | string;
}

export interface PipelineRuleResult {
  nodeId: string;
  ruleName: string;
  kind: PipelineRuleKind;
  field: string;
  severity: PipelineQualitySeverity;
  evaluatedRows: number;
  passedRows: number;
  failedRows: number;
  sampleReasons?: string[];
}

export interface PipelineQualityReport {
  totalInputRows: number;
  validRows: number;
  warningRows: number;
  quarantinedRows: number;
  blockingErrors: number;
  blocked: boolean;
  rules: PipelineRuleResult[];
}

export interface PipelineQuarantineRow {
  id: string;
  orgId?: string;
  pipelineId: string;
  runId: string;
  ontology: string;
  pipelineName: string;
  targetObjectType?: string;
  nodeId: string;
  ruleName: string;
  severity: PipelineQualitySeverity;
  rowPk?: string;
  rowPayload: Record<string, unknown>;
  failureReason: string;
  status: "QUARANTINED" | "REPLAYED" | "DISCARDED" | string;
  replayedBy?: string;
  replayedAt?: string;
  createdAt: string;
}

export interface QuarantineTriageItem {
  id: string;
  source: "indexer" | "pipeline";
  orgId?: string;
  ontology: string;
  objectType: string;
  sourceId?: string;
  pipelineId?: string;
  pipelineName?: string;
  runId?: string;
  nodeId?: string;
  ruleName?: string;
  fromState?: string;
  toState?: string;
  rowPk: string;
  rowPayload: Record<string, unknown>;
  patchedPayload?: Record<string, unknown>;
  redactedFields?: string[];
  failureReason: string;
  status: "QUARANTINED" | "REPLAYED" | "DISCARDED" | string;
  resolutionReason?: string;
  resolvedBy?: string;
  resolvedAt?: string;
  replayedVersion?: number;
  createdAt: string;
}

export interface QuarantineTriageListResponse {
  ontology: string;
  items: QuarantineTriageItem[];
  total: number;
  hiddenByAuth?: number;
}

export interface QuarantineBatchReplayOutcome {
  id: string;
  source: string;
  status: "REPLAYED" | "REJECTED" | "ERROR" | string;
  errorCode?: string;
  error?: string;
  violations?: string[];
  item?: QuarantineTriageItem;
}

export interface QuarantineBatchReplayResponse {
  ontology: string;
  replayed: number;
  rejected: number;
  results: QuarantineBatchReplayOutcome[];
}

export interface IcebergCommitRef {
  dataset: string;
  branch: string;
  snapshotId: string;
  rowsWritten: number;
  mode: "APPEND" | "OVERWRITE" | "MERGE" | "SCD_TYPE_2" | string;
}

export interface PipelineRunOutputRecord {
  id: string;
  orgId?: string;
  runId: string;
  pipelineId: string;
  ontology: string;
  nodeId: string;
  nodeLabel?: string;
  targetKind: "OBJECT_TYPE" | "ICEBERG_DATASET" | string;
  targetName: string;
  datasetBranch?: string;
  writeMode?: string;
  snapshotId?: string;
  inputRows: number;
  outputRows: number;
  insertedRows: number;
  updatedRows: number;
  quarantinedRows: number;
  status: "SUCCEEDED" | "BLOCKED_BY_QUALITY" | "FAILED" | string;
  errorMessage?: string;
  durationMs: number;
  createdAt?: string;
}

export interface PipelineRunRecord {
  id: string;
  orgId?: string;
  pipelineId: string;
  ontology: string;
  pipelineName: string;
  mode: "PREVIEW" | "RUN" | "REPLAY" | string;
  status: "QUEUED" | "RUNNING" | "SUCCEEDED" | "BLOCKED_BY_QUALITY" | "FAILED" | "CANCELLED" | string;
  targetObjectType?: string;
  inputRows: number;
  outputRows: number;
  insertedRows: number;
  updatedRows: number;
  warningRows: number;
  quarantinedRows: number;
  compiledSql?: string;
  nodeMetrics: PipelineNodeMetric[];
  qualityReport: PipelineQualityReport;
  watermarkBefore?: string;
  watermarkAfter?: string;
  errorMessage?: string;
  triggeredBy?: string;
  runnerId?: string;
  heartbeatAt?: string;
  cancelRequested?: boolean;
  icebergCommits?: IcebergCommitRef[];
  outputs?: PipelineRunOutputRecord[];
  sourceCursors?: Record<string, number>;
  durationMs: number;
  startedAt: string;
  finishedAt?: string;
}

export interface DatasetRecord {
  id: string;
  orgId: string;
  ontology: string;
  name: string;
  displayName: string;
  description?: string;
  catalogNamespace: string;
  tableName: string;
  warehouseLocation?: string;
  defaultBranch: string;
  markings: string[];
  schemaEvolutionPolicy: "STRICT" | "ADD_COLUMNS" | string;
  lastSnapshotId: string;
  lastRunId?: string;
  createdBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface DatasetSchemaField {
  id: number;
  name: string;
  type: string;
  required: boolean;
}

export interface DatasetSnapshot {
  snapshotId: string;
  parentSnapshotId?: string;
  sequenceNumber: number;
  timestampMs: number;
  operation: string;
  summary?: Record<string, string>;
  manifestList?: string;
}

export interface DatasetBranch {
  name: string;
  type: "branch" | "tag" | string;
  snapshotId: string;
}

export interface DatasetDetailResponse {
  dataset: DatasetRecord;
  schema?: DatasetSchemaField[];
  snapshots?: DatasetSnapshot[];
  branches?: DatasetBranch[];
  currentSnapshotId?: string;
}

export interface DatasetPreviewResult {
  dataset: string;
  branch?: string;
  snapshotId: string;
  schema: DatasetSchemaField[];
  columns: string[];
  rows: Array<Record<string, unknown>>;
  durationMs: number;
}

export interface MaterializationJob {
  id: string;
  orgId?: string;
  ontology: string;
  objectType: string;
  datasetName: string;
  mode: "FULL" | "INCREMENTAL" | string;
  scheduleCron?: string;
  includeSensitive: boolean;
  includeSystemCols: boolean;
  filterJson?: Record<string, unknown>;
  status: "ACTIVE" | "PAUSED" | string;
  lastSnapshotId: string;
  lastCursorTs?: string;
  lastRowCount: number;
  lastRunAt?: string;
  lastError?: string;
  createdBy?: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface MaterializationRun {
  id: string;
  orgId?: string;
  jobId?: string;
  ontology: string;
  objectType: string;
  datasetName: string;
  kind: "MATERIALIZE" | "TTL_ARCHIVE" | string;
  mode: string;
  snapshotId: string;
  exportedRows: number;
  prunedRows: number;
  skippedReferencedRows: number;
  skippedActiveRows: number;
  markingsInherited: string[];
  status: "RUNNING" | "SUCCEEDED" | "FAILED" | string;
  errorMessage?: string;
  triggeredBy?: string;
  startedAt: string;
  finishedAt?: string;
}

export interface PushIngestReceipt {
  id: string;
  ontology: string;
  objectType: string;
  connector: string;
  idempotencyKey: string;
  payloadSha256?: string;
  acceptedRows: number;
  insertedRows: number;
  updatedRows: number;
  unchangedRows: number;
  actor?: string;
  deduplicated?: boolean;
  receivedAt: string;
}

export interface PipelinePreviewResult {
  pipelineId: string;
  pipelineName: string;
  compiledSql: string;
  columns: string[];
  previewRows: Array<Record<string, unknown>>;
  outputPreviews?: Record<string, Array<Record<string, unknown>>>;
  quarantineRows: PipelineQuarantineRow[];
  nodeMetrics: PipelineNodeMetric[];
  qualityReport: PipelineQualityReport;
  watermarkBefore?: string;
  watermarkAfter?: string;
  durationMs: number;
}

// ---------- Visual Agent Workflow DAG Orchestrator ----------

export type AgentWorkflowNodeKind =
  | "START"
  | "AGENT_STEP"
  | "LOGIC_FN"
  | "CONDITION"
  | "PARALLEL"
  | "HUMAN_APPROVAL"
  | "ACTION_EXEC";

export interface AgentWorkflowRetryPolicy {
  maxAttempts?: number;
  initialIntervalSec?: number;
  backoffCoefficient?: number;
  timeoutSec?: number;
}

export interface AgentWorkflowNodeConfig {
  outputKey?: string;
  retryPolicy?: AgentWorkflowRetryPolicy;
  delayMs?: number;
  agentType?: string;
  promptTemplate?: string;
  systemPrompt?: string;
  model?: string;
  simulateError?: boolean;
  logicFunction?: string;
  logicParams?: Record<string, unknown>;
  expression?: string;
  field?: string;
  op?: string;
  value?: string;
  approvalPrompt?: string;
  approverRole?: string;
  approvalTimeoutHours?: number;
  actionType?: string;
  actionParams?: Record<string, unknown>;
  validateOnly?: boolean;
}

export interface AgentWorkflowNode {
  id: string;
  kind: AgentWorkflowNodeKind;
  label: string;
  position: { x: number; y: number };
  config: AgentWorkflowNodeConfig;
}

export interface AgentWorkflowEdge {
  id: string;
  source: string;
  target: string;
  branch?: string;
}

export interface AgentWorkflowDef {
  id: string;
  orgId?: string;
  ontology: string;
  apiName: string;
  displayName: string;
  description?: string;
  nodes: AgentWorkflowNode[];
  edges: AgentWorkflowEdge[];
  defaultInputs?: Record<string, unknown>;
  status?: "ACTIVE" | "PAUSED" | "DRAFT" | string;
  createdBy?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface AgentWorkflowNodeState {
  nodeId: string;
  kind: AgentWorkflowNodeKind;
  label: string;
  status: "PENDING" | "RUNNING" | "WAITING_APPROVAL" | "WAITING_FOR_REQUESTER" | "SUCCEEDED" | "FAILED" | "SKIPPED" | "REJECTED" | string;
  attempts: number;
  output?: unknown;
  error?: string;
  durationMs: number;
  startedAt?: string;
  finishedAt?: string;
}

export interface AgentWorkflowRun {
  id: string;
  orgId?: string;
  workflowId: string;
  ontology: string;
  workflowName: string;
  status: "RUNNING" | "WAITING_APPROVAL" | "WAITING_FOR_REQUESTER" | "SUCCEEDED" | "FAILED" | "CANCELLED" | string;
  providerMode: string;
  inputs: Record<string, unknown>;
  contextVars: Record<string, unknown>;
  nodeStates: Record<string, AgentWorkflowNodeState>;
  pendingApprovalNodeId?: string;
  checkpointPayload?: Record<string, unknown>;
  finalOutput?: Record<string, unknown>;
  errorMessage?: string;
  triggeredBy?: string;
  /** The agent that started the run for triggeredBy, if any. */
  startedVia?: string;
  resumedBy?: string;
  executionEngine?: "TEMPORAL" | "INLINE" | string;
  temporalWorkflowId?: string;
  temporalRunId?: string;
  canDecide?: boolean;
  cannotDecideCode?: string;
  cannotDecideReasons?: string[];
  currentStageAssignees?: string[];
  expiresAt?: string;
  startedAt: string;
  updatedAt: string;
  finishedAt?: string;
}

// ---------- Enterprise Compliance Governance (Compass / Checkpoints / JIT) ----------

export interface CompassProjectMember {
  principal: string;
  role: "OWNER" | "EDITOR" | "VIEWER" | string;
}

export interface CompassProjectResource {
  id: string;
  orgId: string;
  projectId: string;
  resourceKind:
    | "ONTOLOGY"
    | "PIPELINE"
    | "WORKSHOP_APP"
    | "AGENT_WORKFLOW"
    | "MEDIA_SET"
    | "QUIVER_ANALYSIS"
    | "LIVE_REPORT"
    | string;
  ontology?: string;
  resourceId: string;
  displayName: string;
  metadata?: Record<string, unknown>;
  addedBy?: string;
  createdAt: string;
  trashedAt?: string;
  trashedBy?: string;
  purgeAfter?: string;
}

export interface CompassProject {
  id: string;
  orgId: string;
  parentId?: string;
  slug: string;
  displayName: string;
  description?: string;
  classification: "PUBLIC" | "INTERNAL" | "CONFIDENTIAL" | "RESTRICTED" | string;
  effectiveClassification?: "PUBLIC" | "INTERNAL" | "CONFIDENTIAL" | "RESTRICTED" | string;
  markings: string[];
  inheritedMarkings?: string[];
  effectiveMarkings?: string[];
  depth?: number;
  pathSlugs?: string[];
  members: CompassProjectMember[];
  resourceCount: number;
  resources?: CompassProjectResource[];
  createdBy?: string;
  createdAt: string;
  updatedAt: string;
  trashedAt?: string;
  trashedBy?: string;
  purgeAfter?: string;
  daysRemaining?: number;
}

export interface CompassTrashListResponse {
  projects: CompassProject[];
  resources: CompassProjectResource[];
}

export type CatalogAssetKind =
  | "OBJECT_TYPE"
  | "INTERFACE_TYPE"
  | "ACTION_TYPE"
  | "FUNCTION_TYPE"
  | "SKILL_TYPE"
  | "AGENT_TYPE"
  | "AUTOMATION"
  | "EVENT_SUBSCRIPTION"
  | "WORKSHOP_APP"
  | "PIPELINE"
  | "ICEBERG_DATASET"
  | "LIVE_REPORT"
  | "MEDIA_SET"
  | "SAVED_OBJECT_SET"
  | "COMPASS_FOLDER"
  | string;

export interface CatalogSearchItem {
  id: string;
  kind: CatalogAssetKind;
  ontology?: string;
  apiName: string;
  displayName: string;
  description?: string;
  i18n?: Record<string, { displayName?: string; description?: string }>;
  classification?: string;
  markings?: string[];
  pathSlugs?: string[];
  targetPage: string;
  metadata?: Record<string, string>;
}

export interface CatalogSearchResponse {
  query: string;
  total: number;
  items: CatalogSearchItem[];
  failedKinds?: string[];
}

export interface CheckpointPolicy {
  id: string;
  orgId: string;
  apiName: string;
  displayName: string;
  scopeKind: "COMPLIANCE_EXPORT" | "ACTION_HIGH_RISK" | "SENSITIVE_READ" | "JIT_ELEVATION" | "SECRET_ACCESS" | string;
  targetPattern: string;
  minClearance?: string;
  requireJustification: boolean;
  minLength: number;
  enabled: boolean;
  updatedBy?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface CheckpointEvent {
  id: string;
  orgId: string;
  policyId?: string;
  scopeKind: string;
  actor: string;
  actorRoles: string[];
  resourceType?: string;
  resourceId?: string;
  actionName?: string;
  justification: string;
  outcome: "ALLOWED" | "DENIED" | string;
  metadata?: Record<string, unknown>;
  prevHash: string;
  entryHash: string;
  recordedAt: string;
}

export interface JITElevation {
  id: string;
  orgId: string;
  requesterId: string;
  requesterName: string;
  targetRoles: string[];
  targetClearance?: string;
  targetMarkings: string[];
  durationMinutes: number;
  justification: string;
  status: "PENDING" | "ACTIVE" | "EXPIRED" | "REVOKED" | "REJECTED" | string;
  approverId?: string;
  decisionNote?: string;
  activatedAt?: string;
  expiresAt?: string;
  revokedAt?: string;
  remainingSeconds?: number;
  canDecide?: boolean;
  cannotDecideCode?: string;
  cannotDecideReasons?: string[];
  currentStageAssignees?: string[];
  createdAt: string;
  updatedAt: string;
}

export interface ReadAuditEvent {
  id: string;
  orgId: string;
  ontology: string;
  channel: string;
  operation: string;
  actor: string;
  actorRoles: string[];
  ipAddr?: string;
  objectType?: string;
  objectPk?: string;
  sensitivity?: string;
  markings?: string[];
  queryHash?: string;
  returnedCount: number;
  samplePks?: string[];
  redactedFields?: string[];
  outcome: "ALLOWED" | "DENIED" | string;
  metadata?: Record<string, unknown>;
  prevHash: string;
  entryHash: string;
  recordedAt: string;
}

export interface AuditRetentionPolicy {
  orgId: string;
  retentionDays: number;
  archiveS3Prefix?: string;
  autoArchiveEnabled?: boolean;
  archiveCron?: string;
  pruneAfterArchive?: boolean;
  archiveStorageReady?: boolean;
  readAuditMode: "sensitive" | "all_sync" | string;
  updatedBy?: string;
  updatedAt?: string;
}

export interface AuditArchiveReceipt {
  id: string;
  orgId: string;
  tableName: "iam.audit_log" | "oms.secret_audit" | "iam.checkpoint_event" | "audit.read_log" | string;
  archiveDate: string;
  rowCount: number;
  byteSize: number;
  parquetKey: string;
  manifestKey: string;
  parquetSha256: string;
  manifestSha256: string;
  firstEntryHash?: string;
  lastEntryHash?: string;
  chainVerified: boolean;
  prunedRows: number;
  status: "ARCHIVED" | "PRUNED" | "FAILED" | string;
  errorMessage?: string;
  triggeredBy?: string;
  createdAt: string;
  verifiedAt?: string;
  prunedAt?: string;
}

export interface AuditArchiveTablePlan {
  tableName: string;
  pendingDates: string[];
  prunableDates: string[];
  archivedDays: number;
  prunedDays: number;
  archivedRows: number;
  archivedBytes: number;
  prunedRows: number;
  error?: string;
}

export interface AuditArchiveRunSummary {
  orgId: string;
  dryRun: boolean;
  pruneRequested: boolean;
  retentionDays: number;
  beforeDate: string;
  pruneCutoffDate: string;
  archiveS3Prefix: string;
  tables: AuditArchiveTablePlan[];
  receipts: AuditArchiveReceipt[];
  totalArchivedRows: number;
  totalArchivedBytes: number;
  totalPrunedRows: number;
  failures: number;
}

export interface AuditArchiveDownloadInfo {
  receiptId: string;
  kind: "parquet" | "manifest" | string;
  filename: string;
  contentType: string;
  sha256: string;
  downloadUrl: string;
  expiresAt: string;
}

export interface SCIMToken {
  id: string;
  orgId: string;
  name: string;
  tokenPrefix: string;
  description?: string;
  status: "ACTIVE" | "REVOKED" | string;
  expiresAt?: string;
  lastUsedAt?: string;
  createdBy?: string;
  createdAt: string;
  revokedAt?: string;
}

export interface SCIMTokensResponse {
  orgId: string;
  endpoint: string;
  tokens: SCIMToken[];
}

export interface SCIMCreateTokenResponse {
  token: SCIMToken;
  secret: string;
  endpoint: string;
}

export interface AuditLedgerStatus {
  table: string;
  totalRows: number;
  hashedRows: number;
  hashAlgCounts?: Record<string, number>;
  chainVerified: boolean;
  oldestRecord?: string;
  newestRecord?: string;
  latestHash?: string;
  latestHashAlg?: string;
}

export interface AuditIntegrityReport {
  orgId: string;
  verifiedAt: string;
  allChainsValid: boolean;
  retentionDays: number;
  readAuditMode: string;
  minRetentionDays: number;
  cryptoProfile?: string;
  activeHashAlg?: string;
  cipher?: string;
  jwtSigningAlg?: string;
  activeKid?: string;
  ledgers: AuditLedgerStatus[];
}

export interface CryptoProfileBaseline {
  profile: "standard" | "gm" | string;
  cipher: string;
  cipherPrefix: string;
  kmsProvider?: "local" | "vault_transit" | "http_kms" | string;
  kmsKeyId?: string;
  kmsEnvelopeActive?: boolean;
  kmsFormat?: string;
  hashAlg: "SHA256" | "SM3" | string;
  jwtSigningAlg: string;
  activeKid?: string;
  supportedSigningAlgs: string[];
  gmSelfTestPassed: boolean;
  allChainsValid: boolean;
  totalByHashAlg: Record<string, number>;
  ledgers?: AuditLedgerStatus[];
  checkedAt: string;
}

export interface AuditSIEMCursor {
  sinkId: string;
  orgId: string;
  tableName: string;
  lastCreatedAt: string;
  lastId: string;
  deliveredCount: number;
  updatedAt: string;
}

/** Why a delivery failed. It is absent if the platform itself failed. */
export type AuditSIEMFailureKind =
  | "EGRESS_DENIED"
  | "CONNECTION_FAILED"
  | "SECRET_UNAVAILABLE"
  | "SECRET_MALFORMED"
  | "AUTH_REJECTED"
  | "RECEIVER_ERROR";

export interface AuditSIEMSink {
  id: string;
  orgId: string;
  name: string;
  kind: "SYSLOG_TLS" | "WEBHOOK";
  endpoint: string;
  tables: string[];
  authSecretRef?: string;
  /** How a webhook presents its secret; the secret of BASIC is user:password. */
  authType: "BEARER" | "BASIC";
  tlsCaPem?: string;
  hmacAlg: "SHA256" | "SM3";
  enabled: boolean;
  /** Why an upgrade disabled the sink; empty once it is enabled again. */
  disabledReason?: "ENV_SECRET_REF" | "PLAINTEXT_SECRET_REMOVED" | "ENDPOINT_NOT_HTTPS" | "ENDPOINT_CREDENTIALS_REMOVED";
  lastError?: string;
  lastErrorKind?: AuditSIEMFailureKind;
  lastErrorStatusCode?: number;
  lastDeliveredAt?: string;
  cursors?: AuditSIEMCursor[];
  createdAt: string;
  updatedAt: string;
}

export interface UpsertAuditSIEMSinkRequest {
  name: string;
  kind: "SYSLOG_TLS" | "WEBHOOK";
  endpoint: string;
  tables?: string[];
  authSecretRef?: string;
  authType?: "BEARER" | "BASIC";
  tlsCaPem?: string;
  hmacAlg?: "SHA256" | "SM3";
  enabled?: boolean;
}

export interface AuditSIEMTestResult {
  sinkId: string;
  kind: string;
  endpoint: string;
  delivered: boolean;
  hmacAlg?: string;
  statusCode?: number;
  latencyMs: number;
  error?: string;
  errorKind?: AuditSIEMFailureKind;
  testedAt: string;
}

export interface PurgeResult {
  orgId: string;
  dryRun: boolean;
  retentionDays: number;
  cutoff: string;
  deletedByTable: Record<string, number>;
  totalDeleted: number;
  anchorCreated: boolean;
}

export interface ErasureReceipt {
  id: string;
  orgId: string;
  targetKind: "OBJECT" | "USER" | string;
  ontology?: string;
  objectType?: string;
  targetId: string;
  actor: string;
  justification: string;
  suppressResync: boolean;
  summary?: Record<string, unknown>;
  receiptSha256: string;
  recordedAt: string;
}

export interface ErasedTombstone {
  orgId: string;
  ontology: string;
  objectType: string;
  pk: string;
  receiptId?: string;
  erasedBy?: string;
  erasedAt: string;
}

// ---------- Lightweight Container Function Hosting ----------

export type FunctionHostDriver = "DOCKER" | "KUBERNETES" | "EXTERNAL" | string;
export type FunctionReleaseStatus =
  | "DEPLOYING"
  | "READY"
  | "CANARY"
  | "ACTIVE"
  | "STANDBY"
  | "RETIRED"
  | "FAILED"
  | string;
export type FunctionRolloutRuleKind = "HEADER" | "GROUP" | "BRANCH" | string;

export interface FunctionDiscoveredItem {
  ref: string;
  kind: "action" | "query" | string;
  description?: string;
}

export interface FunctionRolloutRule {
  id: string;
  kind: FunctionRolloutRuleKind;
  matchValue: string;
  targetVersion: string;
  description?: string;
}

export interface FunctionRelease {
  id: string;
  orgId: string;
  packageId: string;
  ontology: string;
  runtimeName: string;
  version: string;
  seq: number;
  driver: FunctionHostDriver;
  imageRef?: string;
  imageDigest?: string;
  externalUrl?: string;
  containerPort: number;
  replicas: number;
  cpuMillicores: number;
  memoryMb: number;
  pidsLimit: number;
  envSecretRefs?: Record<string, string>;
  status: FunctionReleaseStatus;
  endpoints: string[];
  containerIds: string[];
  discoveredFunctions: FunctionDiscoveredItem[];
  missingContractRefs: string[];
  healthStatus: string;
  failureReason?: string;
  notes?: string;
  createdBy?: string;
  createdAt: string;
  activatedAt?: string;
  retiredAt?: string;
}

export interface FunctionPackage {
  id: string;
  orgId: string;
  ontology: string;
  runtimeName: string;
  driver: FunctionHostDriver;
  language: "go" | "typescript" | "python" | "custom" | string;
  description?: string;
  runtimeTokenHint?: string;
  defaultTimeoutMs: number;
  defaultMaxConcurrency: number;
  maxStandbyReleases: number;
  autoRollbackEnabled: boolean;
  autoRollbackErrorRate: number;
  autoRollbackMinSamples: number;
  activeReleaseId?: string;
  canaryReleaseId?: string;
  canaryWeight: number;
  rolloutRules: FunctionRolloutRule[];
  createdBy?: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
  activeRelease?: FunctionRelease;
  canaryRelease?: FunctionRelease;
  releaseCount?: number;
}

export interface FunctionHostAuditEvent {
  id: number;
  orgId: string;
  ontology: string;
  runtimeName: string;
  action: string;
  actor: string;
  fromVersion?: string;
  toVersion?: string;
  summary: string;
  details?: Record<string, unknown>;
  createdAt: string;
}

export interface CloudEventEnvelope {
  specversion: string;
  id: string;
  source: string;
  type: string;
  subject: string;
  time: string;
  datacontenttype: string;
  outboxId: number;
  eventType: "ADDED" | "MODIFIED" | "REMOVED" | string;
  data: Record<string, unknown>;
}

export interface EventSubscriptionPullResponse {
  ontology: string;
  subscription: string;
  consumerGroup: string;
  startCursor: number;
  nextCursor: number;
  ackedCursor: number;
  hasMore: boolean;
  events: CloudEventEnvelope[];
}

export interface EventSubscriptionConsumerCursor {
  orgId: string;
  ontology: string;
  subscriptionName: string;
  consumerGroup: string;
  lastOutboxId: number;
  ackedBy?: string;
  deliveredCount: number;
  updatedAt: string;
}

export interface ComputeModuleReplica {
  id: string;
  orgId: string;
  moduleId: string;
  ontology: string;
  moduleName: string;
  replicaIndex: number;
  containerHandle?: string;
  endpoint?: string;
  status: "STARTING" | "HEALTHY" | "UNHEALTHY" | "RESTARTING" | "STOPPED" | string;
  healthFailures: number;
  restartCount: number;
  lastHealthAt?: string;
  lastError?: string;
  startedAt: string;
  updatedAt: string;
}

export interface ComputeModule {
  id: string;
  orgId: string;
  ontology: string;
  moduleName: string;
  displayName?: string;
  description?: string;
  driver: FunctionHostDriver;
  imageRef?: string;
  externalUrl?: string;
  containerPort: number;
  healthPath: string;
  desiredReplicas: number;
  cpuMillicores: number;
  memoryMb: number;
  pidsLimit: number;
  principalId: string;
  envSecretRefs?: Record<string, string>;
  status: "DEPLOYING" | "RUNNING" | "DEGRADED" | "STOPPED" | "FAILED" | string;
  statusReason?: string;
  tokenExpiresAt?: string;
  tokenRotatedAt?: string;
  accumulatedComputeSeconds: number;
  lastAccountedAt?: string;
  createdBy?: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
  replicas: ComputeModuleReplica[];
}

export interface ComputeModuleListResponse {
  ontology: string;
  availableDrivers: FunctionHostDriver[];
  modules: ComputeModule[];
}

export interface ComputeModuleDetailResponse {
  module: ComputeModule;
  audit: FunctionHostAuditEvent[];
  availableDrivers: FunctionHostDriver[];
}

export interface UpsertComputeModuleInput {
  displayName?: string;
  description?: string;
  driver?: FunctionHostDriver;
  imageRef?: string;
  externalUrl?: string;
  containerPort?: number;
  healthPath?: string;
  desiredReplicas?: number;
  cpuMillicores?: number;
  memoryMb?: number;
  pidsLimit?: number;
  principalId: string;
  envSecretRefs?: Record<string, string>;
  startImmediately?: boolean;
}

export interface ComputeModuleLogsResponse {
  ontology: string;
  moduleName: string;
  tail: number;
  logs: string;
}

export interface FunctionPackageListResponse {
  ontology: string;
  availableDrivers: FunctionHostDriver[];
  packages: FunctionPackage[];
}

export interface FunctionPackageDetailResponse {
  package: FunctionPackage;
  releases: FunctionRelease[];
  audit: FunctionHostAuditEvent[];
  availableDrivers: FunctionHostDriver[];
}

export interface UpdateFunctionPackageInput {
  driver?: FunctionHostDriver;
  language?: string;
  description?: string;
  defaultTimeoutMs?: number;
  defaultMaxConcurrency?: number;
  maxStandbyReleases?: number;
  autoRollbackEnabled?: boolean;
  autoRollbackErrorRate?: number;
  autoRollbackMinSamples?: number;
}

export interface CreateFunctionReleaseInput {
  version?: string;
  driver?: FunctionHostDriver;
  language?: string;
  imageRef?: string;
  externalUrl?: string;
  containerPort?: number;
  replicas?: number;
  cpuMillicores?: number;
  memoryMb?: number;
  pidsLimit?: number;
  envSecretRefs?: Record<string, string>;
  notes?: string;
  promoteImmediately?: boolean;
  skipContractCheck?: boolean;
  branch?: string;
}

export interface FunctionRolloutUpdateInput {
  canaryVersion: string;
  canaryWeight: number;
  rolloutRules: FunctionRolloutRule[];
}

export interface FunctionReleaseLogsResponse {
  ontology: string;
  runtimeName: string;
  version: string;
  tail: number;
  logs: string;
}

// ---------- Notification Center (In-App Inbox, Preferences, SMTP / Feishu / DingTalk / WeCom / Signed Webhook) ----------

export type NotificationChannelKind = "EMAIL_SMTP" | "FEISHU" | "DINGTALK" | "WECOM" | "WEBHOOK";
export type NotificationCategory =
  | "ACTION_APPROVAL"
  | "SCENARIO_APPROVAL"
  | "AGENT_APPROVAL"
  | "PROPOSAL_REVIEW"
  | "ACTION_NOTIFY"
  | "COMMENT_MENTION"
  | "EXTRACTION_REVIEW"
  | "REPORT_SUBSCRIPTION";
export type NotificationSeverity = "INFO" | "WARNING" | "URGENT";
export type NotificationDeliveryStatus = "PENDING" | "SENDING" | "SENT" | "DEAD_LETTER";

export interface NotificationInboxItem {
  id: string;
  orgId?: string;
  recipientId: string;
  ontology?: string;
  category: NotificationCategory;
  severity: NotificationSeverity;
  title: string;
  body: string;
  deepLink?: string;
  resourceKind?: string;
  resourceId?: string;
  requesterId?: string;
  metadata?: Record<string, unknown>;
  dedupeKey?: string;
  readAt?: string | null;
  createdAt: string;
}

export interface NotificationInboxResponse {
  data: NotificationInboxItem[];
  unreadCount: number;
}

export interface NotificationPreference {
  orgId?: string;
  userId?: string;
  category: NotificationCategory;
  inAppEnabled: boolean;
  emailEnabled: boolean;
  feishuEnabled: boolean;
  dingtalkEnabled: boolean;
  wecomEnabled?: boolean;
  webhookEnabled?: boolean;
  updatedAt?: string;
}

// ---------- IAM Expiring Grants & Access Recertification ----------

export interface ExpiringGrantSweepResult {
  sweptAt: string;
  groupMembersRevoked: number;
  rolesRevoked: number;
  markingsRevoked: number;
  cipherLicensesRevoked: number;
  totalRevoked: number;
}

export type AccessReviewScopeKind = "MARKING" | "ROLE" | "GROUP" | "CIPHER_LICENSE" | "ALL_HIGH_SENSITIVITY";

export interface AccessReviewCampaign {
  id: string;
  orgId: string;
  name: string;
  description?: string;
  scopeKind: AccessReviewScopeKind;
  scopeTarget?: string;
  status: "OPEN" | "SEALED" | "CANCELLED";
  dueAt?: string;
  createdBy: string;
  sealedBy?: string;
  sealedAt?: string;
  prevReceiptHash?: string;
  receiptHash?: string;
  hashAlgorithm: string;
  revokedCount: number;
  keptCount: number;
  totalItems?: number;
  pendingItems?: number;
  createdAt: string;
  updatedAt: string;
}

export interface AccessReviewItem {
  id: string;
  orgId: string;
  campaignId: string;
  grantKind: "GROUP_MEMBER" | "ROLE_ASSIGNMENT" | "PRINCIPAL_MARKING" | "CIPHER_LICENSE";
  targetId: string;
  targetLabel: string;
  ontology?: string;
  subjectType: string;
  subjectId: string;
  expiresAt?: string;
  decision: "PENDING" | "KEEP" | "REVOKE";
  decidedBy?: string;
  decidedAt?: string;
  note?: string;
  revokedApplied: boolean;
  createdAt: string;
}

export interface AccessReviewCampaignDetail {
  campaign: AccessReviewCampaign;
  items: AccessReviewItem[];
}

// ---------- Unified Tenant FinOps Attribution ----------

export interface FinOpsTotals {
  apiReads: number;
  apiWrites: number;
  apiErrors: number;
  apiCalls: number;
  activeConsumers: number;
  aiRequests: number;
  aiInputTokens: number;
  aiOutputTokens: number;
  aiCacheReadTokens: number;
  aiTotalTokens: number;
  aiCostCny: number;
  pipelineRuns: number;
  pipelineFailed: number;
  pipelineDurationMs: number;
  pipelineInputRows: number;
  pipelineOutputRows: number;
  syncRuns: number;
  syncFailed: number;
  syncRows: number;
  functionCalls: number;
  activeRuntimes: number;
  totalRuntimes: number;
  datasetCount: number;
  objectTableCount: number;
  storageBytes: number;
}

export interface FinOpsOntologySummary {
  ontology: string;
  apiReads: number;
  apiWrites: number;
  apiErrors: number;
  apiCalls: number;
  aiRequests: number;
  aiTotalTokens: number;
  aiCostCny: number;
  pipelineRuns: number;
  pipelineFailed: number;
  pipelineDurationMs: number;
  pipelineOutputRows: number;
  syncRuns: number;
  syncRows: number;
  functionCalls: number;
  activeRuntimes: number;
  datasetCount: number;
  storageBytes: number;
}

export interface FinOpsConsumerSummary {
  consumerId: string;
  ontologies: string[];
  readCount: number;
  writeCount: number;
  errorCount: number;
  totalCalls: number;
  sharePercent: number;
}

export interface FinOpsModelSummary {
  provider: string;
  model: string;
  sourceKind: string;
  requests: number;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  totalTokens: number;
  costCny: number;
}

export interface FinOpsSummaryResponse {
  orgId: string;
  windowDays: number;
  ontology?: string;
  since: string;
  generatedAt: string;
  totals: FinOpsTotals;
  byOntology: FinOpsOntologySummary[];
  byConsumer: FinOpsConsumerSummary[];
  byModel: FinOpsModelSummary[];
}

export interface NotificationChannel {
  channelId: string;
  orgId?: string;
  name: string;
  kind: NotificationChannelKind;
  enabled: boolean;
  eventTypes: NotificationCategory[];
  ontologyScope: string[];
  config: Record<string, unknown>;
  secretRef?: string;
  createdBy?: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface NotificationChannelInput {
  name: string;
  kind: NotificationChannelKind;
  enabled?: boolean;
  eventTypes?: NotificationCategory[];
  ontologyScope?: string[];
  config: Record<string, unknown>;
  secretRef?: string;
}

export interface NotificationTestResult {
  channelId: string;
  channelKind: NotificationChannelKind;
  success: boolean;
  target?: string;
  error?: string;
  errorCode?: string;
  secretRef?: string;
  latencyMs: number;
}

export interface NotificationDelivery {
  deliveryId: string;
  orgId?: string;
  inboxItemId?: string;
  channelId: string;
  channelKind: NotificationChannelKind;
  recipientId?: string;
  recipientTarget?: string;
  subject: string;
  payload?: Record<string, unknown>;
  status: NotificationDeliveryStatus;
  attempts: number;
  maxAttempts: number;
  nextAttemptAt: string;
  lastError?: string;
  errorCode?: string;
  secretRef?: string;
  dedupeKey?: string;
  sentAt?: string | null;
  createdAt: string;
  updatedAt: string;
}

export interface NotificationDeliveriesResponse {
  data: NotificationDelivery[];
  deadLetterCount: number;
}

export interface NotificationStreamEvent {
  orgId?: string;
  recipientId: string;
  itemId: string;
  category: NotificationCategory;
  severity: NotificationSeverity;
  title: string;
  ontology?: string;
}

// ---------- Developer Ecosystem (App-Scoped SDKs & Releases) ----------

export type SDKLanguage = "ts" | "react" | "react-package" | "python" | "java" | "go";

export interface SDKDriftIssue {
  kind: string;
  assetKind: string;
  assetName: string;
  message: string;
}

export interface SDKSubsetReport {
  explicitObjectTypes: string[];
  inferredObjectTypes: string[];
  explicitInterfaces: string[];
  inferredInterfaces: string[];
  explicitLinkTypes: string[];
  inferredLinkTypes: string[];
  explicitActionTypes: string[];
  explicitFunctionTypes: string[];
  explicitAgentTypes?: string[];
  includeMediaSets?: boolean;
  drift?: SDKDriftIssue[];
}

export interface SDKApplication {
  id: string;
  orgId: string;
  ontology: string;
  apiName: string;
  displayName: string;
  description?: string;
  oauthClientId?: string;
  objectTypes: string[];
  interfaces: string[];
  linkTypes: string[];
  actionTypes: string[];
  functionTypes: string[];
  agentTypes?: string[];
  includeMediaSets?: boolean;
  latestSdkVersion: string;
  createdBy: string;
  updatedBy: string;
  createdAt: string;
  updatedAt: string;
  branch?: string;
  preReleaseVersion?: string;
  ontologyVersion: number;
  closure: SDKSubsetReport;
  drift: SDKDriftIssue[];
  driftCount: number;
}

export interface SDKApplicationInput {
  apiName: string;
  displayName: string;
  description?: string;
  oauthClientId?: string;
  objectTypes: string[];
  interfaces: string[];
  linkTypes: string[];
  actionTypes: string[];
  functionTypes: string[];
  agentTypes?: string[];
  includeMediaSets?: boolean;
  latestSdkVersion?: string;
}

export interface SDKApplicationRelease {
  id: string;
  orgId: string;
  appId: string;
  ontology: string;
  sdkVersion: string;
  ontologyVersion: number;
  languages: string[];
  scopeSnapshot: SDKSubsetReport;
  checksumSha256: string;
  notes?: string;
  createdBy: string;
  createdAt: string;
}

export interface GeneratedSDKPreview {
  lang: SDKLanguage;
  branch?: string;
  isPreRelease?: boolean;
  filename: string;
  contentType: string;
  checksumSha256: string;
  ontologyVersion: number;
  sdkVersion: string;
  closure: SDKSubsetReport;
  drift: SDKDriftIssue[];
  isBinary: boolean;
  code?: string;
  archiveBase64?: string;
}

// ---------- Governed Watermarked Export, Four-Eyes Security Governance & Access What-If ----------

export type GovernedExportFormat = "csv" | "xlsx" | "parquet";

export interface GovernedExportJob {
  id: string;
  orgId: string;
  ontology: string;
  objectType: string;
  format: GovernedExportFormat;
  mode?: "sync" | "async_stream" | string;
  rowCount: number;
  processedRows?: number;
  totalEstimated?: number;
  lastCursor?: string;
  s3Key?: string;
  byteSize?: number;
  errorSummary?: string;
  redactedColumns: string[];
  markingsSeen?: string[];
  watermarkDigest: string;
  justification?: string;
  status: "PENDING_APPROVAL" | "APPROVED" | "RUNNING" | "COMPLETED" | "FAILED" | "REJECTED";
  requestedBy: string;
  approvedBy?: string;
  decisionNote?: string;
  canDecide?: boolean;
  cannotDecideCode?: string;
  cannotDecideReasons?: string[];
  currentStageAssignees?: string[];
  expiresAt?: string;
  createdAt: string;
  updatedAt: string;
  completedAt?: string;
}

export interface GovernedExportResult {
  mode: "DOWNLOADED" | "PENDING_APPROVAL" | "ASYNC_RUNNING";
  blob?: Blob;
  filename?: string;
  watermark?: string;
  exportId?: string;
  rowCount?: number;
  redactedColumns?: string[];
  job?: GovernedExportJob;
}

export interface ObjectSuggestion {
  objectType: string;
  pk: string;
  rid: string;
  title: string;
  subtitle?: string;
  matchedField?: string;
  score: number;
  markings?: string[];
}

export interface SuggestObjectsResult {
  ontologyVersion: number;
  suggestions: ObjectSuggestion[];
}

export interface TimeSeriesBatchItemRequest {
  objectType: string;
  pk: string;
  property: string;
  from?: string;
  to?: string;
  interval?: string;
  agg?: string;
  limit?: number;
}

export interface TimeSeriesBatchPointsResult {
  ontologyVersion: number;
  results: Array<{
    objectType: string;
    pk: string;
    property: string;
    seriesId?: string;
    source?: string;
    unit?: string;
    dimension?: string;
    interval?: string;
    agg?: string;
    points: Array<{ ts: string; value: number; quality?: string }>;
    truncated?: boolean;
    errorCode?: string;
    error?: string;
  }>;
}

export interface VectorBackfillJob {
  id: string;
  orgId?: string;
  ontology: string;
  ontologyVersion: number;
  objectType: string;
  property: string;
  embeddingMode: "live" | "deterministic" | "text" | string;
  batchSize: number;
  rateLimitRps: number;
  lastPk?: string;
  processedRows: number;
  totalEstimated: number;
  failedRows: number;
  status: "PENDING" | "RUNNING" | "PAUSED" | "SUCCEEDED" | "FAILED" | "CANCELLED" | string;
  errorSummary?: string;
  createdBy?: string;
  startedAt?: string;
  finishedAt?: string;
  createdAt: string;
  updatedAt: string;
}

export interface SecurityGovernancePolicy {
  orgId: string;
  requireDualApprovalForSecurity: boolean;
  exportMaxRows: number;
  exportApprovalThresholdRows: number;
  exportRequire428OnSensitive: boolean;
  updatedBy?: string;
  updatedAt?: string;
}

export type SecurityChangeKind =
  | "MARKING_POLICY"
  | "RESTRICTED_VIEW"
  | "EGRESS_POLICY"
  | "SCIM_TOKEN"
  | "AUDIT_RETENTION"
  | "ROLE_BINDING"
  | "CIPHER_LICENSE"
  | "SERVICE_PRINCIPAL_GRANT";

export interface SecurityChangeRequest {
  id: string;
  orgId: string;
  changeKind: SecurityChangeKind;
  targetId: string;
  payload: Record<string, unknown>;
  diffSummary: string;
  requestedBy: string;
  justification: string;
  status: "PENDING" | "APPROVED" | "REJECTED" | "EXECUTED" | "CANCELLED";
  decidedBy?: string;
  decisionNote?: string;
  decidedAt?: string;
  executedAt?: string;
  errorMessage?: string;
  canDecide?: boolean;
  cannotDecideCode?: string;
  cannotDecideReasons?: string[];
  currentStageAssignees?: string[];
  expiresAt?: string;
  createdAt: string;
  updatedAt: string;
}

export interface AccessSimulateRequest {
  userId: string;
  ontology: string;
  addGroups?: string[];
  removeGroups?: string[];
  addRoles?: string[];
  removeRoles?: string[];
  addMarkings?: string[];
  removeMarkings?: string[];
  addPurposes?: string[];
  removePurposes?: string[];
  addCipherLicenses?: string[];
  removeCipherLicenses?: string[];
}

export interface SimulatedPrincipalSummary {
  userId: string;
  username: string;
  groups: string[];
  roles: string[];
  clearance: string;
  markings: string[];
  purposes?: string[];
  cipherLicenses?: string[];
}

export interface SimulatedRestrictedViewDelta {
  objectType: string;
  hasRestrictedView: boolean;
  beforeAccessible: boolean;
  afterAccessible: boolean;
  beforeBypassed: boolean;
  afterBypassed: boolean;
  beforeVisibleCount?: number | null;
  afterVisibleCount?: number | null;
}

export interface SimulatedObjectTypeFourDimDelta {
  objectType: string;
  hasRestrictedView: boolean;
  beforeAccessible: boolean;
  afterAccessible: boolean;
  beforeBypassed: boolean;
  afterBypassed: boolean;
  beforeVisibleCount?: number | null;
  afterVisibleCount?: number | null;
  unlockedMaskingProperties: string[];
  newlyMaskedProperties: string[];
  beforeCipherEncryptProperties: string[];
  afterCipherEncryptProperties: string[];
  beforeCipherDecryptProperties: string[];
  afterCipherDecryptProperties: string[];
  requirePurpose: boolean;
  allowedPurposes: string[];
  beforePurposeAllowed: boolean;
  afterPurposeAllowed: boolean;
  unlockedPurposeProperties: string[];
  newlyPurposeMaskedProperties: string[];
}

export interface AccessSimulateResult {
  ontology: string;
  ontologyVersion: number;
  sideEffects: string;
  before: SimulatedPrincipalSummary;
  after: SimulatedPrincipalSummary;
  gainedObjectTypes: string[];
  lostObjectTypes: string[];
  gainedPurposeObjectTypes?: string[];
  lostPurposeObjectTypes?: string[];
  restrictedViewDeltas: SimulatedRestrictedViewDelta[];
  objectTypeFourDimDeltas?: SimulatedObjectTypeFourDimDelta[];
  unlockedProperties: string[];
  newlyRedactedProperties: string[];
  gainedCipherEncryptProperties?: string[];
  lostCipherEncryptProperties?: string[];
  gainedCipherDecryptProperties?: string[];
  lostCipherDecryptProperties?: string[];
  gainedWorkshopApps: string[];
  lostWorkshopApps: string[];
  gainedWorkshopPages: string[];
  lostWorkshopPages: string[];
  gainedActions: string[];
  lostActions: string[];
}

export interface AccessPurpose {
  code: string;
  orgId?: string;
  displayName: string;
  description?: string;
  allowedOntologies: string[];
  allowedMarkings: string[];
  status: "ACTIVE" | "DISABLED" | string;
  createdBy?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface PurposeGrant {
  id: string;
  orgId?: string;
  purposeCode: string;
  subjectType: "user" | "group" | string;
  subjectId: string;
  subjectName?: string;
  expiresAt?: string | null;
  approvalRef?: string;
  grantedBy?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface EmergencyAccessSession {
  id: string;
  orgId?: string;
  responderId: string;
  responderUsername: string;
  incidentTicket: string;
  justification: string;
  grantedMarkings: string[];
  grantedRoles: string[];
  grantedPurposes: string[];
  expiresAt: string;
  remainingSeconds?: number;
  status: "ACTIVE" | "EXPIRED" | "REVOKED" | "REVIEWED" | string;
  revokedBy?: string;
  revokedReason?: string;
  revokedAt?: string | null;
  reviewerId?: string;
  reviewerUsername?: string;
  reviewNote?: string;
  reviewedAt?: string | null;
  createdAt?: string;
  updatedAt?: string;
}

export interface EmergencySessionAuditSummary {
  readEventCount: number;
  actionEventCount: number;
  recentReads?: Array<Record<string, unknown>>;
  recentActions?: Array<Record<string, unknown>>;
}

export interface MyAccessPurposesResponse {
  purposes: AccessPurpose[];
  codes: string[];
  emergencySession?: EmergencyAccessSession | null;
}

export interface ActivateEmergencyAccessRequest {
  incidentTicket: string;
  justification: string;
  mfaCode: string;
  durationMinutes: number;
  grantedMarkings?: string[];
  grantedRoles?: string[];
  grantedPurposes?: string[];
}

export interface ApplyBatchItemResult {
  index: number;
  result?: ApplyResult;
  error?: { errorCode?: string; message?: string };
}

export interface ApplyBatchResponse {
  atomic?: boolean;
  results: ApplyBatchItemResult[];
}

export interface GraphNodeRef {
  objectType: string;
  pk: string;
}

export interface ShortestPathRequest {
  from: GraphNodeRef;
  to: GraphNodeRef;
  maxHops?: number;
  maxVisited?: number;
  linkTypes?: string[];
  weightProperty?: string;
  asOf?: string;
}

export interface GraphPathNode {
  objectType: string;
  pk: string;
  title: string;
  properties?: Record<string, unknown>;
  __redacted?: string[];
  markings?: string[];
}

export interface GraphPathEdge {
  fromObjectType: string;
  fromPk: string;
  toObjectType: string;
  toPk: string;
  linkType: string;
  navName: string;
  weight?: number;
}

export interface ShortestPathResult {
  found: boolean;
  hops: number;
  totalWeight?: number;
  visitedCount: number;
  path: GraphPathNode[];
  edges: GraphPathEdge[];
  asOf?: string;
  ontologyVersion: number;
}

export interface GraphNodeRef {
  objectType: string;
  pk: string;
}

export interface GraphAnalyticsRequest {
  seeds?: GraphNodeRef[];
  objectSet?: Record<string, unknown>;
  linkTypes?: string[];
  maxHops?: number;
  maxNodes?: number;
  maxEdges?: number;
  algorithms?: Array<"pagerank" | "degree" | "betweenness" | "components" | string>;
  directed?: boolean;
  dampingFactor?: number;
  weightProperty?: string;
  scenarioId?: string;
  compareBaseline?: boolean;
  includeEdges?: boolean;
  ontologyVersion?: number;
}

export interface GraphNodeMetrics {
  objectType: string;
  pk: string;
  title: string;
  hop: number;
  inDegree: number;
  outDegree: number;
  totalDegree: number;
  degreeDelta?: number;
  pageRank: number;
  pageRankDelta?: number;
  betweenness: number;
  betweennessDelta?: number;
  componentId: number;
  componentSize: number;
  baselineComponentId?: number;
}

export interface GraphComponentSummary {
  componentId: number;
  size: number;
  sampleNodes: GraphNodeRef[];
}

export interface GraphAnalyticsResult {
  ontologyVersion: number;
  scenarioId?: string;
  algorithms: string[];
  nodeCount: number;
  edgeCount: number;
  componentCount: number;
  baselineComponentCount?: number;
  componentSplitDelta?: number;
  removedNodes?: GraphNodeRef[];
  nodes: GraphNodeMetrics[];
  components: GraphComponentSummary[];
  edges?: GraphPathEdge[];
}

export interface GraphMotifHop {
  fromType: string;
  link: string;
  direction?: "OUTBOUND" | "INBOUND" | "ANY" | string;
  toType: string;
  nodeWhere?: Record<string, unknown>;
  edgeWhere?: Record<string, unknown>;
}

export interface GraphMotifRequest {
  seeds?: GraphNodeRef[];
  objectSet?: Record<string, unknown>;
  startWhere?: Record<string, unknown>;
  hops: GraphMotifHop[];
  allowCycles?: boolean;
  limit?: number;
  maxNodes?: number;
  maxEdges?: number;
  scenarioId?: string;
  ontologyVersion?: number;
}

export interface GraphMotifMatch {
  nodes: GraphPathNode[];
  edges: GraphPathEdge[];
}

export interface GraphMotifResult {
  ontologyVersion: number;
  scenarioId?: string;
  matchCount: number;
  truncated?: boolean;
  exploredNodes: number;
  exploredEdges: number;
  paths: GraphMotifMatch[];
}

export interface GraphTimelineEvent {
  timestamp: string;
  objectType: string;
  pk: string;
  title: string;
  version: number;
  op: string;
  source: string;
  actor: string;
  actionRid?: string;
  changedFields?: string[];
  properties?: Record<string, unknown>;
  __redacted?: string[];
}

export interface GraphTimelineResult {
  events: GraphTimelineEvent[];
  nodeCount: number;
  from?: string;
  to?: string;
  ontologyVersion: number;
}

export interface VertexGraphView {
  viewId: string;
  orgId?: string;
  ontology: string;
  name: string;
  description?: string;
  tags: string[];
  visibility: "PRIVATE" | "SHARED" | "ORG" | string;
  state: Record<string, unknown>;
  createdBy: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
  myRole?: "VIEWER" | "EDITOR" | "OWNER" | string;
  shares?: SavedObjectSetShare[];
}

export interface LiveReportParameter {
  name: string;
  label?: string;
  kind: "objectRef" | "objectSet" | "string" | "date" | "timestamp" | string;
  objectType?: string;
  interfaceType?: string;
  required?: boolean;
  defaultValue?: unknown;
}

export interface LiveReportSection {
  id: string;
  kind:
    | "markdown"
    | "kpi"
    | "aggregation"
    | "chart"
    | "table"
    | "graph_summary"
    | "process_summary"
    | "timeseries"
    | "spatial_map"
    | "quiver_card"
    | "scenario_summary"
    | string;
  title: string;
  markdown?: string;
  objectType?: string;
  objectPk?: string;
  objectRefParam?: string;
  objectSetParam?: string;
  where?: Record<string, unknown>;
  op?: string;
  interval?: string;
  chartType?: "bar" | "line" | "pie" | string;
  field?: string;
  geoProperty?: string;
  groupBy?: string;
  columns?: string[];
  unit?: string;
  limit?: number;
  graphViewId?: string;
  quiverBoardId?: string;
  quiverCardId?: string;
  scenarioId?: string;
  scenarioParam?: string;
  stateProperty?: string;
  slaThresholdSeconds?: number;
  windowDays?: number;
}

export interface LiveReport {
  reportId: string;
  orgId?: string;
  ontology: string;
  title: string;
  description?: string;
  tags: string[];
  visibility: "PRIVATE" | "SHARED" | "ORG" | string;
  parameters?: LiveReportParameter[];
  sections: LiveReportSection[];
  createdBy: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
  myRole?: "VIEWER" | "EDITOR" | "OWNER" | string;
  shares?: SavedObjectSetShare[];
}

export interface EvaluatedProcessEdge {
  from: string;
  to: string;
  transitionCount: number;
  avgSeconds: number;
  p90Seconds: number;
  slaBreachCount: number;
}

export interface EvaluatedProcessSummary {
  objectType: string;
  stateProperty: string;
  totalCases: number;
  slaBreachCases: number;
  avgCycleSeconds: number;
  bottlenecks?: EvaluatedProcessEdge[];
}

export interface EvaluatedTimeSeriesStats {
  count: number;
  min: number;
  max: number;
  avg: number;
  latest: number;
}

export interface EvaluatedSpatialFeature {
  pk: string;
  title?: string;
  lat: number;
  lon: number;
  geoType?: string;
}

export interface EvaluatedQuiverCardSummary {
  boardId: string;
  boardName?: string;
  cardId: string;
  cardTitle?: string;
  cardKind?: string;
  objectType?: string;
  metricValue?: number | null;
  unit?: string;
  buckets?: Array<{ key: string; value: number }>;
}

export interface EvaluatedScenarioChange {
  objectType: string;
  pk: string;
  op: "CREATE" | "MODIFY" | "DELETE" | string;
  changedFields?: string[];
}

export interface EvaluatedScenarioSummary {
  scenarioId: string;
  title?: string;
  status?: string;
  createdCount: number;
  modifiedCount: number;
  deletedCount: number;
  typeCounts?: Record<string, number>;
  sampleChanges?: EvaluatedScenarioChange[];
}

export interface EvaluatedReportSection {
  id: string;
  kind: string;
  title: string;
  markdown?: string;
  objectType?: string;
  chartType?: string;
  metricValue?: number | null;
  unit?: string;
  buckets?: Array<{ key: string; value: number }>;
  columns?: string[];
  rows?: Array<Record<string, unknown>>;
  rowCount?: number;
  graphViewName?: string;
  graphNodeCount?: number;
  graphEdgeCount?: number;
  processSummary?: EvaluatedProcessSummary;
  timeseriesPoints?: Array<{ timestamp: string; value: number }>;
  timeseriesStats?: EvaluatedTimeSeriesStats;
  spatialFeatures?: EvaluatedSpatialFeature[];
  quiverCard?: EvaluatedQuiverCardSummary;
  scenarioSummary?: EvaluatedScenarioSummary;
  redactedColumns?: string[];
  markingsSeen?: string[];
  error?: string;
}

export interface EvaluatedLiveReport {
  reportId: string;
  ontology: string;
  ontologyVersion: number;
  title: string;
  description?: string;
  actor: string;
  orgId: string;
  branch: string;
  scenarioId?: string;
  evaluatedAt: string;
  parametersUsed?: Record<string, unknown>;
  /** Required parameters have no value: the report is for the screen only, not for PDFs and subscriptions. */
  preview?: boolean;
  missingParameters?: string[];
  totalRows: number;
  sensitivity: string;
  redactedColumns: string[];
  markingsSeen: string[];
  sections: EvaluatedReportSection[];
}

export interface LiveReportDossierJob {
  dossierJobId: string;
  orgId?: string;
  ontology: string;
  reportId: string;
  mode: "SINGLE_PDF" | "BATCH_ZIP" | string;
  targetType?: string;
  objectCount: number;
  redactedColumns: string[];
  markingsSeen: string[];
  watermarkDigest: string;
  justification?: string;
  status: "COMPLETED" | "FAILED" | string;
  requestedBy: string;
  errorMessage?: string;
  createdAt: string;
}

export interface GenerateReportDossiersRequest {
  parameterName?: string;
  objectPk?: string;
  objectType?: string;
  objectPks?: string[];
  objectSet?: Record<string, unknown>;
  savedObjectSetId?: string;
  parameters?: Record<string, unknown>;
  justification?: string;
}

export interface ReportDossierExportResult {
  blob: Blob;
  filename: string;
  contentType: string;
  dossierJobId: string;
  exportId: string;
  watermark: string;
  objectCount: number;
  redactedColumns: string[];
}

export interface ReportPDFExportResult {
  blob: Blob;
  filename: string;
  exportId: string;
  watermark: string;
  rowCount: number;
  redactedColumns: string[];
}

export interface OrganizationQuota {
  orgId: string;
  maxObjects: number;
  maxStorageBytes: number;
  maxApiQps: number;
  maxUsers: number;
  maxDailyLlmCostCny: number;
  warnThresholdPct: number;
  updatedBy?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface OrganizationUsage {
  orgId: string;
  objects: number;
  storageBytes: number;
  users: number;
  dailyLlmCostCny: number;
  activeSessions: number;
  activePats: number;
  quota: OrganizationQuota;
}

export interface OrganizationLifecycleReceipt {
  id: string;
  orgId: string;
  orgName: string;
  action: "ONBOARD" | "SUSPEND" | "RESUME" | "OFFBOARD" | string;
  actorId: string;
  justification: string;
  erasedSummary?: Record<string, number>;
  receiptHash: string;
  createdAt: string;
}

export interface ProviderDiscoveryMatch {
  orgId: string;
  orgName: string;
  orgStatus: string;
  providerId: string;
  providerName: string;
  displayName: string;
  providerType: string;
  loginUrl: string;
}

export interface SAMLMetadataImportResult {
  providerId: string;
  entityId: string;
  ssoUrl: string;
  sloUrl?: string;
  certCount: number;
}

// ---------- Carbon Operational Portal Workspaces ----------

export interface PortalDefaultItem {
  kind: "home" | "app" | "report" | "board" | "agent";
  ontology?: string;
  resourceId?: string;
  pageId?: string;
}

export interface PortalPinnedApp {
  ontology: string;
  appName: string;
  pageId?: string;
  label?: string;
  description?: string;
  icon?: string;
  i18n?: I18nMap;
}

export interface PortalPinnedReport {
  ontology: string;
  reportId: string;
  label?: string;
  description?: string;
}

export interface PortalPinnedBoard {
  ontology: string;
  boardId: string;
  label?: string;
  description?: string;
}

export interface PortalPinnedAgent {
  ontology: string;
  agentName: string;
  label?: string;
  description?: string;
}

export interface PortalSearchHit {
  kind: "app" | "report" | "board" | "agent";
  workspaceSlug?: string;
  ontology: string;
  resourceId: string;
  pageId?: string;
  title: string;
  description?: string;
  icon?: string;
}

export interface PortalWorkspace {
  id: string;
  orgId: string;
  slug: string;
  displayName: string;
  description?: string;
  icon: string;
  targetRoles: string[];
  targetGroups: string[];
  defaultItem?: PortalDefaultItem | null;
  pinnedApps: PortalPinnedApp[];
  pinnedReports: PortalPinnedReport[];
  pinnedBoards?: PortalPinnedBoard[];
  pinnedAgents: PortalPinnedAgent[];
  showInbox: boolean;
  allowConsoleSwitch: boolean;
  sortOrder: number;
  updatedBy?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface PortalAccessibleApp {
  ontology: string;
  ontologyDisplayName: string;
  appName: string;
  displayName: string;
  description?: string;
  i18n?: I18nMap;
  icon?: string;
  pageCount: number;
}

export interface PortalAccessibleAgent {
  ontology: string;
  agentName: string;
  displayName: string;
  description?: string;
}

export interface PortalMeResponse {
  orgId: string;
  actor: string;
  isAdmin: boolean;
  defaultMode: "portal" | "console";
  canSwitchConsole: boolean;
  workspaces: PortalWorkspace[];
  accessibleApps: PortalAccessibleApp[];
  accessibleAgents: PortalAccessibleAgent[];
}

// ---------- Quiver Time-Series Formula & Vertex What-If Propagation ----------

export interface TimeSeriesFormulaRef {
  alias: string;
  objectType: string;
  pk: string;
  property: string;
  interval?: string;
  agg?: string;
}

export interface TimeSeriesFormulaStep {
  output: string;
  op:
    | "rollingMean"
    | "rollingStd"
    | "rollingMin"
    | "rollingMax"
    | "derivative"
    | "cumsum"
    | "shift"
    | "binaryOp"
    | "zscoreAnomaly"
    | "detectWindows"
    | "detectAnomalies"
    | "convertUnit"
    | "forecast";
  input?: string;
  left?: string;
  right?: string;
  binaryOp?: "add" | "sub" | "mul" | "div";
  window?: number;
  shift?: string;
  sigma?: number;
  thresholdOp?: "gt" | "gte" | "lt" | "lte";
  thresholdValue?: number;
  minDuration?: string;
  maxGap?: string;
  fromUnit?: string;
  toUnit?: string;
  method?: "linear" | "holt_winters" | "rolling_zscore" | "rolling_mad";
  forecastMethod?: "linear" | "holt_winters";
  horizonSteps?: number;
  periodSteps?: number;
  damping?: number;
  alpha?: number;
  beta?: number;
  gamma?: number;
}

export interface TimeSeriesFormulaPoint {
  ts: string;
  value: number;
  mean?: number;
  upperBand?: number;
  lowerBand?: number;
  zscore?: number;
  anomaly?: boolean;
  forecast?: boolean;
  lower80?: number;
  upper80?: number;
  lower95?: number;
  upper95?: number;
}

export interface TimeSeriesCorrelateRequest {
  left: TimeSeriesFormulaRef;
  right: TimeSeriesFormulaRef;
  from?: string;
  to?: string;
  interval?: string;
  agg?: string;
  maxLagSteps?: number;
  limit?: number;
  allowCrossDimension?: boolean;
  ontologyVersion?: number;
}

export interface TimeSeriesLagCorrelation {
  lagSteps: number;
  lagOffsetSeconds: number;
  overlapCount: number;
  pearson: number;
  spearman: number;
}

export interface TimeSeriesCorrelateResult {
  ontologyVersion: number;
  interval: string;
  stepIntervalSeconds: number;
  alignedPointCount: number;
  maxLagSteps: number;
  leftUnit?: string;
  rightUnit?: string;
  dimension?: string;
  unitConverted?: boolean;
  bestPearsonLag: number;
  bestPearson: number;
  bestSpearmanLag: number;
  bestSpearman: number;
  lags: TimeSeriesLagCorrelation[];
}

export interface TimeSeriesEventsOverlayRequest {
  objectType: string;
  pk: string;
  from?: string;
  to?: string;
  properties?: string[];
  includeActions?: boolean;
  limit?: number;
  ontologyVersion?: number;
}

export interface TimeSeriesOverlayEvent {
  ts: string;
  kind: "STATE_TRANSITION" | "PROPERTY_CHANGE" | "ACTION_EXECUTED" | string;
  objectType: string;
  pk: string;
  property?: string;
  fromValue?: unknown;
  toValue?: unknown;
  actionType?: string;
  actionRid?: string;
  actor?: string;
  summary: string;
}

export interface TimeSeriesEventsOverlayResult {
  objectType: string;
  pk: string;
  from?: string;
  to?: string;
  ontologyVersion: number;
  events: TimeSeriesOverlayEvent[];
}

export interface TimeWindow {
  start: string;
  end: string;
  durationSeconds: number;
  pointCount: number;
  peakValue: number;
  meanValue: number;
  ongoing: boolean;
  objectType?: string;
  pk?: string;
}

export interface TimeSeriesFormulaSeries {
  alias: string;
  op?: string;
  unit?: string;
  dimension?: string;
  anomalyCount?: number;
  points: TimeSeriesFormulaPoint[];
  windows?: TimeWindow[];
  detectedWindows?: TimeWindow[];
  windowsTruncated?: boolean;
}

export interface TimeSeriesFormulaResult {
  ontologyVersion: number;
  series: TimeSeriesFormulaSeries[];
}

export interface TimeSeriesRollupRequest {
  objectSet: Record<string, unknown>;
  property: string;
  from?: string;
  to?: string;
  interval: string;
  perObjectAgg?: "avg" | "min" | "max" | "sum" | "last";
  fleetMetrics?: Array<"mean" | "min" | "max" | "p50" | "p95" | "count">;
  groupBy?: string;
  limit?: number;
}

export interface TimeSeriesRollupBucket {
  ts: string;
  count: number;
  metrics: Record<string, number>;
}

export interface TimeSeriesRollupGroup {
  groupKey: string;
  groupValue?: unknown;
  objectCount: number;
  seriesWithData: number;
  emptySeriesCount: number;
  buckets: TimeSeriesRollupBucket[];
  truncated?: boolean;
}

export interface TimeSeriesRollupResult {
  objectType: string;
  property: string;
  source: string;
  unit?: string;
  interval: string;
  perObjectAgg: string;
  fleetMetrics: string[];
  groupBy?: string;
  evaluatedObjects: number;
  seriesWithData: number;
  emptySeriesCount: number;
  ontologyVersion: number;
  buckets: TimeSeriesRollupBucket[];
  groups?: TimeSeriesRollupGroup[];
  truncated?: boolean;
}

export interface PropagationSeedOverride {
  objectType: string;
  pk: string;
  overrides: Record<string, unknown>;
}

export interface PropagationRule {
  id?: string;
  fromType: string;
  linkNav: string;
  toType?: string;
  condition?: string;
  setExpressions?: Record<string, string>;
  functionType?: string;
  functionParams?: Record<string, string>;
}

export interface PropagatedNodeImpact {
  objectType: string;
  pk: string;
  title: string;
  hop: number;
  causedBy: string;
  before: Record<string, unknown>;
  after: Record<string, unknown>;
  delta: Record<string, unknown>;
  __redacted?: string[];
}

export interface GraphPropagateResult {
  scenarioId: string;
  ontologyVersion: number;
  appliedToScenario: boolean;
  actionRid?: string;
  maxHops: number;
  visitedNodes: number;
  truncated?: boolean;
  affectedNodes: PropagatedNodeImpact[];
}

export interface LiveReportSubscription {
  subscriptionId: string;
  orgId?: string;
  reportId: string;
  ontology: string;
  name: string;
  cronExpr: string;
  timezone: string;
  recipientUsers: string[];
  recipientGroups: string[];
  channelIds: string[];
  parameters?: Record<string, unknown>;
  attachPdfOnDirectEmail: boolean;
  snapshotTtlHours: number;
  enabled: boolean;
  lastRunAt?: string | null;
  nextRunAt?: string | null;
  createdBy: string;
  createdAt: string;
  updatedAt: string;
}

export interface CreateLiveReportSubscriptionInput {
  name: string;
  cronExpr: string;
  timezone?: string;
  recipientUsers?: string[];
  recipientGroups?: string[];
  channelIds?: string[];
  parameters?: Record<string, unknown>;
  attachPdfOnDirectEmail?: boolean;
  snapshotTtlHours?: number;
  enabled?: boolean;
}

export interface LiveReportSnapshot {
  snapshotId: string;
  orgId?: string;
  /** The subscription or the dossier job of an automation that made it. */
  subscriptionId?: string;
  dossierJobId?: string;
  reportId: string;
  ontology: string;
  recipientId: string;
  filename: string;
  watermarkText: string;
  sha256: string;
  sizeBytes: number;
  renderedAt: string;
  expiresAt: string;
}

export interface ReportSubscriptionRunResult {
  subscriptionId: string;
  reportId: string;
  ontology: string;
  tickMinute: string;
  skippedDuplicate?: boolean;
  recipientsResolved: number;
  snapshotsCreated: number;
  skippedUnauthorized?: number;
  groupNoticesQueued: number;
  snapshots?: LiveReportSnapshot[];
}

export type ExecutionTraceKind = "AGENT_TURN" | "AIP_LOGIC" | "WORKFLOW_STEP";
export type ExecutionSpanKind =
  | "PROMPT_RENDER"
  | "LLM_CALL"
  | "RAG_RETRIEVE"
  | "TOOL_CALL"
  | "SUBAGENT_DELEGATE"
  | "GUARDRAIL";

export interface ExecutionTrace {
  id: string;
  orgId?: string;
  ontology: string;
  kind: ExecutionTraceKind | string;
  sessionId?: string;
  agentType?: string;
  functionName?: string;
  promptVersion?: string;
  providerMode: "live" | "replay" | string;
  model?: string;
  actorId: string;
  markings?: string[];
  inputJson?: Record<string, unknown>;
  outputJson?: Record<string, unknown>;
  status: "RUNNING" | "SUCCEEDED" | "FAILED" | "ABORTED" | string;
  errorMessage?: string;
  totalDurationMs: number;
  inputTokens: number;
  outputTokens: number;
  costCny: number;
  createdAt: string;
}

export interface ExecutionSpan {
  id: string;
  orgId?: string;
  traceId: string;
  parentSpanId?: string;
  seq: number;
  spanKind: ExecutionSpanKind | string;
  name: string;
  inputJson?: Record<string, unknown>;
  outputJson?: Record<string, unknown>;
  metadataJson?: Record<string, unknown>;
  durationMs: number;
  inputTokens: number;
  outputTokens: number;
  costCny: number;
  status: "RUNNING" | "SUCCEEDED" | "FAILED" | "BLOCKED" | string;
  errorMessage?: string;
  createdAt: string;
}

export interface TraceDetail {
  trace: ExecutionTrace;
  spans: ExecutionSpan[];
}

export interface TraceReplayRequest {
  promptVersionId?: string;
  model?: string;
  provider?: string;
  providerMode?: "live" | "replay";
}

export interface SpanReplayDiff {
  seq: number;
  spanKind: string;
  name: string;
  baselineOutput: string;
  candidateOutput: string;
  unifiedDiff: string;
  baselineTokens: number;
  candidateTokens: number;
  tokenDelta: number;
  baselineDurationMs: number;
  candidateDurationMs: number;
  durationDeltaMs: number;
  baselineCostCny: number;
  candidateCostCny: number;
  costDeltaCny: number;
  changed: boolean;
}

export interface TraceReplayResult {
  traceId: string;
  ontology: string;
  kind: string;
  providerMode: string;
  baselineModel: string;
  candidateModel: string;
  baselinePromptVersion?: string;
  candidatePromptVersion?: string;
  readOnlySandbox: boolean;
  baselineOutput: string;
  candidateOutput: string;
  outputUnifiedDiff: string;
  baselineTokens: number;
  candidateTokens: number;
  totalTokenDelta: number;
  baselineDurationMs: number;
  candidateDurationMs: number;
  totalDurationDeltaMs: number;
  baselineCostCny: number;
  candidateCostCny: number;
  totalCostDeltaCny: number;
  spanDiffs: SpanReplayDiff[];
}

export interface BranchCopilotRequest {
  prompt: string;
  providerMode?: "live" | "replay";
  provider?: string;
  model?: string;
}

export interface BranchCopilotResponse {
  ontology: string;
  branch: string;
  providerMode: string;
  provider?: string;
  model?: string;
  valid: boolean;
  attempts: number;
  summary: string;
  changedFiles: string[];
  proposedFiles: SourceFile[];
  unifiedDiff: string;
  diagnostics?: SpecDiagnostic[];
  changeset?: { changes?: SpecChange[] | null };
  blastRadius?: ImpactReport;
}

export interface HyperAutoDiscoveredColumn {
  name: string;
  sourceType: string;
  ontologyType: string;
  nullable: boolean;
  isPrimaryKey?: boolean;
  pkOrdinal?: number;
  validKeyCandidate: boolean;
  suggestedProperty: string;
  comment?: string;
}

export interface HyperAutoDiscoveredForeignKey {
  constraintName?: string;
  column: string;
  referencedSchema?: string;
  referencedTable: string;
  referencedColumn: string;
}

export interface HyperAutoSuggestedLink {
  apiName: string;
  fromObjectType: string;
  fromApiName: string;
  toObjectType: string;
  toApiName: string;
  foreignKeyColumn: string;
  foreignKeyProperty: string;
  referencedTable: string;
  referencedColumn: string;
  inferenceSource?: "DECLARED_FK" | "HEURISTIC_NAMING" | string;
  confidence?: number;
}

export interface HyperAutoDiscoveredTable {
  table: string;
  schema?: string;
  name: string;
  comment?: string;
  status: "READY" | "COMPOSITE_PK_REQUIRES_KEY_SELECTION" | string;
  existingObjectType?: string;
  primaryKeyColumns?: string[];
  suggestedObjectType: string;
  suggestedPrimaryKeyColumn?: string;
  suggestedPrimaryKeyProperty?: string;
  suggestedTitleProperty?: string;
  suggestedTimestampColumn?: string;
  columns: HyperAutoDiscoveredColumn[];
  foreignKeys?: HyperAutoDiscoveredForeignKey[];
}

export interface HyperAutoDiscoveryReport {
  connector: string;
  connectorKind: string;
  truncated: boolean;
  maxTables: number;
  tables: HyperAutoDiscoveredTable[];
  suggestedLinks: HyperAutoSuggestedLink[];
}

export interface HyperAutoDiscoverRequest {
  branch?: string;
  schema?: string;
  prefix?: string;
  maxTables?: number;
  inferHeuristicLinks?: boolean;
}

export interface HyperAutoTableSelection {
  table: string;
  skip?: boolean;
  objectType?: string;
  selectedPrimaryKey?: string;
  titleProperty?: string;
  timestampColumn?: string;
}

export interface HyperAutoBootstrapRequest {
  connector: string;
  schema?: string;
  prefix?: string;
  maxTables?: number;
  tables?: HyperAutoTableSelection[];
  includeLinks?: boolean;
  inferHeuristicLinks?: boolean;
  dryRun?: boolean;
  polishLabels?: boolean;
  providerMode?: "live" | "replay";
}

export interface HyperAutoAddedProperty {
  objectType: string;
  property: string;
  column: string;
  type: string;
}

export interface HyperAutoBootstrapResponse {
  ontology: string;
  branch: string;
  connector: string;
  connectorKind: string;
  dryRun: boolean;
  savedVersion?: number;
  valid: boolean;
  addedObjectTypes: string[];
  updatedObjectTypes: string[];
  addedProperties: HyperAutoAddedProperty[];
  addedLinkTypes: string[];
  skippedTables: string[];
  changedFiles: string[];
  proposedFiles: SourceFile[];
  unifiedDiff: string;
  diagnostics?: SpecDiagnostic[];
  changeset?: { changes?: SpecChange[] | null };
  impact?: ImpactReport;
}

export type ObjectWritebackSyncState =
  | "PENDING"
  | "SYNCED"
  | "RETRYING"
  | "FAILED_DLQ"
  | "DISCARDED"
  | "STAGED_IN_SCENARIO";

export interface ObjectWritebackSinkStatus {
  sinkName: string;
  status: ObjectWritebackSyncState | string;
  lastOutboxId: number;
  attempts: number;
  lastError?: string;
  lastDeliveredAt?: string;
  updatedAt?: string;
}

export interface ObjectWritebackStatus {
  ontology: string;
  objectType: string;
  pk: string;
  overallStatus?: ObjectWritebackSyncState | string;
  stagedInScenario?: boolean;
  sinks: ObjectWritebackSinkStatus[];
}

export interface BatchWritebackStatusResult {
  ontology: string;
  objectType: string;
  results: Record<string, ObjectWritebackStatus>;
}

export interface DriftProposeRequest {
  objectType: string;
  connector?: string;
  branchName?: string;
  title?: string;
  description?: string;
  submitImmediately?: boolean;
  extraColumns?: string[];
  sourceColumnTypes?: Record<string, string>;
}

export interface DriftWidenedProperty {
  objectType: string;
  property: string;
  column: string;
  fromType: string;
  toType: string;
}

/** A source column whose new type the proposal does not adopt, and why. */
export interface DriftUnproposedColumn extends DriftWidenedProperty {
  reason: string;
}

export interface DriftProposeResponse {
  ontology: string;
  objectType: string;
  connector: string;
  branch: BranchRecord;
  proposal: ChangeProposal;
  addedProperties: HyperAutoAddedProperty[];
  widenedProperties: DriftWidenedProperty[];
  unproposedColumns?: DriftUnproposedColumn[];
  updatedFile: string;
  migrationFile?: string;
  unifiedDiff: string;
}

export interface StorageReclaimColumnCandidate {
  objectType: string;
  tableName: string;
  columnName: string;
  dataType: string;
  droppedAtVersion?: number;
  status: "ELIGIBLE" | "BLOCKED" | "RECLAIMED" | string;
  reason?: string;
}

export interface StorageReclaimRequest {
  objectType?: string;
  retainVersions?: number;
  dryRun?: boolean;
  lockTimeoutMs?: number;
  justification?: string;
}

export interface StorageReclaimResponse {
  ontology: string;
  activeVersion: number;
  dryRun: boolean;
  retainVersions: number;
  lockTimeoutMs: number;
  checkpointId?: string;
  candidates: StorageReclaimColumnCandidate[];
  reclaimedCount: number;
  blockedCount: number;
}

export interface FunctionContractTestCaseResult {
  apiName: string;
  displayName?: string;
  functionType: string;
  passed: boolean;
  durationMs: number;
  maxDurationMs?: number;
  actualOutput?: unknown;
  actualErrorCode?: string;
  failureReason?: string;
}

export interface FunctionContractTestsRunRequest {
  branch?: string;
  functions?: string[];
}

export interface FunctionContractTestsRunResponse {
  ontology: string;
  branch: string;
  total: number;
  passed: number;
  failed: number;
  results: FunctionContractTestCaseResult[];
}

export interface AutomationBacktestHourBucket {
  hour: string;
  matched: number;
  wouldTrigger: number;
  suppressedMute: number;
  coalescedDigest: number;
  suppressedDepth: number;
}

export interface AutomationBacktestSampleHit {
  outboxId?: number;
  occurredAt: string;
  objectType: string;
  pk: string;
  op: string;
  source?: string;
  changedFields?: string[];
  renderedParams?: Record<string, unknown>;
  redactedParams?: string[];
  outcome: "WOULD_TRIGGER" | "SUPPRESSED_MUTE" | "COALESCED_DIGEST" | "SUPPRESSED_CAUSAL_DEPTH" | string;
  metricValue?: number;
  zoneKey?: string;
  transition?: string;
}

export interface AutomationBacktestRequest {
  windowDays?: number;
  maxEvents?: number;
  maxSamples?: number;
  maxCausalDepth?: number;
  pageToken?: string;
}

export interface AutomationBacktestResponse {
  ontology: string;
  automationName: string;
  triggerKind: string;
  triggerMode?: string;
  windowDays: number;
  windowStart: string;
  windowEnd: string;
  scannedEvents: number;
  truncated: boolean;
  nextPageToken?: string;
  matchedCount: number;
  wouldTriggerCount: number;
  suppressedByMuteCount: number;
  coalescedByDigestCount: number;
  suppressedByCausalDepthCount: number;
  hiddenHitsCount: number;
  hourlyHistogram: AutomationBacktestHourBucket[];
  sampleHits: AutomationBacktestSampleHit[];
  summary: string;
}

// ---------- Controlled CBAC Declassification, Storage Reconcile & Proactive FinOps Budgets ----------

export interface MarkingDeclassifyGrant {
  id: string;
  orgId: string;
  markingId: string;
  subjectType: "user" | "group" | "role" | string;
  subjectId: string;
  subjectName?: string;
  expiresAt?: string;
  grantedBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface StorageReconcileAction {
  kind: "CREATE_TABLE" | "ADD_COLUMN" | "CREATE_INDEX" | "GRANT_RLS" | string;
  objectType?: string;
  linkType?: string;
  tableName: string;
  columnName?: string;
  indexName?: string;
  expectedType?: string;
  statement?: string;
  status: "PLANNED" | "APPLIED" | string;
}

export interface StorageReconcileTypeConflict {
  objectType?: string;
  linkType?: string;
  tableName: string;
  columnName: string;
  expectedType: string;
  actualType: string;
}

export interface StorageReconcileResponse {
  ontology: string;
  activeVersion: number;
  dryRun: boolean;
  checkedTables: number;
  missingTables: number;
  missingColumns: number;
  missingIndexes: number;
  appliedCount: number;
  conflicts: StorageReconcileTypeConflict[];
  actions: StorageReconcileAction[];
  indexBuilderTriggered: boolean;
}

export interface FinOpsBudget {
  id: string;
  orgId: string;
  name: string;
  scopeKind: "ORGANIZATION" | "ONTOLOGY" | "AGENT_TYPE" | "PIPELINE" | string;
  scopeId: string;
  period: "DAILY" | "MONTHLY" | string;
  metric: "AI_COST_CNY" | "API_CALLS" | "PIPELINE_DURATION_MS" | "COMPUTE_SECONDS" | string;
  limitValue: number;
  warnPercent: number;
  enforcementMode: "WARN_ONLY" | "HARD_CAP" | string;
  enabled: boolean;
  overrideLimitValue?: number;
  overrideExpiresAt?: string;
  overrideJustification?: string;
  overrideBy?: string;
  createdBy?: string;
  createdAt: string;
  updatedAt: string;
  usedValue: number;
  effectiveLimit: number;
  utilizationRatio: number;
  overrideActive: boolean;
  periodKey: string;
  status: "OK" | "WARN" | "BREACHED" | "DISABLED" | string;
}

export interface FinOpsBudgetAlert {
  id: string;
  orgId: string;
  budgetId: string;
  budgetName?: string;
  scopeKind?: string;
  scopeId?: string;
  metric?: string;
  period?: string;
  periodKey: string;
  severity: "WARN" | "BREACH" | string;
  usedValue: number;
  limitValue: number;
  utilizationRatio: number;
  notifiedAt: string;
}

export interface FinOpsEvaluateResult {
  orgId: string;
  evaluated: number;
  newAlerts: number;
  breachedCount: number;
  warningCount: number;
  budgets: FinOpsBudget[];
  emittedAlerts: FinOpsBudgetAlert[];
}
