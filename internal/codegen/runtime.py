import json
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass, field
from typing import (Any, Callable, Dict, Generic, Iterator, List, Literal, Mapping, Optional, Sequence,
                    Tuple, TypedDict, TypeVar, Union, cast, overload)

# ---------------------------------------------------------------------------
# Runtime (standard library only; Python 3.9+)
# ---------------------------------------------------------------------------

P = TypeVar("P")
O = TypeVar("O")
F = TypeVar("F", bound=str)
L = TypeVar("L", bound=str)

Scalar = Union[str, int, float, bool, None]
JSONObject = Dict[str, Any]


class GeoPoint(TypedDict):
    lat: float
    lon: float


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


class OrderBy(Generic[F]):
    __slots__ = ("field", "direction")

    def __init__(self, field: F, direction: str = "asc") -> None:
        self.field = field
        self.direction = direction

    def to_json(self) -> JSONObject:
        return {"field": self.field, "direction": self.direction}


class Metric(Generic[F]):
    __slots__ = ("op", "field", "name")

    def __init__(self, op: str, field: Optional[F] = None, name: Optional[str] = None) -> None:
        self.op = op
        self.field = field
        self.name = name

    def to_json(self) -> JSONObject:
        out: JSONObject = {"op": self.op}
        if self.field is not None:
            out["field"] = self.field
        if self.name is not None:
            out["name"] = self.name
        return out


@dataclass(frozen=True)
class OntologyObject(Generic[P]):
    """An object as returned by the query service. Hidden properties are None and listed in redacted."""

    type: str
    pk: str
    rid: str
    version: int
    properties: P
    redacted: Tuple[str, ...] = ()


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
    """One full-text, semantic or hybrid search result: the visible object plus its relevance score."""

    type: str
    pk: str
    rid: str
    version: int
    properties: P
    score: float
    redacted: Tuple[str, ...] = ()


@dataclass(frozen=True)
class SearchResultPage(Generic[P]):
    data: List[SearchHit[P]]
    ontology_version: int
    visibility: Optional[str] = None


@dataclass(frozen=True)
class AggregateGroup:
    group: JSONObject
    metrics: JSONObject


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
class ActionResult:
    status: str
    """VALID (validate), COMMITTED, WRITEBACK_PENDING, or SCENARIO_RECORDED."""
    ontology_version: int
    validation_result: str
    criteria: List[CriterionResult]
    edits: EditSummary
    action_rid: Optional[str] = None
    scenario_id: Optional[str] = None
    consistency_token: Optional[str] = None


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
    return OntologyObject(
        type=str(d.get("type", "")),
        pk=str(d.get("pk", "")),
        rid=str(d.get("rid", "")),
        version=_int(d.get("version")),
        properties=parse(_dict(d.get("properties"))),
        redacted=tuple(str(x) for x in _list(d.get("__redacted"))),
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
    return SearchHit(
        type=str(d.get("type", "")),
        pk=str(d.get("pk", "")),
        rid=str(d.get("rid", "")),
        version=_int(d.get("version")),
        properties=parse(_dict(d.get("properties"))),
        score=_float(d.get("score")),
        redacted=tuple(str(x) for x in _list(d.get("__redacted"))),
    )


def _search_page(d: Mapping[str, Any], parse: Callable[[Mapping[str, Any]], P]) -> SearchResultPage[P]:
    return SearchResultPage(
        data=[_search_hit(_dict(x), parse) for x in _list(d.get("data"))],
        ontology_version=_int(d.get("ontologyVersion")),
        visibility=_str(d.get("visibility")),
    )


def _edit_summary(e: Mapping[str, Any]) -> EditSummary:
    return EditSummary(
        created=[_ref(x) for x in _list(e.get("created"))],
        modified=[_ref(x) for x in _list(e.get("modified"))],
        deleted=[_ref(x) for x in _list(e.get("deleted"))],
        links=[LinkEdit(op=str(x.get("op", "")), link_type=str(x.get("linkType", "")), source=_ref(x.get("from")),
                        target=_ref(x.get("to"))) for x in (_dict(y) for y in _list(e.get("links")))],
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
    )


def _error(status: int, body: Any, text: str) -> OntologyError:
    d = _dict(body)
    return OntologyError(status, str(d.get("errorCode") or "HTTP_" + str(status)), str(d.get("message") or text), _dict(d.get("details")))


class Transport:
    """HTTP transport (urllib). token returns an OIDC access token for each request."""

    def __init__(self, ontology: str, query_url: str, action_url: Optional[str] = None,
                 token: Optional[Callable[[], str]] = None, headers: Optional[Mapping[str, str]] = None,
                 timeout: float = 30.0, scenario_id: Optional[str] = None) -> None:
        self.ontology = ontology
        self.query_url = query_url.rstrip("/")
        self.action_url = (action_url or query_url).rstrip("/")
        self.token = token
        self.headers: Dict[str, str] = dict(headers or {})
        self.timeout = timeout
        self.scenario_id = scenario_id

    def with_scenario(self, scenario_id: str) -> Transport:
        return Transport(
            self.ontology,
            self.query_url,
            self.action_url,
            self.token,
            self.headers,
            self.timeout,
            scenario_id,
        )

    def _send(self, service: str, method: str, path: str, data: Optional[bytes],
              headers: Optional[Mapping[str, str]]) -> JSONObject:
        base = self.action_url if service == "action" else self.query_url
        url = base + "/api/v1/ontologies/" + urllib.parse.quote(self.ontology, safe="") + path
        h: Dict[str, str] = {"Accept": "application/json"}
        h.update(self.headers)
        if self.scenario_id:
            h["X-Onto-Scenario"] = self.scenario_id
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


def _q(*parts: str) -> str:
    return "/".join(urllib.parse.quote(p, safe="") for p in parts)


class ObjectSet(Generic[P, F, L]):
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

    def find(self, pk: str) -> Optional[OntologyObject[P]]:
        """One object, or None when it is missing or not visible."""
        try:
            return self.get(pk)
        except OntologyError as e:
            if e.status == 404:
                return None
            raise

    def search(self, where: Optional[Where[F]] = None, order_by: Sequence[OrderBy[F]] = (),
               page_size: Optional[int] = None, page_token: Optional[str] = None,
               ontology_version: Optional[int] = None) -> Page[OntologyObject[P]]:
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
        return _page(self._t.request("query", "POST", self._path("search"), body), self._obj)

    def all(self, where: Optional[Where[F]] = None, order_by: Sequence[OrderBy[F]] = (),
            page_size: Optional[int] = None) -> Iterator[OntologyObject[P]]:
        """Iterates over every matching object, following page tokens."""
        token: Optional[str] = None
        while True:
            page = self.search(where, order_by, page_size, token)
            yield from page.data
            token = page.next_page_token
            if not token:
                return

    def aggregate(self, where: Optional[Where[F]] = None, group_by: Sequence[F] = (),
                  metrics: Sequence[Metric[F]] = (), limit: Optional[int] = None) -> AggregateResult:
        body: JSONObject = {}
        if where is not None:
            body["where"] = where.to_json()
        if group_by:
            body["groupBy"] = list(group_by)
        if metrics:
            body["metrics"] = [m.to_json() for m in metrics]
        if limit is not None:
            body["limit"] = limit
        d = self._t.request("query", "POST", self._path("aggregate"), body)
        return AggregateResult(
            groups=[AggregateGroup(group=_dict(g.get("group")), metrics=_dict(g.get("metrics")))
                    for g in (_dict(x) for x in _list(d.get("groups")))],
            truncated=bool(d.get("truncated", False)),
            ontology_version=_int(d.get("ontologyVersion")),
            visibility=_str(d.get("visibility")),
        )

    def text_search(self, query: str, where: Optional[Where[F]] = None, page_size: Optional[int] = None,
                    ontology_version: Optional[int] = None) -> SearchResultPage[P]:
        """Full-text BM25 search with an optional scalar pre-filter."""
        body: JSONObject = {"query": query}
        if where is not None:
            body["where"] = where.to_json()
        if page_size is not None:
            body["pageSize"] = page_size
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        return _search_page(self._t.request("query", "POST", self._path("search", "text"), body), self._parse)

    def semantic_search(self, query: str, where: Optional[Where[F]] = None, k: Optional[int] = None,
                        ontology_version: Optional[int] = None) -> SearchResultPage[P]:
        """Vector k-NN semantic search with an optional scalar pre-filter."""
        body: JSONObject = {"query": query}
        if where is not None:
            body["where"] = where.to_json()
        if k is not None:
            body["k"] = k
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        return _search_page(self._t.request("query", "POST", self._path("search", "semantic"), body), self._parse)

    def hybrid_search(self, query: str, where: Optional[Where[F]] = None, page_size: Optional[int] = None,
                      k: Optional[int] = None, text_weight: Optional[float] = None,
                      vector_weight: Optional[float] = None,
                      ontology_version: Optional[int] = None) -> SearchResultPage[P]:
        """Hybrid Reciprocal Rank Fusion (BM25 + k-NN) search with an optional scalar pre-filter."""
        body: JSONObject = {"query": query}
        if where is not None:
            body["where"] = where.to_json()
        if page_size is not None:
            body["pageSize"] = page_size
        if k is not None:
            body["k"] = k
        if text_weight is not None:
            body["textWeight"] = text_weight
        if vector_weight is not None:
            body["vectorWeight"] = vector_weight
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        return _search_page(self._t.request("query", "POST", self._path("search", "hybrid"), body), self._parse)

    def links(self, pk: str, link: L, page_size: Optional[int] = None) -> Page[OntologyObject[JSONObject]]:
        """Objects linked through navigation name link (untyped; the links_<name> methods are typed)."""
        return self._links(pk, link, _dict, page_size)

    def as_expr(self) -> ObjectSetExpr:
        """Starts a composable ObjectSet expression rooted at this object type."""
        return ObjectSetExpr(self._t, {"base": {"objectType": self.type}})

    def _links(self, pk: str, link: str, parse: Callable[[Mapping[str, Any]], O],
               page_size: Optional[int]) -> Page[OntologyObject[O]]:
        q = "?pageSize=" + str(page_size) if page_size else ""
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

    def asc(self, field: F) -> OrderBy[F]:
        return OrderBy(field, "asc")

    def desc(self, field: F) -> OrderBy[F]:
        return OrderBy(field, "desc")

    def count(self, name: Optional[str] = None) -> Metric[F]:
        return Metric("count", None, name)

    def sum(self, field: F, name: Optional[str] = None) -> Metric[F]:
        return Metric("sum", field, name)

    def avg(self, field: F, name: Optional[str] = None) -> Metric[F]:
        return Metric("avg", field, name)

    def min(self, field: F, name: Optional[str] = None) -> Metric[F]:
        return Metric("min", field, name)

    def max(self, field: F, name: Optional[str] = None) -> Metric[F]:
        return Metric("max", field, name)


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
               ontology_version: Optional[int] = None) -> Page[OntologyObject[P]]:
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
        return _page(self._t.request("query", "POST", self._path("search"), body), self._obj)

    def all(self, where: Optional[Where[F]] = None, order_by: Sequence[OrderBy[F]] = (),
            page_size: Optional[int] = None) -> Iterator[OntologyObject[P]]:
        """Iterates over every matching object implementing this interface, following scatter page tokens."""
        token: Optional[str] = None
        while True:
            page = self.search(where, order_by, page_size, token)
            yield from page.data
            token = page.next_page_token
            if not token:
                return

    def aggregate(self, where: Optional[Where[F]] = None, metrics: Sequence[Metric[F]] = (),
                  group_by: Sequence[F] = (), limit: Optional[int] = None,
                  ontology_version: Optional[int] = None) -> AggregateResult:
        body: JSONObject = {}
        if where is not None:
            body["where"] = where.to_json()
        if group_by:
            body["groupBy"] = list(group_by)
        if metrics:
            body["metrics"] = [m.to_json() for m in metrics]
        if limit is not None:
            body["limit"] = limit
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", self._path("aggregate"), body)
        return AggregateResult(
            groups=[AggregateGroup(group=_dict(g.get("group")), metrics=_dict(g.get("metrics")))
                    for g in (_dict(x) for x in _list(d.get("groups")))],
            truncated=bool(d.get("truncated", False)),
            ontology_version=_int(d.get("ontologyVersion")),
            visibility=_str(d.get("visibility")),
        )

    def as_expr(self) -> ObjectSetExpr:
        """Starts a composable ObjectSet expression rooted at this interface type."""
        return ObjectSetExpr(self._t, {"base": {"interfaceType": self.api_name}})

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

    def and_(self, *conds: Where[F]) -> Where[F]:
        return Where({"and": [c.to_json() for c in conds]})

    def or_(self, *conds: Where[F]) -> Where[F]:
        return Where({"or": [c.to_json() for c in conds]})

    def not_(self, cond: Where[F]) -> Where[F]:
        return Where({"not": cond.to_json()})

    def asc(self, field: F) -> OrderBy[F]:
        return OrderBy(field, "asc")

    def desc(self, field: F) -> OrderBy[F]:
        return OrderBy(field, "desc")

    def count(self, name: Optional[str] = None) -> Metric[F]:
        return Metric("count", None, name)

    def sum(self, field: F, name: Optional[str] = None) -> Metric[F]:
        return Metric("sum", field, name)

    def avg(self, field: F, name: Optional[str] = None) -> Metric[F]:
        return Metric("avg", field, name)

    def min(self, field: F, name: Optional[str] = None) -> Metric[F]:
        return Metric("min", field, name)

    def max(self, field: F, name: Optional[str] = None) -> Metric[F]:
        return Metric("max", field, name)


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
    """Composable ObjectSet expression supporting filter, search_around, union, intersect, subtract, and 24h handles."""

    __slots__ = ("_t", "_ast")

    def __init__(self, t: Transport, ast: JSONObject) -> None:
        self._t = t
        self._ast = ast

    def to_json(self) -> JSONObject:
        return self._ast

    def filter(self, where: Where[Any]) -> ObjectSetExpr:
        return ObjectSetExpr(self._t, {"filter": {"from": self._ast, "where": where.to_json()}})

    def search_around(self, link: str) -> ObjectSetExpr:
        return ObjectSetExpr(self._t, {"searchAround": {"from": self._ast, "link": link}})

    def union(self, *others: Union[ObjectSetExpr, JSONObject]) -> ObjectSetExpr:
        return ObjectSetExpr(self._t, {"union": [self._ast] + [_unwrap_object_set(o) for o in others]})

    def intersect(self, *others: Union[ObjectSetExpr, JSONObject]) -> ObjectSetExpr:
        return ObjectSetExpr(self._t, {"intersect": [self._ast] + [_unwrap_object_set(o) for o in others]})

    def subtract(self, exclude: Union[ObjectSetExpr, JSONObject]) -> ObjectSetExpr:
        return ObjectSetExpr(self._t, {"subtract": {"left": self._ast, "right": _unwrap_object_set(exclude)}})

    def register(self) -> ObjectSetHandle:
        return _object_set_handle(self._t.request("query", "POST", "/objectSets", {"objectSet": self._ast}))

    def search(self, order_by: Sequence[OrderBy[Any]] = (), page_size: Optional[int] = None,
               page_token: Optional[str] = None) -> Page[OntologyObject[JSONObject]]:
        return ObjectSetsAPI(self._t).search(self._ast, order_by=order_by, page_size=page_size, page_token=page_token)

    def aggregate(self, group_by: Sequence[str] = (), metrics: Sequence[Metric[Any]] = (),
                  limit: Optional[int] = None) -> AggregateResult:
        return ObjectSetsAPI(self._t).aggregate(self._ast, group_by=group_by, metrics=metrics, limit=limit)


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
               page_size: Optional[int] = None, page_token: Optional[str] = None) -> Page[OntologyObject[JSONObject]]:
        body: JSONObject = {"objectSet": _unwrap_object_set(object_set)}
        if order_by:
            body["orderBy"] = [o.to_json() for o in order_by]
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        d = self._t.request("query", "POST", "/objectSets/search", body)
        return _page(d, lambda x: _object(x, _dict))

    def aggregate(self, object_set: Union[ObjectSetExpr, JSONObject], group_by: Sequence[str] = (),
                  metrics: Sequence[Metric[Any]] = (), limit: Optional[int] = None) -> AggregateResult:
        body: JSONObject = {"objectSet": _unwrap_object_set(object_set)}
        if group_by:
            body["groupBy"] = list(group_by)
        if metrics:
            body["metrics"] = [m.to_json() for m in metrics]
        if limit is not None:
            body["limit"] = limit
        d = self._t.request("query", "POST", "/objectSets/aggregate", body)
        return AggregateResult(
            groups=[AggregateGroup(group=_dict(g.get("group")), metrics=_dict(g.get("metrics")))
                    for g in (_dict(x) for x in _list(d.get("groups")))],
            truncated=bool(d.get("truncated", False)),
            ontology_version=_int(d.get("ontologyVersion")),
            visibility=_str(d.get("visibility")),
        )


class Action:
    """Base of the generated action classes."""

    def __init__(self, t: Transport, api_name: str) -> None:
        self._t = t
        self.api_name = api_name

    def _path(self, op: str) -> str:
        return "/actions/" + _q(self.api_name) + "/" + op

    def _call(self, op: str, params: JSONObject, ontology_version: Optional[int],
              idempotency_key: Optional[str]) -> ActionResult:
        body: JSONObject = {"parameters": params}
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        headers = {"Idempotency-Key": idempotency_key} if idempotency_key else None
        return _action_result(self._t.request("action", "POST", self._path(op), body, headers))

    def _batch(self, items: Sequence[JSONObject]) -> List[BatchItem]:
        d = self._t.request("action", "POST", self._path("applyBatch"), {"requests": [{"parameters": p} for p in items]})
        out: List[BatchItem] = []
        for x in (_dict(y) for y in _list(d.get("results"))):
            err = x.get("error")
            out.append(BatchItem(
                index=_int(x.get("index")),
                result=_action_result(_dict(x.get("result"))) if x.get("result") is not None else None,
                error=_error(0, err, "") if err is not None else None,
            ))
        return out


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
                 ontology_version: Optional[int] = None) -> FunctionResult[O]:
        wire: JSONObject = {k: _unwrap_param(v) for k, v in params.items()}
        body: JSONObject = {"parameters": wire}
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        d = self._t.request("query", "POST", "/functions/" + _q(self.api_name) + "/execute", body)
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
        return _scenario(self._t.request("action", "POST", "/scenarios/" + _q(scenario_id) + "/commit", {}))

    def upgrade(self, scenario_id: str) -> Scenario:
        return _scenario(self._t.request("action", "POST", "/scenarios/" + _q(scenario_id) + "/upgrade", {}))

    def discard(self, scenario_id: str) -> Scenario:
        return _scenario(self._t.request("action", "POST", "/scenarios/" + _q(scenario_id) + "/discard", {}))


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
