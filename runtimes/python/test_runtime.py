"""Tests for the Python runtime: python3 runtimes/python/test_runtime.py"""

import json
import os
import sys
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import time
import urllib.error
import urllib.request

import example_functions  # noqa: E402,F401  (registers groundAircraft)
from ontology_runtime import ReadError, _Handler, Obj, Rejected, edit, function, invoke, invoke_transform, query_function, transform  # noqa: E402


@query_function("estimateTurnaround")
def _estimate_turnaround(ctx):
    weather = ctx.webhook("weatherApi", query={"station": "SIN"})
    agg = ctx.osdk_request("/api/v1/ontologies/mro/objectSets/aggregate",
                           body={"objectSet": ctx.object_sets.get("assets")})
    wind = (weather.get("json") or {}).get("windKnots", 0)
    count = agg["groups"][0]["metrics"]["count"]
    return {"delayMinutes": wind + count * 10, "scenarioId": ctx.scenario_id}


class FakeReader(BaseHTTPRequestHandler):
    """Plays the Action Service's read callback."""

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = json.loads(self.rfile.read(n)) if n else {}
        if "/webhooks/weatherApi" in self.path:
            out, status = {"status": 200, "body": '{"windKnots":28}', "json": {"windKnots": 28}}, 200
        elif "/osdk/api/v1/ontologies/mro/objectSets/aggregate" in self.path:
            out, status = {"groups": [{"metrics": {"count": 3}}]}, 200
        elif "/system/" in self.path:
            invoice = {"type": "Invoice", "pk": "I-1", "version": 2, "props": {"number": "100"}}
            if self.path.endswith("/search"):
                if body.get("type") == "Invoice":
                    out, status = {"data": [invoice], "nextPageToken": "p2" if body.get("pageSize") == 1 else ""}, 200
                else:
                    out, status = {"message": "not listed"}, 422
            elif self.path.endswith("/search-around"):
                if body.get("type") == "Invoice" and (body.get("link") == "invoiceLines" or body.get("hops")):
                    out, status = {"data": [{"type": "InvoiceLine", "pk": "IL-1", "version": 1, "props": {"qty": 2}}]}, 200
                else:
                    out, status = {"message": "not listed"}, 422
            elif self.path.endswith("/aggregate"):
                if body.get("type") == "Invoice":
                    out, status = {"groups": [{"metrics": {"count": 1, "sum_amount": 250}}], "truncated": False}, 200
                else:
                    out, status = {"message": "not listed"}, 422
            elif body.get("type") != "Invoice":
                out, status = {"message": "not listed"}, 422
            elif self.path.endswith("/get"):
                out, status = invoice, 200
            else:
                out, status = {"data": [invoice] if body["eq"] == {"number": "100"} else []}, 200
        elif self.path.endswith("/search") and body.get("type") == "WorkOrder":
            out = {"data": [{"type": "WorkOrder", "pk": "WO-1", "version": 4, "props": {"status": "OPEN", "hours": 12}}],
                   "nextPageToken": "tok2" if body.get("pageSize") == 1 else ""}
            status = 200
        elif self.path.endswith("/search-around") and body.get("type") == "Aircraft":
            edge_ok = ((body.get("edgeWhere") or {}).get("eq") or {}).get("field") == "role" or bool(body.get("hops"))
            out = {"data": [{"type": "WorkOrder", "pk": "WO-EDGE", "version": 2, "props": {"status": "OPEN"}}] if edge_ok else []}
            status = 200
        elif self.path.endswith("/aggregate") and (body.get("type") == "WorkOrder" or body.get("objectSet")):
            out = {"groups": [{"group": {"status": "OPEN"}, "metrics": {"count": 2, "sum_hours": 18}}], "truncated": False}
            status = 200
        elif self.path.endswith("/find") and body.get("type") == "WorkOrder":
            out = {"data": [{"type": "WorkOrder", "pk": "WO-1", "version": 4, "props": {"status": "OPEN"}}],
                   "hasMore": body.get("limit") == 1}
            status = 200
        else:
            out, status = {"message": "not visible"}, 404
        raw = json.dumps(out).encode()
        self.send_response(status)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def log_message(self, *args):
        pass


class RuntimeTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.srv = ThreadingHTTPServer(("127.0.0.1", 0), FakeReader)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        cls.reader = "http://127.0.0.1:%d/internal/function-reads/tok" % cls.srv.server_address[1]

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()

    def request(self, status="ACTIVE"):
        return {"ref": "groundAircraft", "actor": {"id": "alice", "kind": "USER"},
                "params": {"reason": "bird strike"},
                "objects": {"aircraft": {"type": "Aircraft", "pk": "B-1234", "version": 2, "props": {"status": status}}},
                "reader": {"url": self.reader}}

    def test_a_search_says_whether_there_are_more_matches(self):
        seen = []

        @function("searches")
        def searches(ctx):
            for limit in (1, None):
                found = ctx.find("WorkOrder", limit=limit)
                seen.append(([o.pk for o in found], found.has_more))
            return []

        status, body = invoke(dict(self.request(), ref="searches"))
        self.assertEqual(status, 200, body)
        self.assertEqual(seen, [(["WO-1"], True), (["WO-1"], False)])

    def test_reads_as_a_service_account_go_to_their_own_address(self):
        seen = []

        @function("system_reads")
        def system_reads(ctx):
            if ctx.system_reader is None:
                seen.append(None)
                return []
            seen.append([o.pk for o in ctx.system_reader.find("Invoice", eq={"number": "100"})])
            seen.append(ctx.system_reader.get("Invoice", "I-1").props)
            with self.assertRaisesRegex(ReadError, "not listed"):
                ctx.system_reader.find("Payment")
            return []

        req = dict(self.request(), ref="system_reads")
        invoke(req)
        req["reader"] = {"url": self.reader, "systemUrl": self.reader + "/system"}
        status, body = invoke(req)
        self.assertEqual(status, 200, body)
        self.assertEqual(seen, [None, ["I-1"], {"number": "100"}])

    def test_ground_aircraft(self):
        status, body = invoke(self.request())
        self.assertEqual(status, 200, body)
        edits = body["edits"]
        self.assertEqual(edits[0], {"op": "MODIFY", "type": "Aircraft", "pk": "B-1234",
                                    "changes": {"status": "GROUNDED"}, "expectedVersion": 2})
        self.assertEqual(edits[1]["pk"], "WO-1")
        self.assertEqual(edits[1]["expectedVersion"], 4)
        self.assertEqual(edits[2]["op"], "CREATE")
        self.assertEqual(edits[2]["changes"]["tailNumber"], "B-1234")
        json.dumps(body)  # the response must be serialisable

    def test_links_carry_both_versions(self):
        aircraft = Obj({"type": "Aircraft", "pk": "B-1234", "version": 2})
        work_order = Obj({"type": "WorkOrder", "pk": "WO-1", "version": 4})
        want = {"op": "LINK", "type": "Aircraft", "pk": "B-1234", "linkType": "aircraftWorkOrders", "expectedVersion": 2,
                "target": {"type": "WorkOrder", "pk": "WO-1", "expectedVersion": 4}}
        self.assertEqual(edit.link(aircraft, "aircraftWorkOrders", work_order), want)
        self.assertEqual(edit.unlink(aircraft, "aircraftWorkOrders", work_order), dict(want, op="UNLINK"))
        new = edit.link(aircraft, "aircraftWorkOrders", ("WorkOrder", "WO-NEW"))
        self.assertEqual(new["target"], {"type": "WorkOrder", "pk": "WO-NEW"})

    def test_rejection(self):
        status, body = invoke(self.request(status="GROUNDED"))
        self.assertEqual((status, body["errorCode"]), (422, "ALREADY_GROUNDED"))

    def test_unknown_function(self):
        status, _ = invoke({"ref": "nope"})
        self.assertEqual(status, 404)

    def test_failure(self):
        req = self.request()
        req["reader"]["url"] = "http://127.0.0.1:1/unreachable"
        status, body = invoke(req)
        self.assertEqual(status, 500)
        self.assertIn("message", body)

    def test_query_function_webhook_and_osdk(self):
        status, body = invoke({
            "ref": "estimateTurnaround",
            "kind": "query",
            "ontology": "mro",
            "scenarioId": "ri.scenario.s1",
            "actor": {"id": "alice", "kind": "USER"},
            "params": {},
            "objects": {},
            "lists": {},
            "objectSets": {"assets": {"base": {"interfaceType": "LocatedAsset"}}},
            "reader": {"url": self.reader, "osdkUrl": self.reader + "/osdk"},
        })
        self.assertEqual(status, 200, body)
        self.assertEqual(body["output"], {"delayMinutes": 58, "scenarioId": "ri.scenario.s1"})

    def test_search_search_around_aggregate_and_system_reader_callbacks(self):
        seen = {}

        @function("graph_and_agg_callbacks")
        def graph_and_agg(ctx):
            page = ctx.search("WorkOrder", where={"eq": {"field": "status", "value": "OPEN"}},
                              order_by=[{"field": "hours", "direction": "desc"}], page_size=1)
            around = ctx.search_around("Aircraft", pk="B-1234", link="aircraftWorkOrders",
                                       edge_where={"eq": {"field": "role", "value": "PRIMARY"}})
            agg = ctx.aggregate(type_="WorkOrder", group_by=["status"],
                                metrics=[{"op": "count"}, {"op": "sum", "field": "hours"}])
            seen["page"] = ([o.pk for o in page], page.next_page_token)
            seen["around"] = [o.pk for o in around]
            seen["agg"] = agg["groups"]
            if ctx.system_reader is not None:
                sp = ctx.system_reader.search("Invoice", page_size=1)
                sa = ctx.system_reader.search_around("Invoice", pk="I-1", link="invoiceLines")
                sagg = ctx.system_reader.aggregate(type_="Invoice", metrics=[{"op": "sum", "field": "amount"}])
                seen["sys"] = ([o.pk for o in sp], sp.next_page_token, [o.pk for o in sa], sagg["groups"])
            return []

        req = dict(self.request(), ref="graph_and_agg_callbacks")
        req["reader"] = {"url": self.reader, "systemUrl": self.reader + "/system"}
        status, body = invoke(req)
        self.assertEqual(status, 200, body)
        self.assertEqual(seen["page"], (["WO-1"], "tok2"))
        self.assertEqual(seen["around"], ["WO-EDGE"])
        self.assertEqual(seen["agg"], [{"group": {"status": "OPEN"}, "metrics": {"count": 2, "sum_hours": 18}}])
        self.assertEqual(seen["sys"], (["I-1"], "p2", ["IL-1"], [{"metrics": {"count": 1, "sum_amount": 250}}]))


if __name__ == "__main__":
    unittest.main()


@function("sleep")
def _sleep_function(ctx):
    time.sleep(float(ctx.params.get("seconds", 0)))
    return []


def _post(port, body, path="/functions/sleep"):
    req = urllib.request.Request("http://127.0.0.1:%d%s" % (port, path),
                                 data=json.dumps(body).encode(), method="POST",
                                 headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=5) as resp:
            return resp.status, json.loads(resp.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read())


class IsolationTest(unittest.TestCase):
    """Exercises _Handler's concurrency limit and call timeout over a real HTTP server, the way
    the Action Service actually calls this runtime (invoke() alone, used above, bypasses both).
    """

    def _serve(self, max_concurrency=0, call_timeout=0, isolate_process=False):
        _Handler.semaphore = threading.Semaphore(max_concurrency) if max_concurrency > 0 else None
        _Handler.call_timeout = call_timeout
        _Handler.isolate_process = isolate_process
        _Handler.cpu_seconds = 0
        _Handler.max_memory_mb = 0
        _Handler._executor = None
        if call_timeout and not isolate_process:
            from concurrent.futures import ThreadPoolExecutor
            _Handler._executor = ThreadPoolExecutor(max_workers=max_concurrency or 8)
        srv = ThreadingHTTPServer(("127.0.0.1", 0), _Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        return srv.server_address[1]

    def test_concurrency_limit_rejects_the_second_call(self):
        port = self._serve(max_concurrency=1)
        results = []

        def call(seconds):
            results.append(_post(port, {"params": {"seconds": seconds}}))

        t1 = threading.Thread(target=call, args=(0.3,))
        t1.start()
        time.sleep(0.05)  # let the first call acquire the one slot
        status, body = _post(port, {"params": {"seconds": 0}})
        t1.join()
        self.assertEqual(status, 503, body)
        self.assertEqual(results[0][0], 200)

    def test_call_timeout_returns_504(self):
        port = self._serve(call_timeout=0.2)
        start = time.time()
        status, body = _post(port, {"params": {"seconds": 2}})
        self.assertEqual(status, 504, body)
        self.assertLess(time.time() - start, 1.5)  # must not wait for the full 2s sleep

    def test_isolated_process_timeout_actually_kills_the_worker(self):
        port = self._serve(call_timeout=0.2, isolate_process=True)
        status, body = _post(port, {"params": {"seconds": 5}})
        self.assertEqual(status, 504, body)

    def test_isolated_process_runs_normally_within_timeout(self):
        port = self._serve(call_timeout=5, isolate_process=True)
        status, body = _post(port, {"params": {"seconds": 0}})
        self.assertEqual(status, 200, body)
        self.assertEqual(body["edits"], [])

    def test_unlimited_by_default(self):
        port = self._serve()
        status, body = _post(port, {"params": {"seconds": 0}})
        self.assertEqual(status, 200, body)


@transform("rawParquetCopy", raw_parquet=True)
def _raw_parquet_copy(ctx):
    import tempfile
    with tempfile.TemporaryDirectory() as td:
        in_p = os.path.join(td, "in.bin")
        out_p = os.path.join(td, "out.bin")
        ctx.download_input(in_p)
        with open(in_p, "rb") as src, open(out_p, "wb") as dst:
            data = src.read()
            dst.write(data + b"|TRANSFORMED")
        ctx.upload_output(out_p)
    return 42


@transform("rejectNegative")
def _reject_negative(ctx):
    for r in ctx.rows:
        if r.get("cost", 0) < 0:
            raise Rejected("NEGATIVE_COST", "cost must be >= 0")
    return ctx.rows


class TransformTest(unittest.TestCase):
    def test_json_batch_transform_over_http(self):
        _Handler.semaphore = None
        _Handler.call_timeout = 0
        _Handler.isolate_process = False
        _Handler.token = ""
        srv = ThreadingHTTPServer(("127.0.0.1", 0), _Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        port = srv.server_address[1]

        status, body = _post(port, {
            "mode": "JSON_BATCH",
            "params": {"taxRate": 1.2, "highThreshold": 500},
            "rows": [{"id": "WO-1", "cost": 100}, {"id": "WO-2", "cost": 500}],
        }, path="/transforms/enrichWorkOrderCost")
        self.assertEqual(status, 200, body)
        self.assertEqual(len(body["rows"]), 2)
        self.assertEqual(body["rows"][0]["gross_cost"], 120.0)
        self.assertEqual(body["rows"][0]["risk_tier"], "STANDARD")
        self.assertEqual(body["rows"][1]["gross_cost"], 600.0)
        self.assertEqual(body["rows"][1]["risk_tier"], "HIGH")

    def test_transform_rejection_and_not_found(self):
        st, body = invoke_transform({"ref": "missingTransform", "rows": []})
        self.assertEqual((st, body["errorCode"]), (404, "TRANSFORM_NOT_REGISTERED"))
        st, body = invoke_transform({"ref": "rejectNegative", "rows": [{"cost": -1}]})
        self.assertEqual((st, body["errorCode"]), (422, "NEGATIVE_COST"))

    def test_s3_parquet_presigned_roundtrip(self):
        storage = {"in": b"PAR1-MOCK-INPUT", "out": b""}

        class PresignedMock(BaseHTTPRequestHandler):
            def do_GET(self):
                raw = storage["in"]
                self.send_response(200)
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def do_PUT(self):
                n = int(self.headers.get("Content-Length") or 0)
                storage["out"] = self.rfile.read(n)
                self.send_response(200)
                self.end_headers()

            def log_message(self, *args):
                pass

        s3_srv = ThreadingHTTPServer(("127.0.0.1", 0), PresignedMock)
        threading.Thread(target=s3_srv.serve_forever, daemon=True).start()
        self.addCleanup(s3_srv.shutdown)
        base = "http://127.0.0.1:%d" % s3_srv.server_address[1]

        st, body = invoke_transform({
            "ref": "rawParquetCopy",
            "mode": "S3_PARQUET",
            "inputUrl": base + "/in.parquet?sig=1",
            "outputUrl": base + "/out.parquet?sig=2",
        })
        self.assertEqual(st, 200, body)
        self.assertEqual(body["rowsWritten"], 42)
        self.assertEqual(storage["out"], b"PAR1-MOCK-INPUT|TRANSFORMED")

    def test_multi_input_json_batch_and_s3_parquet_alias_download(self):
        @transform("pyJoinOrdersRates")
        def _join_orders_rates(ctx):
            rate_map = {r["code"]: r["rate"] for r in ctx.input("rates")}
            return [
                {"id": o["id"], "total": o["qty"] * rate_map[o["code"]]}
                for o in ctx.input("orders")
            ]

        st, body = invoke_transform({
            "ref": "pyJoinOrdersRates",
            "mode": "JSON_BATCH",
            "inputs": {
                "orders": [{"id": "O-1", "code": "ENG", "qty": 3}],
                "rates": [{"code": "ENG", "rate": 250}],
            },
        })
        self.assertEqual(st, 200, body)
        self.assertEqual(body["rows"], [{"id": "O-1", "total": 750}])

        @transform("pyRawMultiParquet", raw_parquet=True)
        def _raw_multi(ctx):
            import tempfile
            with tempfile.TemporaryDirectory() as td:
                a_path = ctx.download_input(os.path.join(td, "a.bin"), alias="left")
                b_path = ctx.download_input(os.path.join(td, "b.bin"), alias="right")
                out_p = os.path.join(td, "out.bin")
                with open(a_path, "rb") as fa, open(b_path, "rb") as fb, open(out_p, "wb") as fo:
                    fo.write(fa.read() + b"+" + fb.read())
                ctx.upload_output(out_p)
            return 2

        blobs = {"/left.parquet": b"LEFT-DATA", "/right.parquet": b"RIGHT-DATA", "out": b""}

        class MultiPresignedMock(BaseHTTPRequestHandler):
            def do_GET(self):
                raw = blobs.get(self.path, b"")
                self.send_response(200)
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def do_PUT(self):
                n = int(self.headers.get("Content-Length") or 0)
                blobs["out"] = self.rfile.read(n)
                self.send_response(200)
                self.end_headers()

            def log_message(self, *args):
                pass

        srv = ThreadingHTTPServer(("127.0.0.1", 0), MultiPresignedMock)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        base = "http://127.0.0.1:%d" % srv.server_address[1]
        st, body = invoke_transform({
            "ref": "pyRawMultiParquet",
            "mode": "S3_PARQUET",
            "inputUrls": {"left": base + "/left.parquet", "right": base + "/right.parquet"},
            "outputUrl": base + "/out.parquet",
        })
        self.assertEqual(st, 200, body)
        self.assertEqual(body["rowsWritten"], 2)
        self.assertEqual(blobs["out"], b"LEFT-DATA+RIGHT-DATA")
