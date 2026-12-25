import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as api from "./api";
import { EntityResolutionDrawer } from "./components/EntityResolutionDrawer";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import { translateApiError } from "./i18n/ontology";
import type { ObjectType, ObjectView } from "./types";

const material: ObjectType = {
  apiName: "Material",
  displayName: "物料",
  primaryKey: "materialId",
  titleProperty: "name",
  entityResolution: { enabled: true, threshold: 0.65, matchFields: [{ property: "name", weight: 1 }] },
  properties: {
    materialId: { apiName: "materialId", type: { base: "string" }, required: true },
    name: { apiName: "name", type: { base: "string" }, required: true },
    leadDays: { apiName: "leadDays", type: { base: "integer" } },
    unitCost: { apiName: "unitCost", type: { base: "double" } },
    auditNote: { apiName: "auditNote", type: { base: "string" } },
  },
  propertyOrder: ["materialId", "name", "leadDays", "unitCost", "auditNote"],
};

const session: api.SessionConfig = {
  ontology: "supply_chain", actor: "alice", groups: "", token: "", scenarioId: "", branch: "main",
};

function view(pk: string, leadDays: number | null, auditNote: string | null, redacted: string[]): ObjectView {
  return {
    type: "Material", pk, rid: `rid-${pk}`, version: 1, __redacted: redacted,
    properties: { materialId: pk, name: "Battery cell", leadDays, unitCost: null, auditNote },
  };
}

async function openMergePage(left: ObjectView, right: ObjectView) {
  vi.spyOn(api, "findDuplicateObjects").mockResolvedValue({
    objectType: "Material", ontologyVersion: 5, threshold: 0.65, scannedObjects: 2,
    candidates: [{ left, right, score: 0.92, fieldScores: [] }],
  });
  vi.spyOn(api, "listEntityMerges").mockResolvedValue([]);
  const merge = vi.spyOn(api, "mergeObjects").mockResolvedValue({
    id: "mrg_1", orgId: "default", ontology: "supply_chain", objectType: "Material", targetPk: left.pk, sourcePks: [right.pk],
    status: "ACTIVE", targetAfterVersion: 2, actor: "alice", reason: "same cell", mergedAt: new Date().toISOString(),
  });
  render(
    <ToastProvider>
      <EntityResolutionDrawer open onClose={() => {}} session={session} objectType={material} onChanged={() => {}} />
    </ToastProvider>,
  );
  await waitFor(() => expect(screen.getByTestId("duplicate-pair-0")).toBeTruthy());
  const submit = async () => {
    fireEvent.change(screen.getByTestId("entity-merge-reason-input"), { target: { value: "重复录入的电芯" } });
    fireEvent.click(screen.getByTestId("entity-merge-submit-btn"));
    await waitFor(() => expect(merge).toHaveBeenCalledTimes(1));
    return merge.mock.calls[0][2];
  };
  return { submit };
}

// The two choices of a field, left and right.
function choices(field: string): HTMLInputElement[] {
  return Array.from(document.querySelectorAll<HTMLInputElement>(`input[name="merge-field-${field}"]`));
}

describe("Merging objects with fields hidden from the user", () => {
  beforeEach(async () => {
    vi.restoreAllMocks();
    await i18n.changeLanguage("zh-CN");
  });
  afterEach(() => vi.restoreAllMocks());

  it("shows them as redacted, does not let them be chosen and never sends them", async () => {
    // auditNote is hidden on one of the objects only.
    const { submit } = await openMergePage(
      view("MAT-1", 10, "checked", ["unitCost"]),
      view("MAT-1A", 20, null, ["unitCost", "auditNote"]),
    );
    for (const field of ["unitCost", "auditNote"]) {
      expect(choices(field).map((c) => c.disabled)).toEqual([true, true]);
      expect(choices(field).map((c) => c.checked)).toEqual([true, false]);
      fireEvent.click(choices(field)[1]);
    }
    const cost = choices("unitCost")[0].closest("tr")!;
    expect(cost.textContent!.match(/已脱敏/g)).toHaveLength(2);
    expect(cost.textContent).toContain("保留 MAT-1 原来的值");
    const note = choices("auditNote")[0].closest("tr")!;
    expect(note.textContent!.match(/已脱敏/g)).toHaveLength(1);

    fireEvent.click(choices("leadDays")[1]);
    expect((await submit()).fieldResolutions).toEqual({ leadDays: 20 });
  });

  it("follows the object to keep", async () => {
    const { submit } = await openMergePage(view("MAT-1", 10, "a", ["unitCost"]), view("MAT-1A", 20, "b", ["unitCost"]));
    fireEvent.click(screen.getByTestId("merge-target-right-btn"));
    expect(choices("unitCost").map((c) => c.checked)).toEqual([false, true]);
    expect(choices("unitCost")[0].closest("tr")!.textContent).toContain("保留 MAT-1A 原来的值");
    expect(await submit()).toMatchObject({ targetPk: "MAT-1A", sourcePks: ["MAT-1"], fieldResolutions: {} });
  });

  it("still lets an empty value be chosen if it is visible", async () => {
    const { submit } = await openMergePage(view("MAT-1", 10, "a", []), view("MAT-1A", null, "a", []));
    fireEvent.click(choices("leadDays")[1]);
    expect((await submit()).fieldResolutions).toEqual({ leadDays: null });
  });

  it("explains refusals of the server in Chinese", () => {
    const text = (code: string) => translateApiError(new api.ApiError(409, code, "technical message"), i18n.t);
    expect(text("MERGE_REQUIRES_MAIN")).toContain("只能在主干上");
    expect(text("FORCE_UNMERGE_FORBIDDEN")).toContain("组织管理员");
    expect(text("MERGE_NOT_FOUND")).toContain("合并记录");
  });
});
