import json
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass, field
from typing import (Any, Callable, Dict, Generic, Iterator, List, Literal, Mapping, Optional, Sequence,
                    Tuple, TypeVar, Union, cast)

# ---------------------------------------------------------------------------
# Runtime (standard library only; Python 3.9+)
# ---------------------------------------------------------------------------

P = TypeVar("P")
O = TypeVar("O")
F = TypeVar("F", bound=str)
L = TypeVar("L", bound=str)

Scalar = Union[str, int, float, bool, None]
JSONObject = Dict[str, Any]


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
    """none, pushdown or per_object: how results were limited to the caller's objects."""
    scan_limited: bool = False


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
    """VALID (validate), COMMITTED, or WRITEBACK_PENDING (the write-back is still running)."""
    ontology_version: int
    validation_result: str
    criteria: List[CriterionResult]
    edits: EditSummary
    action_rid: Optional[str] = None
    consistency_token: Optional[str] = None


@dataclass(frozen=True)
class BatchItem:
    index: int
    result: Optional[ActionResult] = None
    error: Optional[OntologyError] = None


def _dict(v: Any) -> JSONObject:
    return cast(JSONObject, v) if isinstance(v, dict) else {}


def _list(v: Any) -> List[Any]:
    return cast(List[Any], v) if isinstance(v, list) else []


def _str(v: Any) -> Optional[str]:
    return v if isinstance(v, str) else None


def _int(v: Any) -> int:
    return v if isinstance(v, int) and not isinstance(v, bool) else 0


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


def _action_result(d: Mapping[str, Any]) -> ActionResult:
    v = _dict(d.get("validation"))
    e = _dict(d.get("edits"))
    return ActionResult(
        status=str(d.get("status", "")),
        ontology_version=_int(d.get("ontologyVersion")),
        validation_result=str(v.get("result", "")),
        criteria=[CriterionResult(index=_int(c.get("index")), passed=bool(c.get("passed")), message=_str(c.get("message")))
                  for c in (_dict(x) for x in _list(v.get("criteria")))],
        edits=EditSummary(
            created=[_ref(x) for x in _list(e.get("created"))],
            modified=[_ref(x) for x in _list(e.get("modified"))],
            deleted=[_ref(x) for x in _list(e.get("deleted"))],
            links=[LinkEdit(op=str(x.get("op", "")), link_type=str(x.get("linkType", "")), source=_ref(x.get("from")),
                            target=_ref(x.get("to"))) for x in (_dict(y) for y in _list(e.get("links")))],
        ),
        action_rid=_str(d.get("actionRid")),
        consistency_token=_str(d.get("consistencyToken")),
    )


def _error(status: int, body: Any, text: str) -> OntologyError:
    d = _dict(body)
    return OntologyError(status, str(d.get("errorCode") or "HTTP_" + str(status)), str(d.get("message") or text), _dict(d.get("details")))


class Transport:
    """HTTP transport (urllib). token returns an OIDC access token for each request."""

    def __init__(self, ontology: str, query_url: str, action_url: Optional[str] = None,
                 token: Optional[Callable[[], str]] = None, headers: Optional[Mapping[str, str]] = None,
                 timeout: float = 30.0) -> None:
        self.ontology = ontology
        self.query_url = query_url.rstrip("/")
        self.action_url = (action_url or query_url).rstrip("/")
        self.token = token
        self.headers: Dict[str, str] = dict(headers or {})
        self.timeout = timeout

    def request(self, service: str, method: str, path: str, body: Optional[Any] = None,
                headers: Optional[Mapping[str, str]] = None) -> JSONObject:
        base = self.action_url if service == "action" else self.query_url
        url = base + "/api/v1/ontologies/" + urllib.parse.quote(self.ontology, safe="") + path
        h: Dict[str, str] = {"Accept": "application/json"}
        h.update(self.headers)
        h.update(headers or {})
        data: Optional[bytes] = None
        if body is not None:
            data = json.dumps(body, ensure_ascii=False).encode("utf-8")
            h["Content-Type"] = "application/json"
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

    def links(self, pk: str, link: L, page_size: Optional[int] = None) -> Page[OntologyObject[JSONObject]]:
        """Objects linked through navigation name link (untyped; the links_<name> methods are typed)."""
        return self._links(pk, link, _dict, page_size)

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

    def and_(self, *conds: Where[F]) -> Where[F]:
        return Where({"and": [c.to_json() for c in conds]})

    def or_(self, *conds: Where[F]) -> Where[F]:
        return Where({"or": [c.to_json() for c in conds]})

    def not_(self, cond: Where[F]) -> Where[F]:
        return Where({"not": cond.to_json()})

    def link(self, nav: L, where: Optional["Where[Any]"] = None) -> Where[F]:
        """Objects with at least one linked object (through nav) matching where."""
        return self.link_path(nav, where)

    def link_path(self, path: str, where: Optional["Where[Any]"] = None) -> Where[F]:
        """Like link, for a dotted multi-hop path (e.g. "aircraft.parts"); the path is not type-checked."""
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
