import { fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ActionUndoModal } from "./components/ActionUndoModal";
import { SavedObjectSetsDrawer } from "./components/SavedObjectSetsDrawer";
import { setAppLocale } from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { OntologyManagerView } from "./modules/OntologyManagerView";
import { startBackend } from "./testing/backend";
import { ontology, renderPage, session } from "./testing/fixtures";
import type { ActionRunRecord, CompiledOntology, SavedObjectSet } from "./types";

function collectLeafEntries(obj: Record<string, unknown>, prefix = ""): Array<[string, string]> {
  const out: Array<[string, string]> = [];
  for (const [k, v] of Object.entries(obj)) {
    const path = prefix ? `${prefix}.${k}` : k;
    if (typeof v === "string") {
      out.push([path, v]);
    } else if (v && typeof v === "object") {
      out.push(...collectLeafEntries(v as Record<string, unknown>, path));
    }
  }
  return out;
}

describe("semantic and action kernel console UX & bilingual purity", () => {
  it("keeps zh-CN and en-US dictionaries 100% symmetric with zero mixed-language leakage", () => {
    const sections = ["actionUndo", "savedSets", "modelingExtra", "errors"] as const;
    for (const sec of sections) {
      const zhEntries = collectLeafEntries(zhCN[sec] as unknown as Record<string, unknown>);
      const enEntries = collectLeafEntries(enUS[sec] as unknown as Record<string, unknown>);
      expect(zhEntries.map(([k]) => k).sort(), `${sec} key mismatch`).toEqual(enEntries.map(([k]) => k).sort());

      for (const [k, val] of enEntries) {
        expect(val, `en-US ${sec}.${k} leaks CJK`).not.toMatch(/[\u4e00-\u9fff]/);
      }
      for (const [k, val] of zhEntries) {
        expect(val, `zh-CN ${sec}.${k} should contain localized Chinese`).toMatch(/[\u4e00-\u9fff]/);
      }
    }
  });

  it("handles 409 UNDO_CONFLICT in ActionUndoModal and succeeds on admin force override", async () => {
    const undoPayloads: Array<Record<string, unknown>> = [];
    let attempt = 0;

    startBackend({
      "POST /action/api/v1/ontologies/fleet/actionRuns/act_run_1/undo": (req) => {
        attempt += 1;
        undoPayloads.push(req.body as Record<string, unknown>);
        if (attempt === 1) {
          return new Response(
            JSON.stringify({
              errorCode: "UNDO_CONFLICT",
              message: "undo conflict",
              details: {
                conflicts: [
                  {
                    objectType: "Aircraft",
                    pk: "N101",
                    expectedVersion: 2,
                    currentVersion: 3,
                    currentDeleted: false,
                    reason: "object modified after action run",
                  },
                ],
              },
            }),
            { status: 409, headers: { "Content-Type": "application/json" } },
          );
        }
        return {
          undoActionRid: "act_undo_9",
          revertedActionRid: "act_run_1",
          status: "COMMITTED",
          appliedEdits: 1,
        };
      },
    });

    const run: ActionRunRecord = {
      actionRid: "act_run_1",
      actionType: "groundAircraft",
      actorId: "alice",
      actorKind: "user",
      status: "COMMITTED",
      createdAt: "2026-12-22T08:00:00Z",
    };

    const onClose = vi.fn();
    const onUndone = vi.fn();

    setAppLocale("en-US");
    renderPage(
      <ActionUndoModal
        open
        run={run}
        ontology={ontology}
        session={session}
        onClose={onClose}
        onUndone={onUndone}
      />,
    );

    const reasonInput = screen.getByPlaceholderText(enUS.actionUndo.reasonPlaceholder);
    fireEvent.change(reasonInput, { target: { value: "Rollback mistaken edit" } });
    fireEvent.click(screen.getByRole("button", { name: enUS.actionUndo.btnConfirm }));

    await waitFor(() => {
      expect(screen.getByText("Aircraft/N101")).toBeTruthy();
      expect(screen.getByText("v2")).toBeTruthy();
      expect(screen.getByText("v3")).toBeTruthy();
    });

    const forceBtn = screen.getByRole("button", { name: enUS.actionUndo.btnForceConfirm });
    fireEvent.click(forceBtn);

    await waitFor(() => {
      expect(onUndone).toHaveBeenCalledTimes(1);
      expect(onClose).toHaveBeenCalledTimes(1);
    });

    expect(undoPayloads).toHaveLength(2);
    expect(undoPayloads[0]).toMatchObject({ reason: "Rollback mistaken edit" });
    expect(undoPayloads[1]).toMatchObject({ reason: "Rollback mistaken edit", force: true });
  });

  it("creates, shares, and loads Saved ObjectSets in SavedObjectSetsDrawer", async () => {
    const store: SavedObjectSet[] = [];
    let sharesReplacedPayload: Record<string, unknown> | null = null;

    startBackend({
      "GET /query/api/v1/ontologies/fleet/savedObjectSets": () => ({ data: store }),
      "POST /query/api/v1/ontologies/fleet/savedObjectSets": (req) => {
        const body = req.body as Record<string, unknown>;
        const item: SavedObjectSet = {
          objectSetId: "sos_high_risk",
          ontology: "fleet",
          name: String(body.name || ""),
          description: body.description ? String(body.description) : undefined,
          tags: [],
          kind: (body.kind as "DYNAMIC" | "STATIC") || "DYNAMIC",
          resultKind: "object",
          resultType: "Aircraft",
          visibility: (body.visibility as "PRIVATE" | "SHARED" | "ORG") || "PRIVATE",
          createdBy: "alice",
          createdAt: "2026-12-22T08:10:00Z",
          updatedAt: "2026-12-22T08:10:00Z",
          myRole: "OWNER",
          shares: [],
        };
        store.unshift(item);
        return item;
      },
      "GET /query/api/v1/ontologies/fleet/savedObjectSets/sos_high_risk/shares": () => ({ data: [] }),
      "PUT /query/api/v1/ontologies/fleet/savedObjectSets/sos_high_risk/shares": (req) => {
        sharesReplacedPayload = req.body as Record<string, unknown>;
        if (store[0]) {
          store[0].visibility = (sharesReplacedPayload.visibility as "SHARED") || "SHARED";
        }
        return { data: sharesReplacedPayload.shares ?? [] };
      },
    });

    const onLoadSavedSet = vi.fn();
    const onClose = vi.fn();

    setAppLocale("en-US");
    renderPage(
      <SavedObjectSetsDrawer
        open
        onClose={onClose}
        ontology={ontology}
        session={session}
        currentObjectType="Aircraft"
        currentAst={{ base: { objectType: "Aircraft" } }}
        currentStaticPks={["N101", "N102"]}
        onLoadSavedSet={onLoadSavedSet}
      />,
    );

    await waitFor(() => {
      expect(screen.getByText(enUS.savedSets.emptyTitle)).toBeTruthy();
    });

    fireEvent.change(screen.getByTestId("saved-set-name-input"), { target: { value: "High Risk Fleet" } });
    fireEvent.click(screen.getByTestId("saved-set-create-btn"));

    await waitFor(() => {
      expect(screen.getByText("High Risk Fleet")).toBeTruthy();
    });

    // Open share modal, grant bob VIEWER, save
    fireEvent.click(screen.getByRole("button", { name: enUS.savedSets.btnShare }));
    await waitFor(() => {
      expect(screen.getByPlaceholderText(enUS.savedSets.sharePrincipalPlaceholder)).toBeTruthy();
    });
    fireEvent.change(screen.getByPlaceholderText(enUS.savedSets.sharePrincipalPlaceholder), { target: { value: "bob" } });
    fireEvent.click(screen.getByRole("button", { name: enUS.savedSets.btnAddGrant }));
    fireEvent.click(screen.getByRole("button", { name: enUS.savedSets.btnSaveShares }));

    await waitFor(() => {
      expect(sharesReplacedPayload).not.toBeNull();
    });
    expect(sharesReplacedPayload).toMatchObject({
      shares: [{ principalKind: "USER", principalId: "bob", role: "VIEWER" }],
    });

    // Load saved ObjectSet
    fireEvent.click(screen.getByRole("button", { name: enUS.savedSets.btnLoad }));
    expect(onLoadSavedSet).toHaveBeenCalledWith(expect.objectContaining({ objectSetId: "sos_high_risk", name: "High Risk Fleet" }));
    expect(onClose).toHaveBeenCalled();
  });

  it("renders multi-datasource fusion, objectified link, undoable:false, and interface inheritance badges in OntologyManagerView", async () => {
    const richOntology = {
      ...ontology,
      objectTypes: {
        ...ontology.objectTypes,
        Aircraft: {
          ...ontology.objectTypes.Aircraft,
          implements: ["FlyingAsset", "TrackedAsset"],
          directImplements: ["FlyingAsset"],
          datasources: [
            {
              id: "erp_primary",
              connector: "erp_pg",
              table: "aircraft_master",
              primaryKeyColumn: "tail",
              lifecycle: "PRIMARY",
              priority: 10,
              columnMapping: { tail: "tail", status: "status" },
            },
            {
              id: "telemetry_enrich",
              connector: "iot_pg",
              table: "aircraft_hours",
              primaryKeyColumn: "tail_id",
              lifecycle: "ENRICHMENT",
              priority: 20,
              columnMapping: { flightHours: "hrs" },
            },
          ],
        },
        CrewAssignment: {
          apiName: "CrewAssignment",
          primaryKey: "assignmentId",
          titleProperty: "assignmentId",
          properties: {
            assignmentId: { apiName: "assignmentId", type: { base: "string" } },
            aircraftTail: { apiName: "aircraftTail", type: { base: "string" } },
            pilotId: { apiName: "pilotId", type: { base: "string" } },
          },
          propertyOrder: ["assignmentId", "aircraftTail", "pilotId"],
        },
        Pilot: {
          apiName: "Pilot",
          primaryKey: "pilotId",
          titleProperty: "pilotId",
          properties: { pilotId: { apiName: "pilotId", type: { base: "string" } } },
          propertyOrder: ["pilotId"],
        },
      },
      linkTypes: {
        aircraftPilots: {
          apiName: "aircraftPilots",
          from: { objectType: "Aircraft", apiName: "pilots", cardinality: "MANY" },
          to: { objectType: "Pilot", apiName: "aircraft", cardinality: "MANY" },
          viaObjectType: {
            objectType: "CrewAssignment",
            fromProperty: "aircraftTail",
            toProperty: "pilotId",
          },
        },
      },
      interfaceTypes: {
        TrackedAsset: {
          apiName: "TrackedAsset",
          properties: {
            tail: { apiName: "tail", type: { base: "string" }, required: true },
          },
        },
        FlyingAsset: {
          apiName: "FlyingAsset",
          extends: ["TrackedAsset"],
          ancestors: ["TrackedAsset"],
          properties: {
            tail: { apiName: "tail", type: { base: "string" }, required: true, inheritedFrom: "TrackedAsset" },
            flightHours: { apiName: "flightHours", type: { base: "double" }, required: false },
          },
        },
      },
      actionTypes: {
        groundAircraft: {
          apiName: "groundAircraft",
          undoable: false,
          parameters: {},
          paramOrder: [],
          rules: [],
        },
      },
    } as unknown as CompiledOntology;

    startBackend({
      "GET /oms/api/v1/ontologies/fleet/codeRules": () => ({ data: [] }),
    });

    setAppLocale("zh-CN");
    renderPage(<OntologyManagerView ontology={richOntology} session={session} />);

    // Multi-datasource card & objectified link badge on Aircraft
    await waitFor(() => {
      expect(screen.getByText(/多数据源融合绑定/)).toBeTruthy();
      expect(screen.getByText("erp_primary")).toBeTruthy();
      expect(screen.getByText("telemetry_enrich")).toBeTruthy();
      expect(screen.getByText(zhCN.modelingExtra.primaryBadge)).toBeTruthy();
      expect(screen.getByText(zhCN.modelingExtra.enrichmentBadge)).toBeTruthy();
      expect(screen.getByText(zhCN.modelingExtra.objectifiedBadge)).toBeTruthy();
    });

    // Click inherited interface badge -> inspects FlyingAsset with extends & inheritedFrom
    const flyingMatches = screen.getAllByText("FlyingAsset");
    fireEvent.click(flyingMatches[flyingMatches.length - 1]);
    await waitFor(() => {
      expect(screen.getByText(/继承自接口/)).toBeTruthy();
      expect(screen.getByText("继承自 TrackedAsset")).toBeTruthy();
    });
  });
});
