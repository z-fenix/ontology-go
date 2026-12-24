import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as api from "./api";
import { EntityResolutionDrawer } from "./components/EntityResolutionDrawer";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import { ObjectExplorerView } from "./modules/ObjectExplorerView";
import type { CompiledOntology, ObjectType } from "./types";

const materialOT: ObjectType = {
  apiName: "Material",
  displayName: "物料主数据",
  i18n: { "zh-CN": { displayName: "物料主数据" }, "en-US": { displayName: "Material Catalog" } },
  primaryKey: "materialId",
  titleProperty: "materialName",
  entityResolution: {
    enabled: true,
    threshold: 0.65,
    matchFields: [
      { property: "sku", weight: 0.5, matcher: "exact" },
      { property: "materialName", weight: 0.5, matcher: "trigram" },
    ],
  },
  properties: {
    materialId: { apiName: "materialId", type: { base: "string" }, required: true },
    sku: { apiName: "sku", type: { base: "string" }, required: true },
    materialName: { apiName: "materialName", type: { base: "string" }, required: true },
  },
  propertyOrder: ["materialId", "sku", "materialName"],
};

const sampleOntology: CompiledOntology = {
  apiName: "supply_chain",
  displayName: "Supply Chain",
  version: 5,
  objectTypes: { Material: materialOT },
  linkTypes: {},
  actionTypes: {},
};

const baseSession: api.SessionConfig = {
  ontology: "supply_chain",
  actor: "alice",
  groups: "sys_admin",
  token: "",
  scenarioId: "",
  branch: "main",
};

describe("Temporal asOf slicing and Master Data Entity Resolution UI", () => {
  beforeEach(async () => {
    vi.restoreAllMocks();
    await i18n.changeLanguage("en-US");
  });

  afterEach(async () => {
    await i18n.changeLanguage("zh-CN");
  });

  it("triggers point-in-time search with asOf and disables asOf when Scenario is active", async () => {
    const searchSpy = vi.spyOn(api, "searchObjects").mockResolvedValue({
      data: [
        {
          type: "Material",
          pk: "MAT-1",
          rid: "rid-1",
          version: 1,
          properties: { materialId: "MAT-1", sku: "SKU-001", materialName: "Titanium Bolt" },
        },
      ],
      ontologyVersion: 5,
    });

    const { rerender } = render(
      <ToastProvider>
        <ObjectExplorerView ontology={sampleOntology} session={baseSession} />
      </ToastProvider>,
    );

    await waitFor(() => expect(searchSpy).toHaveBeenCalled());
    expect(screen.getByTestId("open-entity-resolution-btn")).toBeTruthy();

    fireEvent.click(screen.getByTestId("temporal-preset-1h"));
    await waitFor(() => {
      const lastCall = searchSpy.mock.calls[searchSpy.mock.calls.length - 1];
      expect(typeof lastCall[2].asOf).toBe("string");
      expect(String(lastCall[2].asOf)).toMatch(/^\d{4}-\d{2}-\d{2}T/);
    });
    expect(screen.getByTestId("temporal-asof-reset-btn")).toBeTruthy();

    fireEvent.click(screen.getByTestId("temporal-asof-reset-btn"));
    await waitFor(() => {
      const lastCall = searchSpy.mock.calls[searchSpy.mock.calls.length - 1];
      expect(lastCall[2].asOf).toBeUndefined();
    });

    rerender(
      <ToastProvider>
        <ObjectExplorerView
          ontology={sampleOntology}
          session={{ ...baseSession, scenarioId: "sc_active_1" }}
        />
      </ToastProvider>,
    );
    expect((screen.getByTestId("temporal-preset-1h") as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByTestId("temporal-asof-bar").textContent).toContain("Exit the active Scenario");
  });

  it("scans duplicate candidates, executes governed merge, and handles 409 UNMERGE_CONFLICT with admin force", async () => {
    await i18n.changeLanguage("zh-CN");

    vi.spyOn(api, "findDuplicateObjects").mockResolvedValue({
      objectType: "Material",
      ontologyVersion: 5,
      threshold: 0.65,
      scannedObjects: 2,
      candidates: [
        {
          left: {
            type: "Material",
            pk: "MAT-1",
            rid: "rid-1",
            version: 1,
            properties: { materialId: "MAT-1", sku: "SKU-001", materialName: "钛合金螺栓 M12" },
          },
          right: {
            type: "Material",
            pk: "MAT-DUP",
            rid: "rid-2",
            version: 1,
            properties: { materialId: "MAT-DUP", sku: "SKU-001", materialName: "钛合金螺栓 M12 备件" },
          },
          score: 0.91,
          fieldScores: [
            { property: "sku", matcher: "exact", weight: 0.5, score: 1, leftValue: "SKU-001", rightValue: "SKU-001" },
            { property: "materialName", matcher: "trigram", weight: 0.5, score: 0.82, leftValue: "钛合金螺栓 M12", rightValue: "钛合金螺栓 M12 备件" },
          ],
        },
      ],
    });
    const mergeSpy = vi.spyOn(api, "mergeObjects").mockResolvedValue({
      id: "mrg_123456",
      orgId: "default",
      ontology: "supply_chain",
      objectType: "Material",
      targetPk: "MAT-1",
      sourcePks: ["MAT-DUP"],
      status: "ACTIVE",
      targetAfterVersion: 2,
      migratedLinks: [{ kind: "FK", linkType: "OrderMaterial", holderType: "SupplyOrder", holderPk: "SO-1" }],
      actor: "alice",
      reason: "合并重复物料",
      mergedAt: new Date().toISOString(),
    });
    vi.spyOn(api, "listEntityMerges").mockResolvedValue([
      {
        id: "mrg_123456",
        orgId: "default",
        ontology: "supply_chain",
        objectType: "Material",
        targetPk: "MAT-1",
        sourcePks: ["MAT-DUP"],
        status: "ACTIVE",
        targetAfterVersion: 2,
        migratedLinks: [{ kind: "FK", linkType: "OrderMaterial", holderType: "SupplyOrder", holderPk: "SO-1" }],
        actor: "alice",
        reason: "合并重复物料",
        mergedAt: new Date().toISOString(),
      },
    ]);
    const unmergeSpy = vi
      .spyOn(api, "unmergeObjects")
      .mockRejectedValueOnce(
        new api.ApiError(409, "UNMERGE_CONFLICT", "target modified", {
          targetPk: "MAT-1",
          expectedVersion: 2,
          currentVersion: 3,
        }),
      )
      .mockResolvedValueOnce({
        id: "mrg_123456",
        orgId: "default",
        ontology: "supply_chain",
        objectType: "Material",
        targetPk: "MAT-1",
        sourcePks: ["MAT-DUP"],
        status: "UNMERGED",
        targetAfterVersion: 2,
        actor: "alice",
        reason: "合并重复物料",
        mergedAt: new Date().toISOString(),
      });

    const onChanged = vi.fn();
    render(
      <ToastProvider>
        <EntityResolutionDrawer
          open
          onClose={() => {}}
          session={baseSession}
          objectType={materialOT}
          onChanged={onChanged}
        />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("duplicate-pair-0")).toBeTruthy());
    fireEvent.change(screen.getByTestId("entity-merge-reason-input"), { target: { value: "合并重复录入物料" } });
    fireEvent.click(screen.getByTestId("entity-merge-submit-btn"));

    await waitFor(() => expect(mergeSpy).toHaveBeenCalledTimes(1));
    expect(mergeSpy.mock.calls[0][2].targetPk).toBe("MAT-1");
    expect(mergeSpy.mock.calls[0][2].sourcePks).toEqual(["MAT-DUP"]);

    fireEvent.click(screen.getByTestId("entity-resolution-tab-ledger"));
    await waitFor(() => expect(screen.getByTestId("entity-unmerge-btn-mrg_123456")).toBeTruthy());
    fireEvent.click(screen.getByTestId("entity-unmerge-btn-mrg_123456"));

    await waitFor(() => expect(screen.getByTestId("force-unmerge-confirm-btn")).toBeTruthy());
    fireEvent.change(screen.getByTestId("force-unmerge-reason-input"), { target: { value: "管理员核验后强制拆分" } });
    fireEvent.click(screen.getByTestId("force-unmerge-confirm-btn"));

    await waitFor(() => expect(unmergeSpy).toHaveBeenCalledTimes(2));
    expect(unmergeSpy.mock.calls[1][2]).toEqual({ force: true, reason: "管理员核验后强制拆分" });
  });
});
