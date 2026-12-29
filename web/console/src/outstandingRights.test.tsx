import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import { IamConsoleView } from "./modules/IamConsoleView";

const session: SessionConfig = {
  ontology: "mro",
  branch: "main",
  actor: "admin",
  groups: "sys_admin",
  scenarioId: "",
  token: "test-jwt",
};

function jsonRes(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

/** Renders the IAM console. Requests that are not in `answers` get an empty object. */
function renderConsole(answers: Record<string, () => Response>) {
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const path = Object.keys(answers).find((p) => new URL(url, "http://console.test").pathname.endsWith(p));
    return path ? answers[path]() : jsonRes({});
  });
  render(
    <ToastProvider>
      <IamConsoleView session={session} />
    </ToastProvider>,
  );
}

/** Opens a page from the menu on the left. */
async function open(label: string) {
  fireEvent.click(await within(screen.getByRole("complementary")).findByRole("button", { name: new RegExp(i18n.t(label)) }));
}

const lacking = {
  refused: 1,
  removalWaiting: 1,
  waiting: 1200,
  tuples: [
    { user: "user:night shift", relation: "member", object: "group:hangar", store: "s1", state: "REFUSED", reason: 'the name "user:night shift" must not contain spaces' },
    { user: "user:mia", relation: "member", object: "group:tower", store: "s1", state: "REMOVAL_WAITING" },
    { user: "user:noa", relation: "member", object: "group:tower", store: "s1", state: "WAITING" },
  ],
};

describe("Rights that OpenFGA lacks", () => {
  beforeEach(async () => {
    vi.restoreAllMocks();
    setAppLocale("zh-CN");
    await i18n.changeLanguage("zh-CN");
  });

  it("counts them in the menu and lists them with the reason on the OpenFGA page", async () => {
    renderConsole({ "/fga/tuples/outstanding": () => jsonRes(lacking) });
    const menu = await screen.findByRole("button", { name: /1202/ });
    fireEvent.click(menu);
    const card = await screen.findByTestId("outstanding-rights");
    expect(card.textContent).toContain("1 项权限被 OpenFGA 拒绝");
    expect(card.textContent).toContain("1 项已收回的权限可能仍然有效");
    expect(card.textContent).toContain("1200 项新权限尚未生效");
    const refused = within(card).getByText("user:night shift").closest("tr");
    expect(refused?.textContent).toContain("被拒绝");
    expect(refused?.textContent).toContain('the name "user:night shift" must not contain spaces');
    expect(card.textContent).toContain("仅显示前 3 项，共 1202 项");
  });

  it("shows no warning while OpenFGA has everything", async () => {
    renderConsole({ "/fga/tuples/outstanding": () => jsonRes({ refused: 0, removalWaiting: 0, waiting: 0, tuples: [] }) });
    await open("iam.navOpenFga");
    await screen.findByText(i18n.t("iam.fgaTitle"));
    expect(screen.queryByTestId("outstanding-rights")).toBeNull();
    expect(screen.queryByText(i18n.t("iam.outstandingLoadFailed"))).toBeNull();
  });

  it("says that it could not check, except to administrators who may not see it", async () => {
    let status = 500;
    renderConsole({ "/fga/tuples/outstanding": () => jsonRes({ errorCode: "STORE_ERROR", message: "database is down" }, status) });
    await open("iam.navOpenFga");
    await screen.findByText(i18n.t("iam.outstandingLoadFailed"));
    status = 403;
    await open("iam.navUsers");
    fireEvent.click(await screen.findByRole("button", { name: i18n.t("common.refresh") }));
    await open("iam.navOpenFga");
    await waitFor(() => expect(screen.queryByText(i18n.t("iam.outstandingLoadFailed"))).toBeNull());
  });

  it("lists the entries of a directory batch that were not saved", async () => {
    renderConsole({
      "/scim/sync": () =>
        jsonRes({ groupsUpserted: 0, usersUpserted: 1, fgaTuples: 2, refused: [{ kind: "user", name: "new hire", reason: "must not contain spaces" }] }),
    });
    await open("iam.navProviders");
    fireEvent.click(await screen.findByRole("button", { name: i18n.t("iam.btnRunScim") }));
    expect((await screen.findByTestId("directory-refused")).textContent).toContain("用户 new hire: must not contain spaces");
    expect(screen.queryByText(i18n.t("iam.toastScimDone"))).toBeNull();
  });
});
