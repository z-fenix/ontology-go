"""Python function runtime for ontology-go actions (standard library only, Python 3.9+).

Register functions with @function("<ref>") and call serve(). The Action Service POSTs each
invocation to /functions/<ref>; the function returns a list of edits and may read further objects
through ctx.get / ctx.find, which call back into the Action Service with the caller's permissions.

    from ontology_runtime import function, edit, serve, Rejected

    @function("groundAircraft")
    def ground_aircraft(ctx):
        ac = ctx.objects["aircraft"]
        ...
        return [edit.modify(ac, status="GROUNDED")]

    serve(port=9100)

Raise Rejected(code, message) for a business-rule failure (HTTP 422, shown to the caller as is);
any other exception is reported as FUNCTION_FAILED.
"""

import json
import os
import threading
import urllib.error
import urllib.request
from concurrent.futures import ThreadPoolExecutor, TimeoutError as FutureTimeoutError
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

_FUNCTIONS = {}
_QUERY_FUNCTIONS = {}
_TRANSFORMS = {}
MAX_REQUEST = 32 << 20

# Per-call isolation (Spec 5.3). All four are read once by serve(); see runtimes/README.md.
#   ONTO_RUNTIME_MAX_CONCURRENCY   calls in flight at once, 0 = unlimited (default 0)
#   ONTO_RUNTIME_CALL_TIMEOUT      seconds before a call is abandoned and 504 returned (default 0 = unlimited)
#   ONTO_RUNTIME_ISOLATE_PROCESS   "true": run each call in its own forked subprocess with
#                                   resource limits, instead of the request-handling thread
#   ONTO_RUNTIME_MAX_CPU_SECONDS / ONTO_RUNTIME_MAX_MEMORY_MB  only used in that process-isolated mode


class Rejected(Exception):
    """A business-rule rejection, returned to the caller with its code."""

    def __init__(self, code, message):
        super().__init__(message)
        self.code = code
        self.message = message


class ReadError(Exception):
    """A read callback failed (object missing or not visible, read limit exceeded, ...)."""


class Obj:
    """An ontology object as passed to a function."""

    def __init__(self, d):
        self.type = d["type"]
        self.pk = d["pk"]
        self.version = d.get("version", 0)
        self.props = d.get("props") or {}

    def __getitem__(self, name):
        return self.props.get(name)

    def __repr__(self):
        return "Obj(%s:%s v%d)" % (self.type, self.pk, self.version)


class Found(list):
    """The objects a search returned. has_more says that others match, or that this could not be ruled out."""

    def __init__(self, objects, has_more):
        super().__init__(objects)
        self.has_more = has_more


class SearchPage(list):
    """One page of objects returned by search or search_around, with optional next_page_token."""

    def __init__(self, objects, next_page_token=""):
        super().__init__(objects)
        self.next_page_token = next_page_token or ""


def _build_search_body(type_, where=None, order_by=None, page_size=None, page_token=None):
    body = {"type": type_}
    if where is not None:
        body["where"] = where
    if order_by:
        body["orderBy"] = order_by
    if page_size is not None:
        body["pageSize"] = page_size
    if page_token:
        body["pageToken"] = page_token
    return body


def _build_search_around_body(type_, pk=None, where=None, link=None, edge_where=None, hops=None,
                              target_where=None, order_by=None, page_size=None, page_token=None):
    body = {"type": type_}
    if pk is not None:
        body["pk"] = pk
    if where is not None:
        body["where"] = where
    if link is not None:
        body["link"] = link
    if edge_where is not None:
        body["edgeWhere"] = edge_where
    if hops is not None:
        norm = []
        for h in hops:
            item = {"link": h["link"]}
            if h.get("edge_where") is not None:
                item["edgeWhere"] = h["edge_where"]
            elif h.get("edgeWhere") is not None:
                item["edgeWhere"] = h["edgeWhere"]
            if h.get("where") is not None:
                item["where"] = h["where"]
            norm.append(item)
        body["hops"] = norm
    if target_where is not None:
        body["targetWhere"] = target_where
    if order_by:
        body["orderBy"] = order_by
    if page_size is not None:
        body["pageSize"] = page_size
    if page_token:
        body["pageToken"] = page_token
    return body


def _build_aggregate_body(type_=None, object_set=None, where=None, group_by=None, metrics=None, limit=None):
    body = {}
    if type_:
        body["type"] = type_
    if object_set is not None:
        body["objectSet"] = object_set
    if where is not None:
        body["where"] = where
    if group_by:
        body["groupBy"] = list(group_by)
    if metrics:
        body["metrics"] = list(metrics)
    if limit is not None:
        body["limit"] = limit
    return body


class SystemReader:
    """Reads the properties that the action type lists in function.systemReader, as the service account named there and
    whatever the caller may see.

    If a read is not complete, or fails for another reason than a missing object, the whole action fails, whatever the
    function returns. The caller sees what ends up in edits and rejections.
    """

    def __init__(self, call):
        self._call = call

    def get(self, type_, pk):
        """Reads one object; raises ReadError if there is none."""
        return Obj(self._call("get", {"type": type_, "pk": pk}))

    def find(self, type_, eq=None, in_=None):
        """Finds every object that matches; more than 10000 are an error."""
        return [Obj(o) for o in self._call("find", {"type": type_, "eq": eq or {}, "in": in_ or {}}).get("data") or []]

    def search(self, type_, where=None, order_by=None, page_size=None, page_token=None):
        """Searches declared properties with full Where filtering, sorting, and pagination."""
        out = self._call("search", _build_search_body(type_, where, order_by, page_size, page_token))
        return SearchPage((Obj(o) for o in out.get("data") or []), out.get("nextPageToken", ""))

    def search_around(self, type_, pk=None, where=None, link=None, edge_where=None, hops=None,
                      target_where=None, order_by=None, page_size=None, page_token=None):
        """Traverses 1..3 declared graph hops with optional edge_where filtering."""
        out = self._call("search-around", _build_search_around_body(
            type_, pk, where, link, edge_where, hops, target_where, order_by, page_size, page_token))
        return SearchPage((Obj(o) for o in out.get("data") or []), out.get("nextPageToken", ""))

    def aggregate(self, type_=None, object_set=None, where=None, group_by=None, metrics=None, limit=None):
        """Runs server-side aggregations over declared object types and properties."""
        return self._call("aggregate", _build_aggregate_body(type_, object_set, where, group_by, metrics, limit))


class Context:
    def __init__(self, req, timeout=10):
        self.ref = req["ref"]
        self.ontology = req.get("ontology") or ""
        self.scenario_id = req.get("scenarioId") or ""
        self.actor = req.get("actor") or {}
        self.params = req.get("params") or {}
        self.objects = {k: Obj(v) for k, v in (req.get("objects") or {}).items() if v}
        self.lists = {k: [Obj(o) for o in v or []] for k, v in (req.get("lists") or {}).items()}
        self.object_sets = req.get("objectSets") or {}
        reader = req.get("reader") or {}
        self._reader = reader.get("url", "")
        self.osdk_url = reader.get("osdkUrl") or ((self._reader + "/osdk") if self._reader else "")
        self._timeout = timeout
        # None unless the action type declares function.systemReader.
        self.system_reader = None
        if reader.get("systemUrl"):
            self.system_reader = SystemReader(lambda op, body: self._call(op, body, reader["systemUrl"]))

    def _call(self, op, body, base=None):
        data = json.dumps(body).encode()
        r = urllib.request.Request((base or self._reader) + "/" + op, data=data, method="POST",
                                   headers={"Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(r, timeout=self._timeout) as resp:
                return json.loads(resp.read())
        except urllib.error.HTTPError as e:
            try:
                msg = json.loads(e.read()).get("message", "")
            except Exception:
                msg = ""
            raise ReadError("%s failed (HTTP %d): %s" % (op, e.code, msg)) from None

    def get(self, type_, pk):
        """Reads one object; raises ReadError if it is missing or not visible to the caller."""
        return Obj(self._call("get", {"type": type_, "pk": pk}))

    def find(self, type_, eq=None, in_=None, limit=None):
        """Finds the visible objects that match equality / membership filters.

        With a limit (1 to 10000) it returns at most that many, and has_more on the result says whether others match
        or this could not be ruled out. Without one it returns all of them, or raises ReadError if there are more
        than 10000.
        """
        body = {"type": type_}
        if limit is not None:
            body["limit"] = limit
        if eq:
            body["eq"] = eq
        if in_:
            body["in"] = in_
        out = self._call("find", body)
        return Found((Obj(o) for o in out.get("data") or []), out.get("hasMore", False))

    def search(self, type_, where=None, order_by=None, page_size=None, page_token=None):
        """Searches objects with full Where filtering, sorting, and cursor pagination under the caller's permissions."""
        out = self._call("search", _build_search_body(type_, where, order_by, page_size, page_token))
        return SearchPage((Obj(o) for o in out.get("data") or []), out.get("nextPageToken", ""))

    def search_around(self, type_, pk=None, where=None, link=None, edge_where=None, hops=None,
                      target_where=None, order_by=None, page_size=None, page_token=None):
        """Traverses 1..3 relationship hops (with optional edge_where) under the caller's permissions."""
        out = self._call("search-around", _build_search_around_body(
            type_, pk, where, link, edge_where, hops, target_where, order_by, page_size, page_token))
        return SearchPage((Obj(o) for o in out.get("data") or []), out.get("nextPageToken", ""))

    def aggregate(self, type_=None, object_set=None, where=None, group_by=None, metrics=None, limit=None):
        """Runs server-side aggregations (count/sum/avg/min/max/groupBy) under the caller's permissions."""
        return self._call("aggregate", _build_aggregate_body(type_, object_set, where, group_by, metrics, limit))

    def webhook(self, name, path_suffix="", query=None, headers=None, body=None):
        """Calls a declarative webhook declared in this function's `webhooks` allowlist."""
        payload = {}
        if path_suffix:
            payload["pathSuffix"] = path_suffix
        if query:
            payload["query"] = query
        if headers:
            payload["headers"] = headers
        if body is not None:
            payload["body"] = body
        return self._call("webhooks/" + urllib.request.quote(name, safe=""), payload)

    def osdk_request(self, path, method=None, body=None):
        """Issues a read-only request against the caller- and scenario-bound internal OSDK proxy."""
        rel = path if path.startswith("/") else "/" + path
        data = json.dumps(body).encode() if body is not None else None
        m = method or ("POST" if body is not None else "GET")
        hdrs = {"Content-Type": "application/json"} if data is not None else {}
        r = urllib.request.Request(self.osdk_url + rel, data=data, method=m, headers=hdrs)
        try:
            with urllib.request.urlopen(r, timeout=self._timeout) as resp:
                return json.loads(resp.read())
        except urllib.error.HTTPError as e:
            try:
                msg = json.loads(e.read()).get("message", "")
            except Exception:
                msg = ""
            raise ReadError("osdk %s failed (HTTP %d): %s" % (rel, e.code, msg)) from None


def _ref(o):
    return (o.type, o.pk, o.version) if isinstance(o, Obj) else (o[0], o[1], 0)


class edit:
    """Edit constructors. Objects may be Obj instances or (type, pk) tuples.

    The platform refuses to change an object without the version that the function read, so that a
    concurrent change is never overwritten. Pass the Obj that the function received or read. A tuple
    will do only for an object that an earlier edit of the same call created or changed.
    """

    @staticmethod
    def create(type_, pk, **changes):
        return {"op": "CREATE", "type": type_, "pk": pk, "changes": changes}

    @staticmethod
    def modify(obj, **changes):
        t, pk, v = _ref(obj)
        e = {"op": "MODIFY", "type": t, "pk": pk, "changes": changes}
        if v:
            e["expectedVersion"] = v  # optimistic locking against the version the function saw
        return e

    @staticmethod
    def delete(obj):
        t, pk, v = _ref(obj)
        e = {"op": "DELETE", "type": t, "pk": pk}
        if v:
            e["expectedVersion"] = v
        return e

    @staticmethod
    def link(obj, link_type, target):
        t, pk, v = _ref(obj)
        tt, tpk, tv = _ref(target)
        e = {"op": "LINK", "type": t, "pk": pk, "linkType": link_type, "target": {"type": tt, "pk": tpk}}
        if v:
            e["expectedVersion"] = v
        if tv:
            e["target"]["expectedVersion"] = tv
        return e

    @staticmethod
    def unlink(obj, link_type, target):
        e = edit.link(obj, link_type, target)
        e["op"] = "UNLINK"
        return e


def function(ref):
    """Registers fn(ctx) -> list of edits under ref."""

    def deco(fn):
        _FUNCTIONS[ref] = fn
        return fn

    return deco


def query_function(ref):
    """Registers a read-only FunctionType handler fn(ctx) -> output under ref."""

    def deco(fn):
        _QUERY_FUNCTIONS[ref] = fn
        return fn

    return deco


class TransformContext:
    """Context passed to a @transform("<ref>") pipeline batch function (single- or multi-input)."""

    def __init__(self, req):
        self.ref = req.get("ref") or ""
        self.mode = (req.get("mode") or "JSON_BATCH").upper()
        self.ontology = req.get("ontology") or ""
        self.params = req.get("params") or {}
        raw_inputs = req.get("inputs") or {}
        self.inputs = {str(k): list(v or []) for k, v in raw_inputs.items()}
        self.rows = list(req.get("rows") or [])
        if not self.inputs and self.rows:
            self.inputs = {"input": self.rows}
        elif not self.rows and self.inputs:
            self.rows = list(next(iter(self.inputs.values())))
        raw_urls = req.get("inputUrls") or {}
        self.input_urls = {str(k): str(v) for k, v in raw_urls.items() if v}
        self.input_url = req.get("inputUrl") or ""
        if not self.input_urls and self.input_url:
            self.input_urls = {"input": self.input_url}
        elif not self.input_url and self.input_urls:
            self.input_url = next(iter(self.input_urls.values()))
        self.output_url = req.get("outputUrl") or ""

    def input(self, alias):
        """Returns the list of row dicts for a named upstream input alias."""
        return self.inputs.get(alias, [])

    def download_input(self, dest_path, alias=None, timeout=120):
        """Downloads an S3_PARQUET input file (optionally selected by input alias) to dest_path."""
        target_url = self.input_urls.get(alias, "") if alias is not None else self.input_url
        if not target_url:
            raise ValueError("input_url is empty (mode=%s, alias=%r)" % (self.mode, alias))
        req = urllib.request.Request(target_url, method="GET")
        with urllib.request.urlopen(req, timeout=timeout) as resp, open(dest_path, "wb") as f:
            while True:
                chunk = resp.read(1 << 20)
                if not chunk:
                    break
                f.write(chunk)
        return dest_path

    def upload_output(self, src_path, timeout=120):
        """Uploads a Parquet file at src_path to the presigned S3 output_url."""
        if not self.output_url:
            raise ValueError("output_url is empty (mode=%s)" % self.mode)
        with open(src_path, "rb") as f:
            data = f.read()
        req = urllib.request.Request(
            self.output_url,
            data=data,
            method="PUT",
            headers={"Content-Type": "application/octet-stream", "Content-Length": str(len(data))},
        )
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            resp.read()


def transform(ref, raw_parquet=False):
    """Registers a batch pipeline transform exposed at POST /transforms/<ref>.

    In JSON_BATCH mode the function receives ctx.rows (list of dicts) and returns a list of dicts.
    In S3_PARQUET mode:
      - If raw_parquet=True, the function manages ctx.download_input() / ctx.upload_output() directly
        and returns rows_written (int) or {"rowsWritten": int}.
      - If raw_parquet=False (default), the runtime transparently loads Parquet via pyarrow into
        ctx.rows, calls fn(ctx), and uploads the resulting rows back as Parquet to ctx.output_url.
    """
    def deco(fn):
        _TRANSFORMS[ref] = (fn, bool(raw_parquet))
        return fn
    return deco


def invoke_transform(req):
    """Runs one pipeline @transform invocation and returns (status, body). Exposed for tests."""
    ref = req.get("ref", "")
    entry = _TRANSFORMS.get(ref)
    if entry is None:
        return 404, {"errorCode": "TRANSFORM_NOT_REGISTERED", "message": "transform %r is not registered" % ref}
    fn, raw_parquet = entry
    ctx = TransformContext(req)
    try:
        if ctx.mode == "S3_PARQUET":
            if raw_parquet:
                out = fn(ctx)
                if isinstance(out, dict):
                    return 200, out
                return 200, {"rowsWritten": int(out or 0)}
            return _invoke_parquet_via_rows(fn, ctx)
        out_rows = fn(ctx)
        return 200, {"rows": list(out_rows or [])}
    except Rejected as r:
        return 422, {"errorCode": r.code, "message": r.message}
    except Exception as e:  # noqa: BLE001
        return 500, {"message": "%s: %s" % (type(e).__name__, e)}


def _invoke_parquet_via_rows(fn, ctx):
    import tempfile
    try:
        import pyarrow as pa
        import pyarrow.parquet as pq
    except ImportError:
        return 501, {
            "errorCode": "PYARROW_NOT_INSTALLED",
            "message": "S3_PARQUET row-bridge mode requires pyarrow in the Python container, or register @transform(..., raw_parquet=True)",
        }
    with tempfile.TemporaryDirectory(prefix="onto-py-transform-") as tmpdir:
        out_path = os.path.join(tmpdir, "out.parquet")
        if ctx.input_urls:
            loaded_inputs = {}
            for idx, alias in enumerate(ctx.input_urls):
                in_path = os.path.join(tmpdir, "in_%d.parquet" % idx)
                ctx.download_input(in_path, alias=alias)
                tbl = pq.read_table(in_path)
                loaded_inputs[alias] = tbl.to_pylist()
            ctx.inputs = loaded_inputs
            ctx.rows = list(next(iter(loaded_inputs.values()))) if loaded_inputs else []
        else:
            in_path = os.path.join(tmpdir, "in.parquet")
            ctx.download_input(in_path)
            tbl = pq.read_table(in_path)
            ctx.rows = tbl.to_pylist()
            ctx.inputs = {"input": ctx.rows}
        out_rows = list(fn(ctx) or [])
        out_tbl = pa.Table.from_pylist(out_rows) if out_rows else pa.table({})
        pq.write_table(out_tbl, out_path, compression="zstd")
        ctx.upload_output(out_path)
        return 200, {"rowsWritten": len(out_rows)}


def invoke(req):
    """Runs one invocation request and returns (status, body). Exposed for tests."""
    if req.get("_kind") == "transform":
        return invoke_transform(req)
    ref = req.get("ref", "")
    kind = req.get("kind", "")
    qfn = _QUERY_FUNCTIONS.get(ref)
    if qfn is not None and kind != "action":
        try:
            out = qfn(Context(req))
        except Rejected as r:
            return 422, {"errorCode": r.code, "message": r.message}
        except Exception as e:  # noqa: BLE001
            return 500, {"message": "%s: %s" % (type(e).__name__, e)}
        return 200, {"output": out}

    fn = _FUNCTIONS.get(ref)
    if fn is None:
        return 404, {"errorCode": "FUNCTION_NOT_REGISTERED", "message": "function %r is not registered" % ref}
    try:
        out = fn(Context(req))
    except Rejected as r:
        return 422, {"errorCode": r.code, "message": r.message}
    except Exception as e:  # noqa: BLE001 - reported to the Action Service as FUNCTION_FAILED
        return 500, {"message": "%s: %s" % (type(e).__name__, e)}
    if kind == "query":
        return 200, {"output": out}
    return 200, {"edits": list(out or [])}


def _isolated_invoke(req, cpu_seconds, max_memory_mb):
    """Runs invoke(req) in a fresh forked subprocess with resource limits, for
    ONTO_RUNTIME_ISOLATE_PROCESS=true. Only available on platforms with fork (Linux/macOS, i.e.
    every container this runtime ships for); import is deferred so the module still loads on
    platforms without it.
    """
    import multiprocessing

    def _worker(conn):
        try:
            import resource

            if cpu_seconds > 0:
                resource.setrlimit(resource.RLIMIT_CPU, (cpu_seconds, cpu_seconds))
            if max_memory_mb > 0:
                limit = max_memory_mb * 1024 * 1024
                resource.setrlimit(resource.RLIMIT_AS, (limit, limit))
        except (ImportError, ValueError, OSError):
            pass  # resource limits are best-effort; still run the call unconstrained
        try:
            conn.send(invoke(req))
        except Exception as e:  # noqa: BLE001 - must not leave the parent waiting forever
            conn.send((500, {"message": "isolated call failed: %s: %s" % (type(e).__name__, e)}))
        finally:
            conn.close()

    ctx = multiprocessing.get_context("fork")
    parent_conn, child_conn = ctx.Pipe(duplex=False)
    proc = ctx.Process(target=_worker, args=(child_conn,), daemon=True)
    proc.start()
    child_conn.close()
    return proc, parent_conn


class _Handler(BaseHTTPRequestHandler):
    token = ""
    # Configured once by serve(); see the ONTO_RUNTIME_* constants documented at the top.
    semaphore = None
    call_timeout = 0
    isolate_process = False
    cpu_seconds = 0
    max_memory_mb = 0
    # Reused across calls in the (default) non-isolated mode, so a timed-out call's thread is
    # abandoned rather than the pool being recreated; Python gives no safe way to kill a thread,
    # so an abandoned call keeps running until it finishes on its own. The isolated-process mode
    # does not have this limitation: a timed-out subprocess is terminated outright.
    _executor = None

    def _send(self, status, body):
        raw = json.dumps(body, default=str).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        if self.path == "/healthz":
            self._send(200, {
                "functions": sorted(set(_FUNCTIONS) | set(_QUERY_FUNCTIONS)),
                "transforms": sorted(_TRANSFORMS),
            })
        elif self.path == "/functions":
            items = []
            for ref in sorted(_FUNCTIONS):
                items.append({"ref": ref, "kind": "action"})
            for ref in sorted(_QUERY_FUNCTIONS):
                items.append({"ref": ref, "kind": "query"})
            for ref in sorted(_TRANSFORMS):
                items.append({"ref": ref, "kind": "transform"})
            self._send(200, {"functions": items})
        else:
            self._send(404, {"message": "not found"})

    def _dispatch(self, req):
        """Runs req through invoke(), honouring the configured concurrency limit, call timeout
        and (optionally) process isolation. Always returns a (status, body) pair.
        """
        if self.isolate_process:
            proc, conn = _isolated_invoke(req, self.cpu_seconds, self.max_memory_mb)
            try:
                if conn.poll(self.call_timeout or None):
                    return conn.recv()
                proc.terminate()
                proc.join(1)
                return 504, {"message": "function exceeded ONTO_RUNTIME_CALL_TIMEOUT (%ss)" % self.call_timeout}
            finally:
                conn.close()
                if proc.is_alive():
                    proc.kill()
        if not self.call_timeout:
            return invoke(req)
        future = self._executor.submit(invoke, req)
        try:
            return future.result(timeout=self.call_timeout)
        except FutureTimeoutError:
            return 504, {"message": "function exceeded ONTO_RUNTIME_CALL_TIMEOUT (%ss); it keeps "
                                     "running in the background (Python cannot kill a thread) but "
                                     "its result is discarded" % self.call_timeout}

    def do_POST(self):
        if self.token and self.headers.get("Authorization") != "Bearer " + self.token:
            self._send(401, {"message": "unauthorized"})
            return
        if self.path.startswith("/functions/"):
            kind = "function"
            ref = urllib.request.unquote(self.path[len("/functions/"):])
        elif self.path.startswith("/transforms/"):
            kind = "transform"
            ref = urllib.request.unquote(self.path[len("/transforms/"):])
        else:
            self._send(404, {"message": "not found"})
            return
        n = int(self.headers.get("Content-Length") or 0)
        if n > MAX_REQUEST:
            self._send(413, {"message": "request too large"})
            return
        try:
            req = json.loads(self.rfile.read(n))
        except ValueError:
            self._send(400, {"message": "invalid JSON"})
            return
        req["ref"] = ref
        if kind == "transform":
            req["_kind"] = "transform"

        if self.semaphore is not None and not self.semaphore.acquire(blocking=False):
            self._send(503, {"message": "at ONTO_RUNTIME_MAX_CONCURRENCY; try again shortly"})
            return
        try:
            self._send(*self._dispatch(req))
        finally:
            if self.semaphore is not None:
                self.semaphore.release()

    def log_message(self, fmt, *args):  # quieter than the default stderr access log
        if os.environ.get("ONTO_RUNTIME_ACCESS_LOG"):
            super().log_message(fmt, *args)


def _env_int(name, default):
    try:
        return int(os.environ.get(name, default))
    except ValueError:
        return default


def serve(host="0.0.0.0", port=9100, token=None):
    """Serves registered functions. token defaults to ONTO_FUNCTION_RUNTIME_TOKEN. The isolation
    settings (concurrency, call timeout, process isolation) default to the ONTO_RUNTIME_*
    environment variables documented at the top of this module; pass them explicitly to
    override.
    """
    _Handler.token = token if token is not None else os.environ.get("ONTO_FUNCTION_RUNTIME_TOKEN", "")
    max_concurrency = _env_int("ONTO_RUNTIME_MAX_CONCURRENCY", 0)
    _Handler.semaphore = threading.Semaphore(max_concurrency) if max_concurrency > 0 else None
    _Handler.call_timeout = _env_int("ONTO_RUNTIME_CALL_TIMEOUT", 0)
    _Handler.isolate_process = os.environ.get("ONTO_RUNTIME_ISOLATE_PROCESS", "").lower() == "true"
    _Handler.cpu_seconds = _env_int("ONTO_RUNTIME_MAX_CPU_SECONDS", 0)
    _Handler.max_memory_mb = _env_int("ONTO_RUNTIME_MAX_MEMORY_MB", 0)
    if _Handler.call_timeout and not _Handler.isolate_process:
        _Handler._executor = ThreadPoolExecutor(max_workers=max_concurrency if max_concurrency > 0 else 8)
    srv = ThreadingHTTPServer((host, port), _Handler)
    print("python function runtime on %s:%d: functions=[%s] transforms=[%s] (maxConcurrency=%s callTimeout=%ss isolateProcess=%s)" % (
        host, port, ", ".join(sorted(_FUNCTIONS)) or "(none)", ", ".join(sorted(_TRANSFORMS)) or "(none)",
        max_concurrency or "unlimited", _Handler.call_timeout or "unlimited", _Handler.isolate_process))
    srv.serve_forever()
