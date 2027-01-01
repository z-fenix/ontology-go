// ---------------------------------------------------------------------------
// Runtime (dependency-free; uses the global fetch of Node 18+ and browsers)
// ---------------------------------------------------------------------------

/** Primary key of an object, as sent to and returned by the API. */
export type PK = string;

export interface ObjectRef<T extends string = string> {
  type: T;
  pk: PK;
}

/** An object as returned by the query service. Hidden properties are null and listed in __redacted. */
export interface OntologyObject<T extends string, P> {
  /** Owning ontology apiName when returned from a federated cross-ontology traversal or interface query. */
  ontology?: string;
  type: T;
  pk: PK;
  rid: string;
  version: number;
  markings?: string[];
  properties: P;
  __redacted?: Array<keyof P & string>;
  /** Edge properties attached when the object was returned via links(). */
  linkProperties?: Record<string, unknown>;
  /** Link edge properties redacted due to caller clearance or CBAC markings. */
  __linkRedacted?: string[];
}

/** How results were limited to the caller's objects (see the query service OpenAPI). */
export type Visibility = "none" | "pushdown" | "per_object" | "scatter";

export interface Page<O> {
  data: O[];
  nextPageToken?: string;
  ontologyVersion: number;
  visibility?: Visibility;
  /** A per_object search stopped at the scan limit with fewer results than requested; keep paging. */
  scanLimited?: boolean;
}

/** One full-text, semantic, or hybrid search result: the visible object plus its relevance score and optional highlights. */
export interface SearchHit<T extends string, P> extends OntologyObject<T, P> {
  score: number;
  highlights?: Record<string, string[]>;
}

export interface PropertyProvenance {
  source: "ACTION" | "DATASOURCE" | "PIPELINE";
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
  pk: PK;
  version: number;
  properties: Record<string, PropertyProvenance>;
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

export interface FacetRequest<F extends string = string> {
  field: F;
  size?: number;
  ranges?: RangeBucket[];
}

export interface GroupBucket<F extends string = string> {
  field: F;
  kind?: "exact" | "dateHistogram" | "range" | "geohash" | "arrayUnnest";
  name?: string;
  interval?: "hour" | "day" | "week" | "month" | "quarter" | "year";
  timeZone?: string;
  ranges?: RangeBucket[];
  /** WGS84 geohash precision (1..8) when kind is "geohash". */
  precision?: number;
}

export interface SearchResultPage<T extends string, P> {
  data: Array<SearchHit<T, P>>;
  nextPageToken?: string;
  totalCount?: number;
  facets?: Record<string, FacetBucket[]>;
  reranked?: boolean;
  ontologyVersion: number;
  visibility?: Visibility;
  indexIncomplete?: boolean;
  scanLimited?: boolean;
}

export type Scalar = string | number | boolean | null;

export interface GeoPoint {
  lat: number;
  lon: number;
}

export interface GeoBoundingBox {
  minLat: number;
  minLon: number;
  maxLat: number;
  maxLon: number;
}

export type SpatialJoinPredicate = "intersects" | "within" | "contains" | "withinDistance";

export interface SpatialSearchAroundOptions<TT extends string = string> {
  sourceField: string;
  targetType: TT;
  targetField: string;
  predicate: SpatialJoinPredicate;
  distanceMeters?: number;
}

export interface GeoShape {
  type: "Point" | "LineString" | "Polygon" | "MultiPoint" | "MultiLineString" | "MultiPolygon" | "GeometryCollection";
  coordinates?: unknown;
  geometries?: GeoShape[];
}

export interface MediaReference {
  mediaSet: string;
  documentId: string;
  versionNum?: number;
  page?: number;
  mimeType?: string;
  filename?: string;
  sha256?: string;
  locator?: string;
  bbox?: Record<string, unknown>;
  _erased?: boolean;
}

export interface MediaReferenceMetadata {
  objectType: string;
  pk: string;
  property: string;
  reference: MediaReference;
  mediaSet: Record<string, unknown>;
  document: Record<string, unknown>;
  chunks: Array<Record<string, unknown>>;
  contentUrl: string;
}

/** Leaf scalar and spatial comparisons shared by object and interface filters. */
export type ScalarWhere<F extends string = string> =
  | { eq: { field: F; value: Scalar } }
  | { gt: { field: F; value: Scalar } }
  | { gte: { field: F; value: Scalar } }
  | { lt: { field: F; value: Scalar } }
  | { lte: { field: F; value: Scalar } }
  | { contains: { field: F; value: Scalar } }
  | { startsWith: { field: F; value: string } }
  | { in: { field: F; values: Scalar[] } }
  | { isNull: { field: F } }
  | { withinDistance: { field: F; center: GeoPoint; distanceMeters: number } }
  | { withinBoundingBox: { field: F; topLeft: GeoPoint; bottomRight: GeoPoint } }
  | { withinPolygon: { field: F; shape: GeoShape } }
  | { intersects: { field: F; shape: GeoShape } }
  | { geoContains: { field: F; shape: GeoShape } }
  | { elemMatch: { field: F; where: Where<string> } };

/** Typed spatial filter builders for geopoint and geoshape properties. */
export const geo = {
  withinDistance<F extends string>(field: F, center: GeoPoint, distanceMeters: number): ScalarWhere<F> {
    return { withinDistance: { field, center, distanceMeters } };
  },
  withinBoundingBox<F extends string>(field: F, topLeft: GeoPoint, bottomRight: GeoPoint): ScalarWhere<F> {
    return { withinBoundingBox: { field, topLeft, bottomRight } };
  },
  withinPolygon<F extends string>(field: F, shape: GeoShape): ScalarWhere<F> {
    return { withinPolygon: { field, shape } };
  },
  intersects<F extends string>(field: F, shape: GeoShape): ScalarWhere<F> {
    return { intersects: { field, shape } };
  },
  geoContains<F extends string>(field: F, shape: GeoShape): ScalarWhere<F> {
    return { geoContains: { field, shape } };
  },
  geohashBucket<F extends string>(field: F, precision: number, name?: string): GroupBucket<F> {
    return { field, kind: "geohash", precision, ...(name ? { name } : {}) };
  },
};

/** Object-set filter (one operator per condition). */
export type Where<F extends string = string> =
  | ScalarWhere<F>
  | { and: Where<F>[] }
  | { or: Where<F>[] }
  | { not: Where<F> }
  | { link: { path: string; where?: Where<string> } };

export interface OrderBy<F extends string = string> {
  field: F;
  direction?: "asc" | "desc";
}

export interface SearchRequest<F extends string = string, W = Where<F>> {
  where?: W;
  orderBy?: OrderBy<F>[];
  pageSize?: number;
  pageToken?: string;
  ontologyVersion?: number;
  /** Optional RFC 3339 point-in-time historical slice timestamp. */
  asOf?: string;
  /** For polymorphic interface searches: include authorized implementing types across federated ontologies. */
  includeFederated?: boolean;
}

export interface TextSearchRequest<W = Where<string>> {
  query: string;
  where?: W;
  pageSize?: number;
  pageToken?: string;
  facets?: FacetRequest[];
  rerank?: boolean;
  rerankTopN?: number;
  highlight?: boolean;
  ontologyVersion?: number;
}

export interface SemanticSearchRequest<W = Where<string>> {
  query: string;
  where?: W;
  k?: number;
  pageSize?: number;
  pageToken?: string;
  facets?: FacetRequest[];
  rerank?: boolean;
  rerankTopN?: number;
  highlight?: boolean;
  ontologyVersion?: number;
}

export interface HybridSearchRequest<W = Where<string>> {
  query: string;
  where?: W;
  pageSize?: number;
  pageToken?: string;
  k?: number;
  textWeight?: number;
  vectorWeight?: number;
  facets?: FacetRequest[];
  rerank?: boolean;
  rerankTopN?: number;
  highlight?: boolean;
  ontologyVersion?: number;
}

export interface MultiObjectHybridSearchRequest {
  query: string;
  objectTypes?: string[];
  mode?: "hybrid" | "text" | "semantic";
  where?: Where<string>;
  pageSize?: number;
  pageToken?: string;
  k?: number;
  textWeight?: number;
  vectorWeight?: number;
  facets?: FacetRequest[];
  rerank?: boolean;
  rerankTopN?: number;
  highlight?: boolean;
  ontologyVersion?: number;
}

export interface Metric<F extends string = string> {
  op: "count" | "sum" | "avg" | "min" | "max" | "countDistinct" | "distinct_count" | "percentile" | "p50" | "p90" | "p95" | "p99";
  field?: F;
  name?: string;
  percentile?: number;
}

export interface AggregateRequest<F extends string = string, W = Where<F>> {
  where?: W;
  groupBy?: F[];
  groupByBuckets?: GroupBucket<F>[];
  metrics?: Metric<F>[];
  limit?: number;
  ontologyVersion?: number;
  /** Optional RFC 3339 point-in-time historical slice timestamp. */
  asOf?: string;
}

export interface InterfaceAggregateRequest<F extends string = string, W = Where<F>> {
  where?: W;
  groupBy?: F[];
  groupByBuckets?: GroupBucket<F>[];
  metrics?: Metric<F>[];
  limit?: number;
  ontologyVersion?: number;
  /** Optional RFC 3339 point-in-time historical slice timestamp. */
  asOf?: string;
  /** When true, aggregate across authorized implementing types in federated ontologies. */
  includeFederated?: boolean;
}

/** Composable ObjectSet algebra AST (base, ref, filter, searchAround, spatialSearchAround, narrowTo, union, intersect, subtract). */
export type ObjectSetDef =
  | { base: { objectType?: string; interfaceType?: string } }
  | { ref: { objectSetId: string } }
  | { filter: { from: ObjectSetDef; where?: Where<string> } }
  | { searchAround: { from: ObjectSetDef; link: string; edgeWhere?: Where<string> } }
  | {
      spatialSearchAround: {
        source: ObjectSetDef;
        sourceField: string;
        targetType: string;
        targetField: string;
        predicate: SpatialJoinPredicate;
        distanceMeters?: number;
      };
    }
  | { narrowTo: { from: ObjectSetDef; objectType?: string; interfaceType?: string } }
  | { union: ObjectSetDef[] }
  | { intersect: ObjectSetDef[] }
  | { subtract: { left: ObjectSetDef; right: ObjectSetDef } };

export interface ObjectSetHandle {
  objectSetId: string;
  objectType?: string;
  interfaceType?: string;
  objectSet?: ObjectSetDef;
  ontologyVersion?: number;
  expiresAt: string;
}

export interface ObjectSetSearchRequest<F extends string = string> {
  objectSet: ObjectSetDef;
  orderBy?: OrderBy<F>[];
  pageSize?: number;
  pageToken?: string;
  ontologyVersion?: number;
  /** Optional RFC 3339 point-in-time historical slice timestamp. */
  asOf?: string;
}

export interface ObjectSetAggregateRequest<F extends string = string> {
  objectSet: ObjectSetDef;
  groupBy?: F[];
  groupByBuckets?: GroupBucket<F>[];
  metrics?: Metric<F>[];
  limit?: number;
  ontologyVersion?: number;
  /** Optional RFC 3339 point-in-time historical slice timestamp. */
  asOf?: string;
}

export interface SavedObjectSet {
  objectSetId: string;
  orgId?: string;
  ontology: string;
  name: string;
  description?: string;
  tags?: string[];
  projectId?: string;
  kind: "DYNAMIC" | "STATIC" | string;
  objectSet?: ObjectSetDef;
  staticTargetType?: string;
  staticPks?: string[];
  staticCount?: number;
  resultKind?: string;
  resultType?: string;
  visibility: "PRIVATE" | "SHARED" | "ORG" | string;
  createdBy: string;
  updatedBy?: string;
  createdAt: string;
  updatedAt: string;
  myRole?: string;
}

export interface SavedObjectSetListOptions {
  q?: string;
  kind?: "DYNAMIC" | "STATIC" | string;
  visibility?: "PRIVATE" | "SHARED" | "ORG" | string;
  projectId?: string;
}

export interface SavedObjectSetSearchRequest<F extends string = string> {
  orderBy?: OrderBy<F>[];
  pageSize?: number;
  pageToken?: string;
  ontologyVersion?: number;
  asOf?: string;
}

export interface SavedObjectSetAggregateRequest<F extends string = string> {
  groupBy?: F[];
  groupByBuckets?: GroupBucket<F>[];
  metrics?: Metric<F>[];
  limit?: number;
  ontologyVersion?: number;
  asOf?: string;
}

export interface AggregateResult {
  groups: Array<{
    group?: Record<string, unknown>;
    metrics: Record<string, unknown>;
    centroid?: GeoPoint;
    bbox?: GeoBoundingBox;
  }>;
  truncated: boolean;
  ontologyVersion: number;
  visibility?: Visibility;
}

export interface CriterionResult {
  index: number;
  passed: boolean;
  message?: string;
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
  pk: PK;
  version: number;
  properties: Record<string, unknown>;
  __redacted?: string[];
}

export interface ActionResult {
  actionRid?: string;
  scenarioId?: string;
  scheduledActionId?: string;
  scheduledAt?: string;
  approvalId?: string;
  status: "VALID" | "COMMITTED" | "WRITEBACK_PENDING" | "SCENARIO_RECORDED" | "SCHEDULED" | "PENDING_APPROVAL" | string;
  ontologyVersion: number;
  validation: { result: "VALID" | "INVALID"; criteria: CriterionResult[] };
  edits: EditSummary;
  createdObjects?: ReturnedObject[];
  modifiedObjects?: ReturnedObject[];
  deletedObjectKeys?: ObjectRef[];
  hiddenEditCount?: number;
  simulatedWebhook?: boolean;
  consistencyToken?: string;
}

export type ApplyResultWithEdits = ActionResult & {
  createdObjects: ReturnedObject[];
  modifiedObjects: ReturnedObject[];
  deletedObjectKeys: ObjectRef[];
  hiddenEditCount: number;
};

export interface ActionJob {
  id: string;
  orgId?: string;
  ontology: string;
  branch?: string;
  actionType: string;
  actorId?: string;
  mode?: "CHUNKED" | "ATOMIC" | string;
  chunkSize?: number;
  status: "QUEUED" | "RUNNING" | "SUCCEEDED" | "PARTIAL_FAILED" | "FAILED" | "CANCELLED" | string;
  totalItems: number;
  processedItems: number;
  succeededItems: number;
  failedItems: number;
  actionRids?: string[];
  errorSummary?: string;
  notificationId?: string;
  cancelRequested?: boolean;
  createdAt?: string;
  updatedAt?: string;
  startedAt?: string;
  finishedAt?: string;
}

export interface SubmitActionJobRequest {
  actionType: string;
  items?: Array<Record<string, unknown>>;
  mode?: "CHUNKED" | "ATOMIC";
  chunkSize?: number;
  objectSetParam?: string;
  objectSet?: ObjectSetDef;
  parameters?: Record<string, unknown>;
  ontologyVersion?: number;
  notifyOnComplete?: boolean;
}

export interface ActionJobListOptions {
  status?: string;
  limit?: number;
}

export interface CipherDecryptResult {
  objectType: string;
  pk: PK;
  property: string;
  channel: string;
  value: unknown;
  maskedValue?: string;
  auditEventId: string;
}

export interface ScheduledAction {
  id: string;
  orgId: string;
  ontology: string;
  actionType: string;
  parameters: Record<string, unknown>;
  targetVersions?: Record<string, number>;
  actorId: string;
  actorKind: string;
  actorOnBehalfOf?: string;
  actorGroups?: string[];
  actorRoles?: string[];
  actorClearance?: string;
  actorMarkings?: string[];
  approvalId?: string;
  scheduledAt: string;
  status: "PENDING_APPROVAL" | "SCHEDULED" | "EXECUTING" | "COMMITTED" | "CANCELLED" | "FAILED_CONFLICT" | "FAILED" | string;
  cancelReason?: string;
  cancelledBy?: string;
  cancelledAt?: string;
  actionRunId?: string;
  errorCode?: string;
  errorMessage?: string;
  createdAt: string;
  updatedAt: string;
}

export interface ScheduleOptions extends ApplyOptions {
  /** Required RFC 3339 execution timestamp. */
  scheduledAt: string;
}

export interface ScheduledActionListOptions {
  status?: string;
  limit?: number;
}

export interface ObjectWritebackSinkStatus {
  sinkName: string;
  status: "PENDING" | "SYNCED" | "RETRYING" | "FAILED_DLQ" | "DISCARDED" | "STAGED_IN_SCENARIO" | string;
  lastOutboxId: number;
  attempts: number;
  lastError?: string;
  lastDeliveredAt?: string;
  updatedAt?: string;
}

export interface ObjectWritebackStatus {
  ontology: string;
  objectType: string;
  pk: PK;
  overallStatus?: string;
  stagedInScenario?: boolean;
  sinks: ObjectWritebackSinkStatus[];
}

export interface BatchWritebackStatusResult {
  ontology: string;
  objectType: string;
  results: Record<string, ObjectWritebackStatus>;
}

export interface SecurityExplainRequest {
  userId?: string;
  objectType: string;
  pk: PK;
  actionType?: string;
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
  status: "READABLE" | "MASKED_CIPHER" | "REDACTED_SENSITIVITY" | "REDACTED_MARKINGS" | string;
  sensitivity?: string;
  requiredMarkings?: string[];
  missingMarkings?: string[];
  visibleToRelation?: string;
  unlockedByRelation?: boolean;
  cipherChannel?: string;
  canEncrypt?: boolean;
  canDecrypt?: boolean;
  reason?: string;
  remediation?: string;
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
  pk: PK;
  objectExists: boolean;
  visible: boolean;
  layers: SecurityExplainLayer[];
  properties: SecurityExplainProperty[];
  actions: SecurityExplainAction[];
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

export interface ProcessAnalyzeRequest {
  objectType?: string;
  objectSet?: ObjectSetDef | ObjectSetExpr<any, any>;
  where?: Where<string>;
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
  samplePks: PK[];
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
  visibility: Visibility | string;
}

export interface GraphNodeRef {
  objectType: string;
  pk: PK;
}

export interface GraphPathEdge {
  fromObjectType: string;
  fromPk: PK;
  toObjectType: string;
  toPk: PK;
  linkType: string;
  navName: string;
}

export interface GraphPathNode {
  objectType: string;
  pk: PK;
  title: string;
  properties?: Record<string, unknown>;
  __redacted?: string[];
  markings?: string[];
}

export interface ShortestPathRequest {
  from: GraphNodeRef;
  to: GraphNodeRef;
  maxHops?: number;
  maxVisited?: number;
  linkTypes?: string[];
  asOf?: string;
  ontologyVersion?: number;
}

export interface ShortestPathResult {
  found: boolean;
  hops: number;
  visitedCount: number;
  path: GraphPathNode[];
  edges: GraphPathEdge[];
  asOf?: string;
  ontologyVersion: number;
}

export interface GraphAnalyticsRequest {
  seeds?: GraphNodeRef[];
  objectSet?: ObjectSetDef | ObjectSetExpr<any, any>;
  linkTypes?: string[];
  maxHops?: number;
  maxNodes?: number;
  maxEdges?: number;
  algorithms?: Array<"pagerank" | "degree" | "betweenness" | "components" | string>;
  directed?: boolean;
  dampingFactor?: number;
  scenarioId?: string;
  compareBaseline?: boolean;
  includeEdges?: boolean;
  ontologyVersion?: number;
}

export interface GraphNodeMetrics {
  objectType: string;
  pk: PK;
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
  nodeWhere?: Where<string>;
  edgeWhere?: Where<string>;
}

export interface GraphMotifRequest {
  seeds?: GraphNodeRef[];
  objectSet?: ObjectSetDef | ObjectSetExpr<any, any>;
  startWhere?: Where<string>;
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

export interface DuplicateFieldScore {
  property: string;
  matcher: string;
  weight: number;
  score: number;
  leftValue?: unknown;
  rightValue?: unknown;
}

export interface DuplicateScanRequest {
  maxObjects?: number;
  minScore?: number;
  ontologyVersion?: number;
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

export interface DuplicateCandidateListOptions {
  status?: "PENDING_REVIEW" | "DISMISSED" | "MERGED" | "ALL" | string;
  minScore?: number;
  limit?: number;
  offset?: number;
  ontologyVersion?: number;
}

export interface DuplicateCandidateRecord {
  left: OntologyObject<string, Record<string, unknown>>;
  right: OntologyObject<string, Record<string, unknown>>;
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

export interface DismissDuplicateCandidateRequest {
  leftPk: PK;
  rightPk: PK;
  reason?: string;
  ontologyVersion?: number;
}

export interface DismissDuplicateCandidateResult {
  objectType: string;
  ontologyVersion: number;
  leftPk: PK;
  rightPk: PK;
  status: string;
  pairFingerprint: string;
  decidedBy: string;
  decidedAt?: string;
  decisionReason?: string;
}

export interface DuplicateMergePreviewRequest {
  targetPk: PK;
  sourcePks: PK[];
  fieldResolutions?: Record<string, unknown>;
  fieldWinners?: Record<string, PK>;
  ontologyVersion?: number;
}

export interface MergePreviewField {
  property: string;
  strategy: string;
  winnerPk?: PK;
  sourceId?: string;
  resolvedValue: unknown;
  cipher?: boolean;
  redacted?: boolean;
  explanation: string;
}

export interface DuplicateMergePreviewResult {
  objectType: string;
  ontologyVersion: number;
  target: OntologyObject<string, Record<string, unknown>>;
  sources: Array<OntologyObject<string, Record<string, unknown>>>;
  fields: MergePreviewField[];
  mergedMarkings?: string[];
  warnings?: string[];
}

export type ScenarioStatus = "OPEN" | "PENDING_APPROVAL" | "COMMITTED" | "DISCARDED" | "SCHEMA_OUTDATED";

export interface Scenario {
  scenarioId: string;
  ontology: string;
  baseOntologyVersion: number;
  name: string;
  description?: string;
  status: ScenarioStatus;
  createdBy: string;
  createdAt: string;
  updatedAt: string;
  committedAt?: string;
  editCount?: number;
  actionCount?: number;
}

export interface ScenarioActionEntry {
  seq: number;
  actionType: string;
  parameters?: Record<string, unknown>;
  actor: string;
  recordedAt: string;
}

export interface ScenarioDetail extends Scenario {
  edits?: EditSummary;
  actions?: ScenarioActionEntry[];
}

export interface Attachment {
  attachmentId: string;
  ontology: string;
  filename: string;
  contentType: string;
  sizeBytes: number;
  sha256: string;
  status: "STAGING" | "BOUND";
  objectType?: string;
  objectPk?: string;
  property?: string;
  uploadedBy: string;
  createdAt: string;
  expiresAt?: string;
}

export interface AttachmentDownload {
  attachmentId: string;
  filename: string;
  contentType: string;
  sizeBytes: number;
  downloadUrl: string;
  expiresAt: string;
}

export interface ObjectSnapshot {
  id: number;
  version: number;
  op: string;
  source: string;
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
  pk: PK;
  ontologyVersion: number;
  snapshots: ObjectSnapshot[];
}

export interface TimeSeriesPoint {
  ts: string;
  value: number;
  quality?: string;
}

export interface TimeSeriesPointsOptions {
  from?: string;
  to?: string;
  interval?: string;
  agg?: "raw" | "avg" | "min" | "max" | "sum" | "last" | "count" | string;
  limit?: number;
  ontologyVersion?: number;
}

export interface TimeSeriesPointsResult {
  objectType: string;
  pk: PK;
  property: string;
  seriesId: string;
  source: string;
  unit?: string;
  interval?: string;
  agg?: string;
  ontologyVersion: number;
  points: TimeSeriesPoint[];
}

export interface TimeSeriesFormulaRef {
  alias: string;
  objectType: string;
  pk: PK;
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
    | "convertUnit"
    | "forecast"
    | string;
  input?: string;
  left?: string;
  right?: string;
  binaryOp?: "add" | "sub" | "mul" | "div" | string;
  window?: number;
  shift?: string;
  sigma?: number;
  thresholdOp?: "gt" | "gte" | "lt" | "lte" | string;
  thresholdValue?: number;
  minDuration?: string;
  maxGap?: string;
  fromUnit?: string;
  toUnit?: string;
  method?: "linear" | "holt_winters" | string;
  forecastMethod?: "linear" | "holt_winters" | string;
  horizonSteps?: number;
  periodSteps?: number;
  damping?: number;
  alpha?: number;
  beta?: number;
  gamma?: number;
}

export interface TimeSeriesFormulaRequest {
  series: TimeSeriesFormulaRef[];
  steps: TimeSeriesFormulaStep[];
  from?: string;
  to?: string;
  limit?: number;
  ontologyVersion?: number;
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
  bestPearsonLag: number;
  bestPearson: number;
  bestSpearmanLag: number;
  bestSpearman: number;
  lags: TimeSeriesLagCorrelation[];
}

export interface TimeSeriesEventsOverlayRequest {
  objectType: string;
  pk: PK;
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
  pk: PK;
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
  pk: PK;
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
  pk?: PK;
}

export interface TimeSeriesFormulaSeries {
  alias: string;
  op?: string;
  unit?: string;
  anomalyCount?: number;
  points: TimeSeriesFormulaPoint[];
  windows?: TimeWindow[];
  windowsTruncated?: boolean;
}

export interface TimeSeriesFormulaResult {
  ontologyVersion: number;
  series: TimeSeriesFormulaSeries[];
}

export interface TimeSeriesRollupRequest {
  objectSet: ObjectSetDef;
  property: string;
  from?: string;
  to?: string;
  interval: string;
  perObjectAgg?: "avg" | "min" | "max" | "sum" | "last" | string;
  fleetMetrics?: Array<"mean" | "min" | "max" | "p50" | "p95" | "count" | string>;
  groupBy?: string;
  limit?: number;
  ontologyVersion?: number;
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

export interface TimeSeriesBatchPointsRequest {
  items: TimeSeriesBatchItemRequest[];
  from?: string;
  to?: string;
  interval?: string;
  agg?: string;
  limit?: number;
  ontologyVersion?: number;
}

export interface TimeSeriesBatchPointsItem {
  objectType: string;
  pk: string;
  property: string;
  seriesId?: string;
  source?: string;
  unit?: string;
  dimension?: string;
  interval?: string;
  agg?: string;
  points: TimeSeriesPoint[];
  truncated?: boolean;
  errorCode?: string;
  error?: string;
}

export interface TimeSeriesBatchPointsResult {
  ontologyVersion: number;
  results: TimeSeriesBatchPointsItem[];
}

export interface SuggestObjectsRequest {
  prefix: string;
  objectTypes?: string[];
  interfaceType?: string;
  where?: Where<string>;
  fuzzy?: boolean;
  limit?: number;
  ontologyVersion?: number;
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

export interface WatchEvent<T extends string = string, P = Record<string, unknown>> {
  event: string;
  seq: number;
  op?: "CREATED" | "UPDATED" | "DELETED" | string;
  type?: T;
  pk?: PK;
  object?: OntologyObject<T, P>;
  raw: Record<string, unknown>;
}

export interface WatchOptions {
  lastEventId?: number;
  ontologyVersion?: number;
  signal?: AbortSignal;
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
  status: string;
  currentStage: number;
  stages: Array<Record<string, unknown>>;
  parameters: Record<string, unknown>;
  actor: Record<string, unknown>;
  baselineVersions?: Record<string, number>;
  summary?: string;
  appliedActionRid?: string;
  errorMessage?: string;
  expiresAt?: string;
  createdAt: string;
  updatedAt: string;
  decisions: ApprovalDecision[];
}

export interface ApprovalDecisionResult {
  request: ApprovalRequest;
  applyResult?: ActionResult;
}

export interface ScenarioCompareMetricSpec {
  id: string;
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
  deltaPercent?: number;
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

export interface ScenarioObjectCell {
  op: "UNCHANGED" | "CREATE" | "MODIFY" | "DELETE" | string;
  changedFields?: string[];
  props?: Record<string, unknown>;
}

export interface ScenarioObjectDiffRow {
  objectType: string;
  pk: PK;
  touchedFields: string[];
  baselineProps?: Record<string, unknown>;
  byScenario: Record<string, ScenarioObjectCell>;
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
  validation?: { result: "VALID" | "INVALID"; criteria: CriterionResult[] };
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

export interface BatchApplyOptions {
  /** When true, commit every request in a single atomic database transaction. */
  atomic?: boolean;
}

export interface UndoActionOptions {
  reason?: string;
  /** Admin-only: override optimistic concurrency conflict checks. */
  force?: boolean;
  /** Admin-only: skip external writeback compensation and revert local edits only. */
  skipWriteback?: boolean;
}

export interface UndoActionResult {
  undoActionRid: string;
  revertedActionRid: string;
  status: string;
  ontologyVersion: number;
  edits: EditSummary;
  consistencyToken?: string;
  compensatedWritebacks?: string[];
  notices?: string[];
}

export interface FunctionResult<R> {
  function: string;
  output: R;
  ontologyVersion: number;
}

export interface ContextRequest {
  seeds: ObjectRef[];
  maxHops?: number;
  maxTokens?: number;
  maxObjects?: number;
  includeLogs?: boolean;
  includeAttachments?: boolean;
  ontologyVersion?: number;
}

export interface ContextNode {
  type: string;
  pk: PK;
  rid: string;
  version: number;
  hop: number;
  title?: string;
  properties: Record<string, unknown>;
  __redacted?: string[];
  logs?: Array<{ rid: string; pk: string; actionType?: string; status?: string; actor?: string; createdAt?: string }>;
  attachments?: Array<{ property: string; attachmentId: string; filename: string; contentType: string; sizeBytes: number; excerpt?: string }>;
}

export interface ContextResult {
  nodes: ContextNode[];
  edges: Array<{ from: { type: string; pk: PK; rid?: string }; link: string; to: { type: string; pk: PK; rid?: string } }>;
  citations: Array<{ rid: string; type: string; pk: PK; hop: number; title?: string }>;
  markdown: string;
  usedTokens: number;
  maxTokens: number;
  truncated: boolean;
  ontologyVersion: number;
}

/** A non-2xx response. errorCode is stable (e.g. SUBMISSION_CRITERIA_FAILED, STALE_OBJECT). */
export class OntologyError extends Error {
  constructor(
    readonly status: number,
    readonly errorCode: string,
    message: string,
    readonly details?: Record<string, unknown>,
  ) {
    super(`${errorCode}: ${message}`);
    this.name = "OntologyError";
  }
}

export interface ClientOptions {
  /** query-service base URL, e.g. https://ontology.example.com */
  queryUrl: string;
  /** action-service base URL; defaults to queryUrl (when both sit behind one gateway). */
  actionUrl?: string;
  /** agent-service base URL; defaults to queryUrl (when sitting behind one gateway). */
  agentUrl?: string;
  /** Returns a bearer token for each request (OIDC access token). */
  token?: () => string | Promise<string>;
  /** Optional path to an auto-rotated JWT file (e.g. /var/run/ontology/token in Compute Modules); reloaded on mtime change. */
  tokenFile?: string;
  /** Optional Copy-on-Write Scenario ID forwarded as X-Onto-Scenario on reads and action applies. */
  scenarioId?: string;
  /** Optional Ontology global branch name forwarded as X-Onto-Branch on reads and action applies. */
  branch?: string;
  /** Optional PBAC purpose code forwarded as X-Onto-Purpose on reads, reports, and action applies. */
  purpose?: string;
  /** Optional consumer identifier sent as X-Onto-Client (defaults to osdk/ts/<ontology>). */
  clientId?: string;
  /** Extra headers on every request (e.g. X-Actor for a dev backend). */
  headers?: Record<string, string>;
  /** Custom fetch (tests, proxies). Defaults to globalThis.fetch. */
  fetch?: typeof fetch;
}

/** Per-request or scoped execution context headers (X-Onto-Scenario, X-Onto-Branch, and X-Onto-Purpose). */
export interface RequestContext {
  scenarioId?: string;
  branch?: string;
  purpose?: string;
}

export class Transport {
  private readonly f: typeof fetch;
  private readonly defaultClientId: string;
  private cachedToken?: string;
  private cachedTokenMtime?: number;
  constructor(private readonly opts: ClientOptions, readonly ontology: string, defaultClientId?: string) {
    const f = opts.fetch ?? globalThis.fetch;
    if (!f) throw new Error("no fetch implementation available; pass ClientOptions.fetch");
    this.f = f;
    this.defaultClientId = defaultClientId || `osdk/ts/${ontology}`;
  }

  private async resolveBearerToken(): Promise<string | undefined> {
    if (this.opts.token) {
      return await this.opts.token();
    }
    const procEnv = (globalThis as { process?: { env?: Record<string, string | undefined> } }).process?.env;
    const filePath = this.opts.tokenFile || procEnv?.ONTO_COMPUTE_TOKEN_FILE || procEnv?.ONTO_TOKEN_FILE;
    if (!filePath) return undefined;
    const fsMod = "node:fs";
    const dynamicImport = Function("m", "return import(m)") as (m: string) => Promise<{
      promises: {
        stat(p: string): Promise<{ mtimeMs: number }>;
        readFile(p: string, enc: string): Promise<string>;
      };
    }>;
    const fs = await dynamicImport(fsMod);
    const st = await fs.promises.stat(filePath);
    if (this.cachedToken !== undefined && this.cachedTokenMtime === st.mtimeMs) {
      return this.cachedToken;
    }
    const tok = (await fs.promises.readFile(filePath, "utf8")).trim();
    this.cachedToken = tok;
    this.cachedTokenMtime = st.mtimeMs;
    return tok;
  }

  withScenario(scenarioId: string): Transport {
    return new Transport({ ...this.opts, scenarioId }, this.ontology, this.defaultClientId);
  }

  withBranch(branch: string): Transport {
    return new Transport({ ...this.opts, branch }, this.ontology, this.defaultClientId);
  }

  withPurpose(purpose: string): Transport {
    return new Transport({ ...this.opts, purpose }, this.ontology, this.defaultClientId);
  }

  withContext(ctx: RequestContext): Transport {
    return new Transport(
      {
        ...this.opts,
        ...(ctx.scenarioId !== undefined ? { scenarioId: ctx.scenarioId } : {}),
        ...(ctx.branch !== undefined ? { branch: ctx.branch } : {}),
        ...(ctx.purpose !== undefined ? { purpose: ctx.purpose } : {}),
      },
      this.ontology,
      this.defaultClientId,
    );
  }

  private buildHeaders(extra?: Record<string, string>, jsonBody = false): Record<string, string> {
    const h: Record<string, string> = {
      Accept: "application/json",
      "X-Onto-Client": this.defaultClientId,
      ...(this.opts.headers ?? {}),
    };
    if (this.opts.clientId) h["X-Onto-Client"] = this.opts.clientId;
    if (this.opts.scenarioId) h["X-Onto-Scenario"] = this.opts.scenarioId;
    if (this.opts.branch) h["X-Onto-Branch"] = this.opts.branch;
    if (this.opts.purpose) h["X-Onto-Purpose"] = this.opts.purpose;
    if (jsonBody) h["Content-Type"] = "application/json";
    if (extra) Object.assign(h, extra);
    return h;
  }

  urlFor(service: "query" | "action" | "agent", path: string): string {
    if (service === "agent") {
      const base = this.opts.agentUrl ?? this.opts.queryUrl;
      return base.replace(/\/+$/, "") + "/api/v1/agent" + path;
    }
    const base = service === "action" ? (this.opts.actionUrl ?? this.opts.queryUrl) : this.opts.queryUrl;
    return base.replace(/\/+$/, "") + `/api/v1/ontologies/${encodeURIComponent(this.ontology)}` + path;
  }

  async request<T>(service: "query" | "action" | "agent", method: string, path: string, body?: unknown, headers?: Record<string, string>): Promise<T> {
    const h = this.buildHeaders(headers, body !== undefined);
    return this.send<T>(service, method, path, body === undefined ? undefined : JSON.stringify(body), h);
  }

  async requestRaw<T>(service: "query" | "action" | "agent", method: string, path: string, body: BodyInit, headers?: Record<string, string>): Promise<T> {
    const h = this.buildHeaders(headers, false);
    return this.send<T>(service, method, path, body, h);
  }

  async requestText(service: "query" | "action" | "agent", method: string, path: string, headers?: Record<string, string>): Promise<string> {
    const h = this.buildHeaders({ Accept: "text/csv, text/plain, */*", ...(headers ?? {}) }, false);
    const tok = await this.resolveBearerToken();
    if (tok) h["Authorization"] = `Bearer ${tok}`;
    const res = await this.f(this.urlFor(service, path), { method, headers: h });
    const text = await res.text();
    if (!res.ok) {
      let json: any = undefined;
      if (text) {
        try {
          json = JSON.parse(text);
        } catch {
          json = undefined;
        }
      }
      throw new OntologyError(res.status, json?.errorCode ?? "HTTP_" + res.status, json?.message ?? text, json?.details);
    }
    return text;
  }

  async *streamSSE(
    service: "query" | "action" | "agent",
    method: string,
    path: string,
    body?: unknown,
    headers?: Record<string, string>,
    signal?: AbortSignal,
  ): AsyncGenerator<{ event: string; id?: string; data: string }> {
    const h = this.buildHeaders({ Accept: "text/event-stream", ...(headers ?? {}) }, body !== undefined);
    const tok = await this.resolveBearerToken();
    if (tok) h["Authorization"] = `Bearer ${tok}`;
    const res = await this.f(this.urlFor(service, path), {
      method,
      headers: h,
      body: body === undefined ? undefined : JSON.stringify(body),
      signal,
    });
    if (!res.ok) {
      const text = await res.text();
      let json: any = undefined;
      if (text) {
        try {
          json = JSON.parse(text);
        } catch {
          json = undefined;
        }
      }
      throw new OntologyError(res.status, json?.errorCode ?? "HTTP_" + res.status, json?.message ?? text, json?.details);
    }
    if (!res.body) return;
    const reader = res.body.getReader();
    const decoder = new TextDecoder("utf-8");
    let buf = "";
    try {
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        buf += decoder.decode(value, { stream: true });
        buf = buf.replace(/\r\n/g, "\n");
        let idx = buf.indexOf("\n\n");
        while (idx >= 0) {
          const frame = buf.slice(0, idx);
          buf = buf.slice(idx + 2);
          idx = buf.indexOf("\n\n");
          let ev = "message";
          let id: string | undefined;
          const dataLines: string[] = [];
          for (const line of frame.split("\n")) {
            if (!line || line.startsWith(":")) continue;
            if (line.startsWith("event:")) ev = line.slice(6).trim();
            else if (line.startsWith("id:")) id = line.slice(3).trim();
            else if (line.startsWith("data:")) dataLines.push(line.slice(5).trimStart());
          }
          if (dataLines.length > 0) {
            yield { event: ev, id, data: dataLines.join("\n") };
          }
        }
      }
    } finally {
      reader.releaseLock();
    }
  }

  private async send<T>(service: "query" | "action" | "agent", method: string, path: string, body: BodyInit | undefined, h: Record<string, string>): Promise<T> {
    const tok = await this.resolveBearerToken();
    if (tok) h["Authorization"] = `Bearer ${tok}`;
    const res = await this.f(this.urlFor(service, path), {
      method,
      headers: h,
      body,
    });
    const text = await res.text();
    let json: any = undefined;
    if (text) {
      try {
        json = JSON.parse(text);
      } catch {
        json = undefined;
      }
    }
    if (!res.ok) {
      throw new OntologyError(res.status, json?.errorCode ?? "HTTP_" + res.status, json?.message ?? text, json?.details);
    }
    return json as T;
  }
}

/** Typed access to one object type. */
export class ObjectSet<T extends string, P, L extends string, W = Where<keyof P & string>, OF extends string = keyof P & string> {
  constructor(private readonly t: Transport, readonly type: T) {}

  private path(...parts: string[]): string {
    return "/objects/" + [this.type, ...parts].map(encodeURIComponent).join("/");
  }

  /** One object, or throws OntologyError (404 OBJECT_NOT_FOUND when missing or not visible). */
  get(pk: PK): Promise<OntologyObject<T, P>> {
    return this.t.request("query", "GET", this.path(pk));
  }

  /** Point-in-time historical snapshot of an object as of RFC 3339 timestamp `asOf`. */
  getAt(pk: PK, asOf: string, opts: { ontologyVersion?: number } = {}): Promise<OntologyObject<T, P>> {
    const qs = new URLSearchParams({ asOf });
    if (opts.ontologyVersion !== undefined) qs.set("ontologyVersion", String(opts.ontologyVersion));
    return this.t.request("query", "GET", `${this.path(pk)}?${qs.toString()}`);
  }

  /** Security-trimmed chronological change history for one object. */
  history(pk: PK, opts: { limit?: number; ontologyVersion?: number } = {}): Promise<ObjectHistoryResult> {
    const qs = new URLSearchParams();
    if (opts.limit !== undefined) qs.set("limit", String(opts.limit));
    if (opts.ontologyVersion !== undefined) qs.set("ontologyVersion", String(opts.ontologyVersion));
    const q = qs.toString() ? `?${qs.toString()}` : "";
    return this.t.request("query", "GET", this.path(pk, "history") + q);
  }

  /** Reads federated external timeseries points for a timeseries pointer property on this object. */
  timeseries(pk: PK, property: string, opts: TimeSeriesPointsOptions = {}): Promise<TimeSeriesPointsResult> {
    const qs = new URLSearchParams();
    if (opts.from) qs.set("from", opts.from);
    if (opts.to) qs.set("to", opts.to);
    if (opts.interval) qs.set("interval", opts.interval);
    if (opts.agg) qs.set("agg", opts.agg);
    if (opts.limit !== undefined) qs.set("limit", String(opts.limit));
    if (opts.ontologyVersion !== undefined) qs.set("ontologyVersion", String(opts.ontologyVersion));
    const q = qs.toString() ? `?${qs.toString()}` : "";
    return this.t.request("query", "GET", this.path(pk, "timeseries", property, "points") + q);
  }

  /** Reads governed dual-gate metadata & chunks for a mediaReference property on this object. */
  mediaReferenceMetadata(pk: PK, property: string, ontologyVersion?: number): Promise<MediaReferenceMetadata> {
    const qs = new URLSearchParams({ meta: "true" });
    if (ontologyVersion !== undefined) qs.set("ontologyVersion", String(ontologyVersion));
    return this.t.request("query", "GET", this.path(pk, "media", property) + "?" + qs.toString());
  }

  /** Returns the dual-gate streaming URL (with HTTP Range support) for a mediaReference property. */
  mediaReferenceUrl(pk: PK, property: string): string {
    return this.t.urlFor("query", this.path(pk, "media", property));
  }

  /** Reads external writeback synchronization status across declared sinks for one object. */
  writebackStatus(pk: PK, opts: { ontologyVersion?: number } = {}): Promise<ObjectWritebackStatus> {
    const q = opts.ontologyVersion !== undefined ? `?ontologyVersion=${encodeURIComponent(String(opts.ontologyVersion))}` : "";
    return this.t.request("query", "GET", this.path(pk, "writeback-status") + q);
  }

  /** Batch reads external writeback synchronization statuses for up to 200 primary keys of this object type. */
  batchWritebackStatus(pks: PK[], opts: { ontologyVersion?: number } = {}): Promise<BatchWritebackStatusResult> {
    return this.t.request("query", "POST", "/writeback-status/batch", {
      objectType: this.type,
      pks,
      ...(opts.ontologyVersion !== undefined ? { ontologyVersion: opts.ontologyVersion } : {}),
    });
  }

  /** One object, or undefined when it is missing or not visible. */
  async find(pk: PK): Promise<OntologyObject<T, P> | undefined> {
    try {
      return await this.get(pk);
    } catch (e) {
      if (e instanceof OntologyError && e.status === 404) return undefined;
      throw e;
    }
  }

  search(req: SearchRequest<OF, W> = {}): Promise<Page<OntologyObject<T, P>>> {
    return this.t.request("query", "POST", this.path("search"), req);
  }

  /** Iterates over every matching object, following page tokens. */
  async *all(req: Omit<SearchRequest<OF, W>, "pageToken"> = {}): AsyncGenerator<OntologyObject<T, P>> {
    let pageToken: string | undefined;
    do {
      const page = await this.search({ ...req, pageToken });
      for (const o of page.data) yield o;
      pageToken = page.nextPageToken;
    } while (pageToken);
  }

  aggregate(req: AggregateRequest<OF, W> = {}): Promise<AggregateResult> {
    return this.t.request("query", "POST", this.path("aggregate"), req);
  }

  /** Full-text BM25 search with an optional scalar pre-filter. */
  textSearch(req: TextSearchRequest<W>): Promise<SearchResultPage<T, P>> {
    return this.t.request("query", "POST", this.path("search", "text"), req);
  }

  /** Vector k-NN semantic search with an optional scalar pre-filter. */
  semanticSearch(req: SemanticSearchRequest<W>): Promise<SearchResultPage<T, P>> {
    return this.t.request("query", "POST", this.path("search", "semantic"), req);
  }

  /** Hybrid Reciprocal Rank Fusion (BM25 + k-NN) search with an optional scalar pre-filter. */
  hybridSearch(req: HybridSearchRequest<W>): Promise<SearchResultPage<T, P>> {
    return this.t.request("query", "POST", this.path("search", "hybrid"), req);
  }

  /** Cell-level write provenance per readable property (omits redacted, cell-masked, and Cipher fields). */
  getProvenance(pk: PK, opts?: { ontologyVersion?: number }): Promise<ObjectProvenanceResponse> {
    const q = opts?.ontologyVersion ? `?ontologyVersion=${encodeURIComponent(String(opts.ontologyVersion))}` : "";
    return this.t.request("query", "GET", this.path(pk, "provenance") + q);
  }

  /** Objects linked through navigation name `link`, optionally at a historical RFC 3339 `asOf` timestamp. */
  links<R = OntologyObject<string, Record<string, unknown>>>(
    pk: PK,
    link: L,
    pageSize?: number,
    opts?: { asOf?: string },
  ): Promise<Page<R>> {
    const qs = new URLSearchParams();
    if (pageSize) qs.set("pageSize", String(pageSize));
    if (opts?.asOf) qs.set("asOf", opts.asOf);
    const q = qs.toString() ? `?${qs.toString()}` : "";
    return this.t.request("query", "GET", this.path(pk, "links", link) + q);
  }

  /** Starts a composable ObjectSet expression rooted at this object type. */
  asExpr(): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { base: { objectType: this.type } });
  }

  /** Traverses a link from this object type with optional edge-property filter (edgeWhere). */
  searchAround<NT extends string = string, NP = Record<string, unknown>>(
    link: L,
    edgeWhere?: Where<string>,
  ): ObjectSetExpr<NT, NP> {
    return this.asExpr().searchAround<NT, NP>(link, edgeWhere);
  }
}

/** Typed access to an interface type across all implementing object types. */
export class InterfaceSet<P, W = Where<keyof P & string>, Impl extends string = string> {
  constructor(private readonly t: Transport, readonly apiName: string) {}

  private path(op: string): string {
    return `/interfaces/${encodeURIComponent(this.apiName)}/${op}`;
  }

  search(req: SearchRequest<keyof P & string, W> = {}): Promise<Page<OntologyObject<Impl, P>>> {
    return this.t.request("query", "POST", this.path("search"), req);
  }

  /** Iterates over every matching object implementing this interface, following scatter page tokens. */
  async *all(req: Omit<SearchRequest<keyof P & string, W>, "pageToken"> = {}): AsyncGenerator<OntologyObject<Impl, P>> {
    let pageToken: string | undefined;
    do {
      const page = await this.search({ ...req, pageToken });
      for (const o of page.data) yield o;
      pageToken = page.nextPageToken;
    } while (pageToken);
  }

  aggregate(req: InterfaceAggregateRequest<keyof P & string, W> = {}): Promise<AggregateResult> {
    return this.t.request("query", "POST", this.path("aggregate"), req);
  }

  /** Polymorphic full-text BM25 search across all search-capable implementing types of this interface. */
  textSearch(req: TextSearchRequest<W>): Promise<SearchResultPage<Impl, P>> {
    return this.t.request("query", "POST", this.path("search/text"), req);
  }

  /** Polymorphic semantic vector search across all search-capable implementing types of this interface. */
  semanticSearch(req: SemanticSearchRequest<W>): Promise<SearchResultPage<Impl, P>> {
    return this.t.request("query", "POST", this.path("search/semantic"), req);
  }

  /** Polymorphic hybrid RRF (BM25 + vector) search across all search-capable implementing types of this interface. */
  hybridSearch(req: HybridSearchRequest<W>): Promise<SearchResultPage<Impl, P>> {
    return this.t.request("query", "POST", this.path("search/hybrid"), req);
  }

  /** Starts a composable ObjectSet expression rooted at this interface type. */
  asExpr(): ObjectSetExpr<Impl, P> {
    return new ObjectSetExpr<Impl, P>(this.t, { base: { interfaceType: this.apiName } });
  }

  /** Traverses a declared interface link across all implementing object types with optional edgeWhere. */
  searchAround<NT extends string = string, NP = Record<string, unknown>>(
    link: string,
    edgeWhere?: Where<string>,
  ): ObjectSetExpr<NT, NP> {
    return this.asExpr().searchAround<NT, NP>(link, edgeWhere);
  }

  /** Narrows this interface ObjectSet to one concrete implementing object type. */
  narrowTo<NT extends Impl = Impl, NP = Record<string, unknown>>(objectType: NT): ObjectSetExpr<NT, NP> {
    return this.asExpr().narrowTo<NT, NP>(objectType);
  }

  /** Narrows this interface ObjectSet to a sub-interface that extends it. */
  narrowToInterface<NI extends string = string, NP = P>(interfaceType: NI): ObjectSetExpr<NI, NP> {
    return this.asExpr().narrowToInterface<NI, NP>(interfaceType);
  }
}

function unwrapObjectSet(x: ObjectSetExpr<any, any> | ObjectSetDef): ObjectSetDef {
  return x instanceof ObjectSetExpr ? x.ast : x;
}

/** Composable ObjectSet expression supporting filter, searchAround, narrowTo, union, intersect, subtract, and 24h handles. */
export class ObjectSetExpr<T extends string = string, P = Record<string, unknown>> {
  constructor(private readonly t: Transport, readonly ast: ObjectSetDef) {}

  filter(where: Where<keyof P & string>): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { filter: { from: this.ast, where: where as Where<string> } });
  }

  searchAround<NT extends string = string, NP = Record<string, unknown>>(
    link: string,
    edgeWhere?: Where<string>,
  ): ObjectSetExpr<NT, NP> {
    return new ObjectSetExpr<NT, NP>(this.t, {
      searchAround: { from: this.ast, link, ...(edgeWhere ? { edgeWhere } : {}) },
    });
  }

  /** Narrows an interface ObjectSet to an implementing ObjectType or sub-InterfaceType ("@SubIface" or { interfaceType }). */
  narrowTo<NT extends string = string, NP = Record<string, unknown>>(
    target: NT | { objectType?: NT; interfaceType?: string },
  ): ObjectSetExpr<NT, NP> {
    if (typeof target === "string") {
      if (target.startsWith("@")) {
        return new ObjectSetExpr<NT, NP>(this.t, { narrowTo: { from: this.ast, interfaceType: target.slice(1) } });
      }
      return new ObjectSetExpr<NT, NP>(this.t, { narrowTo: { from: this.ast, objectType: target } });
    }
    return new ObjectSetExpr<NT, NP>(this.t, {
      narrowTo: {
        from: this.ast,
        ...(target.objectType ? { objectType: target.objectType } : {}),
        ...(target.interfaceType ? { interfaceType: target.interfaceType } : {}),
      },
    });
  }

  narrowToInterface<NI extends string = string, NP = Record<string, unknown>>(interfaceType: NI): ObjectSetExpr<NI, NP> {
    return new ObjectSetExpr<NI, NP>(this.t, { narrowTo: { from: this.ast, interfaceType } });
  }

  /** Cross-object zero-foreign-key spatial join (intersects | within | contains | withinDistance <= 500,000m). */
  spatialSearchAround<TT extends string = string, TP = Record<string, unknown>>(
    opts: SpatialSearchAroundOptions<TT>,
  ): ObjectSetExpr<TT, TP> {
    return new ObjectSetExpr<TT, TP>(this.t, {
      spatialSearchAround: {
        source: this.ast,
        sourceField: opts.sourceField,
        targetType: opts.targetType,
        targetField: opts.targetField,
        predicate: opts.predicate,
        ...(opts.distanceMeters !== undefined ? { distanceMeters: opts.distanceMeters } : {}),
      },
    });
  }

  union(...others: Array<ObjectSetExpr<T, P> | ObjectSetDef>): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { union: [this.ast, ...others.map(unwrapObjectSet)] });
  }

  intersect(...others: Array<ObjectSetExpr<T, P> | ObjectSetDef>): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { intersect: [this.ast, ...others.map(unwrapObjectSet)] });
  }

  subtract(exclude: ObjectSetExpr<T, P> | ObjectSetDef): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { subtract: { left: this.ast, right: unwrapObjectSet(exclude) } });
  }

  /** Registers this ObjectSet AST on query-service and returns a 24h-TTL handle. */
  register(): Promise<ObjectSetHandle> {
    return this.t.request("query", "POST", "/objectSets", { objectSet: this.ast });
  }

  search(req: Omit<ObjectSetSearchRequest<keyof P & string>, "objectSet"> = {}): Promise<Page<OntologyObject<T, P>>> {
    return this.t.request("query", "POST", "/objectSets/search", { ...req, objectSet: this.ast });
  }

  aggregate(req: Omit<ObjectSetAggregateRequest<keyof P & string>, "objectSet"> = {}): Promise<AggregateResult> {
    return this.t.request("query", "POST", "/objectSets/aggregate", { ...req, objectSet: this.ast });
  }

  /** Subscribes to live CREATED/UPDATED/DELETED deltas over Server-Sent Events (/objectSets/watch). */
  subscribe(opts: WatchOptions = {}): AsyncGenerator<WatchEvent<T, P>> {
    return new ObjectSetClient(this.t).subscribe<T, P>(this.ast, opts);
  }
}

function parseWatchFrame<T extends string, P>(frame: { event: string; id?: string; data: string }): WatchEvent<T, P> {
  let parsed: Record<string, unknown> = {};
  try {
    parsed = JSON.parse(frame.data) as Record<string, unknown>;
  } catch {
    parsed = { data: frame.data };
  }
  const seqNum = typeof parsed.seq === "number" ? parsed.seq : Number(frame.id ?? 0) || 0;
  return {
    event: frame.event,
    seq: seqNum,
    op: typeof parsed.op === "string" ? parsed.op : undefined,
    type: typeof parsed.type === "string" ? (parsed.type as T) : undefined,
    pk: typeof parsed.pk === "string" ? parsed.pk : undefined,
    object: parsed.object as OntologyObject<T, P> | undefined,
    raw: parsed,
  };
}

/** Client operations for composable ObjectSets and 24h-TTL handles (/objectSets). */
export class ObjectSetClient {
  constructor(private readonly t: Transport) {}

  create(objectSet: ObjectSetDef | ObjectSetExpr<any, any>): Promise<ObjectSetHandle> {
    return this.t.request("query", "POST", "/objectSets", { objectSet: unwrapObjectSet(objectSet) });
  }

  get(objectSetId: string): Promise<ObjectSetHandle> {
    return this.t.request("query", "GET", `/objectSets/${encodeURIComponent(objectSetId)}`);
  }

  fromRef<T extends string = string, P = Record<string, unknown>>(objectSetId: string): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { ref: { objectSetId } });
  }

  search<T extends string = string, P = Record<string, unknown>>(req: ObjectSetSearchRequest): Promise<Page<OntologyObject<T, P>>> {
    return this.t.request("query", "POST", "/objectSets/search", req);
  }

  aggregate(req: ObjectSetAggregateRequest): Promise<AggregateResult> {
    return this.t.request("query", "POST", "/objectSets/aggregate", req);
  }

  /** Subscribes to live deltas for an inline ObjectSet AST over SSE (/objectSets/watch). */
  async *subscribe<T extends string = string, P = Record<string, unknown>>(
    objectSet: ObjectSetDef | ObjectSetExpr<any, any>,
    opts: WatchOptions = {},
  ): AsyncGenerator<WatchEvent<T, P>> {
    const hdrs: Record<string, string> = {};
    if (opts.lastEventId !== undefined) hdrs["Last-Event-ID"] = String(opts.lastEventId);
    const body: Record<string, unknown> = { objectSet: unwrapObjectSet(objectSet) };
    if (opts.lastEventId !== undefined) body.lastEventId = opts.lastEventId;
    if (opts.ontologyVersion !== undefined) body.ontologyVersion = opts.ontologyVersion;
    for await (const frame of this.t.streamSSE("query", "POST", "/objectSets/watch", body, hdrs, opts.signal)) {
      yield parseWatchFrame<T, P>(frame);
    }
  }

  /** Subscribes to live deltas for a registered ObjectSet handle over SSE (/objectSets/{id}/watch). */
  async *subscribeHandle<T extends string = string, P = Record<string, unknown>>(
    objectSetId: string,
    opts: WatchOptions = {},
  ): AsyncGenerator<WatchEvent<T, P>> {
    const hdrs: Record<string, string> = {};
    if (opts.lastEventId !== undefined) hdrs["Last-Event-ID"] = String(opts.lastEventId);
    const body: Record<string, unknown> = {};
    if (opts.lastEventId !== undefined) body.lastEventId = opts.lastEventId;
    if (opts.ontologyVersion !== undefined) body.ontologyVersion = opts.ontologyVersion;
    for await (const frame of this.t.streamSSE(
      "query",
      "POST",
      `/objectSets/${encodeURIComponent(objectSetId)}/watch`,
      body,
      hdrs,
      opts.signal,
    )) {
      yield parseWatchFrame<T, P>(frame);
    }
  }
}

export interface ApplyOptions {
  /** Makes retries safe: the same key with the same parameters returns the first result. */
  idempotencyKey?: string;
  ontologyVersion?: number;
  /** When true, return security-trimmed createdObjects, modifiedObjects, and deletedObjectKeys inline. */
  returnEdits?: boolean;
}

function serializeActionParams(params: unknown): Record<string, unknown> {
  if (!params || typeof params !== "object") return {};
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(params as Record<string, unknown>)) {
    if (v && typeof v === "object" && "toJson" in v && typeof (v as { toJson?: unknown }).toJson === "function") {
      out[k] = (v as { toJson: () => unknown }).toJson();
    } else {
      out[k] = v;
    }
  }
  return out;
}

/** Typed access to one action type. */
export class Action<A> {
  constructor(private readonly t: Transport, readonly apiName: string) {}

  private path(op: string): string {
    return `/actions/${encodeURIComponent(this.apiName)}/${op}`;
  }

  /** Checks parameters, permissions and preconditions without writing anything. */
  validate(params: A, opts: ApplyOptions = {}): Promise<ActionResult> {
    return this.t.request("action", "POST", this.path("validate"), {
      parameters: serializeActionParams(params),
      ontologyVersion: opts.ontologyVersion,
    });
  }

  /** Runs the action. Throws OntologyError on rejection (422 criteria, 403 permission, 409 conflict). */
  apply(params: A, opts: ApplyOptions = {}): Promise<ActionResult> {
    const headers = opts.idempotencyKey ? { "Idempotency-Key": opts.idempotencyKey } : undefined;
    return this.t.request(
      "action",
      "POST",
      this.path("apply"),
      {
        parameters: serializeActionParams(params),
        ontologyVersion: opts.ontologyVersion,
        ...(opts.returnEdits ? { returnEdits: true } : {}),
      },
      headers,
    );
  }

  /** Runs the action with `returnEdits: true` to receive security-trimmed created/modified objects inline. */
  async applyWithEdits(params: A, opts: Omit<ApplyOptions, "returnEdits"> = {}): Promise<ApplyResultWithEdits> {
    const res = await this.apply(params, { ...opts, returnEdits: true });
    return {
      ...res,
      createdObjects: res.createdObjects ?? [],
      modifiedObjects: res.modifiedObjects ?? [],
      deletedObjectKeys: res.deletedObjectKeys ?? [],
      hiddenEditCount: res.hiddenEditCount ?? 0,
    };
  }

  /** Schedules the action for deferred execution at an RFC 3339 timestamp (`scheduledAt`). */
  schedule(params: A, opts: ScheduleOptions): Promise<ActionResult> {
    const scheduledAt = (opts?.scheduledAt ?? "").trim();
    if (!scheduledAt) {
      return Promise.reject(new Error("scheduledAt is required and must be a non-empty RFC 3339 timestamp"));
    }
    const headers = opts.idempotencyKey ? { "Idempotency-Key": opts.idempotencyKey } : undefined;
    return this.t.request(
      "action",
      "POST",
      this.path("apply"),
      {
        parameters: serializeActionParams(params),
        scheduledAt,
        ...(opts.ontologyVersion !== undefined ? { ontologyVersion: opts.ontologyVersion } : {}),
      },
      headers,
    );
  }

  /** Runs the action for each parameter set; set `{ atomic: true }` for a single all-or-nothing transaction. */
  applyBatch(
    items: A[],
    opts?: BatchApplyOptions,
  ): Promise<{ atomic?: boolean; results: Array<{ index: number; result?: ActionResult; error?: { errorCode: string; message: string } }> }> {
    const body: Record<string, unknown> = { requests: items.map((p) => ({ parameters: serializeActionParams(p) })) };
    if (opts?.atomic) body.atomic = true;
    return this.t.request("action", "POST", this.path("applyBatch"), body);
  }

  /** Submits an asynchronous bulk action job (/actionJobs) for up to 10,000 parameter sets. */
  submitJob(items: A[]): Promise<ActionJob> {
    return new ActionJobsClient(this.t).submit({
      actionType: this.apiName,
      items: items.map((p) => serializeActionParams(p)),
    });
  }

  /** Reverts a previously committed action run by RID with optimistic concurrency checks. */
  undo(actionRid: string, opts: UndoActionOptions = {}): Promise<UndoActionResult> {
    return new ActionRunsClient(this.t).undo(actionRid, opts);
  }
}

/** Client operations for committed action runs (/actionRuns). */
export class ActionRunsClient {
  constructor(private readonly t: Transport) {}

  /** Reverts a previously committed action run by RID. */
  undo(actionRid: string, opts: UndoActionOptions = {}): Promise<UndoActionResult> {
    return this.t.request("action", "POST", `/actionRuns/${encodeURIComponent(actionRid)}/undo`, opts);
  }
}

/** Client operations for asynchronous bulk action jobs (/actionJobs). */
export class ActionJobsClient {
  constructor(private readonly t: Transport) {}

  /** Submits a new asynchronous bulk action job (202 Accepted) via /actions/{action}/jobs. */
  submit(req: SubmitActionJobRequest): Promise<ActionJob> {
    const { actionType, ...body } = req;
    return this.t.request("action", "POST", `/actions/${encodeURIComponent(actionType)}/jobs`, body);
  }

  /** Lists asynchronous bulk action jobs visible to the caller. */
  async list(opts: ActionJobListOptions = {}): Promise<ActionJob[]> {
    const qs = new URLSearchParams();
    if (opts.status) qs.set("status", opts.status);
    if (opts.limit !== undefined) qs.set("limit", String(opts.limit));
    const q = qs.toString() ? `?${qs.toString()}` : "";
    const res = await this.t.request<{ jobs?: ActionJob[]; data?: ActionJob[] }>("action", "GET", `/actionJobs${q}`);
    return res?.jobs ?? res?.data ?? [];
  }

  /** Reads status and progress counters for one bulk action job. */
  get(jobId: string): Promise<ActionJob> {
    return this.t.request("action", "GET", `/actionJobs/${encodeURIComponent(jobId)}`);
  }

  /** Downloads the row-level failures report as CSV text. */
  errorsCsv(jobId: string): Promise<string> {
    return this.t.requestText("action", "GET", `/actionJobs/${encodeURIComponent(jobId)}/errors.csv`);
  }

  /** Requests cooperative cancellation of a QUEUED or RUNNING bulk action job. */
  cancel(jobId: string): Promise<ActionJob> {
    return this.t.request("action", "POST", `/actionJobs/${encodeURIComponent(jobId)}/cancel`, {});
  }
}

/** Client operations for multi-step timeseries formula pipelines (/timeseries/formula). */
export class TimeSeriesClient {
  constructor(private readonly t: Transport) {}

  /** Evaluates a deterministic timeseries formula pipeline over authorized timeseries inputs. */
  formula(req: TimeSeriesFormulaRequest): Promise<TimeSeriesFormulaResult> {
    return this.t.request("query", "POST", "/timeseries/formula", req);
  }

  /** Evaluates a zero-persistence federated fleet timeseries rollup over an authorized ObjectSet (<= 200 visible objects). */
  rollup(req: TimeSeriesRollupRequest): Promise<TimeSeriesRollupResult> {
    return this.t.request("query", "POST", "/timeseries/rollup", req);
  }

  /** Vectorized batch retrieval of up to 100 authorized object timeseries properties (supports hosted Iceberg, SQL, and derived formulas). */
  batchPoints(req: TimeSeriesBatchPointsRequest): Promise<TimeSeriesBatchPointsResult> {
    return this.t.request("query", "POST", "/timeseries/batch-points", req);
  }

  /** Computes Pearson & Spearman cross-correlation curves across [-maxLagSteps, +maxLagSteps] for two authorized timeseries. */
  correlate(req: TimeSeriesCorrelateRequest): Promise<TimeSeriesCorrelateResult> {
    return this.t.request("query", "POST", "/timeseries/correlate", req);
  }

  /** Extracts security-trimmed ontology state transitions and action runs within a time window for chart overlay. */
  eventsOverlay(req: TimeSeriesEventsOverlayRequest): Promise<TimeSeriesEventsOverlayResult> {
    return this.t.request("query", "POST", "/timeseries/events-overlay", req);
  }
}

/** Client operations for permanent, shareable SavedObjectSets (/savedObjectSets). */
export class SavedObjectSetsClient {
  constructor(private readonly t: Transport) {}

  async list(opts: SavedObjectSetListOptions = {}): Promise<SavedObjectSet[]> {
    const qs = new URLSearchParams();
    if (opts.q) qs.set("q", opts.q);
    if (opts.kind) qs.set("kind", opts.kind);
    if (opts.visibility) qs.set("visibility", opts.visibility);
    if (opts.projectId) qs.set("projectId", opts.projectId);
    const q = qs.toString() ? `?${qs.toString()}` : "";
    const res = await this.t.request<{ data?: SavedObjectSet[] }>("query", "GET", `/savedObjectSets${q}`);
    return res?.data ?? [];
  }

  get(objectSetId: string): Promise<SavedObjectSet> {
    return this.t.request("query", "GET", `/savedObjectSets/${encodeURIComponent(objectSetId)}`);
  }

  search<T extends string = string, P = Record<string, unknown>>(
    objectSetId: string,
    req: SavedObjectSetSearchRequest = {},
  ): Promise<Page<OntologyObject<T, P>>> {
    return this.t.request("query", "POST", `/savedObjectSets/${encodeURIComponent(objectSetId)}/search`, req);
  }

  aggregate(objectSetId: string, req: SavedObjectSetAggregateRequest = {}): Promise<AggregateResult> {
    return this.t.request("query", "POST", `/savedObjectSets/${encodeURIComponent(objectSetId)}/aggregate`, req);
  }
}

function unwrapParamValue(v: unknown): unknown {
  if (v instanceof ObjectSetExpr) return v.ast;
  if (Array.isArray(v)) return v.map(unwrapParamValue);
  return v;
}

/** Typed access to one read-only FunctionType (/functions/{fn}/execute). */
export class QueryFunction<A, R> {
  constructor(private readonly t: Transport, readonly apiName: string) {}

  execute(params: A, opts: { ontologyVersion?: number; providerMode?: "live" | "replay" } = {}): Promise<FunctionResult<R>> {
    const wire: Record<string, unknown> = {};
    if (params && typeof params === "object") {
      for (const [k, v] of Object.entries(params as Record<string, unknown>)) {
        wire[k] = unwrapParamValue(v);
      }
    }
    const headers = opts.providerMode ? { "X-AI-Provider-Mode": opts.providerMode } : undefined;
    return this.t.request(
      "query",
      "POST",
      `/functions/${encodeURIComponent(this.apiName)}/execute`,
      {
        parameters: wire,
        ontologyVersion: opts.ontologyVersion,
      },
      headers,
    );
  }
}

/** Client operations for Copy-on-Write sandbox Scenarios (/scenarios). */
export class ScenarioClient {
  constructor(private readonly t: Transport) {}

  create(req: { name: string; description?: string }): Promise<Scenario> {
    return this.t.request("action", "POST", "/scenarios", req);
  }

  list(status?: ScenarioStatus): Promise<{ data: Scenario[] }> {
    const q = status ? `?status=${encodeURIComponent(status)}` : "";
    return this.t.request("action", "GET", `/scenarios${q}`);
  }

  get(scenarioId: string): Promise<ScenarioDetail> {
    return this.t.request("action", "GET", `/scenarios/${encodeURIComponent(scenarioId)}`);
  }

  propose(scenarioId: string): Promise<Scenario> {
    return this.t.request("action", "POST", `/scenarios/${encodeURIComponent(scenarioId)}/propose`, {});
  }

  /** Commits the scenario. Its status is PENDING_APPROVAL when a staged action needs approval first. */
  async commit(scenarioId: string): Promise<Scenario> {
    const res = await this.t.request<{ scenario: Scenario }>("action", "POST", `/scenarios/${encodeURIComponent(scenarioId)}/commit`, {});
    return res.scenario;
  }

  upgrade(scenarioId: string): Promise<Scenario> {
    return this.t.request("action", "POST", `/scenarios/${encodeURIComponent(scenarioId)}/upgrade`, {});
  }

  discard(scenarioId: string): Promise<Scenario> {
    return this.t.request("action", "POST", `/scenarios/${encodeURIComponent(scenarioId)}/discard`, {});
  }

  /** Evaluates 1..6 Copy-on-Write Scenarios side-by-side against current production baseline. */
  compare(req: { scenarioIds: string[]; metrics?: ScenarioCompareMetricSpec[] }): Promise<CompareScenariosResult> {
    return this.t.request("action", "POST", "/scenarios/compare", req);
  }

  /** Composes 2..6 same-branch Scenarios (whole or step-level cherry-pick) via deterministic replay. */
  compose(req: ComposeScenariosRequest): Promise<ComposeScenariosResult> {
    return this.t.request("action", "POST", "/scenarios/compose", req);
  }

  /** Evaluates a bounded What-If parameter grid (1..3 axes, <= 12 variants) in memory by default. */
  sweep(req: ScenarioSweepRequest): Promise<ScenarioSweepResult> {
    return this.t.request("action", "POST", "/scenarios/sweep", req);
  }

  /** Promotes one ephemeral sweep parameter combination into a persisted OPEN Scenario. */
  materializeSweep(req: MaterializeScenarioSweepRequest): Promise<ScenarioDetail> {
    return this.t.request("action", "POST", "/scenarios/sweep/materialize", req);
  }
}

/** Client operations for multi-stage governed Action approvals (/approvals). */
export class ApprovalClient {
  constructor(private readonly t: Transport) {}

  async list(opts: { status?: string; actionType?: string } = {}): Promise<ApprovalRequest[]> {
    const qs = new URLSearchParams();
    if (opts.status) qs.set("status", opts.status);
    if (opts.actionType) qs.set("actionType", opts.actionType);
    const q = qs.toString() ? `?${qs.toString()}` : "";
    const res = await this.t.request<{ approvals?: ApprovalRequest[] }>("action", "GET", `/approvals${q}`);
    return res?.approvals ?? [];
  }

  get(id: string): Promise<ApprovalRequest> {
    return this.t.request("action", "GET", `/approvals/${encodeURIComponent(id)}`);
  }

  approve(id: string, comment?: string): Promise<ApprovalDecisionResult> {
    return this.t.request("action", "POST", `/approvals/${encodeURIComponent(id)}/approve`, { comment: comment ?? "" });
  }

  reject(id: string, comment?: string): Promise<ApprovalDecisionResult> {
    return this.t.request("action", "POST", `/approvals/${encodeURIComponent(id)}/reject`, { comment: comment ?? "" });
  }
}

/** Client operations for two-phase S3 Attachments (/attachments). */
export class AttachmentClient {
  constructor(private readonly t: Transport) {}

  upload(data: Uint8Array | ArrayBuffer | Blob | string, opts: { filename?: string; contentType?: string } = {}): Promise<Attachment> {
    const headers: Record<string, string> = { "Content-Type": opts.contentType ?? "application/octet-stream" };
    if (opts.filename) headers["X-Attachment-Filename"] = opts.filename;
    return this.t.requestRaw("query", "POST", "/attachments/upload", data as BodyInit, headers);
  }

  get(attachmentId: string): Promise<Attachment> {
    return this.t.request("query", "GET", `/attachments/${encodeURIComponent(attachmentId)}`);
  }

  download(attachmentId: string): Promise<AttachmentDownload> {
    return this.t.request("query", "GET", `/attachments/${encodeURIComponent(attachmentId)}/download`);
  }
}

/** Client operations for audited Cipher property decryption (/objects/{type}/{pk}/cipher/{prop}/decrypt). */
export class CipherClient {
  constructor(private readonly t: Transport) {}

  /** Audited single-property decryption; requires a non-empty checkpoint justification. */
  decrypt(objectType: string, pk: PK, property: string, justification: string, opts: { ontologyVersion?: number } = {}): Promise<CipherDecryptResult> {
    const trimmed = (justification ?? "").trim();
    if (!trimmed) {
      return Promise.reject(new Error("justification is required for audited cipher decryption"));
    }
    const q = opts.ontologyVersion !== undefined ? `?ontologyVersion=${encodeURIComponent(String(opts.ontologyVersion))}` : "";
    const path = `/objects/${encodeURIComponent(objectType)}/${encodeURIComponent(pk)}/cipher/${encodeURIComponent(property)}/decrypt${q}`;
    return this.t.request("query", "POST", path, { justification: trimmed }, { "X-Checkpoint-Justification": trimmed });
  }
}

/** Client operations for deferred scheduled actions (/scheduled-actions). */
export class ScheduledActionsClient {
  constructor(private readonly t: Transport) {}

  async list(opts: ScheduledActionListOptions = {}): Promise<ScheduledAction[]> {
    const qs = new URLSearchParams();
    if (opts.status) qs.set("status", opts.status);
    if (opts.limit !== undefined) qs.set("limit", String(opts.limit));
    const q = qs.toString() ? `?${qs.toString()}` : "";
    const res = await this.t.request<{ scheduledActions?: ScheduledAction[] }>("action", "GET", `/scheduled-actions${q}`);
    return res?.scheduledActions ?? [];
  }

  cancel(scheduledActionId: string, reason?: string): Promise<ScheduledAction> {
    const body = reason ? { reason } : {};
    return this.t.request("action", "POST", `/scheduled-actions/${encodeURIComponent(scheduledActionId)}/cancel`, body);
  }
}

/** Client operations for zero-side-channel seven-layer security diagnosis (/security/explain). */
export class SecurityClient {
  constructor(private readonly t: Transport) {}

  explain(req: SecurityExplainRequest): Promise<SecurityExplainResult> {
    return this.t.request("query", "POST", "/security/explain", req);
  }
}

/** Client operations for SQL-pushed state-machine process mining (/process/analyze). */
export class ProcessClient {
  constructor(private readonly t: Transport) {}

  analyze(req: ProcessAnalyzeRequest): Promise<ProcessAnalyzeResponse> {
    const wire: Record<string, unknown> = { ...req };
    if (req.objectSet !== undefined) {
      wire.objectSet = unwrapObjectSet(req.objectSet);
    }
    return this.t.request("query", "POST", "/process/analyze", wire);
  }
}

/** Client operations for scalable master-data entity resolution triage and survivorship preview. */
export class EntityResolutionClient {
  constructor(private readonly t: Transport) {}

  scan(objectType: string, req: DuplicateScanRequest = {}): Promise<DuplicateScanResult> {
    return this.t.request("query", "POST", `/objects/${encodeURIComponent(objectType)}/duplicates/scan`, req);
  }

  listCandidates(objectType: string, opts: DuplicateCandidateListOptions = {}): Promise<DuplicateCandidateListResult> {
    const qs = new URLSearchParams();
    if (opts.status) qs.set("status", opts.status);
    if (opts.minScore !== undefined) qs.set("minScore", String(opts.minScore));
    if (opts.limit !== undefined) qs.set("limit", String(opts.limit));
    if (opts.offset !== undefined) qs.set("offset", String(opts.offset));
    if (opts.ontologyVersion !== undefined) qs.set("ontologyVersion", String(opts.ontologyVersion));
    const q = qs.toString() ? `?${qs.toString()}` : "";
    return this.t.request("query", "GET", `/objects/${encodeURIComponent(objectType)}/duplicates/candidates${q}`);
  }

  dismissCandidate(objectType: string, req: DismissDuplicateCandidateRequest): Promise<DismissDuplicateCandidateResult> {
    return this.t.request("query", "POST", `/objects/${encodeURIComponent(objectType)}/duplicates/candidates/dismiss`, req);
  }

  previewMerge(objectType: string, req: DuplicateMergePreviewRequest): Promise<DuplicateMergePreviewResult> {
    return this.t.request("query", "POST", `/objects/${encodeURIComponent(objectType)}/duplicates/preview-merge`, req);
  }
}

/** Client operations for security-trimmed graph topology analytics, motif matching, and shortest paths (/graph/*). */
export class GraphClient {
  constructor(private readonly t: Transport) {}

  analytics(req: GraphAnalyticsRequest): Promise<GraphAnalyticsResult> {
    const wire: Record<string, unknown> = { ...req };
    if (req.objectSet !== undefined) {
      wire.objectSet = unwrapObjectSet(req.objectSet);
    }
    return this.t.request("query", "POST", "/graph/analytics", wire);
  }

  motifs(req: GraphMotifRequest): Promise<GraphMotifResult> {
    const wire: Record<string, unknown> = { ...req };
    if (req.objectSet !== undefined) {
      wire.objectSet = unwrapObjectSet(req.objectSet);
    }
    return this.t.request("query", "POST", "/graph/motifs", wire);
  }

  shortestPath(req: ShortestPathRequest): Promise<ShortestPathResult> {
    return this.t.request("query", "POST", "/graph/shortestPath", req);
  }
}

/** Formats a symbolic cross-step reference token ({{$batch.<stepId>}} or {{$batch.<stepId>.<field>}}) for atomic applyBatch. */
export function batchRef(stepId: string, field?: string): string {
  return field ? `{{$batch.${stepId}.${field}}}` : `{{$batch.${stepId}}}`;
}

/** One step inside a heterogeneous cross-action applyBatch call (POST /actions/applyBatch). */
export interface HeterogeneousBatchStep {
  /** Optional step identifier referenced by later steps via batchRef(stepId). */
  stepId?: string;
  /** Optional alias for stepId. */
  id?: string;
  /** Target ActionType apiName. */
  actionType: string;
  /** Action parameters map (may include {{$batch.<stepId>}} references when atomic is true). */
  parameters: Record<string, unknown>;
  returnEdits?: boolean;
}

export interface HeterogeneousBatchResult {
  atomic?: boolean;
  results: Array<{
    index: number;
    stepId?: string;
    actionType?: string;
    createdPrimaryKey?: string;
    result?: ActionResult;
    error?: { errorCode: string; message: string; details?: Record<string, unknown> };
  }>;
}

export interface ReportRenderRequest {
  parameters?: Record<string, unknown>;
  scenarioId?: string;
}

export interface ReportRenderResult {
  reportId: string;
  ontology?: string;
  title?: string;
  parameters?: Record<string, unknown>;
  sections?: Array<Record<string, unknown>>;
  [key: string]: unknown;
}

export interface GenerateDossiersRequest {
  mode: "SINGLE_PDF" | "BATCH_ZIP" | "PER_RECIPIENT";
  parameters?: Record<string, unknown>;
  items?: Array<{ parameters: Record<string, unknown>; filename?: string }>;
  recipients?: Array<{ recipientId: string; parameters?: Record<string, unknown> }>;
  watermarkText?: string;
  [key: string]: unknown;
}

export interface GenerateDossiersResult {
  jobId?: string;
  id?: string;
  reportId?: string;
  mode?: string;
  status?: string;
  itemCount?: number;
  downloadUrl?: string;
  [key: string]: unknown;
}

/** Client operations for parameterized Live Reports and watermarked dossier archive generation (/reports/*). */
export class ReportsClient {
  constructor(private readonly t: Transport) {}

  render(reportId: string, req: ReportRenderRequest = {}): Promise<ReportRenderResult> {
    const hdrs = req.scenarioId ? { "X-Onto-Scenario": req.scenarioId } : undefined;
    const body = req.parameters ? { parameters: req.parameters } : {};
    return this.t.request("query", "POST", `/reports/${encodeURIComponent(reportId)}/render`, body, hdrs);
  }

  generateDossiers(reportId: string, req: GenerateDossiersRequest): Promise<GenerateDossiersResult> {
    return this.t.request("query", "POST", `/reports/${encodeURIComponent(reportId)}/generate-dossiers`, req);
  }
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

export interface EventSubscriptionPullRequest {
  consumerGroup?: string;
  afterOutboxId?: number;
  limit?: number;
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

export interface EventSubscriptionAckRequest {
  consumerGroup?: string;
  lastOutboxId: number;
  deliveredCount?: number;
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

export interface EventSubscriptionStreamOptions {
  consumerGroup?: string;
  afterOutboxId?: number;
  lastEventId?: string;
  once?: boolean;
  signal?: AbortSignal;
}

/** Client operations for inbound EventSubscription CloudEvents 1.0 SSE and Pull/Ack consumer streams. */
export class EventSubscriptionsClient {
  constructor(private readonly t: Transport) {}

  pull(subscriptionName: string, req: EventSubscriptionPullRequest = {}): Promise<EventSubscriptionPullResponse> {
    return this.t.request("query", "POST", `/event-subscriptions/${encodeURIComponent(subscriptionName)}/pull`, req);
  }

  ack(subscriptionName: string, req: EventSubscriptionAckRequest): Promise<EventSubscriptionConsumerCursor> {
    return this.t.request("query", "POST", `/event-subscriptions/${encodeURIComponent(subscriptionName)}/ack`, req);
  }

  async *stream(subscriptionName: string, opts: EventSubscriptionStreamOptions = {}): AsyncGenerator<CloudEventEnvelope> {
    const q = new URLSearchParams();
    if (opts.consumerGroup) q.set("consumerGroup", opts.consumerGroup);
    if (opts.afterOutboxId !== undefined) q.set("afterOutboxId", String(opts.afterOutboxId));
    if (opts.once) q.set("once", "true");
    const qs = q.toString();
    const path = `/event-subscriptions/${encodeURIComponent(subscriptionName)}/stream${qs ? "?" + qs : ""}`;
    const hdrs: Record<string, string> = {};
    if (opts.lastEventId) hdrs["Last-Event-ID"] = opts.lastEventId;
    for await (const frame of this.t.streamSSE("query", "GET", path, undefined, hdrs, opts.signal)) {
      try {
        yield JSON.parse(frame.data) as CloudEventEnvelope;
      } catch {
        // ignore non-JSON frames
      }
    }
  }
}
