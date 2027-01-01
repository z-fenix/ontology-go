import base64
import json
import os
import urllib.error
import urllib.parse
import urllib.request
import warnings
from dataclasses import dataclass, field
from typing import (Any, Callable, Dict, Generic, Iterator, List, Literal, Mapping, Optional, Sequence,
                    Tuple, TypedDict, TypeVar, Union, cast, overload)

# ---------------------------------------------------------------------------
# Runtime (standard library only; Python 3.9+)
# ---------------------------------------------------------------------------

P = TypeVar("P")
O = TypeVar("O")
F = TypeVar("F", bound=str)
OF = TypeVar("OF", bound=str)
F_co = TypeVar("F_co", bound=str, covariant=True)
L = TypeVar("L", bound=str)

Scalar = Union[str, int, float, bool, None]
JSONObject = Dict[str, Any]


class GeoPoint(TypedDict):
    lat: float
    lon: float


class GeoBoundingBox(TypedDict):
    minLat: float
    minLon: float
    maxLat: float
    maxLon: float


class _GeoShapeReq(TypedDict):
    type: str


class GeoShape(_GeoShapeReq, total=False):
    coordinates: Any
    geometries: List["GeoShape"]


class _MediaReferenceReq(TypedDict):
    mediaSet: str
    documentId: str


class MediaReference(_MediaReferenceReq, total=False):
    versionNum: int
    page: int
    mimeType: str
    filename: str
    sha256: str
    locator: str
    bbox: JSONObject
    _erased: bool


class MediaReferenceMetadata(TypedDict, total=False):
    objectType: str
    pk: str
    property: str
    reference: MediaReference
    mediaSet: JSONObject
    document: JSONObject
    chunks: List[JSONObject]
    contentUrl: str


class OntologyError(Exception):
    """A non-2xx response. error_code is stable (e.g. SUBMISSION_CRITERIA_FAILED, STALE_OBJECT)."""

    def __init__(self, status: int, error_code: str, message: str, details: Optional[JSONObject] = None) -> None:
        super().__init__(error_code + ": " + message)
        self.status = status
        self.error_code = error_code
        self.message = message
        self.details: JSONObject = details or {}


class Where(Generic[F]):
    """An object-set filter. Build it with the filter methods of an object set (eq, and_, link, ...)."""

    __slots__ = ("_raw",)

    def __init__(self, raw: JSONObject) -> None:
        self._raw = raw

    def to_json(self) -> JSONObject:
        return self._raw

    def __repr__(self) -> str:
        return "Where(" + json.dumps(self._raw, ensure_ascii=False) + ")"


class OrderBy(Generic[F_co]):
    __slots__ = ("field", "direction")

    def __init__(self, field: F_co, direction: str = "asc") -> None:
        self.field = field
        self.direction = direction

    def to_json(self) -> JSONObject:
        return {"field": self.field, "direction": self.direction}


class Metric(Generic[F_co]):
    __slots__ = ("op", "field", "name", "percentile")

    def __init__(self, op: str, field: Optional[F_co] = None, name: Optional[str] = None,
                 percentile: Optional[float] = None) -> None:
        self.op = op
        self.field = field
        self.name = name
        self.percentile = percentile

    def to_json(self) -> JSONObject:
        out: JSONObject = {"op": self.op}
        if self.field is not None:
            out["field"] = self.field
        if self.name is not None:
            out["name"] = self.name
        if self.percentile is not None:
            out["percentile"] = self.percentile
        return out


@dataclass(frozen=True)
class RangeBucket:
    label: Optional[str] = None
    from_val: Optional[float] = None
    to_val: Optional[float] = None

    def to_json(self) -> JSONObject:
        out: JSONObject = {}
        if self.label is not None:
            out["label"] = self.label
        if self.from_val is not None:
            out["from"] = self.from_val
        if self.to_val is not None:
            out["to"] = self.to_val
        return out


class GroupBucket(Generic[F_co]):
    __slots__ = ("field", "kind", "name", "interval", "time_zone", "ranges", "precision")

    def __init__(self, field: F_co, kind: str = "exact", *, name: Optional[str] = None,
                 interval: Optional[str] = None, time_zone: Optional[str] = None,
                 ranges: Sequence[RangeBucket] = (), precision: Optional[int] = None) -> None:
        self.field = field
        self.kind = kind
        self.name = name
        self.interval = interval
        self.time_zone = time_zone
        self.ranges = tuple(ranges)
        self.precision = precision

    def to_json(self) -> JSONObject:
        out: JSONObject = {"field": self.field, "kind": self.kind}
        if self.name is not None:
            out["name"] = self.name
        if self.interval is not None:
            out["interval"] = self.interval
        if self.time_zone is not None:
            out["timeZone"] = self.time_zone
        if self.ranges:
            out["ranges"] = [r.to_json() for r in self.ranges]
        if self.precision is not None:
            out["precision"] = self.precision
        return out


def _bucket_json(b: Union[GroupBucket[Any], JSONObject]) -> JSONObject:
    return b.to_json() if isinstance(b, GroupBucket) else dict(b)


@dataclass(frozen=True)
class FacetBucket:
    value: str
    count: int


@dataclass(frozen=True)
class OntologyObject(Generic[P]):
    """An object as returned by the query service. Hidden properties are None and listed in redacted."""

    type: str
    pk: str
    rid: str
    version: int
    properties: P
    redacted: Tuple[str, ...] = ()
    markings: Tuple[str, ...] = ()
    link_properties: Optional[JSONObject] = None
    link_redacted: Tuple[str, ...] = ()
    ontology: Optional[str] = None


@dataclass(frozen=True)
class Page(Generic[O]):
    data: List[O]
    ontology_version: int
    next_page_token: Optional[str] = None
    visibility: Optional[str] = None
    """none, pushdown, per_object or scatter: how results were limited to the caller's objects."""
    scan_limited: bool = False


@dataclass(frozen=True)
class SearchHit(Generic[P]):
    """One full-text, semantic or hybrid search result: the visible object plus its relevance score and highlights."""

    type: str
    pk: str
    rid: str
    version: int
    properties: P
    score: float
    redacted: Tuple[str, ...] = ()
    highlights: Optional[Dict[str, List[str]]] = None


@dataclass(frozen=True)
class PropertyProvenance:
    source: str
    actor: Optional[str] = None
    action_rid: Optional[str] = None
    source_id: Optional[str] = None
    pipeline_id: Optional[str] = None
    version: int = 0
    updated_at: Optional[str] = None


@dataclass(frozen=True)
class ObjectProvenanceResponse:
    ontology: str
    ontology_version: int
    object_type: str
    pk: str
    version: int
    properties: Dict[str, PropertyProvenance]


@dataclass(frozen=True)
class SearchResultPage(Generic[P]):
    data: List[SearchHit[P]]
    ontology_version: int
    visibility: Optional[str] = None
    next_page_token: Optional[str] = None
    total_count: Optional[int] = None
    facets: Optional[Dict[str, List[FacetBucket]]] = None
    reranked: bool = False


@dataclass(frozen=True)
class AggregateGroup:
    group: JSONObject
    metrics: JSONObject
    centroid: Optional[GeoPoint] = None
    bbox: Optional[GeoBoundingBox] = None


def _parse_agg_group(g: Mapping[str, Any]) -> AggregateGroup:
    c_raw = g.get("centroid")
    centroid: Optional[GeoPoint] = None
    if isinstance(c_raw, Mapping) and "lat" in c_raw and "lon" in c_raw:
        centroid = {"lat": _float(c_raw.get("lat")), "lon": _float(c_raw.get("lon"))}
    b_raw = g.get("bbox")
    bbox: Optional[GeoBoundingBox] = None
    if isinstance(b_raw, Mapping) and "minLat" in b_raw and "minLon" in b_raw and "maxLat" in b_raw and "maxLon" in b_raw:
        bbox = {
            "minLat": _float(b_raw.get("minLat")),
            "minLon": _float(b_raw.get("minLon")),
            "maxLat": _float(b_raw.get("maxLat")),
            "maxLon": _float(b_raw.get("maxLon")),
        }
    return AggregateGroup(group=_dict(g.get("group")), metrics=_dict(g.get("metrics")), centroid=centroid, bbox=bbox)


@dataclass(frozen=True)
class AggregateResult:
    groups: List[AggregateGroup]
    truncated: bool
    ontology_version: int
    visibility: Optional[str] = None


@dataclass(frozen=True)
class ObjectSetHandle:
    object_set_id: str
    expires_at: str
    ontology_version: int = 0
    object_type: Optional[str] = None
    interface_type: Optional[str] = None
    object_set: Optional[JSONObject] = None


@dataclass(frozen=True)
class ObjectRef:
    type: str
    pk: str


@dataclass(frozen=True)
class LinkEdit:
    op: str
    link_type: str
    source: ObjectRef
    target: ObjectRef


@dataclass(frozen=True)
class EditSummary:
    created: List[ObjectRef] = field(default_factory=list)
    modified: List[ObjectRef] = field(default_factory=list)
    deleted: List[ObjectRef] = field(default_factory=list)
    links: List[LinkEdit] = field(default_factory=list)


@dataclass(frozen=True)
class CriterionResult:
    index: int
    passed: bool
    message: Optional[str] = None


@dataclass(frozen=True)
class ReturnedObject:
    type: str
    pk: str
    version: int
    properties: JSONObject
    ontology: Optional[str] = None
    redacted: Tuple[str, ...] = ()


@dataclass(frozen=True)
class ActionResult:
    status: str
    """VALID (validate), COMMITTED, WRITEBACK_PENDING, SCENARIO_RECORDED, SCHEDULED, or PENDING_APPROVAL."""
    ontology_version: int
    validation_result: str
    criteria: List[CriterionResult]
    edits: EditSummary
    action_rid: Optional[str] = None
    scenario_id: Optional[str] = None
    consistency_token: Optional[str] = None
    scheduled_action_id: Optional[str] = None
    scheduled_at: Optional[str] = None
    approval_id: Optional[str] = None
    created_objects: List[ReturnedObject] = field(default_factory=list)
    modified_objects: List[ReturnedObject] = field(default_factory=list)
    deleted_object_keys: List[ObjectRef] = field(default_factory=list)
    hidden_edit_count: int = 0
    simulated_webhook: bool = False


@dataclass(frozen=True)
class ActionJob:
    id: str
    ontology: str
    action_type: str
    status: str
    total_items: int
    processed_items: int
    succeeded_items: int
    failed_items: int
    actor_id: Optional[str] = None
    branch: Optional[str] = None
    mode: Optional[str] = None
    chunk_size: int = 0
    action_rids: Tuple[str, ...] = ()
    error_summary: Optional[str] = None
    cancel_requested: bool = False
    created_at: Optional[str] = None
    updated_at: Optional[str] = None
    started_at: Optional[str] = None
    finished_at: Optional[str] = None


@dataclass(frozen=True)
class CipherDecryptResult:
    object_type: str
    pk: str
    property: str
    channel: str
    value: Any
    audit_event_id: str
    masked_value: Optional[str] = None


@dataclass(frozen=True)
class ScheduledAction:
    id: str
    org_id: str
    ontology: str
    action_type: str
    parameters: JSONObject
    actor_id: str
    actor_kind: str
    scheduled_at: str
    status: str
    created_at: str
    updated_at: str
    target_versions: Dict[str, int] = field(default_factory=dict)
    actor_on_behalf_of: Optional[str] = None
    actor_groups: Tuple[str, ...] = ()
    actor_roles: Tuple[str, ...] = ()
    actor_clearance: Optional[str] = None
    actor_markings: Tuple[str, ...] = ()
    approval_id: Optional[str] = None
    cancel_reason: Optional[str] = None
    cancelled_by: Optional[str] = None
    cancelled_at: Optional[str] = None
    action_run_id: Optional[str] = None
    error_code: Optional[str] = None
    error_message: Optional[str] = None


@dataclass(frozen=True)
class ObjectWritebackSinkStatus:
    sink_name: str
    status: str
    last_outbox_id: int
    attempts: int
    last_error: Optional[str] = None
    last_delivered_at: Optional[str] = None
    updated_at: Optional[str] = None


@dataclass(frozen=True)
class ObjectWritebackStatus:
    ontology: str
    object_type: str
    pk: str
    sinks: List[ObjectWritebackSinkStatus]
    overall_status: Optional[str] = None
    staged_in_scenario: bool = False


@dataclass(frozen=True)
class BatchWritebackStatusResult:
    ontology: str
    object_type: str
    results: Dict[str, ObjectWritebackStatus]


@dataclass(frozen=True)
class SecurityExplainLayer:
    layer: str
    name: str
    status: str
    summary: str
    remediation: Optional[str] = None
    details: JSONObject = field(default_factory=dict)


@dataclass(frozen=True)
class SecurityExplainProperty:
    property: str
    status: str
    sensitivity: Optional[str] = None
    required_markings: Tuple[str, ...] = ()
    missing_markings: Tuple[str, ...] = ()
    visible_to_relation: Optional[str] = None
    unlocked_by_relation: bool = False
    cipher_channel: Optional[str] = None
    can_encrypt: bool = False
    can_decrypt: bool = False
    reason: Optional[str] = None
    remediation: Optional[str] = None


@dataclass(frozen=True)
class SecurityExplainAction:
    action_type: str
    allowed: bool
    permission_ok: bool
    write_policy_ok: bool
    state_machine_ok: bool
    cipher_encrypt_ok: bool
    required_relation: Optional[str] = None
    current_state: Optional[str] = None
    allowed_targets: Tuple[str, ...] = ()
    reasons: Tuple[str, ...] = ()
    remediation: Optional[str] = None


@dataclass(frozen=True)
class SecurityExplainResult:
    mode: str
    ontology: str
    ontology_version: int
    org_id: str
    subject_user_id: str
    object_type: str
    pk: str
    object_exists: bool
    visible: bool
    layers: List[SecurityExplainLayer]
    properties: List[SecurityExplainProperty]
    actions: List[SecurityExplainAction]
    subject_groups: Tuple[str, ...] = ()
    subject_roles: Tuple[str, ...] = ()
    subject_clearance: Optional[str] = None
    subject_markings: Tuple[str, ...] = ()


@dataclass(frozen=True)
class ProcessFlowNode:
    state: str
    entered_count: int
    current_wip_count: int
    avg_dwell_seconds: float
    p50_dwell_seconds: float
    p90_dwell_seconds: float
    p95_dwell_seconds: float
    sla_breach_count: int
    sla_breach_rate: float
    is_terminal: bool


@dataclass(frozen=True)
class ProcessStageSpec:
    object_type: str
    state_property: Optional[str] = None
    link_from_prev: Optional[str] = None
    terminal_states: Tuple[str, ...] = ()

    def to_json(self) -> JSONObject:
        out: JSONObject = {"objectType": self.object_type}
        if self.state_property:
            out["stateProperty"] = self.state_property
        if self.link_from_prev:
            out["linkFromPrev"] = self.link_from_prev
        if self.terminal_states:
            out["terminalStates"] = list(self.terminal_states)
        return out


@dataclass(frozen=True)
class ProcessStageFunnelStep:
    stage_index: int
    object_type: str
    reached_cases: int
    conversion_from_start: float
    conversion_from_prev: float
    median_handoff_wait_seconds: float
    p90_handoff_wait_seconds: float
    p95_handoff_wait_seconds: float
    median_stage_dwell_seconds: float
    state_property: Optional[str] = None
    link_from_prev: Optional[str] = None


@dataclass(frozen=True)
class ProcessRootCauseAttribution:
    dimension: str
    value: str
    support_count: int
    support_share: float
    violated_count: int
    violation_rate: float
    baseline_violation_rate: float
    lift_ratio: float
    median_cycle_seconds: float


@dataclass(frozen=True)
class ProcessFlowEdge:
    from_state: str
    to_state: str
    count: int
    ratio: float
    median_transition_seconds: float
    is_rework: bool
    is_cross_object: bool = False


@dataclass(frozen=True)
class ProcessFlowVariant:
    path: Tuple[str, ...]
    case_count: int
    share: float
    median_end_to_end_seconds: float
    sample_pks: Tuple[str, ...]


@dataclass(frozen=True)
class ProcessFlowSummary:
    total_cases: int
    total_transitions: int
    rework_rate: float
    median_cycle_seconds: float
    scenario_id: Optional[str] = None
    p50_cycle_seconds: float = 0.0
    p90_cycle_seconds: float = 0.0
    p95_cycle_seconds: float = 0.0
    violated_cases: int = 0
    violation_rate: float = 0.0


@dataclass(frozen=True)
class ProcessAnalyzeResponse:
    object_type: str
    state_property: str
    from_time: str
    to_time: str
    nodes: List[ProcessFlowNode]
    edges: List[ProcessFlowEdge]
    top_variants: List[ProcessFlowVariant]
    summary: ProcessFlowSummary
    ontology_version: int
    visibility: str
    sla_threshold_seconds: float = 0.0
    stage_funnel: List[ProcessStageFunnelStep] = field(default_factory=list)
    root_cause_attributions: List[ProcessRootCauseAttribution] = field(default_factory=list)


@dataclass(frozen=True)
class GraphNodeRef:
    object_type: str
    pk: str

    def to_json(self) -> JSONObject:
        return {"objectType": self.object_type, "pk": self.pk}


@dataclass(frozen=True)
class GraphPathEdge:
    from_object_type: str
    from_pk: str
    to_object_type: str
    to_pk: str
    link_type: str
    nav_name: str


@dataclass(frozen=True)
class GraphPathNode:
    object_type: str
    pk: str
    title: str
    properties: Optional[JSONObject] = None
    redacted: Tuple[str, ...] = ()
    markings: Tuple[str, ...] = ()


@dataclass(frozen=True)
class ShortestPathResult:
    found: bool
    hops: int
    visited_count: int
    path: List[GraphPathNode]
    edges: List[GraphPathEdge]
    ontology_version: int
    as_of: Optional[str] = None


@dataclass(frozen=True)
class GraphNodeMetrics:
    object_type: str
    pk: str
    title: str
    hop: int
    in_degree: int
    out_degree: int
    total_degree: int
    page_rank: float
    betweenness: float
    component_id: int
    component_size: int
    degree_delta: Optional[int] = None
    page_rank_delta: Optional[float] = None
    betweenness_delta: Optional[float] = None
    baseline_component_id: Optional[int] = None


@dataclass(frozen=True)
class GraphComponentSummary:
    component_id: int
    size: int
    sample_nodes: List[GraphNodeRef]


@dataclass(frozen=True)
class GraphAnalyticsResult:
    ontology_version: int
    algorithms: Tuple[str, ...]
    node_count: int
    edge_count: int
    component_count: int
    nodes: List[GraphNodeMetrics]
    components: List[GraphComponentSummary]
    scenario_id: Optional[str] = None
    baseline_component_count: Optional[int] = None
    component_split_delta: Optional[int] = None
    removed_nodes: List[GraphNodeRef] = field(default_factory=list)
    edges: List[GraphPathEdge] = field(default_factory=list)


@dataclass(frozen=True)
class GraphMotifHop:
    from_type: str
    link: str
    to_type: str
    direction: Optional[str] = None
    node_where: Optional[Union[Where[Any], JSONObject]] = None
    edge_where: Optional[Union[Where[Any], JSONObject]] = None

    def to_json(self) -> JSONObject:
        out: JSONObject = {
            "fromType": self.from_type,
            "link": self.link,
            "toType": self.to_type,
        }
        if self.direction:
            out["direction"] = self.direction
        if self.node_where is not None:
            out["nodeWhere"] = self.node_where.to_json() if isinstance(self.node_where, Where) else dict(self.node_where)
        if self.edge_where is not None:
            out["edgeWhere"] = self.edge_where.to_json() if isinstance(self.edge_where, Where) else dict(self.edge_where)
        return out


@dataclass(frozen=True)
class GraphMotifMatch:
    nodes: List[GraphPathNode]
    edges: List[GraphPathEdge]


@dataclass(frozen=True)
class GraphMotifResult:
    ontology_version: int
    match_count: int
    explored_nodes: int
    explored_edges: int
    paths: List[GraphMotifMatch]
    scenario_id: Optional[str] = None
    truncated: bool = False


@dataclass(frozen=True)
class DuplicateFieldScore:
    property: str
    matcher: str
    weight: float
    score: float
    left_value: Any = None
    right_value: Any = None


@dataclass(frozen=True)
class DuplicateScanResult:
    object_type: str
    ontology_version: int
    threshold: float
    scanned_objects: int
    candidate_pairs_evaluated: int
    matched_pairs: int
    newly_created: int
    updated_pending: int
    reactivated: int
    suppressed_dismissed: int
    skipped_merged: int
    pruned_stale: int
    truncated: bool = False


@dataclass(frozen=True)
class DuplicateCandidateRecord:
    left: JSONObject
    right: JSONObject
    score: float
    field_scores: List[DuplicateFieldScore]
    status: str
    pair_fingerprint: str
    decided_by: str = ""
    decided_at: Optional[str] = None
    decision_reason: str = ""
    merge_id: str = ""
    scanned_at: str = ""
    updated_at: str = ""


@dataclass(frozen=True)
class DuplicateCandidateListResult:
    object_type: str
    ontology_version: int
    status: str
    candidates: List[DuplicateCandidateRecord]
    next_offset: Optional[int] = None


@dataclass(frozen=True)
class DismissDuplicateCandidateResult:
    object_type: str
    ontology_version: int
    left_pk: str
    right_pk: str
    status: str
    pair_fingerprint: str
    decided_by: str
    decided_at: Optional[str] = None
    decision_reason: str = ""


@dataclass(frozen=True)
class MergePreviewField:
    property: str
    strategy: str
    winner_pk: str
    resolved_value: Any
    explanation: str
    source_id: str = ""
    cipher: bool = False
    redacted: bool = False


@dataclass(frozen=True)
class DuplicateMergePreviewResult:
    object_type: str
    ontology_version: int
    target: JSONObject
    sources: List[JSONObject]
    fields: List[MergePreviewField]
    merged_markings: Tuple[str, ...] = ()
    warnings: Tuple[str, ...] = ()


@dataclass(frozen=True)
class ScenarioActionEntry:
    seq: int
    action_type: str
    actor: str
    recorded_at: str
    parameters: JSONObject = field(default_factory=dict)


@dataclass(frozen=True)
class Scenario:
    scenario_id: str
    ontology: str
    base_ontology_version: int
    name: str
    status: str
    created_by: str
    created_at: str
    updated_at: str
    description: Optional[str] = None
    committed_at: Optional[str] = None
    edit_count: int = 0
    action_count: int = 0


@dataclass(frozen=True)
class ScenarioDetail:
    scenario: Scenario
    edits: EditSummary
    actions: List[ScenarioActionEntry] = field(default_factory=list)


@dataclass(frozen=True)
class Attachment:
    attachment_id: str
    ontology: str
    filename: str
    content_type: str
    size_bytes: int
    sha256: str
    status: str
    uploaded_by: str
    created_at: str
    object_type: Optional[str] = None
    object_pk: Optional[str] = None
    property: Optional[str] = None
    expires_at: Optional[str] = None


@dataclass(frozen=True)
class AttachmentDownload:
    attachment_id: str
    filename: str
    content_type: str
    size_bytes: int
    download_url: str
    expires_at: str


@dataclass(frozen=True)
class ObjectSnapshot:
    id: int
    version: int
    op: str
    source: str
    actor: str
    recorded_at: str
    action_rid: Optional[str] = None
    before_props: Optional[JSONObject] = None
    after_props: Optional[JSONObject] = None
    changed_fields: Tuple[str, ...] = ()
    redacted: Tuple[str, ...] = ()


@dataclass(frozen=True)
class ObjectHistoryResult:
    object_type: str
    pk: str
    ontology_version: int
    snapshots: List[ObjectSnapshot]


@dataclass(frozen=True)
class TimeSeriesPoint:
    ts: str
    value: float
    quality: Optional[str] = None


@dataclass(frozen=True)
class TimeSeriesPointsResult:
    object_type: str
    pk: str
    property: str
    series_id: str
    source: str
    ontology_version: int
    points: List[TimeSeriesPoint]
    unit: Optional[str] = None
    interval: Optional[str] = None
    agg: Optional[str] = None


@dataclass(frozen=True)
class TimeSeriesFormulaRef:
    alias: str
    object_type: str
    pk: str
    property: str
    interval: Optional[str] = None
    agg: Optional[str] = None

    def to_json(self) -> JSONObject:
        out: JSONObject = {
            "alias": self.alias,
            "objectType": self.object_type,
            "pk": self.pk,
            "property": self.property,
        }
        if self.interval:
            out["interval"] = self.interval
        if self.agg:
            out["agg"] = self.agg
        return out


@dataclass(frozen=True)
class TimeSeriesFormulaStep:
    output: str
    op: str
    input: Optional[str] = None
    left: Optional[str] = None
    right: Optional[str] = None
    binary_op: Optional[str] = None
    window: Optional[int] = None
    shift: Optional[str] = None
    sigma: Optional[float] = None
    threshold_op: Optional[str] = None
    threshold_value: Optional[float] = None
    min_duration: Optional[str] = None
    max_gap: Optional[str] = None
    from_unit: Optional[str] = None
    to_unit: Optional[str] = None
    method: Optional[str] = None
    forecast_method: Optional[str] = None
    horizon_steps: Optional[int] = None
    period_steps: Optional[int] = None
    damping: Optional[float] = None
    alpha: Optional[float] = None
    beta: Optional[float] = None
    gamma: Optional[float] = None

    def to_json(self) -> JSONObject:
        out: JSONObject = {"output": self.output, "op": self.op}
        if self.input is not None:
            out["input"] = self.input
        if self.left is not None:
            out["left"] = self.left
        if self.right is not None:
            out["right"] = self.right
        if self.binary_op is not None:
            out["binaryOp"] = self.binary_op
        if self.window is not None:
            out["window"] = self.window
        if self.shift is not None:
            out["shift"] = self.shift
        if self.sigma is not None:
            out["sigma"] = self.sigma
        if self.threshold_op is not None:
            out["thresholdOp"] = self.threshold_op
        if self.threshold_value is not None:
            out["thresholdValue"] = self.threshold_value
        if self.min_duration is not None:
            out["minDuration"] = self.min_duration
        if self.max_gap is not None:
            out["maxGap"] = self.max_gap
        if self.from_unit is not None:
            out["fromUnit"] = self.from_unit
        if self.to_unit is not None:
            out["toUnit"] = self.to_unit
        if self.method is not None:
            out["method"] = self.method
        if self.forecast_method is not None:
            out["forecastMethod"] = self.forecast_method
        if self.horizon_steps is not None:
            out["horizonSteps"] = self.horizon_steps
        if self.period_steps is not None:
            out["periodSteps"] = self.period_steps
        if self.damping is not None:
            out["damping"] = self.damping
        if self.alpha is not None:
            out["alpha"] = self.alpha
        if self.beta is not None:
            out["beta"] = self.beta
        if self.gamma is not None:
            out["gamma"] = self.gamma
        return out


@dataclass(frozen=True)
class TimeSeriesFormulaPoint:
    ts: str
    value: float
    mean: Optional[float] = None
    upper_band: Optional[float] = None
    lower_band: Optional[float] = None
    zscore: Optional[float] = None
    anomaly: bool = False
    forecast: bool = False
    lower_80: Optional[float] = None
    upper_80: Optional[float] = None
    lower_95: Optional[float] = None
    upper_95: Optional[float] = None


@dataclass(frozen=True)
class TimeSeriesLagCorrelation:
    lag_steps: int
    lag_offset_seconds: float
    overlap_count: int
    pearson: float
    spearman: float


@dataclass(frozen=True)
class TimeSeriesCorrelateResult:
    ontology_version: int
    interval: str
    step_interval_seconds: float
    aligned_point_count: int
    max_lag_steps: int
    best_pearson_lag: int
    best_pearson: float
    best_spearman_lag: int
    best_spearman: float
    lags: List[TimeSeriesLagCorrelation]


@dataclass(frozen=True)
class TimeSeriesOverlayEvent:
    ts: str
    kind: str
    object_type: str
    pk: str
    summary: str
    property: Optional[str] = None
    from_value: Any = None
    to_value: Any = None
    action_type: Optional[str] = None
    action_rid: Optional[str] = None
    actor: Optional[str] = None


@dataclass(frozen=True)
class TimeSeriesEventsOverlayResult:
    object_type: str
    pk: str
    ontology_version: int
    events: List[TimeSeriesOverlayEvent]
    from_time: Optional[str] = None
    to_time: Optional[str] = None


@dataclass(frozen=True)
class TimeWindow:
    start: str
    end: str
    duration_seconds: float
    point_count: int
    peak_value: float
    mean_value: float
    ongoing: bool = False
    object_type: Optional[str] = None
    pk: Optional[str] = None


@dataclass(frozen=True)
class TimeSeriesFormulaSeries:
    alias: str
    points: List[TimeSeriesFormulaPoint]
    op: Optional[str] = None
    unit: Optional[str] = None
    anomaly_count: int = 0
    windows: Tuple[TimeWindow, ...] = ()
    windows_truncated: bool = False


@dataclass(frozen=True)
class TimeSeriesFormulaResult:
    ontology_version: int
    series: List[TimeSeriesFormulaSeries]


@dataclass(frozen=True)
class TimeSeriesRollupBucket:
    ts: str
    count: int
    metrics: Dict[str, float]


@dataclass(frozen=True)
class TimeSeriesRollupGroup:
    group_key: str
    object_count: int
    series_with_data: int
    empty_series_count: int
    buckets: List[TimeSeriesRollupBucket]
    group_value: Any = None
    truncated: bool = False


@dataclass(frozen=True)
class TimeSeriesRollupResult:
    object_type: str
    property: str
    source: str
    interval: str
    per_object_agg: str
    fleet_metrics: Tuple[str, ...]
    evaluated_objects: int
    series_with_data: int
    empty_series_count: int
    ontology_version: int
    buckets: List[TimeSeriesRollupBucket]
    unit: Optional[str] = None
    group_by: Optional[str] = None
    groups: Tuple[TimeSeriesRollupGroup, ...] = ()
    truncated: bool = False


@dataclass(frozen=True)
class TimeSeriesBatchPointsItem:
    object_type: str
    pk: str
    property: str
    points: List[TimeSeriesPoint]
    series_id: Optional[str] = None
    source: Optional[str] = None
    unit: Optional[str] = None
    dimension: Optional[str] = None
    interval: Optional[str] = None
    agg: Optional[str] = None
    truncated: bool = False
    error_code: Optional[str] = None
    error: Optional[str] = None


@dataclass(frozen=True)
class TimeSeriesBatchPointsResult:
    ontology_version: int
    results: List[TimeSeriesBatchPointsItem]


@dataclass(frozen=True)
class ObjectSuggestion:
    object_type: str
    pk: str
    rid: str
    title: str
    score: float
    subtitle: Optional[str] = None
    matched_field: Optional[str] = None
    markings: Tuple[str, ...] = ()


@dataclass(frozen=True)
class SuggestObjectsResult:
    ontology_version: int
    suggestions: List[ObjectSuggestion]


@dataclass(frozen=True)
class SavedObjectSet:
    object_set_id: str
    ontology: str
    name: str
    kind: str
    visibility: str
    created_by: str
    created_at: str
    updated_at: str
    org_id: Optional[str] = None
    description: Optional[str] = None
    tags: Tuple[str, ...] = ()
    project_id: Optional[str] = None
    object_set: Optional[JSONObject] = None
    static_target_type: Optional[str] = None
    static_pks: Tuple[str, ...] = ()
    static_count: int = 0
    result_kind: Optional[str] = None
    result_type: Optional[str] = None
    updated_by: Optional[str] = None
    my_role: Optional[str] = None


@dataclass(frozen=True)
class UndoActionResult:
    undo_action_rid: str
    reverted_action_rid: str
    status: str
    ontology_version: int
    edits: EditSummary
    consistency_token: Optional[str] = None
    compensated_writebacks: Tuple[str, ...] = ()
    notices: Tuple[str, ...] = ()


@dataclass(frozen=True)
class WatchEvent:
    event: str
    seq: int
    op: Optional[str] = None
    type: Optional[str] = None
    pk: Optional[str] = None
    object: Optional[OntologyObject[JSONObject]] = None
    raw: JSONObject = field(default_factory=dict)


@dataclass(frozen=True)
class ApprovalDecision:
    request_id: str
    stage_index: int
    approver_id: str
    decision: str
    created_at: str
    id: Optional[int] = None
    approver_name: Optional[str] = None
    comment: Optional[str] = None


@dataclass(frozen=True)
class ApprovalRequest:
    id: str
    rid: str
    org_id: str
    ontology: str
    ontology_version: int
    action_type: str
    status: str
    current_stage: int
    stages: List[JSONObject]
    parameters: JSONObject
    actor: JSONObject
    created_at: str
    updated_at: str
    decisions: List[ApprovalDecision] = field(default_factory=list)
    baseline_versions: Dict[str, int] = field(default_factory=dict)
    summary: Optional[str] = None
    applied_action_rid: Optional[str] = None
    error_message: Optional[str] = None
    expires_at: Optional[str] = None


@dataclass(frozen=True)
class ApprovalDecisionResult:
    request: ApprovalRequest
    apply_result: Optional[ActionResult] = None


@dataclass(frozen=True)
class ScenarioCompareMetricSpec:
    id: str
    object_type: str
    property: str
    op: str
    label: Optional[str] = None

    def to_json(self) -> JSONObject:
        out: JSONObject = {
            "id": self.id,
            "objectType": self.object_type,
            "property": self.property,
            "op": self.op,
        }
        if self.label is not None:
            out["label"] = self.label
        return out


@dataclass(frozen=True)
class ScenarioMetricValue:
    metric_id: str
    label: str
    object_type: str
    property: str
    op: str
    baseline: float
    scenario_value: float
    delta: float
    delta_percent: Optional[float] = None


@dataclass(frozen=True)
class ScenarioCompareColumn:
    scenario_id: str
    name: str
    status: str
    base_ontology_version: int
    step_count: int
    summary: EditSummary
    impacted_by_type: Dict[str, int]
    pending_effect_count: int
    metrics: List[ScenarioMetricValue]


@dataclass(frozen=True)
class ScenarioObjectCell:
    op: str
    changed_fields: Tuple[str, ...] = ()
    props: Optional[JSONObject] = None


@dataclass(frozen=True)
class ScenarioObjectDiffRow:
    object_type: str
    pk: str
    touched_fields: Tuple[str, ...]
    by_scenario: Dict[str, ScenarioObjectCell]
    baseline_props: Optional[JSONObject] = None


@dataclass(frozen=True)
class CompareScenariosResult:
    ontology: str
    ontology_version: int
    metrics: List[ScenarioCompareMetricSpec]
    scenarios: List[ScenarioCompareColumn]
    object_diffs: List[ScenarioObjectDiffRow]


@dataclass(frozen=True)
class ComposeScenarioSource:
    scenario_id: str
    action_rids: Tuple[str, ...] = ()

    def to_json(self) -> JSONObject:
        out: JSONObject = {"scenarioId": self.scenario_id}
        if self.action_rids:
            out["actionRids"] = list(self.action_rids)
        return out


@dataclass(frozen=True)
class ComposeConflictResolution:
    object_type: str
    pk: str
    winner_scenario_id: str
    property: str = ""

    def to_json(self) -> JSONObject:
        out: JSONObject = {
            "objectType": self.object_type,
            "pk": self.pk,
            "winnerScenarioId": self.winner_scenario_id,
        }
        if self.property:
            out["property"] = self.property
        return out


@dataclass(frozen=True)
class ComposeScenariosResult:
    scenario: ScenarioDetail
    source_scenario_ids: Tuple[str, ...]
    replayed_steps: int
    resolved_conflicts: int


@dataclass(frozen=True)
class ScenarioSweepAxis:
    parameter: str
    values: Tuple[Any, ...]

    def to_json(self) -> JSONObject:
        return {"parameter": self.parameter, "values": list(self.values)}


@dataclass(frozen=True)
class ScenarioSweepObjective:
    metric_id: str
    direction: str = "maximize"

    def to_json(self) -> JSONObject:
        return {"metricId": self.metric_id, "direction": self.direction}


@dataclass(frozen=True)
class ScenarioSweepVariant:
    variant_index: int
    name: str
    grid_values: JSONObject
    parameters: JSONObject
    valid: bool
    status: str
    step_count: int
    pending_effect_count: int
    metrics: List[ScenarioMetricValue]
    is_pareto_optimal: bool
    violated_code: Optional[str] = None
    error_message: Optional[str] = None
    scenario_id: Optional[str] = None


@dataclass(frozen=True)
class ScenarioSweepResult:
    ontology: str
    ontology_version: int
    action_type: str
    ephemeral: bool
    total_variants: int
    valid_variants: int
    metrics: List[ScenarioCompareMetricSpec]
    variants: List[ScenarioSweepVariant]
    base_scenario_id: Optional[str] = None


@dataclass(frozen=True)
class FunctionResult(Generic[O]):
    function: str
    output: O
    ontology_version: int


@dataclass(frozen=True)
class ContextCitation:
    rid: str
    type: str
    pk: str
    hop: int
    title: Optional[str] = None


@dataclass(frozen=True)
class ContextResult:
    nodes: List[JSONObject]
    edges: List[JSONObject]
    citations: List[ContextCitation]
    markdown: str
    used_tokens: int
    max_tokens: int
    truncated: bool
    ontology_version: int


@dataclass(frozen=True)
class BatchItem:
    index: int
    result: Optional[ActionResult] = None
    error: Optional[OntologyError] = None


def _dict(v: Any) -> JSONObject:
    return cast(JSONObject, v) if isinstance(v, dict) else {}


def _list(v: Any) -> List[Any]:
    return v if isinstance(v, list) else []


def _str(v: Any) -> Optional[str]:
    return v if isinstance(v, str) else None


def _int(v: Any) -> int:
    return v if isinstance(v, int) and not isinstance(v, bool) else 0


def _float(v: Any) -> float:
    return float(v) if isinstance(v, (int, float)) and not isinstance(v, bool) else 0.0


def _ref(v: Any) -> ObjectRef:
    d = _dict(v)
    return ObjectRef(type=str(d.get("type", "")), pk=str(d.get("pk", "")))


def _object(d: Mapping[str, Any], parse: Callable[[Mapping[str, Any]], P]) -> OntologyObject[P]:
    lp = d.get("linkProperties")
    return OntologyObject(
        type=str(d.get("type", "")),
        pk=str(d.get("pk", "")),
        rid=str(d.get("rid", "")),
        version=_int(d.get("version")),
        properties=parse(_dict(d.get("properties"))),
        redacted=tuple(str(x) for x in _list(d.get("__redacted"))),
        markings=tuple(str(x) for x in _list(d.get("markings"))),
        link_properties=_dict(lp) if isinstance(lp, dict) else None,
        link_redacted=tuple(str(x) for x in _list(d.get("__linkRedacted"))),
        ontology=_str(d.get("ontology")),
    )


def _page(d: Mapping[str, Any], item: Callable[[Mapping[str, Any]], O]) -> Page[O]:
    return Page(
        data=[item(_dict(x)) for x in _list(d.get("data"))],
        ontology_version=_int(d.get("ontologyVersion")),
        next_page_token=_str(d.get("nextPageToken")) or None,
        visibility=_str(d.get("visibility")),
        scan_limited=bool(d.get("scanLimited", False)),
    )


def _search_hit(d: Mapping[str, Any], parse: Callable[[Mapping[str, Any]], P]) -> SearchHit[P]:
    raw_hl = d.get("highlights")
    highlights: Optional[Dict[str, List[str]]] = None
    if isinstance(raw_hl, dict):
        highlights = {str(k): [str(x) for x in _list(v)] for k, v in raw_hl.items()}
    return SearchHit(
        type=str(d.get("type", "")),
        pk=str(d.get("pk", "")),
        rid=str(d.get("rid", "")),
        version=_int(d.get("version")),
        properties=parse(_dict(d.get("properties"))),
        score=_float(d.get("score")),
        redacted=tuple(str(x) for x in _list(d.get("__redacted"))),
        highlights=highlights,
    )


def _provenance_response(d: Mapping[str, Any]) -> ObjectProvenanceResponse:
    props: Dict[str, PropertyProvenance] = {}
    raw_props = d.get("properties")
    if isinstance(raw_props, dict):
        for k, v in raw_props.items():
            pm = _dict(v)
            props[str(k)] = PropertyProvenance(
                source=str(pm.get("source", "")),
                actor=_str(pm.get("actor")),
                action_rid=_str(pm.get("actionRid")),
                source_id=_str(pm.get("sourceId")),
                pipeline_id=_str(pm.get("pipelineId")),
                version=_int(pm.get("version")),
                updated_at=_str(pm.get("updatedAt")),
            )
    return ObjectProvenanceResponse(
        ontology=str(d.get("ontology", "")),
        ontology_version=_int(d.get("ontologyVersion")),
        object_type=str(d.get("objectType", "")),
        pk=str(d.get("pk", "")),
        version=_int(d.get("version")),
        properties=props,
    )


def _search_page(d: Mapping[str, Any], parse: Callable[[Mapping[str, Any]], P]) -> SearchResultPage[P]:
    raw_facets = d.get("facets")
    facets: Optional[Dict[str, List[FacetBucket]]] = None
    if isinstance(raw_facets, dict):
        facets = {
            str(k): [FacetBucket(value=str(_dict(b).get("value", "")), count=_int(_dict(b).get("count")))
                     for b in _list(v)]
            for k, v in raw_facets.items()
        }
    total_raw = d.get("totalCount")
    return SearchResultPage(
        data=[_search_hit(_dict(x), parse) for x in _list(d.get("data"))],
        ontology_version=_int(d.get("ontologyVersion")),
        visibility=_str(d.get("visibility")),
        next_page_token=_str(d.get("nextPageToken")),
        total_count=_int(total_raw) if total_raw is not None else None,
        facets=facets,
        reranked=bool(d.get("reranked", False)),
    )


def _edit_summary(e: Mapping[str, Any]) -> EditSummary:
    return EditSummary(
        created=[_ref(x) for x in _list(e.get("created"))],
        modified=[_ref(x) for x in _list(e.get("modified"))],
        deleted=[_ref(x) for x in _list(e.get("deleted"))],
        links=[LinkEdit(op=str(x.get("op", "")), link_type=str(x.get("linkType", "")), source=_ref(x.get("from")),
                        target=_ref(x.get("to"))) for x in (_dict(y) for y in _list(e.get("links")))],
    )


def _returned_object(d: Mapping[str, Any]) -> ReturnedObject:
    return ReturnedObject(
        ontology=_str(d.get("ontology")),
        type=str(d.get("type", "")),
        pk=str(d.get("pk", "")),
        version=_int(d.get("version")),
        properties=_dict(d.get("properties")),
        redacted=tuple(str(x) for x in _list(d.get("__redacted"))),
    )


def _action_job(d: Mapping[str, Any]) -> ActionJob:
    return ActionJob(
        id=str(d.get("id", "")),
        ontology=str(d.get("ontology", "")),
        action_type=str(d.get("actionType", "")),
        status=str(d.get("status", "")),
        total_items=_int(d.get("totalItems")),
        processed_items=_int(d.get("processedItems")),
        succeeded_items=_int(d.get("succeededItems")),
        failed_items=_int(d.get("failedItems")),
        actor_id=_str(d.get("actorId")),
        branch=_str(d.get("branch")),
        mode=_str(d.get("mode")),
        chunk_size=_int(d.get("chunkSize")),
        action_rids=tuple(str(x) for x in _list(d.get("actionRids"))),
        error_summary=_str(d.get("errorSummary")),
        cancel_requested=bool(d.get("cancelRequested", False)),
        created_at=_str(d.get("createdAt")),
        updated_at=_str(d.get("updatedAt")),
        started_at=_str(d.get("startedAt")),
        finished_at=_str(d.get("finishedAt")),
    )


def _action_result(d: Mapping[str, Any]) -> ActionResult:
    v = _dict(d.get("validation"))
    e = _dict(d.get("edits"))
    return ActionResult(
        status=str(d.get("status", "")),
        ontology_version=_int(d.get("ontologyVersion")),
        validation_result=str(v.get("result", "")),
        criteria=[CriterionResult(index=_int(c.get("index")), passed=bool(c.get("passed")), message=_str(c.get("message")))
                  for c in (_dict(x) for x in _list(v.get("criteria")))],
        edits=_edit_summary(e),
        action_rid=_str(d.get("actionRid")),
        scenario_id=_str(d.get("scenarioId")),
        consistency_token=_str(d.get("consistencyToken")),
        scheduled_action_id=_str(d.get("scheduledActionId")),
        scheduled_at=_str(d.get("scheduledAt")),
        approval_id=_str(d.get("approvalId")),
        created_objects=[_returned_object(_dict(x)) for x in _list(d.get("createdObjects"))],
        modified_objects=[_returned_object(_dict(x)) for x in _list(d.get("modifiedObjects"))],
        deleted_object_keys=[_ref(x) for x in _list(d.get("deletedObjectKeys"))],
        hidden_edit_count=_int(d.get("hiddenEditCount")),
        simulated_webhook=bool(d.get("simulatedWebhook", False)),
    )


def _writeback_status(d: Mapping[str, Any]) -> ObjectWritebackStatus:
    sinks = [
        ObjectWritebackSinkStatus(
            sink_name=str(s.get("sinkName", "")),
            status=str(s.get("status", "")),
            last_outbox_id=_int(s.get("lastOutboxId")),
            attempts=_int(s.get("attempts")),
            last_error=_str(s.get("lastError")),
            last_delivered_at=_str(s.get("lastDeliveredAt")),
            updated_at=_str(s.get("updatedAt")),
        )
        for s in (_dict(x) for x in _list(d.get("sinks")))
    ]
    return ObjectWritebackStatus(
        ontology=str(d.get("ontology", "")),
        object_type=str(d.get("objectType", "")),
        pk=str(d.get("pk", "")),
        sinks=sinks,
        overall_status=_str(d.get("overallStatus")),
        staged_in_scenario=bool(d.get("stagedInScenario", False)),
    )


def _scheduled_action(d: Mapping[str, Any]) -> ScheduledAction:
    tvers: Dict[str, int] = {str(k): _int(v) for k, v in _dict(d.get("targetVersions")).items()}
    return ScheduledAction(
        id=str(d.get("id", "")),
        org_id=str(d.get("orgId", "")),
        ontology=str(d.get("ontology", "")),
        action_type=str(d.get("actionType", "")),
        parameters=_dict(d.get("parameters")),
        actor_id=str(d.get("actorId", "")),
        actor_kind=str(d.get("actorKind", "")),
        scheduled_at=str(d.get("scheduledAt", "")),
        status=str(d.get("status", "")),
        created_at=str(d.get("createdAt", "")),
        updated_at=str(d.get("updatedAt", "")),
        target_versions=tvers,
        actor_on_behalf_of=_str(d.get("actorOnBehalfOf")),
        actor_groups=tuple(str(g) for g in _list(d.get("actorGroups"))),
        actor_roles=tuple(str(r) for r in _list(d.get("actorRoles"))),
        actor_clearance=_str(d.get("actorClearance")),
        actor_markings=tuple(str(m) for m in _list(d.get("actorMarkings"))),
        approval_id=_str(d.get("approvalId")),
        cancel_reason=_str(d.get("cancelReason")),
        cancelled_by=_str(d.get("cancelledBy")),
        cancelled_at=_str(d.get("cancelledAt")),
        action_run_id=_str(d.get("actionRunId")),
        error_code=_str(d.get("errorCode")),
        error_message=_str(d.get("errorMessage")),
    )


def _error(status: int, body: Any, text: str) -> OntologyError:
    d = _dict(body)
    return OntologyError(status, str(d.get("errorCode") or "HTTP_" + str(status)), str(d.get("message") or text), _dict(d.get("details")))


def _token_file_provider(path: str) -> Callable[[], str]:
    """Returns a cached mtime-checked bearer token reader for auto-rotated JWT files."""
    state: Dict[str, Any] = {"mtime": None, "token": ""}

    def _read() -> str:
        st = os.stat(path)
        if state["mtime"] != st.st_mtime_ns or not state["token"]:
            with open(path, "r", encoding="utf-8") as fh:
                state["token"] = fh.read().strip()
            state["mtime"] = st.st_mtime_ns
        return str(state["token"])

    return _read


class Transport:
    """HTTP transport (urllib). token returns an OIDC access token for each request."""

    def __init__(self, ontology: str, query_url: str, action_url: Optional[str] = None,
                 token: Optional[Callable[[], str]] = None, headers: Optional[Mapping[str, str]] = None,
                 timeout: float = 30.0, scenario_id: Optional[str] = None,
                 branch: Optional[str] = None, agent_url: Optional[str] = None,
                 client_id: Optional[str] = None, purpose: Optional[str] = None,
                 token_file: Optional[str] = None) -> None:
        self.ontology = ontology
        self.query_url = query_url.rstrip("/")
        self.action_url = (action_url or query_url).rstrip("/")
        self.agent_url = (agent_url or query_url).rstrip("/")
        self.token_file = token_file
        if token is None:
            resolved_tf = token_file or os.environ.get("ONTO_COMPUTE_TOKEN_FILE") or os.environ.get("ONTO_TOKEN_FILE")
            if resolved_tf:
                token = _token_file_provider(resolved_tf)
        self.token = token
        self.headers: Dict[str, str] = dict(headers or {})
        self.timeout = timeout
        self.scenario_id = scenario_id
        self.branch = branch
        self.purpose = purpose
        self.client_id = client_id or ("osdk/python/" + ontology)

    def with_scenario(self, scenario_id: str) -> Transport:
        return Transport(
            self.ontology,
            self.query_url,
            self.action_url,
            self.token,
            self.headers,
            self.timeout,
            scenario_id,
            self.branch,
            self.agent_url,
            self.client_id,
            self.purpose,
        )

    def with_branch(self, branch: str) -> Transport:
        return Transport(
            self.ontology,
            self.query_url,
            self.action_url,
            self.token,
            self.headers,
            self.timeout,
            self.scenario_id,
            branch,
            self.agent_url,
            self.client_id,
            self.purpose,
        )

    def with_purpose(self, purpose: str) -> Transport:
        return Transport(
            self.ontology,
            self.query_url,
            self.action_url,
            self.token,
            self.headers,
            self.timeout,
            self.scenario_id,
            self.branch,
            self.agent_url,
            self.client_id,
            purpose,
        )

    def with_context(self, *, scenario_id: Optional[str] = None, branch: Optional[str] = None,
                     purpose: Optional[str] = None) -> Transport:
        return Transport(
            self.ontology,
            self.query_url,
            self.action_url,
            self.token,
            self.headers,
            self.timeout,
            self.scenario_id if scenario_id is None else scenario_id,
            self.branch if branch is None else branch,
            self.agent_url,
            self.client_id,
            self.purpose if purpose is None else purpose,
        )

    def _url_for(self, service: str, path: str) -> str:
        if service == "agent":
            return self.agent_url + "/api/v1/agent" + path
        base = self.action_url if service == "action" else self.query_url
        return base + "/api/v1/ontologies/" + urllib.parse.quote(self.ontology, safe="") + path

    def _send(self, service: str, method: str, path: str, data: Optional[bytes],
              headers: Optional[Mapping[str, str]]) -> JSONObject:
        url = self._url_for(service, path)
        h: Dict[str, str] = {"Accept": "application/json", "X-Onto-Client": self.client_id}
        h.update(self.headers)
        if self.scenario_id:
            h["X-Onto-Scenario"] = self.scenario_id
        if self.branch:
            h["X-Onto-Branch"] = self.branch
        if self.purpose:
            h["X-Onto-Purpose"] = self.purpose
        h.update(headers or {})
        if self.token is not None:
            h["Authorization"] = "Bearer " + self.token()
        req = urllib.request.Request(url, data=data, method=method, headers=h)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                raw = resp.read()
        except urllib.error.HTTPError as e:
            text = e.read().decode("utf-8", "replace")
            try:
                parsed: Any = json.loads(text) if text else None
            except ValueError:
                parsed = None
            raise _error(e.code, parsed, text) from None
        if not raw:
            return {}
        return _dict(json.loads(raw.decode("utf-8")))

    def request(self, service: str, method: str, path: str, body: Optional[Any] = None,
                headers: Optional[Mapping[str, str]] = None) -> JSONObject:
        h: Dict[str, str] = dict(headers or {})
        data: Optional[bytes] = None
        if body is not None:
            data = json.dumps(body, ensure_ascii=False).encode("utf-8")
            h["Content-Type"] = "application/json"
        return self._send(service, method, path, data, h)

    def request_bytes(self, service: str, method: str, path: str, data: bytes,
                      headers: Optional[Mapping[str, str]] = None) -> JSONObject:
        return self._send(service, method, path, data, headers)

    def request_text(self, service: str, method: str, path: str,
                     headers: Optional[Mapping[str, str]] = None) -> str:
        url = self._url_for(service, path)
        h: Dict[str, str] = {"Accept": "text/csv, text/plain, */*", "X-Onto-Client": self.client_id}
        h.update(self.headers)
        if self.scenario_id:
            h["X-Onto-Scenario"] = self.scenario_id
        if self.branch:
            h["X-Onto-Branch"] = self.branch
        if self.purpose:
            h["X-Onto-Purpose"] = self.purpose
        h.update(headers or {})
        if self.token is not None:
            h["Authorization"] = "Bearer " + self.token()
        req = urllib.request.Request(url, data=None, method=method, headers=h)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                raw: bytes = resp.read()
        except urllib.error.HTTPError as e:
            text = e.read().decode("utf-8", "replace")
            try:
                parsed: Any = json.loads(text) if text else None
            except ValueError:
                parsed = None
            raise _error(e.code, parsed, text) from None
        return raw.decode("utf-8", "replace")

    def stream_sse(self, service: str, method: str, path: str, body: Optional[Any] = None,
                   headers: Optional[Mapping[str, str]] = None) -> Iterator[Tuple[str, Optional[str], str]]:
        url = self._url_for(service, path)
        h: Dict[str, str] = {"Accept": "text/event-stream", "X-Onto-Client": self.client_id}
        h.update(self.headers)
        if self.scenario_id:
            h["X-Onto-Scenario"] = self.scenario_id
        if self.branch:
            h["X-Onto-Branch"] = self.branch
        if self.purpose:
            h["X-Onto-Purpose"] = self.purpose
        h.update(headers or {})
        if self.token is not None:
            h["Authorization"] = "Bearer " + self.token()
        data: Optional[bytes] = None
        if body is not None:
            data = json.dumps(body, ensure_ascii=False).encode("utf-8")
            h["Content-Type"] = "application/json"
        req = urllib.request.Request(url, data=data, method=method, headers=h)
        try:
            resp = urllib.request.urlopen(req, timeout=self.timeout)
        except urllib.error.HTTPError as e:
            text = e.read().decode("utf-8", "replace")
            try:
                parsed: Any = json.loads(text) if text else None
            except ValueError:
                parsed = None
            raise _error(e.code, parsed, text) from None
        with resp:
            ev = "message"
            ev_id: Optional[str] = None
            data_lines: List[str] = []
            for raw_line in resp:
                line = raw_line.decode("utf-8", "replace").rstrip("\r\n")
                if not line:
                    if data_lines:
                        yield (ev, ev_id, "\n".join(data_lines))
                    ev = "message"
                    ev_id = None
                    data_lines = []
                    continue
                if line.startswith(":"):
                    continue
                if line.startswith("event:"):
                    ev = line[6:].strip()
                elif line.startswith("id:"):
                    ev_id = line[3:].strip()
                elif line.startswith("data:"):
                    val = line[5:]
                    if val.startswith(" "):
                        val = val[1:]
                    data_lines.append(val)
            if data_lines:
                yield (ev, ev_id, "\n".join(data_lines))


def _q(*parts: str) -> str:
    return "/".join(urllib.parse.quote(p, safe="") for p in parts)


class ObjectSet(Generic[P, F, L, OF]):
    """Typed access to one object type. Filters built with its methods only accept its own fields."""

    def __init__(self, t: Transport, type_: str, parse: Callable[[Mapping[str, Any]], P]) -> None:
        self._t = t
        self.type = type_
        self._parse = parse

    def _path(self, *parts: str) -> str:
        return "/objects/" + _q(self.type, *parts)

    def _obj(self, d: Mapping[str, Any]) -> OntologyObject[P]:
        return _object(d, self._parse)

    def get(self, pk: str) -> OntologyObject[P]:
        """One object; raises OntologyError (404 OBJECT_NOT_FOUND when missing or not visible)."""
        return self._obj(self._t.request("query", "GET", self._path(pk)))

    def get_at(self, pk: str, as_of: str, *, ontology_version: Optional[int] = None) -> OntologyObject[P]:
        """Point-in-time historical snapshot of an object as of RFC 3339 timestamp as_of."""
        params: Dict[str, str] = {"asOf": as_of}
        if ontology_version is not None:
            params["ontologyVersion"] = str(ontology_version)
        return self._obj(self._t.request("query", "GET", self._path(pk) + "?" + urllib.parse.urlencode(params)))

    def history(self, pk: str, *, limit: Optional[int] = None,
                ontology_version: Optional[int] = None) -> ObjectHistoryResult:
        """Security-trimmed chronological change history for one object."""
        params: Dict[str, str] = {}
        if limit is not None:
            params["limit"] = str(limit)
        if ontology_version is not None:
            params["ontologyVersion"] = str(ontology_version)
        q = "?" + urllib.parse.urlencode(params) if params else ""
        d = self._t.request("query", "GET", self._path(pk, "history") + q)
        snaps: List[ObjectSnapshot] = []
        for s in (_dict(x) for x in _list(d.get("snapshots"))):
            bp = s.get("beforeProps")
            ap = s.get("afterProps")
            snaps.append(ObjectSnapshot(
                id=_int(s.get("id")),
                version=_int(s.get("version")),
                op=str(s.get("op", "")),
                source=str(s.get("source", "")),
                actor=str(s.get("actor", "")),
                recorded_at=str(s.get("recordedAt", "")),
                action_rid=_str(s.get("actionRid")),
                before_props=_dict(bp) if isinstance(bp, dict) else None,
                after_props=_dict(ap) if isinstance(ap, dict) else None,
                changed_fields=tuple(str(f) for f in _list(s.get("changedFields"))),
                redacted=tuple(str(f) for f in _list(s.get("__redacted"))),
            ))
        return ObjectHistoryResult(
            object_type=str(d.get("objectType", self.type)),
            pk=str(d.get("pk", pk)),
            ontology_version=_int(d.get("ontologyVersion")),
            snapshots=snaps,
        )

    def timeseries(self, pk: str, prop: str, *, from_ts: Optional[str] = None, to_ts: Optional[str] = None,
                   interval: Optional[str] = None, agg: Optional[str] = None,
                   limit: Optional[int] = None, ontology_version: Optional[int] = None) -> TimeSeriesPointsResult:
        """Reads federated external timeseries points for a timeseries pointer property on this object."""
        params: Dict[str, str] = {}
        if from_ts:
            params["from"] = from_ts
        if to_ts:
            params["to"] = to_ts
        if interval:
            params["interval"] = interval
        if agg:
            params["agg"] = agg
        if limit is not None:
            params["limit"] = str(limit)
        if ontology_version is not None:
            params["ontologyVersion"] = str(ontology_version)
        q = "?" + urllib.parse.urlencode(params) if params else ""
        d = self._t.request("query", "GET", self._path(pk, "timeseries", prop, "points") + q)
        pts = [
            TimeSeriesPoint(ts=str(p.get("ts", "")), value=_float(p.get("value")), quality=_str(p.get("quality")))
            for p in (_dict(x) for x in _list(d.get("points")))
        ]
        return TimeSeriesPointsResult(
            object_type=str(d.get("objectType", self.type)),
            pk=str(d.get("pk", pk)),
            property=str(d.get("property", prop)),
            series_id=str(d.get("seriesId", "")),
            source=str(d.get("source", "")),
            ontology_version=_int(d.get("ontologyVersion")),
            points=pts,
            unit=_str(d.get("unit")),
            interval=_str(d.get("interval")),
            agg=_str(d.get("agg")),
        )

    def media_reference_metadata(self, pk: str, prop: str, *, ontology_version: Optional[int] = None) -> MediaReferenceMetadata:
        """Reads governed dual-gate metadata & chunks for a mediaReference property on this object."""
        params: Dict[str, str] = {"meta": "true"}
        if ontology_version is not None:
            params["ontologyVersion"] = str(ontology_version)
        q = "?" + urllib.parse.urlencode(params)
        return cast(MediaReferenceMetadata, self._t.request("query", "GET", self._path(pk, "media", prop) + q))

    def writeback_status(self, pk: str, *, ontology_version: Optional[int] = None) -> ObjectWritebackStatus:
        """Reads external writeback synchronization status across declared sinks for one object."""
        q = "?ontologyVersion=" + str(ontology_version) if ontology_version is not None else ""
        return _writeback_status(self._t.request("query", "GET", self._path(pk, "writeback-status") + q))

    def batch_writeback_status(self, pks: Sequence[str], *,
                               ontology_version: Optional[int] = None) -> BatchWritebackStatusResult:
        """Batch reads external writeback synchronization statuses for up to 200 primary keys."""
        body: JSONObject = {"objectType": self.type, "pks": list(pks)}
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/writeback-status/batch", body)
        results = {str(k): _writeback_status(_dict(v)) for k, v in _dict(d.get("results")).items()}
        return BatchWritebackStatusResult(
            ontology=str(d.get("ontology", "")),
            object_type=str(d.get("objectType", self.type)),
            results=results,
        )

    def find(self, pk: str) -> Optional[OntologyObject[P]]:
        """One object, or None when it is missing or not visible."""
        try:
            return self.get(pk)
        except OntologyError as e:
            if e.status == 404:
                return None
            raise

    def search(self, where: Optional[Where[F]] = None, order_by: Sequence[OrderBy[OF]] = (),
               page_size: Optional[int] = None, page_token: Optional[str] = None,
               ontology_version: Optional[int] = None, *, as_of: Optional[str] = None) -> Page[OntologyObject[P]]:
        body: JSONObject = {}
        if where is not None:
            body["where"] = where.to_json()
        if order_by:
            body["orderBy"] = [o.to_json() for o in order_by]
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        if as_of:
            body["asOf"] = as_of
        return _page(self._t.request("query", "POST", self._path("search"), body), self._obj)

    def all(self, where: Optional[Where[F]] = None, order_by: Sequence[OrderBy[OF]] = (),
            page_size: Optional[int] = None, *, as_of: Optional[str] = None) -> Iterator[OntologyObject[P]]:
        """Iterates over every matching object, following page tokens."""
        token: Optional[str] = None
        while True:
            page = self.search(where, order_by, page_size, token, as_of=as_of)
            yield from page.data
            token = page.next_page_token
            if not token:
                return

    def aggregate(self, where: Optional[Where[F]] = None, group_by: Sequence[OF] = (),
                  metrics: Sequence[Metric[OF]] = (), limit: Optional[int] = None,
                  group_by_buckets: Sequence[Union[GroupBucket[OF], JSONObject]] = (), *,
                  as_of: Optional[str] = None, ontology_version: Optional[int] = None) -> AggregateResult:
        body: JSONObject = {}
        if where is not None:
            body["where"] = where.to_json()
        if group_by:
            body["groupBy"] = list(group_by)
        if group_by_buckets:
            body["groupByBuckets"] = [_bucket_json(b) for b in group_by_buckets]
        if metrics:
            body["metrics"] = [m.to_json() for m in metrics]
        if limit is not None:
            body["limit"] = limit
        if as_of:
            body["asOf"] = as_of
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", self._path("aggregate"), body)
        return AggregateResult(
            groups=[_parse_agg_group(g)
                    for g in (_dict(x) for x in _list(d.get("groups")))],
            truncated=bool(d.get("truncated", False)),
            ontology_version=_int(d.get("ontologyVersion")),
            visibility=_str(d.get("visibility")),
        )

    def text_search(self, query: str, where: Optional[Where[F]] = None, page_size: Optional[int] = None,
                    ontology_version: Optional[int] = None, *,
                    page_token: Optional[str] = None, facets: Sequence[JSONObject] = (),
                    rerank: Optional[bool] = None, rerank_top_n: Optional[int] = None,
                    highlight: Optional[bool] = None) -> SearchResultPage[P]:
        """Full-text BM25 search with an optional scalar pre-filter, facets, cursor pagination, and reranking."""
        body: JSONObject = {"query": query}
        if where is not None:
            body["where"] = where.to_json()
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if facets:
            body["facets"] = list(facets)
        if rerank is not None:
            body["rerank"] = rerank
        if rerank_top_n is not None:
            body["rerankTopN"] = rerank_top_n
        if highlight is not None:
            body["highlight"] = highlight
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        return _search_page(self._t.request("query", "POST", self._path("search", "text"), body), self._parse)

    def semantic_search(self, query: str, where: Optional[Where[F]] = None, k: Optional[int] = None,
                        ontology_version: Optional[int] = None, *,
                        page_size: Optional[int] = None, page_token: Optional[str] = None,
                        facets: Sequence[JSONObject] = (), rerank: Optional[bool] = None,
                        rerank_top_n: Optional[int] = None, highlight: Optional[bool] = None) -> SearchResultPage[P]:
        """Vector k-NN semantic search with an optional scalar pre-filter, facets, cursor pagination, and reranking."""
        body: JSONObject = {"query": query}
        if where is not None:
            body["where"] = where.to_json()
        if k is not None:
            body["k"] = k
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if facets:
            body["facets"] = list(facets)
        if rerank is not None:
            body["rerank"] = rerank
        if rerank_top_n is not None:
            body["rerankTopN"] = rerank_top_n
        if highlight is not None:
            body["highlight"] = highlight
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        return _search_page(self._t.request("query", "POST", self._path("search", "semantic"), body), self._parse)

    def hybrid_search(self, query: str, where: Optional[Where[F]] = None, page_size: Optional[int] = None,
                      k: Optional[int] = None, text_weight: Optional[float] = None,
                      vector_weight: Optional[float] = None,
                      ontology_version: Optional[int] = None, *,
                      page_token: Optional[str] = None, facets: Sequence[JSONObject] = (),
                      rerank: Optional[bool] = None, rerank_top_n: Optional[int] = None,
                      highlight: Optional[bool] = None) -> SearchResultPage[P]:
        """Hybrid Reciprocal Rank Fusion (BM25 + k-NN) search with facets, cursor pagination, and reranking."""
        body: JSONObject = {"query": query}
        if where is not None:
            body["where"] = where.to_json()
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if k is not None:
            body["k"] = k
        if text_weight is not None:
            body["textWeight"] = text_weight
        if vector_weight is not None:
            body["vectorWeight"] = vector_weight
        if facets:
            body["facets"] = list(facets)
        if rerank is not None:
            body["rerank"] = rerank
        if rerank_top_n is not None:
            body["rerankTopN"] = rerank_top_n
        if highlight is not None:
            body["highlight"] = highlight
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        return _search_page(self._t.request("query", "POST", self._path("search", "hybrid"), body), self._parse)

    def get_provenance(self, pk: str, *, ontology_version: Optional[int] = None) -> ObjectProvenanceResponse:
        """Cell-level write provenance per readable property (omits redacted, cell-masked, and Cipher fields)."""
        q = f"?ontologyVersion={ontology_version}" if ontology_version is not None else ""
        return _provenance_response(self._t.request("query", "GET", self._path(pk, "provenance") + q))

    def links(self, pk: str, link: L, page_size: Optional[int] = None, *,
              as_of: Optional[str] = None) -> Page[OntologyObject[JSONObject]]:
        """Objects linked through navigation name link (untyped; the links_<name> methods are typed)."""
        return self._links(pk, link, _dict, page_size, as_of=as_of)

    def as_expr(self) -> ObjectSetExpr:
        """Starts a composable ObjectSet expression rooted at this object type."""
        return ObjectSetExpr(self._t, {"base": {"objectType": self.type}})

    def search_around(self, link: L, *, edge_where: Optional[Where[Any]] = None) -> ObjectSetExpr:
        """Traverses a link from this object type with optional edge_where filter."""
        return self.as_expr().search_around(link, edge_where=edge_where)

    def _links(self, pk: str, link: str, parse: Callable[[Mapping[str, Any]], O],
               page_size: Optional[int], *, as_of: Optional[str] = None) -> Page[OntologyObject[O]]:
        params: Dict[str, str] = {}
        if page_size:
            params["pageSize"] = str(page_size)
        if as_of:
            params["asOf"] = as_of
        q = "?" + urllib.parse.urlencode(params) if params else ""
        d = self._t.request("query", "GET", self._path(pk, "links", link) + q)
        return _page(d, lambda x: _object(x, parse))

    # ---- filter builders (typed by this object type's fields) ----

    def eq(self, field: F, value: Scalar) -> Where[F]:
        return Where({"eq": {"field": field, "value": value}})

    def gt(self, field: F, value: Scalar) -> Where[F]:
        return Where({"gt": {"field": field, "value": value}})

    def gte(self, field: F, value: Scalar) -> Where[F]:
        return Where({"gte": {"field": field, "value": value}})

    def lt(self, field: F, value: Scalar) -> Where[F]:
        return Where({"lt": {"field": field, "value": value}})

    def lte(self, field: F, value: Scalar) -> Where[F]:
        return Where({"lte": {"field": field, "value": value}})

    def contains(self, field: F, value: Scalar) -> Where[F]:
        return Where({"contains": {"field": field, "value": value}})

    def starts_with(self, field: F, value: str) -> Where[F]:
        return Where({"startsWith": {"field": field, "value": value}})

    def in_(self, field: F, values: Sequence[Scalar]) -> Where[F]:
        return Where({"in": {"field": field, "values": list(values)}})

    def is_null(self, field: F) -> Where[F]:
        return Where({"isNull": {"field": field}})

    def within_distance(self, field: F, *, lat: float, lon: float, distance_meters: float) -> Where[F]:
        return Where({"withinDistance": {"field": field, "center": {"lat": lat, "lon": lon}, "distanceMeters": distance_meters}})

    def within_bounding_box(self, field: F, *, top_left: GeoPoint, bottom_right: GeoPoint) -> Where[F]:
        return Where({"withinBoundingBox": {"field": field, "topLeft": dict(top_left), "bottomRight": dict(bottom_right)}})

    def within_polygon(self, field: F, *, shape: GeoShape) -> Where[F]:
        return Where({"withinPolygon": {"field": field, "shape": dict(shape)}})

    def intersects(self, field: F, *, shape: GeoShape) -> Where[F]:
        return Where({"intersects": {"field": field, "shape": dict(shape)}})

    def geo_contains(self, field: F, *, shape: GeoShape) -> Where[F]:
        return Where({"geoContains": {"field": field, "shape": dict(shape)}})

    def and_(self, *conds: Where[F]) -> Where[F]:
        return Where({"and": [c.to_json() for c in conds]})

    def or_(self, *conds: Where[F]) -> Where[F]:
        return Where({"or": [c.to_json() for c in conds]})

    def not_(self, cond: Where[F]) -> Where[F]:
        return Where({"not": cond.to_json()})

    def link_path(self, path: str, where: Optional["Where[Any]"] = None) -> Where[F]:
        """Objects with at least one linked object along dotted multi-hop path (e.g. "aircraft.parts") matching where."""
        cond: JSONObject = {"path": path}
        if where is not None:
            cond["where"] = where.to_json()
        return Where({"link": cond})

    def asc(self, field: OF) -> OrderBy[OF]:
        return OrderBy(field, "asc")

    def desc(self, field: OF) -> OrderBy[OF]:
        return OrderBy(field, "desc")

    def count(self, name: Optional[str] = None) -> Metric[OF]:
        return Metric("count", None, name)

    def sum(self, field: OF, name: Optional[str] = None) -> Metric[OF]:
        return Metric("sum", field, name)

    def avg(self, field: OF, name: Optional[str] = None) -> Metric[OF]:
        return Metric("avg", field, name)

    def min(self, field: OF, name: Optional[str] = None) -> Metric[OF]:
        return Metric("min", field, name)

    def count_distinct(self, field: OF, name: Optional[str] = None) -> Metric[OF]:
        return Metric("countDistinct", field, name)

    def percentile(self, field: OF, p: float, name: Optional[str] = None) -> Metric[OF]:
        return Metric("percentile", field, name, p)

    def max(self, field: OF, name: Optional[str] = None) -> Metric[OF]:
        return Metric("max", field, name)

    def date_histogram(self, field: OF, interval: str = "day", *, name: Optional[str] = None,
                       time_zone: Optional[str] = None) -> GroupBucket[OF]:
        return GroupBucket(field, "dateHistogram", name=name, interval=interval, time_zone=time_zone)

    def range_bucket(self, field: OF, ranges: Sequence[RangeBucket], *, name: Optional[str] = None) -> GroupBucket[OF]:
        return GroupBucket(field, "range", name=name, ranges=ranges)

    def elem_match(self, field: F, where: Where[Any]) -> Where[F]:
        return Where({"elemMatch": {"field": field, "where": where.to_json()}})

    def geohash_bucket(self, field: OF, precision: int, *, name: Optional[str] = None) -> GroupBucket[OF]:
        return GroupBucket(field, "geohash", name=name, precision=precision)

    def array_unnest_bucket(self, field: OF, *, name: Optional[str] = None) -> GroupBucket[OF]:
        return GroupBucket(field, "arrayUnnest", name=name)


class InterfaceSet(Generic[P, F]):
    """Typed access to an interface type across all implementing object types."""

    def __init__(self, t: Transport, api_name: str, parse: Callable[[Mapping[str, Any]], P]) -> None:
        self._t = t
        self.api_name = api_name
        self._parse = parse

    def _path(self, op: str) -> str:
        return "/interfaces/" + _q(self.api_name) + "/" + op

    def _obj(self, d: Mapping[str, Any]) -> OntologyObject[P]:
        return _object(d, self._parse)

    def search(self, where: Optional[Where[F]] = None, order_by: Sequence[OrderBy[F]] = (),
               page_size: Optional[int] = None, page_token: Optional[str] = None,
               ontology_version: Optional[int] = None, *, as_of: Optional[str] = None,
               include_federated: Optional[bool] = None) -> Page[OntologyObject[P]]:
        body: JSONObject = {}
        if where is not None:
            body["where"] = where.to_json()
        if order_by:
            body["orderBy"] = [o.to_json() for o in order_by]
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        if as_of:
            body["asOf"] = as_of
        if include_federated is not None:
            body["includeFederated"] = include_federated
        return _page(self._t.request("query", "POST", self._path("search"), body), self._obj)

    def all(self, where: Optional[Where[F]] = None, order_by: Sequence[OrderBy[F]] = (),
            page_size: Optional[int] = None, *, as_of: Optional[str] = None,
            include_federated: Optional[bool] = None) -> Iterator[OntologyObject[P]]:
        """Iterates over every matching object implementing this interface, following scatter page tokens."""
        token: Optional[str] = None
        while True:
            page = self.search(where, order_by, page_size, token, as_of=as_of, include_federated=include_federated)
            yield from page.data
            token = page.next_page_token
            if not token:
                return

    def aggregate(self, where: Optional[Where[F]] = None, metrics: Sequence[Metric[F]] = (),
                  group_by: Sequence[F] = (), limit: Optional[int] = None,
                  ontology_version: Optional[int] = None,
                  group_by_buckets: Sequence[Union[GroupBucket[F], JSONObject]] = (), *,
                  as_of: Optional[str] = None,
                  include_federated: Optional[bool] = None) -> AggregateResult:
        body: JSONObject = {}
        if where is not None:
            body["where"] = where.to_json()
        if group_by:
            body["groupBy"] = list(group_by)
        if group_by_buckets:
            body["groupByBuckets"] = [_bucket_json(b) for b in group_by_buckets]
        if metrics:
            body["metrics"] = [m.to_json() for m in metrics]
        if limit is not None:
            body["limit"] = limit
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        if as_of:
            body["asOf"] = as_of
        if include_federated is not None:
            body["includeFederated"] = include_federated
        d = self._t.request("query", "POST", self._path("aggregate"), body)
        return AggregateResult(
            groups=[_parse_agg_group(g)
                    for g in (_dict(x) for x in _list(d.get("groups")))],
            truncated=bool(d.get("truncated", False)),
            ontology_version=_int(d.get("ontologyVersion")),
            visibility=_str(d.get("visibility")),
        )

    def as_expr(self) -> ObjectSetExpr:
        """Starts a composable ObjectSet expression rooted at this interface type."""
        return ObjectSetExpr(self._t, {"base": {"interfaceType": self.api_name}})

    def text_search(self, query: str, where: Optional[Where[F]] = None, page_size: Optional[int] = None,
                    *, page_token: Optional[str] = None, facets: Sequence[JSONObject] = (),
                    rerank: Optional[bool] = None, rerank_top_n: Optional[int] = None,
                    highlight: Optional[bool] = None, ontology_version: Optional[int] = None) -> SearchResultPage[P]:
        """Polymorphic full-text BM25 search across search-capable implementing types of this interface."""
        body: JSONObject = {"query": query}
        if where is not None:
            body["where"] = where.to_json()
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if facets:
            body["facets"] = list(facets)
        if rerank is not None:
            body["rerank"] = rerank
        if rerank_top_n is not None:
            body["rerankTopN"] = rerank_top_n
        if highlight is not None:
            body["highlight"] = highlight
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        return _search_page(self._t.request("query", "POST", self._path("search/text"), body), self._parse)

    def semantic_search(self, query: str, where: Optional[Where[F]] = None, k: Optional[int] = None,
                        *, page_size: Optional[int] = None, page_token: Optional[str] = None,
                        facets: Sequence[JSONObject] = (), rerank: Optional[bool] = None,
                        rerank_top_n: Optional[int] = None, highlight: Optional[bool] = None,
                        ontology_version: Optional[int] = None) -> SearchResultPage[P]:
        """Polymorphic vector semantic search across search-capable implementing types of this interface."""
        body: JSONObject = {"query": query}
        if where is not None:
            body["where"] = where.to_json()
        if k is not None:
            body["k"] = k
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if facets:
            body["facets"] = list(facets)
        if rerank is not None:
            body["rerank"] = rerank
        if rerank_top_n is not None:
            body["rerankTopN"] = rerank_top_n
        if highlight is not None:
            body["highlight"] = highlight
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        return _search_page(self._t.request("query", "POST", self._path("search/semantic"), body), self._parse)

    def hybrid_search(self, query: str, where: Optional[Where[F]] = None, page_size: Optional[int] = None,
                      k: Optional[int] = None, text_weight: Optional[float] = None,
                      vector_weight: Optional[float] = None, *,
                      page_token: Optional[str] = None, facets: Sequence[JSONObject] = (),
                      rerank: Optional[bool] = None, rerank_top_n: Optional[int] = None,
                      highlight: Optional[bool] = None, ontology_version: Optional[int] = None) -> SearchResultPage[P]:
        """Polymorphic hybrid RRF (BM25 + vector) search across implementing types of this interface."""
        body: JSONObject = {"query": query}
        if where is not None:
            body["where"] = where.to_json()
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if k is not None:
            body["k"] = k
        if text_weight is not None:
            body["textWeight"] = text_weight
        if vector_weight is not None:
            body["vectorWeight"] = vector_weight
        if facets:
            body["facets"] = list(facets)
        if rerank is not None:
            body["rerank"] = rerank
        if rerank_top_n is not None:
            body["rerankTopN"] = rerank_top_n
        if highlight is not None:
            body["highlight"] = highlight
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        return _search_page(self._t.request("query", "POST", self._path("search/hybrid"), body), self._parse)

    def search_around(self, link: str, *, edge_where: Optional[Where[Any]] = None) -> ObjectSetExpr:
        """Traverses a declared interface link across all implementing object types with optional edge_where."""
        return self.as_expr().search_around(link, edge_where=edge_where)

    def narrow_to(self, object_type: Optional[str] = None, *, interface_type: Optional[str] = None) -> ObjectSetExpr:
        """Narrows this interface ObjectSet to an implementing ObjectType or sub-InterfaceType."""
        return self.as_expr().narrow_to(object_type, interface_type=interface_type)

    def eq(self, field: F, value: Scalar) -> Where[F]:
        return Where({"eq": {"field": field, "value": value}})

    def gt(self, field: F, value: Scalar) -> Where[F]:
        return Where({"gt": {"field": field, "value": value}})

    def gte(self, field: F, value: Scalar) -> Where[F]:
        return Where({"gte": {"field": field, "value": value}})

    def lt(self, field: F, value: Scalar) -> Where[F]:
        return Where({"lt": {"field": field, "value": value}})

    def lte(self, field: F, value: Scalar) -> Where[F]:
        return Where({"lte": {"field": field, "value": value}})

    def contains(self, field: F, value: Scalar) -> Where[F]:
        return Where({"contains": {"field": field, "value": value}})

    def starts_with(self, field: F, value: str) -> Where[F]:
        return Where({"startsWith": {"field": field, "value": value}})

    def in_(self, field: F, values: Sequence[Scalar]) -> Where[F]:
        return Where({"in": {"field": field, "values": list(values)}})

    def is_null(self, field: F) -> Where[F]:
        return Where({"isNull": {"field": field}})

    def within_distance(self, field: F, *, lat: float, lon: float, distance_meters: float) -> Where[F]:
        return Where({"withinDistance": {"field": field, "center": {"lat": lat, "lon": lon}, "distanceMeters": distance_meters}})

    def within_bounding_box(self, field: F, *, top_left: GeoPoint, bottom_right: GeoPoint) -> Where[F]:
        return Where({"withinBoundingBox": {"field": field, "topLeft": dict(top_left), "bottomRight": dict(bottom_right)}})

    def within_polygon(self, field: F, *, shape: GeoShape) -> Where[F]:
        return Where({"withinPolygon": {"field": field, "shape": dict(shape)}})

    def intersects(self, field: F, *, shape: GeoShape) -> Where[F]:
        return Where({"intersects": {"field": field, "shape": dict(shape)}})

    def geo_contains(self, field: F, *, shape: GeoShape) -> Where[F]:
        return Where({"geoContains": {"field": field, "shape": dict(shape)}})

    def and_(self, *conds: Where[F]) -> Where[F]:
        return Where({"and": [c.to_json() for c in conds]})

    def or_(self, *conds: Where[F]) -> Where[F]:
        return Where({"or": [c.to_json() for c in conds]})

    def not_(self, cond: Where[F]) -> Where[F]:
        return Where({"not": cond.to_json()})

    def asc(self, field: OF) -> OrderBy[OF]:
        return OrderBy(field, "asc")

    def desc(self, field: OF) -> OrderBy[OF]:
        return OrderBy(field, "desc")

    def count(self, name: Optional[str] = None) -> Metric[OF]:
        return Metric("count", None, name)

    def sum(self, field: OF, name: Optional[str] = None) -> Metric[OF]:
        return Metric("sum", field, name)

    def avg(self, field: OF, name: Optional[str] = None) -> Metric[OF]:
        return Metric("avg", field, name)

    def min(self, field: OF, name: Optional[str] = None) -> Metric[OF]:
        return Metric("min", field, name)

    def count_distinct(self, field: OF, name: Optional[str] = None) -> Metric[OF]:
        return Metric("countDistinct", field, name)

    def percentile(self, field: OF, p: float, name: Optional[str] = None) -> Metric[OF]:
        return Metric("percentile", field, name, p)

    def max(self, field: OF, name: Optional[str] = None) -> Metric[OF]:
        return Metric("max", field, name)

    def date_histogram(self, field: OF, interval: str = "day", *, name: Optional[str] = None,
                       time_zone: Optional[str] = None) -> GroupBucket[OF]:
        return GroupBucket(field, "dateHistogram", name=name, interval=interval, time_zone=time_zone)

    def range_bucket(self, field: OF, ranges: Sequence[RangeBucket], *, name: Optional[str] = None) -> GroupBucket[OF]:
        return GroupBucket(field, "range", name=name, ranges=ranges)

    def elem_match(self, field: F, where: Where[Any]) -> Where[F]:
        return Where({"elemMatch": {"field": field, "where": where.to_json()}})

    def geohash_bucket(self, field: OF, precision: int, *, name: Optional[str] = None) -> GroupBucket[OF]:
        return GroupBucket(field, "geohash", name=name, precision=precision)

    def array_unnest_bucket(self, field: OF, *, name: Optional[str] = None) -> GroupBucket[OF]:
        return GroupBucket(field, "arrayUnnest", name=name)


def _object_set_handle(d: Mapping[str, Any]) -> ObjectSetHandle:
    os_raw = d.get("objectSet")
    return ObjectSetHandle(
        object_set_id=str(d.get("objectSetId", "")),
        expires_at=str(d.get("expiresAt", "")),
        ontology_version=_int(d.get("ontologyVersion")),
        object_type=_str(d.get("objectType")),
        interface_type=_str(d.get("interfaceType")),
        object_set=_dict(os_raw) if isinstance(os_raw, dict) else None,
    )


def _unwrap_object_set(v: Union["ObjectSetExpr", JSONObject]) -> JSONObject:
    return v.to_json() if isinstance(v, ObjectSetExpr) else v


class ObjectSetExpr:
    """Composable ObjectSet expression supporting filter, search_around, narrow_to, union, intersect, subtract, and 24h handles."""

    __slots__ = ("_t", "_ast")

    def __init__(self, t: Transport, ast: JSONObject) -> None:
        self._t = t
        self._ast = ast

    def to_json(self) -> JSONObject:
        return self._ast

    def filter(self, where: Where[Any]) -> ObjectSetExpr:
        return ObjectSetExpr(self._t, {"filter": {"from": self._ast, "where": where.to_json()}})

    def search_around(self, link: str, *, edge_where: Optional[Where[Any]] = None) -> ObjectSetExpr:
        node: JSONObject = {"from": self._ast, "link": link}
        if edge_where is not None:
            node["edgeWhere"] = edge_where.to_json()
        return ObjectSetExpr(self._t, {"searchAround": node})

    def spatial_search_around(
        self,
        *,
        source_field: str,
        target_type: str,
        target_field: str,
        predicate: str,
        distance_meters: Optional[float] = None,
    ) -> ObjectSetExpr:
        node: JSONObject = {
            "source": self._ast,
            "sourceField": source_field,
            "targetType": target_type,
            "targetField": target_field,
            "predicate": predicate,
        }
        if distance_meters is not None:
            node["distanceMeters"] = distance_meters
        return ObjectSetExpr(self._t, {"spatialSearchAround": node})

    def narrow_to(self, object_type: Optional[str] = None, *, interface_type: Optional[str] = None) -> ObjectSetExpr:
        node: JSONObject = {"from": self._ast}
        if object_type and object_type.startswith("@") and not interface_type:
            node["interfaceType"] = object_type[1:]
        else:
            if object_type:
                node["objectType"] = object_type
            if interface_type:
                node["interfaceType"] = interface_type
        return ObjectSetExpr(self._t, {"narrowTo": node})

    def union(self, *others: Union[ObjectSetExpr, JSONObject]) -> ObjectSetExpr:
        return ObjectSetExpr(self._t, {"union": [self._ast] + [_unwrap_object_set(o) for o in others]})

    def intersect(self, *others: Union[ObjectSetExpr, JSONObject]) -> ObjectSetExpr:
        return ObjectSetExpr(self._t, {"intersect": [self._ast] + [_unwrap_object_set(o) for o in others]})

    def subtract(self, exclude: Union[ObjectSetExpr, JSONObject]) -> ObjectSetExpr:
        return ObjectSetExpr(self._t, {"subtract": {"left": self._ast, "right": _unwrap_object_set(exclude)}})

    def register(self) -> ObjectSetHandle:
        return _object_set_handle(self._t.request("query", "POST", "/objectSets", {"objectSet": self._ast}))

    def search(self, order_by: Sequence[OrderBy[Any]] = (), page_size: Optional[int] = None,
               page_token: Optional[str] = None, *, as_of: Optional[str] = None) -> Page[OntologyObject[JSONObject]]:
        return ObjectSetsAPI(self._t).search(self._ast, order_by=order_by, page_size=page_size, page_token=page_token, as_of=as_of)

    def aggregate(self, group_by: Sequence[str] = (), metrics: Sequence[Metric[Any]] = (),
                  limit: Optional[int] = None, group_by_buckets: Sequence[Union[GroupBucket[Any], JSONObject]] = (), *,
                  as_of: Optional[str] = None) -> AggregateResult:
        return ObjectSetsAPI(self._t).aggregate(self._ast, group_by=group_by, metrics=metrics, limit=limit, group_by_buckets=group_by_buckets, as_of=as_of)

    def subscribe(self, *, last_event_id: Optional[int] = None,
                  ontology_version: Optional[int] = None) -> Iterator[WatchEvent]:
        """Subscribes to live CREATED/UPDATED/DELETED deltas over Server-Sent Events (/objectSets/watch)."""
        return ObjectSetsAPI(self._t).subscribe(
            self._ast, last_event_id=last_event_id, ontology_version=ontology_version
        )


def _watch_event(event: str, ev_id: Optional[str], data: str) -> WatchEvent:
    try:
        parsed: Any = json.loads(data)
    except ValueError:
        parsed = {"data": data}
    d = _dict(parsed)
    seq = _int(d.get("seq"))
    if seq == 0 and ev_id and ev_id.isdigit():
        seq = int(ev_id)
    obj_raw = d.get("object")
    return WatchEvent(
        event=event,
        seq=seq,
        op=_str(d.get("op")),
        type=_str(d.get("type")),
        pk=_str(d.get("pk")),
        object=_object(_dict(obj_raw), _dict) if isinstance(obj_raw, dict) else None,
        raw=d,
    )


class ObjectSetsAPI:
    """Client operations for composable ObjectSets and 24h-TTL handles (/objectSets)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def create(self, object_set: Union[ObjectSetExpr, JSONObject]) -> ObjectSetHandle:
        return _object_set_handle(self._t.request("query", "POST", "/objectSets", {"objectSet": _unwrap_object_set(object_set)}))

    def get(self, object_set_id: str) -> ObjectSetHandle:
        return _object_set_handle(self._t.request("query", "GET", "/objectSets/" + _q(object_set_id)))

    def from_ref(self, object_set_id: str) -> ObjectSetExpr:
        return ObjectSetExpr(self._t, {"ref": {"objectSetId": object_set_id}})

    def search(self, object_set: Union[ObjectSetExpr, JSONObject], order_by: Sequence[OrderBy[Any]] = (),
               page_size: Optional[int] = None, page_token: Optional[str] = None, *,
               as_of: Optional[str] = None) -> Page[OntologyObject[JSONObject]]:
        body: JSONObject = {"objectSet": _unwrap_object_set(object_set)}
        if order_by:
            body["orderBy"] = [o.to_json() for o in order_by]
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if as_of:
            body["asOf"] = as_of
        d = self._t.request("query", "POST", "/objectSets/search", body)
        return _page(d, lambda x: _object(x, _dict))

    def aggregate(self, object_set: Union[ObjectSetExpr, JSONObject], group_by: Sequence[str] = (),
                  metrics: Sequence[Metric[Any]] = (), limit: Optional[int] = None,
                  group_by_buckets: Sequence[Union[GroupBucket[Any], JSONObject]] = (), *,
                  as_of: Optional[str] = None) -> AggregateResult:
        body: JSONObject = {"objectSet": _unwrap_object_set(object_set)}
        if group_by:
            body["groupBy"] = list(group_by)
        if group_by_buckets:
            body["groupByBuckets"] = [_bucket_json(b) for b in group_by_buckets]
        if metrics:
            body["metrics"] = [m.to_json() for m in metrics]
        if limit is not None:
            body["limit"] = limit
        if as_of:
            body["asOf"] = as_of
        d = self._t.request("query", "POST", "/objectSets/aggregate", body)
        return AggregateResult(
            groups=[_parse_agg_group(g)
                    for g in (_dict(x) for x in _list(d.get("groups")))],
            truncated=bool(d.get("truncated", False)),
            ontology_version=_int(d.get("ontologyVersion")),
            visibility=_str(d.get("visibility")),
        )

    def subscribe(self, object_set: Union[ObjectSetExpr, JSONObject], *, last_event_id: Optional[int] = None,
                  ontology_version: Optional[int] = None) -> Iterator[WatchEvent]:
        """Subscribes to live deltas for an inline ObjectSet AST over SSE (/objectSets/watch)."""
        body: JSONObject = {"objectSet": _unwrap_object_set(object_set)}
        hdrs: Dict[str, str] = {}
        if last_event_id is not None:
            body["lastEventId"] = last_event_id
            hdrs["Last-Event-ID"] = str(last_event_id)
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        for ev, ev_id, data in self._t.stream_sse("query", "POST", "/objectSets/watch", body, hdrs):
            yield _watch_event(ev, ev_id, data)

    def subscribe_handle(self, object_set_id: str, *, last_event_id: Optional[int] = None,
                         ontology_version: Optional[int] = None) -> Iterator[WatchEvent]:
        """Subscribes to live deltas for a registered ObjectSet handle over SSE (/objectSets/{id}/watch)."""
        body: JSONObject = {}
        hdrs: Dict[str, str] = {}
        if last_event_id is not None:
            body["lastEventId"] = last_event_id
            hdrs["Last-Event-ID"] = str(last_event_id)
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        path = "/objectSets/" + _q(object_set_id) + "/watch"
        for ev, ev_id, data in self._t.stream_sse("query", "POST", path, body, hdrs):
            yield _watch_event(ev, ev_id, data)


class Action:
    """Base of the generated action classes."""

    def __init__(self, t: Transport, api_name: str) -> None:
        self._t = t
        self.api_name = api_name

    def _path(self, op: str) -> str:
        return "/actions/" + _q(self.api_name) + "/" + op

    def _call(self, op: str, params: JSONObject, ontology_version: Optional[int],
              idempotency_key: Optional[str], scheduled_at: Optional[str] = None,
              return_edits: bool = False) -> ActionResult:
        body: JSONObject = {"parameters": params}
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        if return_edits:
            body["returnEdits"] = True
        if scheduled_at is not None:
            trimmed = scheduled_at.strip()
            if not trimmed:
                raise ValueError("scheduled_at must be a non-empty RFC 3339 timestamp")
            body["scheduledAt"] = trimmed
        headers = {"Idempotency-Key": idempotency_key} if idempotency_key else None
        return _action_result(self._t.request("action", "POST", self._path(op), body, headers))

    def _submit_job(self, items: Sequence[JSONObject]) -> ActionJob:
        return ActionJobsAPI(self._t).submit(self.api_name, items)

    def _batch(self, items: Sequence[JSONObject], atomic: bool = False) -> List[BatchItem]:
        body: JSONObject = {"requests": [{"parameters": p} for p in items]}
        if atomic:
            body["atomic"] = True
        d = self._t.request("action", "POST", self._path("applyBatch"), body)
        out: List[BatchItem] = []
        for x in (_dict(y) for y in _list(d.get("results"))):
            err = x.get("error")
            out.append(BatchItem(
                index=_int(x.get("index")),
                result=_action_result(_dict(x.get("result"))) if x.get("result") is not None else None,
                error=_error(0, err, "") if err is not None else None,
            ))
        return out

    def undo(self, action_rid: str, *, reason: Optional[str] = None, force: bool = False,
             skip_writeback: bool = False) -> UndoActionResult:
        """Reverts a previously committed action run by RID."""
        return ActionRunsAPI(self._t).undo(action_rid, reason=reason, force=force, skip_writeback=skip_writeback)


class ActionRunsAPI:
    """Client operations for committed action runs (/actionRuns)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def undo(self, action_rid: str, *, reason: Optional[str] = None, force: bool = False,
             skip_writeback: bool = False) -> UndoActionResult:
        body: JSONObject = {}
        if reason:
            body["reason"] = reason
        if force:
            body["force"] = True
        if skip_writeback:
            body["skipWriteback"] = True
        d = self._t.request("action", "POST", "/actionRuns/" + _q(action_rid) + "/undo", body)
        return UndoActionResult(
            undo_action_rid=str(d.get("undoActionRid", "")),
            reverted_action_rid=str(d.get("revertedActionRid", action_rid)),
            status=str(d.get("status", "")),
            ontology_version=_int(d.get("ontologyVersion")),
            edits=_edit_summary(_dict(d.get("edits"))),
            consistency_token=_str(d.get("consistencyToken")),
            compensated_writebacks=tuple(str(w) for w in _list(d.get("compensatedWritebacks"))),
            notices=tuple(str(n) for n in _list(d.get("notices"))),
        )


class ActionJobsAPI:
    """Client operations for asynchronous bulk action jobs (/actionJobs)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def submit(self, action_type: str, items: Sequence[JSONObject], *,
               mode: Optional[str] = None, chunk_size: Optional[int] = None) -> ActionJob:
        body: JSONObject = {"items": list(items)}
        if mode:
            body["mode"] = mode
        if chunk_size is not None:
            body["chunkSize"] = chunk_size
        return _action_job(self._t.request("action", "POST", "/actions/" + _q(action_type) + "/jobs", body))

    def list(self, *, status: Optional[str] = None, limit: Optional[int] = None) -> List[ActionJob]:
        params: Dict[str, str] = {}
        if status:
            params["status"] = status
        if limit is not None:
            params["limit"] = str(limit)
        qs = ("?" + urllib.parse.urlencode(params)) if params else ""
        d = self._t.request("action", "GET", "/actionJobs" + qs)
        rows = d.get("jobs") if d.get("jobs") is not None else d.get("data")
        return [_action_job(_dict(x)) for x in _list(rows)]

    def get(self, job_id: str) -> ActionJob:
        return _action_job(self._t.request("action", "GET", "/actionJobs/" + _q(job_id)))

    def errors_csv(self, job_id: str) -> str:
        return self._t.request_text("action", "GET", "/actionJobs/" + _q(job_id) + "/errors.csv")

    def cancel(self, job_id: str) -> ActionJob:
        return _action_job(self._t.request("action", "POST", "/actionJobs/" + _q(job_id) + "/cancel", {}))


def _saved_object_set(d: Mapping[str, Any]) -> SavedObjectSet:
    os_raw = d.get("objectSet")
    return SavedObjectSet(
        object_set_id=str(d.get("objectSetId", "")),
        ontology=str(d.get("ontology", "")),
        name=str(d.get("name", "")),
        kind=str(d.get("kind", "")),
        visibility=str(d.get("visibility", "")),
        created_by=str(d.get("createdBy", "")),
        created_at=str(d.get("createdAt", "")),
        updated_at=str(d.get("updatedAt", "")),
        org_id=_str(d.get("orgId")),
        description=_str(d.get("description")),
        tags=tuple(str(t) for t in _list(d.get("tags"))),
        project_id=_str(d.get("projectId")),
        object_set=_dict(os_raw) if isinstance(os_raw, dict) else None,
        static_target_type=_str(d.get("staticTargetType")),
        static_pks=tuple(str(p) for p in _list(d.get("staticPks"))),
        static_count=_int(d.get("staticCount")),
        result_kind=_str(d.get("resultKind")),
        result_type=_str(d.get("resultType")),
        updated_by=_str(d.get("updatedBy")),
        my_role=_str(d.get("myRole")),
    )


class SavedObjectSetsAPI:
    """Client operations for permanent shareable SavedObjectSets (/savedObjectSets)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def list(self, *, q: Optional[str] = None, kind: Optional[str] = None,
             visibility: Optional[str] = None, project_id: Optional[str] = None) -> List[SavedObjectSet]:
        params: Dict[str, str] = {}
        if q:
            params["q"] = q
        if kind:
            params["kind"] = kind
        if visibility:
            params["visibility"] = visibility
        if project_id:
            params["projectId"] = project_id
        qs = "?" + urllib.parse.urlencode(params) if params else ""
        d = self._t.request("query", "GET", "/savedObjectSets" + qs)
        return [_saved_object_set(_dict(x)) for x in _list(d.get("data"))]

    def get(self, object_set_id: str) -> SavedObjectSet:
        return _saved_object_set(self._t.request("query", "GET", "/savedObjectSets/" + _q(object_set_id)))

    def search(self, object_set_id: str, *, order_by: Sequence[OrderBy[Any]] = (),
               page_size: Optional[int] = None, page_token: Optional[str] = None,
               ontology_version: Optional[int] = None, as_of: Optional[str] = None) -> Page[OntologyObject[JSONObject]]:
        body: JSONObject = {}
        if order_by:
            body["orderBy"] = [o.to_json() for o in order_by]
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        if as_of:
            body["asOf"] = as_of
        d = self._t.request("query", "POST", "/savedObjectSets/" + _q(object_set_id) + "/search", body)
        return _page(d, lambda x: _object(x, _dict))

    def aggregate(self, object_set_id: str, *, group_by: Sequence[str] = (),
                  group_by_buckets: Sequence[Union[GroupBucket[Any], JSONObject]] = (),
                  metrics: Sequence[Metric[Any]] = (), limit: Optional[int] = None,
                  ontology_version: Optional[int] = None, as_of: Optional[str] = None) -> AggregateResult:
        body: JSONObject = {}
        if group_by:
            body["groupBy"] = list(group_by)
        if group_by_buckets:
            body["groupByBuckets"] = [_bucket_json(b) for b in group_by_buckets]
        if metrics:
            body["metrics"] = [m.to_json() for m in metrics]
        if limit is not None:
            body["limit"] = limit
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        if as_of:
            body["asOf"] = as_of
        d = self._t.request("query", "POST", "/savedObjectSets/" + _q(object_set_id) + "/aggregate", body)
        return AggregateResult(
            groups=[_parse_agg_group(g)
                    for g in (_dict(x) for x in _list(d.get("groups")))],
            truncated=bool(d.get("truncated", False)),
            ontology_version=_int(d.get("ontologyVersion")),
            visibility=_str(d.get("visibility")),
        )


class TimeSeriesAPI:
    """Client operations for multi-step timeseries formula pipelines (/timeseries/formula)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def formula(self, series: Sequence[Union[TimeSeriesFormulaRef, JSONObject]],
                steps: Sequence[Union[TimeSeriesFormulaStep, JSONObject]], *,
                from_ts: Optional[str] = None, to_ts: Optional[str] = None,
                limit: Optional[int] = None, ontology_version: Optional[int] = None) -> TimeSeriesFormulaResult:
        body: JSONObject = {
            "series": [s.to_json() if isinstance(s, TimeSeriesFormulaRef) else dict(s) for s in series],
            "steps": [st.to_json() if isinstance(st, TimeSeriesFormulaStep) else dict(st) for st in steps],
        }
        if from_ts:
            body["from"] = from_ts
        if to_ts:
            body["to"] = to_ts
        if limit is not None:
            body["limit"] = limit
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/timeseries/formula", body)
        out_series: List[TimeSeriesFormulaSeries] = []
        for s in (_dict(x) for x in _list(d.get("series"))):
            pts: List[TimeSeriesFormulaPoint] = []
            for p in (_dict(y) for y in _list(s.get("points"))):
                mean_raw = p.get("mean")
                ub_raw = p.get("upperBand")
                lb_raw = p.get("lowerBand")
                zs_raw = p.get("zscore")
                l80_raw = p.get("lower80")
                u80_raw = p.get("upper80")
                l95_raw = p.get("lower95")
                u95_raw = p.get("upper95")
                pts.append(TimeSeriesFormulaPoint(
                    ts=str(p.get("ts", "")),
                    value=_float(p.get("value")),
                    mean=_float(mean_raw) if isinstance(mean_raw, (int, float)) and not isinstance(mean_raw, bool) else None,
                    upper_band=_float(ub_raw) if isinstance(ub_raw, (int, float)) and not isinstance(ub_raw, bool) else None,
                    lower_band=_float(lb_raw) if isinstance(lb_raw, (int, float)) and not isinstance(lb_raw, bool) else None,
                    zscore=_float(zs_raw) if isinstance(zs_raw, (int, float)) and not isinstance(zs_raw, bool) else None,
                    anomaly=bool(p.get("anomaly", False)),
                    forecast=bool(p.get("forecast", False)),
                    lower_80=_float(l80_raw) if isinstance(l80_raw, (int, float)) and not isinstance(l80_raw, bool) else None,
                    upper_80=_float(u80_raw) if isinstance(u80_raw, (int, float)) and not isinstance(u80_raw, bool) else None,
                    lower_95=_float(l95_raw) if isinstance(l95_raw, (int, float)) and not isinstance(l95_raw, bool) else None,
                    upper_95=_float(u95_raw) if isinstance(u95_raw, (int, float)) and not isinstance(u95_raw, bool) else None,
                ))
            wins: List[TimeWindow] = []
            for w in (_dict(z) for z in _list(s.get("windows"))):
                wins.append(TimeWindow(
                    start=str(w.get("start", "")),
                    end=str(w.get("end", "")),
                    duration_seconds=_float(w.get("durationSeconds")),
                    point_count=_int(w.get("pointCount")),
                    peak_value=_float(w.get("peakValue")),
                    mean_value=_float(w.get("meanValue")),
                    ongoing=bool(w.get("ongoing", False)),
                    object_type=_str(w.get("objectType")),
                    pk=_str(w.get("pk")),
                ))
            out_series.append(TimeSeriesFormulaSeries(
                alias=str(s.get("alias", "")),
                points=pts,
                op=_str(s.get("op")),
                unit=_str(s.get("unit")),
                anomaly_count=_int(s.get("anomalyCount")),
                windows=tuple(wins),
                windows_truncated=bool(s.get("windowsTruncated", False)),
            ))
        return TimeSeriesFormulaResult(
            ontology_version=_int(d.get("ontologyVersion")),
            series=out_series,
        )

    def rollup(self, object_set: JSONObject, property: str, interval: str, *,
               from_ts: Optional[str] = None, to_ts: Optional[str] = None,
               per_object_agg: Optional[str] = None,
               fleet_metrics: Optional[Sequence[str]] = None,
               group_by: Optional[str] = None,
               limit: Optional[int] = None,
               ontology_version: Optional[int] = None) -> TimeSeriesRollupResult:
        body: JSONObject = {
            "objectSet": dict(object_set),
            "property": property,
            "interval": interval,
        }
        if from_ts:
            body["from"] = from_ts
        if to_ts:
            body["to"] = to_ts
        if per_object_agg:
            body["perObjectAgg"] = per_object_agg
        if fleet_metrics is not None:
            body["fleetMetrics"] = list(fleet_metrics)
        if group_by:
            body["groupBy"] = group_by
        if limit is not None:
            body["limit"] = limit
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/timeseries/rollup", body)

        def parse_buckets(raw_list: Any) -> List[TimeSeriesRollupBucket]:
            out_b: List[TimeSeriesRollupBucket] = []
            for item in (_dict(x) for x in _list(raw_list)):
                m_raw = _dict(item.get("metrics"))
                metrics: Dict[str, float] = {str(k): _float(v) for k, v in m_raw.items()}
                out_b.append(TimeSeriesRollupBucket(
                    ts=str(item.get("ts", "")),
                    count=_int(item.get("count")),
                    metrics=metrics,
                ))
            return out_b

        groups: List[TimeSeriesRollupGroup] = []
        for g in (_dict(x) for x in _list(d.get("groups"))):
            groups.append(TimeSeriesRollupGroup(
                group_key=str(g.get("groupKey", "")),
                group_value=g.get("groupValue"),
                object_count=_int(g.get("objectCount")),
                series_with_data=_int(g.get("seriesWithData")),
                empty_series_count=_int(g.get("emptySeriesCount")),
                buckets=parse_buckets(g.get("buckets")),
                truncated=bool(g.get("truncated", False)),
            ))
        return TimeSeriesRollupResult(
            object_type=str(d.get("objectType", "")),
            property=str(d.get("property", "")),
            source=str(d.get("source", "")),
            unit=_str(d.get("unit")),
            interval=str(d.get("interval", "")),
            per_object_agg=str(d.get("perObjectAgg", "")),
            fleet_metrics=tuple(str(x) for x in _list(d.get("fleetMetrics"))),
            group_by=_str(d.get("groupBy")),
            evaluated_objects=_int(d.get("evaluatedObjects")),
            series_with_data=_int(d.get("seriesWithData")),
            empty_series_count=_int(d.get("emptySeriesCount")),
            ontology_version=_int(d.get("ontologyVersion")),
            buckets=parse_buckets(d.get("buckets")),
            groups=tuple(groups),
            truncated=bool(d.get("truncated", False)),
        )

    def batch_points(
        self,
        items: Sequence[JSONObject],
        *,
        from_ts: Optional[str] = None,
        to_ts: Optional[str] = None,
        interval: Optional[str] = None,
        agg: Optional[str] = None,
        limit: Optional[int] = None,
        ontology_version: Optional[int] = None,
    ) -> TimeSeriesBatchPointsResult:
        """Vectorized batch retrieval of up to 100 authorized object timeseries properties."""
        body: JSONObject = {"items": [dict(x) for x in items]}
        if from_ts:
            body["from"] = from_ts
        if to_ts:
            body["to"] = to_ts
        if interval:
            body["interval"] = interval
        if agg:
            body["agg"] = agg
        if limit is not None:
            body["limit"] = limit
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/timeseries/batch-points", body)
        out_items: List[TimeSeriesBatchPointsItem] = []
        for raw in (_dict(x) for x in _list(d.get("results"))):
            pts = [
                TimeSeriesPoint(
                    ts=str(p.get("ts", "")),
                    value=_float(p.get("value")),
                    quality=_str(p.get("quality")),
                )
                for p in (_dict(x) for x in _list(raw.get("points")))
            ]
            out_items.append(TimeSeriesBatchPointsItem(
                object_type=str(raw.get("objectType", "")),
                pk=str(raw.get("pk", "")),
                property=str(raw.get("property", "")),
                points=pts,
                series_id=_str(raw.get("seriesId")),
                source=_str(raw.get("source")),
                unit=_str(raw.get("unit")),
                dimension=_str(raw.get("dimension")),
                interval=_str(raw.get("interval")),
                agg=_str(raw.get("agg")),
                truncated=bool(raw.get("truncated", False)),
                error_code=_str(raw.get("errorCode")),
                error=_str(raw.get("error")),
            ))
        return TimeSeriesBatchPointsResult(
            ontology_version=_int(d.get("ontologyVersion")),
            results=out_items,
        )

    def correlate(
        self,
        left: Union[TimeSeriesFormulaRef, JSONObject],
        right: Union[TimeSeriesFormulaRef, JSONObject],
        *,
        from_ts: Optional[str] = None,
        to_ts: Optional[str] = None,
        interval: Optional[str] = None,
        agg: Optional[str] = None,
        max_lag_steps: Optional[int] = None,
        limit: Optional[int] = None,
        ontology_version: Optional[int] = None,
    ) -> TimeSeriesCorrelateResult:
        """Computes Pearson & Spearman cross-correlation curves across [-max_lag_steps, +max_lag_steps]."""
        body: JSONObject = {
            "left": left.to_json() if isinstance(left, TimeSeriesFormulaRef) else dict(left),
            "right": right.to_json() if isinstance(right, TimeSeriesFormulaRef) else dict(right),
        }
        if from_ts:
            body["from"] = from_ts
        if to_ts:
            body["to"] = to_ts
        if interval:
            body["interval"] = interval
        if agg:
            body["agg"] = agg
        if max_lag_steps is not None:
            body["maxLagSteps"] = max_lag_steps
        if limit is not None:
            body["limit"] = limit
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/timeseries/correlate", body)
        lags = [
            TimeSeriesLagCorrelation(
                lag_steps=_int(x.get("lagSteps")),
                lag_offset_seconds=_float(x.get("lagOffsetSeconds")),
                overlap_count=_int(x.get("overlapCount")),
                pearson=_float(x.get("pearson")),
                spearman=_float(x.get("spearman")),
            )
            for x in (_dict(item) for item in _list(d.get("lags")))
        ]
        return TimeSeriesCorrelateResult(
            ontology_version=_int(d.get("ontologyVersion")),
            interval=str(d.get("interval", "")),
            step_interval_seconds=_float(d.get("stepIntervalSeconds")),
            aligned_point_count=_int(d.get("alignedPointCount")),
            max_lag_steps=_int(d.get("maxLagSteps")),
            best_pearson_lag=_int(d.get("bestPearsonLag")),
            best_pearson=_float(d.get("bestPearson")),
            best_spearman_lag=_int(d.get("bestSpearmanLag")),
            best_spearman=_float(d.get("bestSpearman")),
            lags=lags,
        )

    def events_overlay(
        self,
        object_type: str,
        pk: str,
        *,
        from_ts: Optional[str] = None,
        to_ts: Optional[str] = None,
        properties: Optional[Sequence[str]] = None,
        include_actions: Optional[bool] = None,
        limit: Optional[int] = None,
        ontology_version: Optional[int] = None,
    ) -> TimeSeriesEventsOverlayResult:
        """Extracts security-trimmed state transitions and action executions within a time window."""
        body: JSONObject = {"objectType": object_type, "pk": pk}
        if from_ts:
            body["from"] = from_ts
        if to_ts:
            body["to"] = to_ts
        if properties is not None:
            body["properties"] = list(properties)
        if include_actions is not None:
            body["includeActions"] = include_actions
        if limit is not None:
            body["limit"] = limit
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/timeseries/events-overlay", body)
        events = [
            TimeSeriesOverlayEvent(
                ts=str(ev.get("ts", "")),
                kind=str(ev.get("kind", "")),
                object_type=str(ev.get("objectType", object_type)),
                pk=str(ev.get("pk", pk)),
                summary=str(ev.get("summary", "")),
                property=_str(ev.get("property")),
                from_value=ev.get("fromValue"),
                to_value=ev.get("toValue"),
                action_type=_str(ev.get("actionType")),
                action_rid=_str(ev.get("actionRid")),
                actor=_str(ev.get("actor")),
            )
            for ev in (_dict(item) for item in _list(d.get("events")))
        ]
        return TimeSeriesEventsOverlayResult(
            object_type=str(d.get("objectType", object_type)),
            pk=str(d.get("pk", pk)),
            from_time=_str(d.get("from")),
            to_time=_str(d.get("to")),
            ontology_version=_int(d.get("ontologyVersion")),
            events=events,
        )


def _drop_none(d: JSONObject) -> JSONObject:
    return {k: v for k, v in d.items() if v is not None}


def _unwrap_param(v: Any) -> Any:
    if isinstance(v, ObjectSetExpr):
        return v.to_json()
    if isinstance(v, ObjectRef):
        return {"type": v.type, "pk": v.pk}
    if isinstance(v, list):
        return [_unwrap_param(x) for x in v]
    return v


class QueryFunction:
    """Base of the generated read-only FunctionType classes."""

    def __init__(self, t: Transport, api_name: str) -> None:
        self._t = t
        self.api_name = api_name

    def _execute(self, params: JSONObject, parse: Callable[[Any], O],
                 ontology_version: Optional[int] = None,
                 provider_mode: Optional[str] = None) -> FunctionResult[O]:
        wire: JSONObject = {k: _unwrap_param(v) for k, v in params.items()}
        body: JSONObject = {"parameters": wire}
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        hdrs = {"X-AI-Provider-Mode": provider_mode} if provider_mode else None
        d = self._t.request("query", "POST", "/functions/" + _q(self.api_name) + "/execute", body, hdrs)
        return FunctionResult(
            function=str(d.get("function", self.api_name)),
            output=parse(d.get("output")),
            ontology_version=_int(d.get("ontologyVersion")),
        )


def _scenario(d: Mapping[str, Any]) -> Scenario:
    return Scenario(
        scenario_id=str(d.get("scenarioId", "")),
        ontology=str(d.get("ontology", "")),
        base_ontology_version=_int(d.get("baseOntologyVersion")),
        name=str(d.get("name", "")),
        status=str(d.get("status", "")),
        created_by=str(d.get("createdBy", "")),
        created_at=str(d.get("createdAt", "")),
        updated_at=str(d.get("updatedAt", "")),
        description=_str(d.get("description")),
        committed_at=_str(d.get("committedAt")),
        edit_count=_int(d.get("editCount")),
        action_count=_int(d.get("actionCount")),
    )


class ScenariosAPI:
    """Client operations for Copy-on-Write sandbox Scenarios (/scenarios)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def create(self, name: str, description: Optional[str] = None) -> Scenario:
        body: JSONObject = {"name": name}
        if description is not None:
            body["description"] = description
        return _scenario(self._t.request("action", "POST", "/scenarios", body))

    def list(self, status: Optional[str] = None) -> List[Scenario]:
        q = "?status=" + urllib.parse.quote(status, safe="") if status else ""
        d = self._t.request("action", "GET", "/scenarios" + q)
        return [_scenario(_dict(x)) for x in _list(d.get("data"))]

    def get(self, scenario_id: str) -> ScenarioDetail:
        d = self._t.request("action", "GET", "/scenarios/" + _q(scenario_id))
        actions = [
            ScenarioActionEntry(
                seq=_int(a.get("seq")),
                action_type=str(a.get("actionType", "")),
                actor=str(a.get("actor", "")),
                recorded_at=str(a.get("recordedAt", "")),
                parameters=_dict(a.get("parameters")),
            )
            for a in (_dict(x) for x in _list(d.get("actions")))
        ]
        return ScenarioDetail(
            scenario=_scenario(d),
            edits=_edit_summary(_dict(d.get("edits"))),
            actions=actions,
        )

    def propose(self, scenario_id: str) -> Scenario:
        return _scenario(self._t.request("action", "POST", "/scenarios/" + _q(scenario_id) + "/propose", {}))

    def commit(self, scenario_id: str) -> Scenario:
        """Commit the scenario. Its status is PENDING_APPROVAL when a staged action needs approval first."""
        d = self._t.request("action", "POST", "/scenarios/" + _q(scenario_id) + "/commit", {})
        return _scenario(_dict(d.get("scenario")))

    def upgrade(self, scenario_id: str) -> Scenario:
        return _scenario(self._t.request("action", "POST", "/scenarios/" + _q(scenario_id) + "/upgrade", {}))

    def discard(self, scenario_id: str) -> Scenario:
        return _scenario(self._t.request("action", "POST", "/scenarios/" + _q(scenario_id) + "/discard", {}))

    def compare(self, scenario_ids: Sequence[str],
                metrics: Sequence[Union[ScenarioCompareMetricSpec, JSONObject]] = ()) -> CompareScenariosResult:
        """Evaluates 1..6 Copy-on-Write Scenarios side-by-side against production baseline."""
        body: JSONObject = {"scenarioIds": list(scenario_ids)}
        if metrics:
            body["metrics"] = [m.to_json() if isinstance(m, ScenarioCompareMetricSpec) else dict(m) for m in metrics]
        d = self._t.request("action", "POST", "/scenarios/compare", body)
        metric_specs = [
            ScenarioCompareMetricSpec(
                id=str(m.get("id", "")),
                object_type=str(m.get("objectType", "")),
                property=str(m.get("property", "")),
                op=str(m.get("op", "")),
                label=_str(m.get("label")),
            )
            for m in (_dict(x) for x in _list(d.get("metrics")))
        ]
        cols: List[ScenarioCompareColumn] = []
        for s in (_dict(x) for x in _list(d.get("scenarios"))):
            mvals: List[ScenarioMetricValue] = []
            for mv in (_dict(y) for y in _list(s.get("metrics"))):
                dp = mv.get("deltaPercent")
                mvals.append(ScenarioMetricValue(
                    metric_id=str(mv.get("metricId", "")),
                    label=str(mv.get("label", "")),
                    object_type=str(mv.get("objectType", "")),
                    property=str(mv.get("property", "")),
                    op=str(mv.get("op", "")),
                    baseline=_float(mv.get("baseline")),
                    scenario_value=_float(mv.get("scenarioValue")),
                    delta=_float(mv.get("delta")),
                    delta_percent=_float(dp) if isinstance(dp, (int, float)) and not isinstance(dp, bool) else None,
                ))
            impacted: Dict[str, int] = {str(k): _int(v) for k, v in _dict(s.get("impactedByType")).items()}
            cols.append(ScenarioCompareColumn(
                scenario_id=str(s.get("scenarioId", "")),
                name=str(s.get("name", "")),
                status=str(s.get("status", "")),
                base_ontology_version=_int(s.get("baseOntologyVersion")),
                step_count=_int(s.get("stepCount")),
                summary=_edit_summary(_dict(s.get("summary"))),
                impacted_by_type=impacted,
                pending_effect_count=_int(s.get("pendingEffectCount")),
                metrics=mvals,
            ))
        diffs: List[ScenarioObjectDiffRow] = []
        for r in (_dict(x) for x in _list(d.get("objectDiffs"))):
            by_sc: Dict[str, ScenarioObjectCell] = {}
            for sid, cell_raw in _dict(r.get("byScenario")).items():
                c = _dict(cell_raw)
                cp = c.get("props")
                by_sc[str(sid)] = ScenarioObjectCell(
                    op=str(c.get("op", "")),
                    changed_fields=tuple(str(f) for f in _list(c.get("changedFields"))),
                    props=_dict(cp) if isinstance(cp, dict) else None,
                )
            bp = r.get("baselineProps")
            diffs.append(ScenarioObjectDiffRow(
                object_type=str(r.get("objectType", "")),
                pk=str(r.get("pk", "")),
                touched_fields=tuple(str(f) for f in _list(r.get("touchedFields"))),
                by_scenario=by_sc,
                baseline_props=_dict(bp) if isinstance(bp, dict) else None,
            ))
        return CompareScenariosResult(
            ontology=str(d.get("ontology", "")),
            ontology_version=_int(d.get("ontologyVersion")),
            metrics=metric_specs,
            scenarios=cols,
            object_diffs=diffs,
        )

    def compose(self, sources: Sequence[Union[ComposeScenarioSource, JSONObject]],
                name: str = "", description: str = "", visibility: str = "",
                conflict_resolutions: Sequence[Union[ComposeConflictResolution, JSONObject]] = ()) -> ComposeScenariosResult:
        """Composes 2..6 same-branch Scenarios (whole or step-level cherry-pick) via deterministic replay."""
        body: JSONObject = {
            "sources": [s.to_json() if isinstance(s, ComposeScenarioSource) else dict(s) for s in sources],
        }
        if name:
            body["name"] = name
        if description:
            body["description"] = description
        if visibility:
            body["visibility"] = visibility
        if conflict_resolutions:
            body["conflictResolutions"] = [
                r.to_json() if isinstance(r, ComposeConflictResolution) else dict(r) for r in conflict_resolutions
            ]
        d = self._t.request("action", "POST", "/scenarios/compose", body)
        sc = _dict(d.get("scenario"))
        ed = _dict(sc.get("summary") or sc.get("edits"))
        actions = [
            ScenarioActionEntry(
                seq=_int(a.get("seq")),
                action_type=str(a.get("actionType", "")),
                actor=str(a.get("actorId") or a.get("actor") or ""),
                recorded_at=str(a.get("createdAt") or a.get("recordedAt") or ""),
                parameters=_dict(a.get("parameters")),
            )
            for a in (_dict(x) for x in _list(sc.get("steps") or sc.get("actions")))
        ]
        detail = ScenarioDetail(
            scenario=_scenario(sc),
            edits=_edit_summary(ed),
            actions=actions,
        )
        return ComposeScenariosResult(
            scenario=detail,
            source_scenario_ids=tuple(str(x) for x in _list(d.get("sourceScenarioIds"))),
            replayed_steps=_int(d.get("replayedSteps")),
            resolved_conflicts=_int(d.get("resolvedConflicts")),
        )

    def sweep(self, action_type: str,
              grid_parameters: Sequence[Union[ScenarioSweepAxis, JSONObject]],
              fixed_parameters: Optional[JSONObject] = None,
              metrics: Sequence[Union[ScenarioCompareMetricSpec, JSONObject]] = (),
              objectives: Sequence[Union[ScenarioSweepObjective, JSONObject]] = (),
              ephemeral: bool = True,
              persist_top_k: int = 0,
              base_scenario_id: str = "",
              name_prefix: str = "") -> ScenarioSweepResult:
        """Evaluates a bounded What-If parameter grid (1..3 axes, <= 12 combinations) in memory by default."""
        body: JSONObject = {
            "actionType": action_type,
            "gridParameters": [g.to_json() if isinstance(g, ScenarioSweepAxis) else dict(g) for g in grid_parameters],
            "ephemeral": ephemeral,
        }
        if fixed_parameters:
            body["fixedParameters"] = dict(fixed_parameters)
        if metrics:
            body["metrics"] = [m.to_json() if isinstance(m, ScenarioCompareMetricSpec) else dict(m) for m in metrics]
        if objectives:
            body["objectives"] = [o.to_json() if isinstance(o, ScenarioSweepObjective) else dict(o) for o in objectives]
        if persist_top_k > 0:
            body["persistTopK"] = persist_top_k
        if base_scenario_id:
            body["baseScenarioId"] = base_scenario_id
        if name_prefix:
            body["namePrefix"] = name_prefix
        d = self._t.request("action", "POST", "/scenarios/sweep", body)
        metric_specs = [
            ScenarioCompareMetricSpec(
                id=str(m.get("id", "")),
                object_type=str(m.get("objectType", "")),
                property=str(m.get("property", "")),
                op=str(m.get("op", "")),
                label=_str(m.get("label")),
            )
            for m in (_dict(x) for x in _list(d.get("metrics")))
        ]
        variants: List[ScenarioSweepVariant] = []
        for v in (_dict(x) for x in _list(d.get("variants"))):
            mvals: List[ScenarioMetricValue] = []
            for mv in (_dict(y) for y in _list(v.get("metrics"))):
                dp = mv.get("deltaPercent")
                mvals.append(ScenarioMetricValue(
                    metric_id=str(mv.get("metricId", "")),
                    label=str(mv.get("label", "")),
                    object_type=str(mv.get("objectType", "")),
                    property=str(mv.get("property", "")),
                    op=str(mv.get("op", "")),
                    baseline=_float(mv.get("baseline")),
                    scenario_value=_float(mv.get("scenarioValue")),
                    delta=_float(mv.get("delta")),
                    delta_percent=_float(dp) if isinstance(dp, (int, float)) and not isinstance(dp, bool) else None,
                ))
            variants.append(ScenarioSweepVariant(
                variant_index=_int(v.get("variantIndex")),
                name=str(v.get("name", "")),
                grid_values=_dict(v.get("gridValues")),
                parameters=_dict(v.get("parameters")),
                valid=bool(v.get("valid", False)),
                status=str(v.get("status", "")),
                step_count=_int(v.get("stepCount")),
                pending_effect_count=_int(v.get("pendingEffectCount")),
                metrics=mvals,
                is_pareto_optimal=bool(v.get("isParetoOptimal", False)),
                violated_code=_str(v.get("violatedCode")),
                error_message=_str(v.get("errorMessage")),
                scenario_id=_str(v.get("scenarioId")),
            ))
        return ScenarioSweepResult(
            ontology=str(d.get("ontology", "")),
            ontology_version=_int(d.get("ontologyVersion")),
            action_type=str(d.get("actionType", "")),
            ephemeral=bool(d.get("ephemeral", True)),
            total_variants=_int(d.get("totalVariants")),
            valid_variants=_int(d.get("validVariants")),
            metrics=metric_specs,
            variants=variants,
            base_scenario_id=_str(d.get("baseScenarioId")),
        )

    def materialize_sweep(self, action_type: str, parameters: JSONObject,
                          name: str = "", description: str = "",
                          base_scenario_id: str = "", visibility: str = "") -> ScenarioDetail:
        """Promotes one ephemeral sweep parameter combination into a persisted OPEN Scenario."""
        body: JSONObject = {"actionType": action_type, "parameters": dict(parameters)}
        if name:
            body["name"] = name
        if description:
            body["description"] = description
        if base_scenario_id:
            body["baseScenarioId"] = base_scenario_id
        if visibility:
            body["visibility"] = visibility
        sc = self._t.request("action", "POST", "/scenarios/sweep/materialize", body)
        ed = _dict(sc.get("summary") or sc.get("edits"))
        actions = [
            ScenarioActionEntry(
                seq=_int(a.get("seq")),
                action_type=str(a.get("actionType", "")),
                actor=str(a.get("actorId") or a.get("actor") or ""),
                recorded_at=str(a.get("createdAt") or a.get("recordedAt") or ""),
                parameters=_dict(a.get("parameters")),
            )
            for a in (_dict(x) for x in _list(sc.get("steps") or sc.get("actions")))
        ]
        return ScenarioDetail(
            scenario=_scenario(sc),
            edits=_edit_summary(ed),
            actions=actions,
        )


def _approval_request(d: Mapping[str, Any]) -> ApprovalRequest:
    decisions = [
        ApprovalDecision(
            request_id=str(x.get("requestId", "")),
            stage_index=_int(x.get("stageIndex")),
            approver_id=str(x.get("approverId", "")),
            decision=str(x.get("decision", "")),
            created_at=str(x.get("createdAt", "")),
            id=_int(x.get("id")) if x.get("id") is not None else None,
            approver_name=_str(x.get("approverName")),
            comment=_str(x.get("comment")),
        )
        for x in (_dict(y) for y in _list(d.get("decisions")))
    ]
    bvers: Dict[str, int] = {str(k): _int(v) for k, v in _dict(d.get("baselineVersions")).items()}
    return ApprovalRequest(
        id=str(d.get("id", "")),
        rid=str(d.get("rid", "")),
        org_id=str(d.get("orgId", "")),
        ontology=str(d.get("ontology", "")),
        ontology_version=_int(d.get("ontologyVersion")),
        action_type=str(d.get("actionType", "")),
        status=str(d.get("status", "")),
        current_stage=_int(d.get("currentStage")),
        stages=[_dict(s) for s in _list(d.get("stages"))],
        parameters=_dict(d.get("parameters")),
        actor=_dict(d.get("actor")),
        created_at=str(d.get("createdAt", "")),
        updated_at=str(d.get("updatedAt", "")),
        decisions=decisions,
        baseline_versions=bvers,
        summary=_str(d.get("summary")),
        applied_action_rid=_str(d.get("appliedActionRid")),
        error_message=_str(d.get("errorMessage")),
        expires_at=_str(d.get("expiresAt")),
    )


class ApprovalsAPI:
    """Client operations for multi-stage governed Action approvals (/approvals)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def list(self, *, status: Optional[str] = None, action_type: Optional[str] = None) -> List[ApprovalRequest]:
        params: Dict[str, str] = {}
        if status:
            params["status"] = status
        if action_type:
            params["actionType"] = action_type
        q = "?" + urllib.parse.urlencode(params) if params else ""
        d = self._t.request("action", "GET", "/approvals" + q)
        return [_approval_request(_dict(x)) for x in _list(d.get("approvals"))]

    def get(self, approval_id: str) -> ApprovalRequest:
        return _approval_request(self._t.request("action", "GET", "/approvals/" + _q(approval_id)))

    def approve(self, approval_id: str, comment: Optional[str] = None) -> ApprovalDecisionResult:
        d = self._t.request("action", "POST", "/approvals/" + _q(approval_id) + "/approve", {"comment": comment or ""})
        ar = d.get("applyResult")
        return ApprovalDecisionResult(
            request=_approval_request(_dict(d.get("request"))),
            apply_result=_action_result(_dict(ar)) if isinstance(ar, dict) else None,
        )

    def reject(self, approval_id: str, comment: Optional[str] = None) -> ApprovalDecisionResult:
        d = self._t.request("action", "POST", "/approvals/" + _q(approval_id) + "/reject", {"comment": comment or ""})
        ar = d.get("applyResult")
        return ApprovalDecisionResult(
            request=_approval_request(_dict(d.get("request"))),
            apply_result=_action_result(_dict(ar)) if isinstance(ar, dict) else None,
        )


def _attachment(d: Mapping[str, Any]) -> Attachment:
    return Attachment(
        attachment_id=str(d.get("attachmentId", "")),
        ontology=str(d.get("ontology", "")),
        filename=str(d.get("filename", "")),
        content_type=str(d.get("contentType", "")),
        size_bytes=_int(d.get("sizeBytes")),
        sha256=str(d.get("sha256", "")),
        status=str(d.get("status", "")),
        uploaded_by=str(d.get("uploadedBy", "")),
        created_at=str(d.get("createdAt", "")),
        object_type=_str(d.get("objectType")),
        object_pk=_str(d.get("objectPk")),
        property=_str(d.get("property")),
        expires_at=_str(d.get("expiresAt")),
    )


class AttachmentsAPI:
    """Client operations for two-phase S3 Attachments (/attachments)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def upload(self, data: bytes, filename: Optional[str] = None,
               content_type: str = "application/octet-stream") -> Attachment:
        h: Dict[str, str] = {"Content-Type": content_type}
        if filename:
            h["X-Attachment-Filename"] = filename
        return _attachment(self._t.request_bytes("query", "POST", "/attachments/upload", data, h))

    def get(self, attachment_id: str) -> Attachment:
        return _attachment(self._t.request("query", "GET", "/attachments/" + _q(attachment_id)))

    def download(self, attachment_id: str) -> AttachmentDownload:
        d = self._t.request("query", "GET", "/attachments/" + _q(attachment_id) + "/download")
        return AttachmentDownload(
            attachment_id=str(d.get("attachmentId", "")),
            filename=str(d.get("filename", "")),
            content_type=str(d.get("contentType", "")),
            size_bytes=_int(d.get("sizeBytes")),
            download_url=str(d.get("downloadUrl", "")),
            expires_at=str(d.get("expiresAt", "")),
        )


def _objects_context(t: Transport, seeds: Sequence[Union[ObjectRef, JSONObject]], max_hops: Optional[int] = None,
                     max_tokens: Optional[int] = None, max_objects: Optional[int] = None,
                     include_logs: Optional[bool] = None, include_attachments: Optional[bool] = None,
                     ontology_version: Optional[int] = None) -> ContextResult:
    body: JSONObject = {"seeds": [_unwrap_param(s) for s in seeds]}
    if max_hops is not None:
        body["maxHops"] = max_hops
    if max_tokens is not None:
        body["maxTokens"] = max_tokens
    if max_objects is not None:
        body["maxObjects"] = max_objects
    if include_logs is not None:
        body["includeLogs"] = include_logs
    if include_attachments is not None:
        body["includeAttachments"] = include_attachments
    if ontology_version is not None:
        body["ontologyVersion"] = ontology_version
    d = t.request("query", "POST", "/objects/context", body)
    return ContextResult(
        nodes=[_dict(x) for x in _list(d.get("nodes"))],
        edges=[_dict(x) for x in _list(d.get("edges"))],
        citations=[
            ContextCitation(
                rid=str(c.get("rid", "")),
                type=str(c.get("type", "")),
                pk=str(c.get("pk", "")),
                hop=_int(c.get("hop")),
                title=_str(c.get("title")),
            )
            for c in (_dict(x) for x in _list(d.get("citations")))
        ],
        markdown=str(d.get("markdown", "")),
        used_tokens=_int(d.get("usedTokens")),
        max_tokens=_int(d.get("maxTokens")),
        truncated=bool(d.get("truncated", False)),
        ontology_version=_int(d.get("ontologyVersion")),
    )


class CipherAPI:
    """Client operations for audited Cipher property decryption (/objects/{type}/{pk}/cipher/{prop}/decrypt)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def decrypt(self, object_type: str, pk: str, prop: str, justification: str, *,
                ontology_version: Optional[int] = None) -> CipherDecryptResult:
        """Audited single-property decryption; requires a non-empty checkpoint justification."""
        trimmed = justification.strip()
        if not trimmed:
            raise ValueError("justification is required for audited cipher decryption")
        q = "?ontologyVersion=" + str(ontology_version) if ontology_version is not None else ""
        path = "/objects/" + _q(object_type, pk, "cipher", prop, "decrypt") + q
        d = self._t.request(
            "query",
            "POST",
            path,
            {"justification": trimmed},
            {"X-Checkpoint-Justification": trimmed},
        )
        return CipherDecryptResult(
            object_type=str(d.get("objectType", object_type)),
            pk=str(d.get("pk", pk)),
            property=str(d.get("property", prop)),
            channel=str(d.get("channel", "")),
            value=d.get("value"),
            audit_event_id=str(d.get("auditEventId", "")),
            masked_value=_str(d.get("maskedValue")),
        )


class ScheduledActionsAPI:
    """Client operations for deferred scheduled actions (/scheduled-actions)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def list(self, *, status: Optional[str] = None, limit: Optional[int] = None) -> List[ScheduledAction]:
        params: Dict[str, str] = {}
        if status:
            params["status"] = status
        if limit is not None:
            params["limit"] = str(limit)
        q = "?" + urllib.parse.urlencode(params) if params else ""
        d = self._t.request("action", "GET", "/scheduled-actions" + q)
        return [_scheduled_action(_dict(x)) for x in _list(d.get("scheduledActions"))]

    def cancel(self, scheduled_action_id: str, reason: Optional[str] = None) -> ScheduledAction:
        body: JSONObject = {"reason": reason} if reason else {}
        d = self._t.request("action", "POST", "/scheduled-actions/" + _q(scheduled_action_id) + "/cancel", body)
        return _scheduled_action(d)


class SecurityAPI:
    """Client operations for zero-side-channel seven-layer security diagnosis (/security/explain)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def explain(self, *, object_type: str, pk: str, user_id: Optional[str] = None,
                action_type: Optional[str] = None, ontology_version: Optional[int] = None) -> SecurityExplainResult:
        body: JSONObject = {"objectType": object_type, "pk": pk}
        if user_id:
            body["userId"] = user_id
        if action_type:
            body["actionType"] = action_type
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/security/explain", body)
        layers = [
            SecurityExplainLayer(
                layer=str(x.get("layer", "")),
                name=str(x.get("name", "")),
                status=str(x.get("status", "")),
                summary=str(x.get("summary", "")),
                remediation=_str(x.get("remediation")),
                details=_dict(x.get("details")),
            )
            for x in (_dict(i) for i in _list(d.get("layers")))
        ]
        props = [
            SecurityExplainProperty(
                property=str(x.get("property", "")),
                status=str(x.get("status", "")),
                sensitivity=_str(x.get("sensitivity")),
                required_markings=tuple(str(m) for m in _list(x.get("requiredMarkings"))),
                missing_markings=tuple(str(m) for m in _list(x.get("missingMarkings"))),
                visible_to_relation=_str(x.get("visibleToRelation")),
                unlocked_by_relation=bool(x.get("unlockedByRelation", False)),
                cipher_channel=_str(x.get("cipherChannel")),
                can_encrypt=bool(x.get("canEncrypt", False)),
                can_decrypt=bool(x.get("canDecrypt", False)),
                reason=_str(x.get("reason")),
                remediation=_str(x.get("remediation")),
            )
            for x in (_dict(i) for i in _list(d.get("properties")))
        ]
        acts = [
            SecurityExplainAction(
                action_type=str(x.get("actionType", "")),
                allowed=bool(x.get("allowed", False)),
                permission_ok=bool(x.get("permissionOk", False)),
                write_policy_ok=bool(x.get("writePolicyOk", False)),
                state_machine_ok=bool(x.get("stateMachineOk", False)),
                cipher_encrypt_ok=bool(x.get("cipherEncryptOk", False)),
                required_relation=_str(x.get("requiredRelation")),
                current_state=_str(x.get("currentState")),
                allowed_targets=tuple(str(t) for t in _list(x.get("allowedTargets"))),
                reasons=tuple(str(r) for r in _list(x.get("reasons"))),
                remediation=_str(x.get("remediation")),
            )
            for x in (_dict(i) for i in _list(d.get("actions")))
        ]
        return SecurityExplainResult(
            mode=str(d.get("mode", "")),
            ontology=str(d.get("ontology", "")),
            ontology_version=_int(d.get("ontologyVersion")),
            org_id=str(d.get("orgId", "")),
            subject_user_id=str(d.get("subjectUserId", "")),
            object_type=str(d.get("objectType", object_type)),
            pk=str(d.get("pk", pk)),
            object_exists=bool(d.get("objectExists", False)),
            visible=bool(d.get("visible", False)),
            layers=layers,
            properties=props,
            actions=acts,
            subject_groups=tuple(str(g) for g in _list(d.get("subjectGroups"))),
            subject_roles=tuple(str(r) for r in _list(d.get("subjectRoles"))),
            subject_clearance=_str(d.get("subjectClearance")),
            subject_markings=tuple(str(m) for m in _list(d.get("subjectMarkings"))),
        )


class ProcessAPI:
    """Client operations for SQL-pushed state-machine & interlinked process mining (/process/analyze)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def analyze(self, *, object_type: Optional[str] = None,
                object_set: Optional[Union[ObjectSetExpr, JSONObject]] = None,
                where: Optional[Union[Where[Any], JSONObject]] = None,
                state_property: Optional[str] = None,
                stages: Optional[Sequence[Union[ProcessStageSpec, JSONObject]]] = None,
                root_cause_dimensions: Optional[Sequence[str]] = None,
                from_time: Optional[str] = None,
                to_time: Optional[str] = None,
                sla_threshold_seconds: Optional[float] = None,
                top_variants: Optional[int] = None,
                max_cases: Optional[int] = None,
                max_events: Optional[int] = None,
                terminal_states: Optional[Sequence[str]] = None,
                ontology_version: Optional[int] = None) -> ProcessAnalyzeResponse:
        body: JSONObject = {}
        if object_type:
            body["objectType"] = object_type
        if object_set is not None:
            body["objectSet"] = _unwrap_object_set(object_set)
        if where is not None:
            body["where"] = where.to_json() if isinstance(where, Where) else dict(where)
        if state_property:
            body["stateProperty"] = state_property
        if stages:
            body["stages"] = [st.to_json() if isinstance(st, ProcessStageSpec) else dict(st) for st in stages]
        if root_cause_dimensions:
            body["rootCauseDimensions"] = list(root_cause_dimensions)
        if from_time:
            body["from"] = from_time
        if to_time:
            body["to"] = to_time
        if sla_threshold_seconds is not None:
            body["slaThresholdSeconds"] = sla_threshold_seconds
        if top_variants is not None:
            body["topVariants"] = top_variants
        if max_cases is not None:
            body["maxCases"] = max_cases
        if max_events is not None:
            body["maxEvents"] = max_events
        if terminal_states is not None:
            body["terminalStates"] = list(terminal_states)
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/process/analyze", body)
        nodes = [
            ProcessFlowNode(
                state=str(n.get("state", "")),
                entered_count=_int(n.get("enteredCount")),
                current_wip_count=_int(n.get("currentWipCount")),
                avg_dwell_seconds=_float(n.get("avgDwellSeconds")),
                p50_dwell_seconds=_float(n.get("p50DwellSeconds")),
                p90_dwell_seconds=_float(n.get("p90DwellSeconds")),
                p95_dwell_seconds=_float(n.get("p95DwellSeconds")),
                sla_breach_count=_int(n.get("slaBreachCount")),
                sla_breach_rate=_float(n.get("slaBreachRate")),
                is_terminal=bool(n.get("isTerminal", False)),
            )
            for n in (_dict(x) for x in _list(d.get("nodes")))
        ]
        edges = [
            ProcessFlowEdge(
                from_state=str(e.get("fromState", "")),
                to_state=str(e.get("toState", "")),
                count=_int(e.get("count")),
                ratio=_float(e.get("ratio")),
                median_transition_seconds=_float(e.get("medianTransitionSeconds")),
                is_rework=bool(e.get("isRework", False)),
                is_cross_object=bool(e.get("isCrossObject", False)),
            )
            for e in (_dict(x) for x in _list(d.get("edges")))
        ]
        variants = [
            ProcessFlowVariant(
                path=tuple(str(s) for s in _list(v.get("path"))),
                case_count=_int(v.get("caseCount")),
                share=_float(v.get("share")),
                median_end_to_end_seconds=_float(v.get("medianEndToEndSeconds")),
                sample_pks=tuple(str(pk) for pk in _list(v.get("samplePks"))),
            )
            for v in (_dict(x) for x in _list(d.get("topVariants")))
        ]
        funnel = [
            ProcessStageFunnelStep(
                stage_index=_int(f.get("stageIndex")),
                object_type=str(f.get("objectType", "")),
                state_property=_str(f.get("stateProperty")),
                link_from_prev=_str(f.get("linkFromPrev")),
                reached_cases=_int(f.get("reachedCases")),
                conversion_from_start=_float(f.get("conversionFromStart")),
                conversion_from_prev=_float(f.get("conversionFromPrev")),
                median_handoff_wait_seconds=_float(f.get("medianHandoffWaitSeconds")),
                p90_handoff_wait_seconds=_float(f.get("p90HandoffWaitSeconds")),
                p95_handoff_wait_seconds=_float(f.get("p95HandoffWaitSeconds")),
                median_stage_dwell_seconds=_float(f.get("medianStageDwellSeconds")),
            )
            for f in (_dict(x) for x in _list(d.get("stageFunnel")))
        ]
        attributions = [
            ProcessRootCauseAttribution(
                dimension=str(a.get("dimension", "")),
                value=str(a.get("value", "")),
                support_count=_int(a.get("supportCount")),
                support_share=_float(a.get("supportShare")),
                violated_count=_int(a.get("violatedCount")),
                violation_rate=_float(a.get("violationRate")),
                baseline_violation_rate=_float(a.get("baselineViolationRate")),
                lift_ratio=_float(a.get("liftRatio")),
                median_cycle_seconds=_float(a.get("medianCycleSeconds")),
            )
            for a in (_dict(x) for x in _list(d.get("rootCauseAttributions")))
        ]
        sm = _dict(d.get("summary"))
        summary = ProcessFlowSummary(
            total_cases=_int(sm.get("totalCases")),
            total_transitions=_int(sm.get("totalTransitions")),
            rework_rate=_float(sm.get("reworkRate")),
            median_cycle_seconds=_float(sm.get("medianCycleSeconds")),
            scenario_id=_str(sm.get("scenarioId")),
            p50_cycle_seconds=_float(sm.get("p50CycleSeconds")),
            p90_cycle_seconds=_float(sm.get("p90CycleSeconds")),
            p95_cycle_seconds=_float(sm.get("p95CycleSeconds")),
            violated_cases=_int(sm.get("violatedCases")),
            violation_rate=_float(sm.get("violationRate")),
        )
        return ProcessAnalyzeResponse(
            object_type=str(d.get("objectType", object_type or "")),
            state_property=str(d.get("stateProperty", state_property or "")),
            from_time=str(d.get("from", "")),
            to_time=str(d.get("to", "")),
            nodes=nodes,
            edges=edges,
            top_variants=variants,
            summary=summary,
            ontology_version=_int(d.get("ontologyVersion")),
            visibility=str(d.get("visibility", "")),
            sla_threshold_seconds=_float(d.get("slaThresholdSeconds")),
            stage_funnel=funnel,
            root_cause_attributions=attributions,
        )


class EntityResolutionAPI:
    """Client operations for scalable master-data entity resolution triage and survivorship merge preview."""

    def __init__(self, transport: Transport) -> None:
        self._t = transport

    def scan(
        self,
        object_type: str,
        *,
        max_objects: Optional[int] = None,
        min_score: Optional[float] = None,
        ontology_version: Optional[int] = None,
    ) -> DuplicateScanResult:
        body: JSONObject = {}
        if max_objects is not None:
            body["maxObjects"] = max_objects
        if min_score is not None:
            body["minScore"] = min_score
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = _dict(self._t.request("query", "POST", f"/objects/{urllib.parse.quote(object_type, safe="")}/duplicates/scan", body))
        return DuplicateScanResult(
            object_type=str(d.get("objectType", object_type)),
            ontology_version=_int(d.get("ontologyVersion")),
            threshold=_float(d.get("threshold")),
            scanned_objects=_int(d.get("scannedObjects")),
            candidate_pairs_evaluated=_int(d.get("candidatePairsEvaluated")),
            matched_pairs=_int(d.get("matchedPairs")),
            newly_created=_int(d.get("newlyCreated")),
            updated_pending=_int(d.get("updatedPending")),
            reactivated=_int(d.get("reactivated")),
            suppressed_dismissed=_int(d.get("suppressedDismissed")),
            skipped_merged=_int(d.get("skippedMerged")),
            pruned_stale=_int(d.get("prunedStale")),
            truncated=bool(d.get("truncated", False)),
        )

    def list_candidates(
        self,
        object_type: str,
        *,
        status: Optional[str] = None,
        min_score: Optional[float] = None,
        limit: Optional[int] = None,
        offset: Optional[int] = None,
        ontology_version: Optional[int] = None,
    ) -> DuplicateCandidateListResult:
        qs: Dict[str, str] = {}
        if status:
            qs["status"] = status
        if min_score is not None:
            qs["minScore"] = str(min_score)
        if limit is not None:
            qs["limit"] = str(limit)
        if offset is not None:
            qs["offset"] = str(offset)
        if ontology_version is not None:
            qs["ontologyVersion"] = str(ontology_version)
        suffix = f"?{urllib.parse.urlencode(qs)}" if qs else ""
        d = _dict(self._t.request("query", "GET", f"/objects/{urllib.parse.quote(object_type, safe="")}/duplicates/candidates{suffix}"))
        cands: List[DuplicateCandidateRecord] = []
        for raw in _list(d.get("candidates")):
            c = _dict(raw)
            fs = [
                DuplicateFieldScore(
                    property=str(f.get("property", "")),
                    matcher=str(f.get("matcher", "")),
                    weight=_float(f.get("weight")),
                    score=_float(f.get("score")),
                    left_value=f.get("leftValue"),
                    right_value=f.get("rightValue"),
                )
                for f in (_dict(x) for x in _list(c.get("fieldScores")))
            ]
            cands.append(
                DuplicateCandidateRecord(
                    left=_dict(c.get("left")),
                    right=_dict(c.get("right")),
                    score=_float(c.get("score")),
                    field_scores=fs,
                    status=str(c.get("status", "")),
                    pair_fingerprint=str(c.get("pairFingerprint", "")),
                    decided_by=str(c.get("decidedBy", "")),
                    decided_at=_str(c.get("decidedAt")),
                    decision_reason=str(c.get("decisionReason", "")),
                    merge_id=str(c.get("mergeId", "")),
                    scanned_at=str(c.get("scannedAt", "")),
                    updated_at=str(c.get("updatedAt", "")),
                )
            )
        raw_next = d.get("nextOffset")
        next_off = int(raw_next) if isinstance(raw_next, (int, float)) and not isinstance(raw_next, bool) else None
        return DuplicateCandidateListResult(
            object_type=str(d.get("objectType", object_type)),
            ontology_version=_int(d.get("ontologyVersion")),
            status=str(d.get("status", "")),
            candidates=cands,
            next_offset=next_off,
        )

    def dismiss_candidate(
        self,
        object_type: str,
        left_pk: str,
        right_pk: str,
        *,
        reason: Optional[str] = None,
        ontology_version: Optional[int] = None,
    ) -> DismissDuplicateCandidateResult:
        body: JSONObject = {"leftPk": left_pk, "rightPk": right_pk}
        if reason is not None:
            body["reason"] = reason
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = _dict(self._t.request("query", "POST", f"/objects/{urllib.parse.quote(object_type, safe="")}/duplicates/candidates/dismiss", body))
        return DismissDuplicateCandidateResult(
            object_type=str(d.get("objectType", object_type)),
            ontology_version=_int(d.get("ontologyVersion")),
            left_pk=str(d.get("leftPk", left_pk)),
            right_pk=str(d.get("rightPk", right_pk)),
            status=str(d.get("status", "")),
            pair_fingerprint=str(d.get("pairFingerprint", "")),
            decided_by=str(d.get("decidedBy", "")),
            decided_at=_str(d.get("decidedAt")),
            decision_reason=str(d.get("decisionReason", "")),
        )

    def preview_merge(
        self,
        object_type: str,
        target_pk: str,
        source_pks: Sequence[str],
        *,
        field_resolutions: Optional[Mapping[str, Any]] = None,
        field_winners: Optional[Mapping[str, str]] = None,
        ontology_version: Optional[int] = None,
    ) -> DuplicateMergePreviewResult:
        body: JSONObject = {"targetPk": target_pk, "sourcePks": list(source_pks)}
        if field_resolutions is not None:
            body["fieldResolutions"] = dict(field_resolutions)
        if field_winners is not None:
            body["fieldWinners"] = dict(field_winners)
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = _dict(self._t.request("query", "POST", f"/objects/{urllib.parse.quote(object_type, safe="")}/duplicates/preview-merge", body))
        fields = [
            MergePreviewField(
                property=str(f.get("property", "")),
                strategy=str(f.get("strategy", "")),
                winner_pk=str(f.get("winnerPk", "")),
                resolved_value=f.get("resolvedValue"),
                explanation=str(f.get("explanation", "")),
                source_id=str(f.get("sourceId", "")),
                cipher=bool(f.get("cipher", False)),
                redacted=bool(f.get("redacted", False)),
            )
            for f in (_dict(x) for x in _list(d.get("fields")))
        ]
        return DuplicateMergePreviewResult(
            object_type=str(d.get("objectType", object_type)),
            ontology_version=_int(d.get("ontologyVersion")),
            target=_dict(d.get("target")),
            sources=[_dict(x) for x in _list(d.get("sources"))],
            fields=fields,
            merged_markings=tuple(str(m) for m in _list(d.get("mergedMarkings"))),
            warnings=tuple(str(w) for w in _list(d.get("warnings"))),
        )


def _graph_path_node(d: Mapping[str, Any]) -> GraphPathNode:
    props = d.get("properties")
    return GraphPathNode(
        object_type=str(d.get("objectType", "")),
        pk=str(d.get("pk", "")),
        title=str(d.get("title", "")),
        properties=_dict(props) if isinstance(props, dict) else None,
        redacted=tuple(str(r) for r in _list(d.get("__redacted"))),
        markings=tuple(str(m) for m in _list(d.get("markings"))),
    )


def _graph_path_edge(d: Mapping[str, Any]) -> GraphPathEdge:
    return GraphPathEdge(
        from_object_type=str(d.get("fromObjectType", "")),
        from_pk=str(d.get("fromPk", "")),
        to_object_type=str(d.get("toObjectType", "")),
        to_pk=str(d.get("toPk", "")),
        link_type=str(d.get("linkType", "")),
        nav_name=str(d.get("navName", "")),
    )


class GraphAPI:
    """Client operations for security-trimmed graph topology analytics, motif matching, and shortest paths (/graph/*)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def analytics(
        self,
        *,
        seeds: Optional[Sequence[Union[GraphNodeRef, JSONObject]]] = None,
        object_set: Optional[Union[ObjectSetExpr, JSONObject]] = None,
        link_types: Optional[Sequence[str]] = None,
        max_hops: Optional[int] = None,
        max_nodes: Optional[int] = None,
        max_edges: Optional[int] = None,
        algorithms: Optional[Sequence[str]] = None,
        directed: Optional[bool] = None,
        damping_factor: Optional[float] = None,
        scenario_id: Optional[str] = None,
        compare_baseline: Optional[bool] = None,
        include_edges: Optional[bool] = None,
        ontology_version: Optional[int] = None,
    ) -> GraphAnalyticsResult:
        body: JSONObject = {}
        if seeds:
            body["seeds"] = [s.to_json() if isinstance(s, GraphNodeRef) else dict(s) for s in seeds]
        if object_set is not None:
            body["objectSet"] = _unwrap_object_set(object_set)
        if link_types:
            body["linkTypes"] = list(link_types)
        if max_hops is not None:
            body["maxHops"] = max_hops
        if max_nodes is not None:
            body["maxNodes"] = max_nodes
        if max_edges is not None:
            body["maxEdges"] = max_edges
        if algorithms:
            body["algorithms"] = list(algorithms)
        if directed is not None:
            body["directed"] = directed
        if damping_factor is not None:
            body["dampingFactor"] = damping_factor
        if scenario_id:
            body["scenarioId"] = scenario_id
        if compare_baseline is not None:
            body["compareBaseline"] = compare_baseline
        if include_edges is not None:
            body["includeEdges"] = include_edges
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/graph/analytics", body)
        nodes: List[GraphNodeMetrics] = []
        for n in (_dict(x) for x in _list(d.get("nodes"))):
            dd = n.get("degreeDelta")
            prd = n.get("pageRankDelta")
            btd = n.get("betweennessDelta")
            bcid = n.get("baselineComponentId")
            nodes.append(GraphNodeMetrics(
                object_type=str(n.get("objectType", "")),
                pk=str(n.get("pk", "")),
                title=str(n.get("title", "")),
                hop=_int(n.get("hop")),
                in_degree=_int(n.get("inDegree")),
                out_degree=_int(n.get("outDegree")),
                total_degree=_int(n.get("totalDegree")),
                degree_delta=_int(dd) if isinstance(dd, int) and not isinstance(dd, bool) else None,
                page_rank=_float(n.get("pageRank")),
                page_rank_delta=_float(prd) if isinstance(prd, (int, float)) and not isinstance(prd, bool) else None,
                betweenness=_float(n.get("betweenness")),
                betweenness_delta=_float(btd) if isinstance(btd, (int, float)) and not isinstance(btd, bool) else None,
                component_id=_int(n.get("componentId")),
                component_size=_int(n.get("componentSize")),
                baseline_component_id=_int(bcid) if isinstance(bcid, int) and not isinstance(bcid, bool) else None,
            ))
        comps = [
            GraphComponentSummary(
                component_id=_int(c.get("componentId")),
                size=_int(c.get("size")),
                sample_nodes=[
                    GraphNodeRef(object_type=str(sn.get("objectType", "")), pk=str(sn.get("pk", "")))
                    for sn in (_dict(y) for y in _list(c.get("sampleNodes")))
                ],
            )
            for c in (_dict(x) for x in _list(d.get("components")))
        ]
        removed = [
            GraphNodeRef(object_type=str(rn.get("objectType", "")), pk=str(rn.get("pk", "")))
            for rn in (_dict(x) for x in _list(d.get("removedNodes")))
        ]
        edges = [_graph_path_edge(_dict(x)) for x in _list(d.get("edges"))]
        bcc = d.get("baselineComponentCount")
        csd = d.get("componentSplitDelta")
        return GraphAnalyticsResult(
            ontology_version=_int(d.get("ontologyVersion")),
            scenario_id=_str(d.get("scenarioId")),
            algorithms=tuple(str(a) for a in _list(d.get("algorithms"))),
            node_count=_int(d.get("nodeCount")),
            edge_count=_int(d.get("edgeCount")),
            component_count=_int(d.get("componentCount")),
            baseline_component_count=_int(bcc) if isinstance(bcc, int) and not isinstance(bcc, bool) else None,
            component_split_delta=_int(csd) if isinstance(csd, int) and not isinstance(csd, bool) else None,
            removed_nodes=removed,
            nodes=nodes,
            components=comps,
            edges=edges,
        )

    def motifs(
        self,
        hops: Sequence[Union[GraphMotifHop, JSONObject]],
        *,
        seeds: Optional[Sequence[Union[GraphNodeRef, JSONObject]]] = None,
        object_set: Optional[Union[ObjectSetExpr, JSONObject]] = None,
        start_where: Optional[Union[Where[Any], JSONObject]] = None,
        allow_cycles: Optional[bool] = None,
        limit: Optional[int] = None,
        max_nodes: Optional[int] = None,
        max_edges: Optional[int] = None,
        scenario_id: Optional[str] = None,
        ontology_version: Optional[int] = None,
    ) -> GraphMotifResult:
        body: JSONObject = {
            "hops": [h.to_json() if isinstance(h, GraphMotifHop) else dict(h) for h in hops],
        }
        if seeds:
            body["seeds"] = [s.to_json() if isinstance(s, GraphNodeRef) else dict(s) for s in seeds]
        if object_set is not None:
            body["objectSet"] = _unwrap_object_set(object_set)
        if start_where is not None:
            body["startWhere"] = start_where.to_json() if isinstance(start_where, Where) else dict(start_where)
        if allow_cycles is not None:
            body["allowCycles"] = allow_cycles
        if limit is not None:
            body["limit"] = limit
        if max_nodes is not None:
            body["maxNodes"] = max_nodes
        if max_edges is not None:
            body["maxEdges"] = max_edges
        if scenario_id:
            body["scenarioId"] = scenario_id
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/graph/motifs", body)
        paths = [
            GraphMotifMatch(
                nodes=[_graph_path_node(_dict(n)) for n in _list(p.get("nodes"))],
                edges=[_graph_path_edge(_dict(e)) for e in _list(p.get("edges"))],
            )
            for p in (_dict(x) for x in _list(d.get("paths")))
        ]
        return GraphMotifResult(
            ontology_version=_int(d.get("ontologyVersion")),
            scenario_id=_str(d.get("scenarioId")),
            match_count=_int(d.get("matchCount")),
            truncated=bool(d.get("truncated", False)),
            explored_nodes=_int(d.get("exploredNodes")),
            explored_edges=_int(d.get("exploredEdges")),
            paths=paths,
        )

    def shortest_path(
        self,
        from_node: Union[GraphNodeRef, JSONObject],
        to_node: Union[GraphNodeRef, JSONObject],
        *,
        max_hops: Optional[int] = None,
        max_visited: Optional[int] = None,
        link_types: Optional[Sequence[str]] = None,
        as_of: Optional[str] = None,
        ontology_version: Optional[int] = None,
    ) -> ShortestPathResult:
        body: JSONObject = {
            "from": from_node.to_json() if isinstance(from_node, GraphNodeRef) else dict(from_node),
            "to": to_node.to_json() if isinstance(to_node, GraphNodeRef) else dict(to_node),
        }
        if max_hops is not None:
            body["maxHops"] = max_hops
        if max_visited is not None:
            body["maxVisited"] = max_visited
        if link_types:
            body["linkTypes"] = list(link_types)
        if as_of:
            body["asOf"] = as_of
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/graph/shortestPath", body)
        return ShortestPathResult(
            found=bool(d.get("found", False)),
            hops=_int(d.get("hops")),
            visited_count=_int(d.get("visitedCount")),
            path=[_graph_path_node(_dict(n)) for n in _list(d.get("path"))],
            edges=[_graph_path_edge(_dict(e)) for e in _list(d.get("edges"))],
            as_of=_str(d.get("asOf")),
            ontology_version=_int(d.get("ontologyVersion")),
        )


def batch_ref(step_id: str, field: Optional[str] = None) -> str:
    """Formats a symbolic cross-step reference token ({{$batch.<step_id>}} or {{$batch.<step_id>.<field>}})."""
    if field:
        return "{{$batch." + step_id + "." + field + "}}"
    return "{{$batch." + step_id + "}}"


class ReportsAPI:
    """Client operations for parameterized Live Reports and watermarked dossier generation (/reports/*)."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def render(self, report_id: str, *, parameters: Optional[Mapping[str, Any]] = None,
               scenario_id: Optional[str] = None) -> JSONObject:
        body: JSONObject = {}
        if parameters:
            body["parameters"] = dict(parameters)
        hdrs = {"X-Onto-Scenario": scenario_id} if scenario_id else None
        return self._t.request("query", "POST", "/reports/" + _q(report_id) + "/render", body, hdrs)

    def generate_dossiers(self, report_id: str, req: Mapping[str, Any]) -> JSONObject:
        return self._t.request("query", "POST", "/reports/" + _q(report_id) + "/generate-dossiers", dict(req))


@dataclass(frozen=True)
class CloudEventEnvelope:
    specversion: str
    id: str
    source: str
    type: str
    subject: str
    time: str
    datacontenttype: str
    outbox_id: int
    event_type: str
    data: JSONObject


@dataclass(frozen=True)
class EventSubscriptionPullResponse:
    ontology: str
    subscription: str
    consumer_group: str
    start_cursor: int
    next_cursor: int
    acked_cursor: int
    has_more: bool
    events: List[CloudEventEnvelope]


@dataclass(frozen=True)
class EventSubscriptionConsumerCursor:
    org_id: str
    ontology: str
    subscription_name: str
    consumer_group: str
    last_outbox_id: int
    acked_by: Optional[str]
    delivered_count: int
    updated_at: str


def _cloud_event_envelope(d: JSONObject) -> CloudEventEnvelope:
    return CloudEventEnvelope(
        specversion=str(d.get("specversion", "1.0")),
        id=str(d.get("id", "")),
        source=str(d.get("source", "")),
        type=str(d.get("type", "")),
        subject=str(d.get("subject", "")),
        time=str(d.get("time", "")),
        datacontenttype=str(d.get("datacontenttype", "application/json")),
        outbox_id=_int(d.get("outboxId")),
        event_type=str(d.get("eventType", "")),
        data=_dict(d.get("data")),
    )


class EventSubscriptionsAPI:
    """Client operations for inbound EventSubscription CloudEvents 1.0 SSE and Pull/Ack consumer streams."""

    def __init__(self, t: Transport) -> None:
        self._t = t

    def pull(
        self,
        subscription_name: str,
        *,
        consumer_group: Optional[str] = None,
        after_outbox_id: Optional[int] = None,
        limit: Optional[int] = None,
    ) -> EventSubscriptionPullResponse:
        body: JSONObject = {}
        if consumer_group:
            body["consumerGroup"] = consumer_group
        if after_outbox_id is not None:
            body["afterOutboxId"] = after_outbox_id
        if limit is not None:
            body["limit"] = limit
        d = self._t.request("query", "POST", "/event-subscriptions/" + _q(subscription_name) + "/pull", body)
        return EventSubscriptionPullResponse(
            ontology=str(d.get("ontology", "")),
            subscription=str(d.get("subscription", "")),
            consumer_group=str(d.get("consumerGroup", "default")),
            start_cursor=_int(d.get("startCursor")),
            next_cursor=_int(d.get("nextCursor")),
            acked_cursor=_int(d.get("ackedCursor")),
            has_more=bool(d.get("hasMore", False)),
            events=[_cloud_event_envelope(_dict(x)) for x in _list(d.get("events"))],
        )

    def ack(
        self,
        subscription_name: str,
        last_outbox_id: int,
        *,
        consumer_group: str = "default",
        delivered_count: int = 0,
    ) -> EventSubscriptionConsumerCursor:
        body: JSONObject = {
            "consumerGroup": consumer_group,
            "lastOutboxId": last_outbox_id,
            "deliveredCount": delivered_count,
        }
        d = self._t.request("query", "POST", "/event-subscriptions/" + _q(subscription_name) + "/ack", body)
        return EventSubscriptionConsumerCursor(
            org_id=str(d.get("orgId", "")),
            ontology=str(d.get("ontology", "")),
            subscription_name=str(d.get("subscriptionName", "")),
            consumer_group=str(d.get("consumerGroup", consumer_group)),
            last_outbox_id=_int(d.get("lastOutboxId")),
            acked_by=_str(d.get("ackedBy")),
            delivered_count=_int(d.get("deliveredCount")),
            updated_at=str(d.get("updatedAt", "")),
        )

    def stream(
        self,
        subscription_name: str,
        *,
        consumer_group: Optional[str] = None,
        after_outbox_id: Optional[int] = None,
        last_event_id: Optional[str] = None,
        once: bool = False,
    ) -> Iterator[CloudEventEnvelope]:
        params: List[Tuple[str, str]] = []
        if consumer_group:
            params.append(("consumerGroup", consumer_group))
        if after_outbox_id is not None:
            params.append(("afterOutboxId", str(after_outbox_id)))
        if once:
            params.append(("once", "true"))
        qs = urllib.parse.urlencode(params)
        path = "/event-subscriptions/" + _q(subscription_name) + "/stream" + (("?" + qs) if qs else "")
        hdrs = {"Last-Event-ID": last_event_id} if last_event_id else None
        for _ev, _eid, data in self._t.stream_sse("query", "GET", path, None, hdrs):
            try:
                yield _cloud_event_envelope(_dict(json.loads(data)))
            except ValueError:
                continue
