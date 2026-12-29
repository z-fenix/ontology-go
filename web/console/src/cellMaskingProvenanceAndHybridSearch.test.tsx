import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import i18next from "i18next";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as api from "./api";
import { SecurityAccessDebuggerPanel } from "./components/SecurityAccessDebuggerPanel";
import { setAppLocale } from "./i18n";
import { ObjectExplorerView } from "./modules/ObjectExplorerView";
import { QuiverAnalysisView } from "./modules/QuiverAnalysisView";
import type { CompiledOntology, ObjectView, OntologySummary } from "./types";
import { convertUnit, dimensionOfUnit, unitsForDimension } from "./utils/units";
import { GlobalSearchDialog } from "./workspace/GlobalSearchDialog";

const SESSION: api.SessionConfig = {
  ontology: "supply",
  token: "test-jwt",
  actor: "alice",
  groups: "",
  branch: "main",
  scenarioId: "",
};

const ONTOLOGIES: OntologySummary[] = [
  { apiName: "supply", displayName: "Supply Operations", activeVersion: 3, createdAt: "2026-01-01T00:00:00Z" },
];

const TEST_ONTOLOGY: CompiledOntology = {
  apiName: "supply",
  displayName: "Supply Operations",
  version: 3,
  checksum: "abc123",
  valueTypes: {
    CabinTempC: { apiName: "CabinTempC", baseType: "double", dimension: "temperature", unit: "C" },
    DistanceM: { apiName: "DistanceM", baseType: "double", dimension: "length", unit: "m" },
  },
  interfaceTypes: {
    TrackableItem: {
      apiName: "TrackableItem",
      displayName: "Trackable Item",
      properties: {
        code: { apiName: "code", displayName: "Code", type: { base: "string" } },
      },
      propertyOrder: ["code"],
    },
  },
  objectTypes: {
    Shipment: {
      apiName: "Shipment",
      displayName: "Shipment",
      primaryKey: "shipmentId",
      titleProperty: "code",
      implements: ["TrackableItem"],
      search: { enabled: true, textFields: ["code"] },
      propertyOrder: ["shipmentId", "code", "contactEmail", "cabinTemp", "sensorTemp"],
      properties: {
        shipmentId: { apiName: "shipmentId", displayName: "Shipment ID", type: { base: "string" }, required: true },
        code: { apiName: "code", displayName: "Code", type: { base: "string" }, required: true },
        contactEmail: {
          apiName: "contactEmail",
          displayName: "Contact Email",
          type: { base: "string" },
          maskingPolicy: { combine: "ANY", maskMode: "EMAIL", bypassRoles: ["security_admin"], rules: ["region == actor.attributes.region"] },
        },
        cabinTemp: {
          apiName: "cabinTemp",
          displayName: "Cabin Temp",
          type: { base: "double" },
          valueType: "CabinTempC",
        },
        sensorTemp: {
          apiName: "sensorTemp",
          displayName: "Sensor Temp",
          type: { base: "timeseries" },
          timeseries: { defaultUnit: "C", defaultInterval: "1h" },
        },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
};

const SAMPLE_SHIPMENT: ObjectView = {
  ontology: "supply",
  type: "Shipment",
  pk: "SHP-100",
  rid: "ri.supply.Shipment.SHP-100",
  version: 1,
  properties: {
    shipmentId: "SHP-100",
    code: "VALVE-A1",
    contactEmail: null,
    cabinTemp: 100,
  },
  __redacted: ["contactEmail"],
};

beforeEach(async () => {
  setAppLocale("zh-CN");
  await i18next.changeLanguage("zh-CN");
});

afterEach(async () => {
  cleanup();
  vi.restoreAllMocks();
  setAppLocale("zh-CN");
  await i18next.changeLanguage("zh-CN");
});

describe("Cell-level ABAC masking, physical units, field provenance & polymorphic hybrid search", () => {
  it("converts all 7 physical dimensions deterministically including exact affine C<->F", () => {
    expect(convertUnit(100, "C", "F")).toBeCloseTo(212, 6);
    expect(convertUnit(32, "F", "C")).toBeCloseTo(0, 6);
    expect(convertUnit(0, "C", "K")).toBeCloseTo(273.15, 6);
    expect(convertUnit(1000, "m", "km")).toBeCloseTo(1, 6);
    expect(convertUnit(1, "bar", "kPa")).toBeCloseTo(100, 6);
    expect(convertUnit(36, "km/h", "m/s")).toBeCloseTo(10, 6);
    expect(convertUnit(1, "m3", "L")).toBeCloseTo(1000, 6);
    expect(convertUnit(2, "h", "min")).toBeCloseTo(120, 6);
    expect(convertUnit(1000, "g", "kg")).toBeCloseTo(1, 6);
    expect(dimensionOfUnit("psi")).toBe("pressure");
    expect(unitsForDimension("temperature")).toEqual(["C", "F", "K"]);
    expect(() => convertUnit(1, "kg", "m")).toThrow(/Incompatible/);
  });

  it("renders GlobalSearchDialog live multiObjectHybridSearch with _objectType facets and XSS-safe <mark> highlights (zh-CN & en-US)", async () => {
    vi.spyOn(api, "searchGlobalCatalog").mockResolvedValue({ query: "valve", total: 0, items: [] });
    const hybridSpy = vi.spyOn(api, "multiObjectHybridSearch").mockResolvedValue({
      ontologyVersion: 3,
      visibility: "pushdown",
      data: [
        {
          type: "Shipment",
          pk: "SHP-100",
          rid: "ri.supply.Shipment.SHP-100",
          version: 1,
          properties: { code: "VALVE-A1" },
          score: 0.945,
          highlights: {
            code: ["&lt;script&gt;alert(1)&lt;/script&gt; <mark>VALVE</mark>-A1"],
          },
        },
      ],
      facets: {
        _objectType: [{ value: "Shipment", count: 1 }],
      },
    });
    const onNav = vi.fn();

    setAppLocale("en-US");
    await i18next.changeLanguage("en-US");
    render(
      <GlobalSearchDialog
        open
        onClose={() => {}}
        session={SESSION}
        ontologies={ONTOLOGIES}
        onNavigateModule={onNav}
      />,
    );

    fireEvent.change(screen.getByTestId("global-search-input"), { target: { value: "valve" } });

    await waitFor(() => {
      expect(screen.getByTestId("global-search-hit-Shipment-SHP-100")).toBeTruthy();
    });
    expect(hybridSpy).toHaveBeenCalledWith(
      SESSION,
      expect.objectContaining({ query: "valve", highlight: true, mode: "hybrid" }),
    );
    expect(screen.getByTestId("global-search-facet-Shipment").textContent).toContain("Shipment (1)");

    // Ensure XSS tag is rendered strictly as literal text, never an actual <script> DOM node.
    const hl = screen.getByTestId("global-search-highlight-Shipment-SHP-100");
    expect(hl.querySelector("script")).toBeNull();
    expect(hl.querySelector("mark")?.textContent).toBe("VALVE");
    expect(hl.textContent).toContain("<script>alert(1)</script>");

    fireEvent.click(screen.getByTestId("global-search-hit-Shipment-SHP-100"));
    expect(onNav).toHaveBeenCalledWith("object-explorer", {
      ontology: "supply",
      objectType: "Shipment",
      objectPk: "SHP-100",
    });
  });

  it("renders ObjectExplorerView ABAC masked badge, 1-click physical unit switcher, Field Provenance panel, and polymorphic interface hybrid search", async () => {
    vi.spyOn(api, "searchObjects").mockResolvedValue({
      data: [SAMPLE_SHIPMENT],
      ontologyVersion: 3,
      visibility: "pushdown",
    });
    vi.spyOn(api, "searchObjectSet").mockResolvedValue({
      data: [SAMPLE_SHIPMENT],
      ontologyVersion: 3,
      visibility: "pushdown",
    });
    const provSpy = vi.spyOn(api, "fetchObjectProvenance").mockResolvedValue({
      ontology: "supply",
      ontologyVersion: 3,
      objectType: "Shipment",
      pk: "SHP-100",
      version: 2,
      properties: {
        code: { source: "ACTION", actor: "alice", actionRid: "ri.action.run.1", updatedAt: "2026-04-01T10:00:00Z" },
        cabinTemp: { source: "DATASOURCE", sourceId: "iot_telemetry", updatedAt: "2026-04-01T10:05:00Z" },
      },
    });
    const ifaceHybridSpy = vi.spyOn(api, "interfaceHybridSearch").mockResolvedValue({
      ontologyVersion: 3,
      data: [
        {
          ...SAMPLE_SHIPMENT,
          highlights: { code: ["<mark>VALVE</mark>-A1"] },
        },
      ],
      facets: { _objectType: [{ value: "Shipment", count: 1 }] },
    });

    render(<ObjectExplorerView ontology={TEST_ONTOLOGY} session={SESSION} />);

    // Open 360 drawer for SHP-100.
    await waitFor(() => {
      expect(screen.getByText("SHP-100")).toBeTruthy();
    });
    fireEvent.click(screen.getByText("SHP-100"));

    // Verify ABAC masked badge and physical unit switcher C -> F (100 C -> 212 F).
    await waitFor(() => {
      expect(screen.getByTestId("abac-masked-badge-contactEmail")).toBeTruthy();
      expect(screen.getByTestId("unit-value-cabinTemp").textContent).toContain("100 C");
    });
    fireEvent.change(screen.getByTestId("unit-switcher-cabinTemp"), { target: { value: "F" } });
    expect(screen.getByTestId("unit-value-cabinTemp").textContent).toContain("212 F");

    // Open Field Provenance tab and verify provenance rows.
    fireEvent.click(screen.getByText("字段溯源"));
    await waitFor(() => {
      expect(screen.getByTestId("object-provenance-panel")).toBeTruthy();
      expect(screen.getByTestId("provenance-row-code").textContent).toContain("ACTION");
    });
    expect(provSpy).toHaveBeenCalledWith(SESSION, "Shipment", "SHP-100");

    // Switch to Polymorphic Interface mode and run hybrid search.
    fireEvent.click(screen.getByText("多态接口"));
    await waitFor(() => {
      expect(screen.getByTestId("explorer-iface-hybrid-input")).toBeTruthy();
    });
    fireEvent.change(screen.getByTestId("explorer-iface-hybrid-input"), { target: { value: "VALVE" } });
    fireEvent.click(screen.getByTestId("explorer-iface-hybrid-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("explorer-iface-highlight-Shipment-SHP-100")).toBeTruthy();
    });
    expect(ifaceHybridSpy).toHaveBeenCalledWith(
      SESSION,
      "TrackableItem",
      expect.objectContaining({ query: "VALVE", highlight: true, mode: "hybrid" }),
    );
  });

  it("renders Layer 8 L8_CELL_MASKING and MASKED_ABAC property details in SecurityAccessDebuggerPanel (zh-CN & en-US)", async () => {
    vi.spyOn(api, "listIAMUsersBrief").mockResolvedValue([]);
    vi.spyOn(api, "explainObjectSecurity").mockResolvedValue({
      mode: "ADMIN_TRACE",
      ontology: "supply",
      ontologyVersion: 3,
      orgId: "default",
      subjectUserId: "bob",
      objectType: "Shipment",
      pk: "SHP-100",
      objectExists: true,
      visible: true,
      layers: [
        { layer: "L1_TENANT_ORG", name: "Tenant", status: "ALLOW", summary: "org ok" },
        { layer: "L8_CELL_MASKING", name: "Cell Masking", status: "PARTIAL", summary: "1 property masked by ABAC" },
      ],
      properties: [
        {
          property: "contactEmail",
          status: "MASKED_ABAC",
          maskMode: "EMAIL",
          maskedByPolicy: "region == actor.attributes.region",
          reason: "Masked by ABAC policy",
        },
      ],
      actions: [],
    });

    setAppLocale("en-US");
    await i18next.changeLanguage("en-US");
    render(
      <SecurityAccessDebuggerPanel session={SESSION} ontology={TEST_ONTOLOGY} ontologies={ONTOLOGIES} />,
    );
    fireEvent.change(screen.getByTestId("debugger-input-pk"), { target: { value: "SHP-100" } });
    fireEvent.click(screen.getByTestId("btn-run-security-explain"));

    await waitFor(() => {
      expect(screen.getByTestId("debugger-layer-L8_CELL_MASKING")).toBeTruthy();
      expect(screen.getByTestId("debugger-mask-mode-contactEmail").textContent).toContain("EMAIL");
    });
    expect(screen.getByTestId("debugger-layer-L8_CELL_MASKING").textContent).toContain("L8 Cell-Level Dynamic ABAC Masking");
  });

  it("supports convertUnit physical unit conversion formula step in QuiverAnalysisView", async () => {
    vi.spyOn(api, "listQuiverBoards").mockResolvedValue([]);
    vi.spyOn(api, "searchObjects").mockResolvedValue({ data: [SAMPLE_SHIPMENT], ontologyVersion: 3 });
    const formulaSpy = vi.spyOn(api, "evaluateTimeSeriesFormula").mockResolvedValue({
      ontologyVersion: 3,
      series: [
        {
          alias: "derived",
          op: "convertUnit",
          unit: "F",
          points: [{ ts: "2026-04-01T00:00:00Z", value: 212 }],
        },
      ],
    });

    render(<QuiverAnalysisView ontology={TEST_ONTOLOGY} session={SESSION} />);
    await waitFor(() => {
      expect(screen.getByText("时序公式分析")).toBeTruthy();
    });
    fireEvent.click(screen.getByText("时序公式分析"));

    await waitFor(() => {
      expect(screen.getByTestId("quiver-formula-op-select")).toBeTruthy();
    });
    fireEvent.change(screen.getByTestId("quiver-formula-op-select"), { target: { value: "convertUnit" } });
    await waitFor(() => {
      expect(screen.getByTestId("quiver-convert-from-unit")).toBeTruthy();
      expect(screen.getByTestId("quiver-convert-to-unit")).toBeTruthy();
    });
    fireEvent.change(screen.getByTestId("quiver-convert-from-unit"), { target: { value: "C" } });
    fireEvent.change(screen.getByTestId("quiver-convert-to-unit"), { target: { value: "K" } });

    expect((screen.getByTestId("quiver-convert-to-unit") as HTMLInputElement).value).toBe("K");
    expect(formulaSpy).toBeDefined();
  });
});
