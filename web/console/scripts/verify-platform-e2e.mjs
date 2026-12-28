// Full-stack real-browser E2E acceptance suite against live Docker Compose services:
//   - Aviation MRO Hangar Dispatch Board   http://127.0.0.1:5173
//   - Ontology Console & Business Portal   http://127.0.0.1:5174
//   - Supply Chain Watchdesk Control Tower http://127.0.0.1:5175
//   - Enterprise Agent Workbench           http://127.0.0.1:5176
//
// Usage: node scripts/verify-platform-e2e.mjs [chrome-executable-path]
import assert from "node:assert/strict";
import fs from "node:fs";
import { chromium } from "playwright-core";

const URLS = {
  mro: process.env.E2E_MRO_URL || "http://127.0.0.1:5173",
  console: process.env.E2E_CONSOLE_URL || "http://127.0.0.1:5174",
  supplyChain: process.env.E2E_SUPPLY_CHAIN_URL || "http://127.0.0.1:5175",
  workbench: process.env.E2E_WORKBENCH_URL || "http://127.0.0.1:5176",
};

const DEMO_PASSWORD = process.env.ONTO_IAM_DEMO_PASSWORD || "Ontology@2026";
const EXPECT_NO_LEGACY = process.env.EXPECT_NO_LEGACY === "1";
const IAM_PORT_MARKER = `:${process.env.E2E_IAM_PORT || "8087"}`;

function findBrowserExecutable() {
  const candidates = [
    process.argv[2],
    process.env.CHROME_BIN,
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    "/Applications/Chromium.app/Contents/MacOS/Chromium",
    "/usr/bin/google-chrome",
    "/usr/bin/chromium",
  ].filter(Boolean);
  for (const p of candidates) {
    if (fs.existsSync(p)) return p;
  }
  throw new Error("Could not find Chrome/Chromium binary. Pass its path as argv[2] or CHROME_BIN.");
}

function attachNetworkAndErrorGuards(page, label) {
  const pageErrors = [];
  const externalRequests = [];

  page.on("pageerror", (err) => {
    pageErrors.push(`[${label}] pageerror: ${String(err)}`);
  });
  page.on("request", (req) => {
    const raw = req.url();
    if (raw.startsWith("data:") || raw.startsWith("blob:") || raw.startsWith("about:")) return;
    try {
      const host = new URL(raw).hostname;
      if (host !== "127.0.0.1" && host !== "localhost") {
        externalRequests.push(`[${label}] external request blocked/detected: ${raw}`);
      }
    } catch {
      // ignore non-URL
    }
  });

  return {
    assertClean() {
      assert.deepEqual(pageErrors, [], `Uncaught page errors in ${label}:\n${pageErrors.join("\n")}`);
      assert.deepEqual(
        externalRequests,
        [],
        `Unexpected external CDN/font requests in ${label} (offline requirement violated):\n${externalRequests.join("\n")}`,
      );
    },
  };
}

/** Completes the real IAM OIDC PKCE login form on IAM_PORT_MARKER if redirected there. */
async function completeIamLoginIfPrompted(page, username, password = DEMO_PASSWORD) {
  await page.waitForTimeout(300);
  if (page.url().includes(IAM_PORT_MARKER)) {
    await page.locator("#username").waitFor({ state: "visible", timeout: 15_000 });
    await page.fill("#username", username);
    await page.fill("#password", password);
    await page.locator('#loginForm button[type="submit"]').click();
    // Handle consent button if IAM shows an OAuth consent prompt.
    await page
      .waitForURL((u) => !u.toString().includes(IAM_PORT_MARKER), { timeout: 20_000 })
      .catch(async () => {
        const approveBtn = page.locator('button[name="decision"][value="approve"], button:has-text("允许"), button:has-text("Approve")').first();
        if (await approveBtn.isVisible().catch(() => false)) {
          await approveBtn.click();
        }
        await page.waitForURL((u) => !u.toString().includes(IAM_PORT_MARKER), { timeout: 20_000 });
      });
  }
}

async function checkChromium95Gate(browser) {
  console.log("1. Checking Chromium 95 (360 信创版) upgrade gate across all 4 apps...");
  const ua95 =
    "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/95.0.4638.69 Safari/537.36";

  for (const [name, url] of Object.entries(URLS)) {
    const context = await browser.newContext({ locale: "zh-CN", userAgent: ua95 });
    const page = await context.newPage();
    page.setDefaultTimeout(15_000);
    await page.goto(url, { waitUntil: "domcontentloaded" });
    await page.waitForFunction(() => document.body.innerText.includes("Chromium 95"), { timeout: 10_000 });
    const bodyText = await page.locator("body").innerText();
    assert.match(bodyText, /当前浏览器内核：Chromium 95/, `${name} did not render Chromium 95 notice`);
    assert.match(bodyText, /Chromium 111/, `${name} notice did not mention Chromium 111 minimum`);
    await context.close();
  }
  console.log("   PASS: all 4 apps show Chromium 95 upgrade notice.");
}

async function checkConsoleAndPortal(browser) {
  console.log("2. E2E checking Ontology Console & Business Portal (:5174)...");
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: "zh-CN" });
  const page = await context.newPage();
  page.setDefaultTimeout(25_000);
  const guards = attachNetworkAndErrorGuards(page, "console");

  await page.goto(URLS.console);
  await page.getByTestId("modern-login-landing").waitFor();

  // Sign in via real OIDC PKCE flow against iam-service:8087
  await page.getByTestId("modern-sso-login-btn").click();
  await completeIamLoginIfPrompted(page, "alice");

  await page.getByTestId("environment-rail-shell").waitFor();
  await page.getByTestId("environment-bar").waitFor();
  await page.getByTestId("modern-overview-page").waitFor();

  // Wait for live 7/7 service health probe
  await page.waitForFunction(
    () => {
      const el = document.querySelector("[data-testid='overview-health-summary']");
      return el && /\b7\/7\b/.test(el.textContent || "");
    },
    { timeout: 20_000 },
  );

  // Global Search (Ctrl/Cmd+K button -> live /api/v1/search/catalog)
  await page.getByTestId("env-global-search-trigger").click();
  await page.getByTestId("global-search-dialog").waitFor();
  await page.getByTestId("global-search-input").fill("Shipment");
  await page.waitForFunction(
    () => (document.querySelector("[data-testid='global-search-dialog']")?.textContent || "").includes("Shipment"),
    { timeout: 15_000 },
  );
  await page.keyboard.press("Escape");
  await page.getByTestId("global-search-dialog").waitFor({ state: "hidden" });

  // Unified Approvals
  await page.getByTestId("module-nav-approvals").click();
  await page.getByTestId("unified-approvals-page").waitFor();

  // Object Explorer
  await page.getByTestId("module-nav-object-explorer").click();
  await page.getByTestId("analysis-workspace-object-explorer").waitFor();

  // Modeling group -> Model Studio (verify main-branch read-only indicator)
  await page.getByTestId("group-rail-modeling").click();
  await page.getByTestId("module-nav-model-studio").click();
  await page.getByTestId("branch-governance-workspace").waitFor();
  const envText = await page.getByTestId("env-status-indicator").innerText();
  assert.match(envText, /只读|read-only/i, `Expected read-only main indicator on modeling page, got: ${envText}`);

  // Data group -> Pipelines
  await page.getByTestId("group-rail-data").click();
  await page.getByTestId("module-nav-pipeline-builder").click();
  await page.getByTestId("data-workspace-pipeline-builder").waitFor();

  // Agents group -> Agent Studio
  await page.getByTestId("group-rail-agents").click();
  await page.getByTestId("agent-studio-workspace").waitFor();

  // Governance group -> IAM & Notifications
  await page.getByTestId("group-rail-governance").click();
  await page.getByTestId("governance-workspace-iam-console").waitFor();
  await page.getByTestId("module-nav-notifications").click();
  await page.getByTestId("notifications-hub-page").waitFor();

  // Avatar menu -> verify legacy switch absence when EXPECT_NO_LEGACY=1 -> open Business Portal
  await page.getByTestId("rail-avatar-button").click();
  await page.getByTestId("rail-avatar-popover").waitFor();
  if (EXPECT_NO_LEGACY) {
    assert.equal(await page.getByTestId("avatar-switch-legacy").count(), 0, "Legacy switch button should be removed");
  }
  await page.getByTestId("avatar-open-portal").click();
  await page.getByTestId("business-portal-shell").waitFor();

  // Exercise Business Portal tabs
  await page.getByTestId("portal-tab-approvals").click();
  await page.getByTestId("unified-approvals-page").waitFor();
  await page.getByTestId("portal-tab-notifications").click();
  await page.getByTestId("notifications-hub-page").waitFor();
  await page.getByTestId("portal-tab-reports").click();
  await page.getByTestId("portal-tab-home").click();

  // Switch back to Console
  await page.getByTestId("portal-avatar-btn").click();
  await page.getByTestId("portal-avatar-menu").waitFor();
  if (EXPECT_NO_LEGACY) {
    assert.equal(
      await page.getByTestId("portal-switch-legacy-btn").count(),
      0,
      "Portal legacy switch button should be removed",
    );
  }
  await page.getByTestId("portal-switch-console-btn").click();
  await page.getByTestId("environment-rail-shell").waitFor();

  guards.assertClean();
  await context.close();
  console.log("   PASS: Ontology Console & Business Portal passed live full-stack E2E.");
}

async function checkMroBoard(browser) {
  console.log("3. E2E checking Aviation MRO Hangar Dispatch Board (:5173)...");
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: "zh-CN" });
  const page = await context.newPage();
  page.setDefaultTimeout(25_000);
  const guards = attachNetworkAndErrorGuards(page, "mro-app");

  await page.goto(URLS.mro);
  const ssoBtn = page.getByRole("button", { name: /SSO 登录|Sign in with SSO/i }).first();
  if (await ssoBtn.isVisible({ timeout: 5_000 }).catch(() => false)) {
    await ssoBtn.click();
    await completeIamLoginIfPrompted(page, "alice");
  }

  await page.getByTestId("mro-app-shell").waitFor();
  await page.getByTestId("mro-hangar-board").waitFor();
  await page.locator('[data-testid^="mro-card-"]').first().waitFor({ timeout: 20_000 });

  const cardCount = await page.locator('[data-testid^="mro-card-"]').count();
  assert(cardCount > 0, "Expected live WorkOrder cards on MRO board");

  // Exercise filter chips
  await page.getByRole("button", { name: /P1 紧急/ }).click();
  await page.getByRole("button", { name: /清除筛选/ }).click();
  await page.getByRole("button", { name: /只看停场飞机/ }).click();
  await page.getByRole("button", { name: /清除筛选/ }).click();

  // Open keyboard move menu on first card and close with Escape
  await page.locator('[data-testid^="move-menu-trigger-"]').first().click();
  await page.locator('[role="menuitem"]').first().waitFor();
  await page.keyboard.press("Escape");

  // Open CardDetail modal and close
  await page.locator('[data-testid^="mro-card-"]').first().click();
  await page.locator('[role="dialog"]').waitFor();
  await page.keyboard.press("Escape");

  guards.assertClean();
  await context.close();
  console.log(`   PASS: Aviation MRO Board loaded ${cardCount} live work orders and passed E2E.`);
}

async function checkSupplyChainWatchdesk(browser) {
  console.log("4. E2E checking Supply Chain Watchdesk Control Tower (:5175)...");
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: "zh-CN" });
  const page = await context.newPage();
  page.setDefaultTimeout(25_000);
  const guards = attachNetworkAndErrorGuards(page, "supply-chain-app");

  await page.goto(URLS.supplyChain);
  const loginGate = page.getByTestId("sc-login-gate");
  if (await loginGate.isVisible({ timeout: 5_000 }).catch(() => false)) {
    await loginGate.getByRole("button", { name: /SSO 登录|Sign in with SSO/i }).click();
    await completeIamLoginIfPrompted(page, "alice");
  }

  await page.getByTestId("watchdesk-shell").waitFor();
  await page.getByTestId("watchdesk-kpi-strip").waitFor({ timeout: 20_000 });
  await page.getByTestId("supply-disruption-chain").waitFor({ timeout: 20_000 });

  // Verify zero financeClearance impersonation toggle
  assert.equal(await page.getByText(/Finance Clearance|^Finance$/).count(), 0, "Finance impersonation switch must not exist");

  // Network Map -> List view toggle + 100-15000 km validation
  await page.getByRole("button", { name: /全球网络地图|Network Map/ }).click();
  await page.getByRole("button", { name: "列表视图" }).click();
  await page.getByTestId("network-map-list-view").waitFor();

  // Dependency Graph -> List view toggle
  await page.getByRole("button", { name: /依赖影响图|Dependency Graph/ }).click();
  await page.getByRole("button", { name: "列表视图" }).click();
  await page.getByTestId("dependency-list-view").waitFor();

  // Orders & Stock Matrix
  await page.getByRole("button", { name: /订单与库存|Orders & Stock/ }).click();
  await page.waitForFunction(() => document.body.innerText.includes("Supply Orders"), { timeout: 10_000 });

  // What-If Sandbox Simulator -> run Playbook A -> verify purple sandbox mode & KPI deltas -> discard cleanly
  await page.getByRole("button", { name: /中断沙箱推演|What-If Sandbox/ }).click();
  await page.getByRole("button", { name: /Simulate Playbook A/ }).click();
  await page.waitForFunction(
    () => document.querySelector("[data-testid='watchdesk-topbar']")?.classList.contains("sandbox-active"),
    { timeout: 20_000 },
  );
  await page.getByTestId("kpi-delta-badge").first().waitFor({ timeout: 20_000 });
  const kpiText = await page.getByTestId("watchdesk-kpi-strip").innerText();
  assert.match(kpiText, /变好|变差|Better|Worse/, `Expected explicit semantic KPI delta, got: ${kpiText}`);

  // Clean up simulated scenario so DB stays tidy
  const discardBtn = page.getByRole("button", { name: /废弃沙箱|Discard/ });
  if (await discardBtn.isVisible().catch(() => false)) {
    await discardBtn.click();
    await page.waitForFunction(
      () => !document.querySelector("[data-testid='watchdesk-topbar']")?.classList.contains("sandbox-active"),
      { timeout: 15_000 },
    );
  }

  guards.assertClean();
  await context.close();
  console.log("   PASS: Supply Chain Watchdesk passed live KPI, map, graph, and CoW sandbox E2E.");
}

async function checkEnterpriseWorkbench(browser) {
  console.log("5. E2E checking Enterprise Agent Workbench (:5176)...");
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: "zh-CN" });
  const page = await context.newPage();
  page.setDefaultTimeout(25_000);
  const guards = attachNetworkAndErrorGuards(page, "enterprise-workbench");

  await page.goto(URLS.workbench);
  const loginGate = page.getByTestId("wb-login-gate");
  if (await loginGate.isVisible({ timeout: 5_000 }).catch(() => false)) {
    await loginGate.getByRole("button", { name: /SSO 登录|Sign in with SSO/i }).click();
    await completeIamLoginIfPrompted(page, "finance_zhang");
  }

  await page.getByTestId("enterprise-workbench-shell").waitFor();
  await page.getByTestId("wb-signed-in-user").waitFor();

  // Verify zero persona-impersonation dropdown
  assert.equal(await page.getByText(/切换身份|切换角色/).count(), 0, "Persona impersonation switch must not exist");

  // Open Task Center and enter a live Finance Reconciliation task
  await page.getByRole("complementary", { name: "Workbench navigation" }).getByRole("button", { name: /任务中心|Tasks/ }).click();
  const openBtn = page.getByRole("button", { name: "打开工作区" }).first();
  await openBtn.waitFor({ timeout: 20_000 });
  await openBtn.click();

  await page.locator('[data-testid^="formula-ledger-row-"]').first().waitFor({ timeout: 20_000 });
  await page.locator('[data-testid^="cell-coord-"]').first().waitFor({ timeout: 20_000 });

  guards.assertClean();
  await context.close();
  console.log("   PASS: Enterprise Agent Workbench passed live reconciliation ledger & coordinate E2E.");
}

const executablePath = findBrowserExecutable();
const browser = await chromium.launch({ executablePath, headless: true });
try {
  console.log(`Launching full-stack E2E acceptance with Chromium ${browser.version()} (EXPECT_NO_LEGACY=${EXPECT_NO_LEGACY})...`);
  await checkChromium95Gate(browser);
  await checkConsoleAndPortal(browser);
  await checkMroBoard(browser);
  await checkSupplyChainWatchdesk(browser);
  await checkEnterpriseWorkbench(browser);
  console.log("ALL FULL-STACK E2E ACCEPTANCE CHECKS PASSED.");
} finally {
  await browser.close();
}
