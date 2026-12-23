import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ToastProvider } from "./design-system";
import { setAppLocale } from "./i18n";
import { IcebergDatasetCenter } from "./modules/IcebergDatasetCenter";
import { OntologyManagerView } from "./modules/OntologyManagerView";
import type { CompiledOntology } from "./types";
import type { SessionConfig } from "./api";

const testSession: SessionConfig = {
  actor: "alice",
  groups: "platform_admin",
  ontology: "geo_ops",
  token: "",
  scenarioId: "",
};

const sampleOntology: CompiledOntology = {
  apiName: "geo_ops",
  displayName: "Geo Ops",
  version: 3,
  objectTypes: {
    ServiceZone: {
      apiName: "ServiceZone",
      displayName: "服务围栏",
      primaryKey: "zoneId",
      titleProperty: "name",
      status: "DEPRECATED",
      deprecatedReason: "Replaced by RegionPolygon v2",
      replacedBy: "RegionPolygon",
      aliases: ["围栏", "电子围栏"],
      aiHints: "Use ServiceZone for delivery polygon geofencing",
      retention: {
        ttlDays: 30,
        archiveDataset: "service_zone_cold_archive",
        mode: "SOFT_DELETE",
      },
      propertyOrder: ["zoneId", "name", "boundary", "legacyCode"],
      properties: {
        zoneId: { apiName: "zoneId", type: { base: "string" }, required: true },
        name: { apiName: "name", type: { base: "string" }, required: true },
        boundary: { apiName: "boundary", type: { base: "geoshape" }, sensitivity: "INTERNAL" },
        legacyCode: {
          apiName: "legacyCode",
          type: { base: "string" },
          status: "EXPERIMENTAL",
          aliases: ["旧编码"],
          replacedBy: "zoneId",
        },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
  functionTypes: {},
};

function jsonResp(body: unknown) {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

describe("Semantic Lifecycle, GeoShape & Materialization/TTL UI (zh-CN / en-US)", () => {
  const fetchSpy = vi.fn();

  beforeEach(() => {
    fetchSpy.mockReset();
    vi.stubGlobal("fetch", fetchSpy);
    fetchSpy.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = (init?.method || "GET").toUpperCase();
      if (url.includes("/datasets")) {
        return jsonResp({ datasets: [] });
      }
      if (url.includes("/materializations/runs")) {
        return jsonResp({
          runs: [
            {
              id: "mrun_1",
              ontology: "geo_ops",
              objectType: "ServiceZone",
              datasetName: "service_zone_cold_archive",
              kind: "TTL_ARCHIVE",
              mode: "SOFT_DELETE",
              snapshotId: "9901",
              exportedRows: 12,
              prunedRows: 12,
              skippedReferencedRows: 2,
              skippedActiveRows: 1,
              markingsInherited: ["COMPARTMENT:PII"],
              status: "SUCCEEDED",
              startedAt: "2026-07-01T10:00:00Z",
            },
          ],
        });
      }
      if (url.includes("/materializations/mat_1/run") && method === "POST") {
        return jsonResp({
          id: "mrun_2",
          ontology: "geo_ops",
          objectType: "ServiceZone",
          datasetName: "zones_lake",
          kind: "MATERIALIZE",
          mode: "INCREMENTAL",
          snapshotId: "9902",
          exportedRows: 5,
          prunedRows: 0,
          skippedReferencedRows: 0,
          skippedActiveRows: 0,
          markingsInherited: ["COMPARTMENT:PII"],
          status: "SUCCEEDED",
          startedAt: "2026-07-01T10:05:00Z",
        });
      }
      if (url.includes("/materializations") && method === "GET") {
        return jsonResp({
          materializations: [
            {
              id: "mat_1",
              ontology: "geo_ops",
              objectType: "ServiceZone",
              datasetName: "zones_lake",
              mode: "INCREMENTAL",
              scheduleCron: "0 * * * *",
              includeSensitive: false,
              includeSystemCols: true,
              status: "ACTIVE",
              lastSnapshotId: "9900",
              lastRowCount: 5,
              createdAt: "2026-07-01T08:00:00Z",
              updatedAt: "2026-07-01T09:00:00Z",
            },
          ],
        });
      }
      if (url.includes("/ttl-archive/run") && method === "POST") {
        return jsonResp({
          id: "mrun_3",
          ontology: "geo_ops",
          objectType: "ServiceZone",
          datasetName: "service_zone_cold_archive",
          kind: "TTL_ARCHIVE",
          mode: "SOFT_DELETE",
          snapshotId: "9903",
          exportedRows: 4,
          prunedRows: 4,
          skippedReferencedRows: 1,
          skippedActiveRows: 0,
          markingsInherited: ["COMPARTMENT:PII"],
          status: "SUCCEEDED",
          startedAt: "2026-07-01T10:06:00Z",
        });
      }
      if (url.includes("/ingest/receipts")) {
        return jsonResp({
          receipts: [
            {
              id: "rec_1",
              ontology: "geo_ops",
              objectType: "ServiceZone",
              connector: "partner_push",
              idempotencyKey: "batch-2026-07-01",
              acceptedRows: 25,
              insertedRows: 20,
              updatedRows: 5,
              unchangedRows: 0,
              receivedAt: "2026-07-01T09:30:00Z",
            },
          ],
        });
      }
      if (url.includes("/code-rules")) return jsonResp({ rules: [] });
      if (url.includes("/versions")) return jsonResp({ versions: [] });
      if (url.includes("/branches")) return jsonResp({ branches: [] });
      return jsonResp({});
    });
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("renders deprecated/experimental status, aliases, retention TTL, and geoshape badge in zh-CN", async () => {
    setAppLocale("zh-CN");
    render(
      <ToastProvider>
        <OntologyManagerView ontology={sampleOntology} session={testSession} />
      </ToastProvider>,
    );
    expect(screen.getByText("已弃用")).toBeTruthy();
    expect(screen.getByText("实验阶段")).toBeTruthy();
    expect(screen.getByText("空间多边形 · PostGIS")).toBeTruthy();
    expect(screen.getByText(/30 天后归档至 service_zone_cold_archive/)).toBeTruthy();
    expect(screen.getByText("电子围栏")).toBeTruthy();
    expect(screen.getByText("geoshape")).toBeTruthy();
  });

  it("renders materialization jobs, TTL archive trigger, runs ledger, and push receipts in en-US and triggers actions", async () => {
    setAppLocale("en-US");
    render(
      <ToastProvider>
        <IcebergDatasetCenter session={testSession} ontology={sampleOntology} />
      </ToastProvider>,
    );

    const matTab = screen.getByRole("button", { name: "Materializations & TTL Archive" });
    fireEvent.click(matTab);

    await waitFor(() => {
      expect(screen.getByTestId("materialization-ttl-panel")).toBeTruthy();
      expect(screen.getByTestId("mat-job-zones_lake")).toBeTruthy();
      expect(screen.getByText("batch-2026-07-01")).toBeTruthy();
      expect(screen.getByText("COMPARTMENT:PII")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("mat-run-zones_lake"));
    await waitFor(() => {
      expect(fetchSpy).toHaveBeenCalledWith(
        expect.stringContaining("/materializations/mat_1/run"),
        expect.objectContaining({ method: "POST" }),
      );
    });

    fireEvent.click(screen.getByTestId("ttl-run-ServiceZone"));
    await waitFor(() => {
      expect(fetchSpy).toHaveBeenCalledWith(
        expect.stringContaining("/objectTypes/ServiceZone/ttl-archive/run"),
        expect.objectContaining({ method: "POST" }),
      );
    });
  });
});
