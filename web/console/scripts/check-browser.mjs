// Opens the built console in a real browser: npm run test:browser -- <path of the browser>
// CI runs it with Chromium 111, the oldest engine that the console supports. The component tests run in Node, which has
// everything that such an engine may lack.
import assert from "node:assert/strict";
import { chromium } from "playwright-core";
import { preview } from "vite";

const executablePath = process.argv[2];
assert(executablePath, "usage: npm run test:browser -- <path of the browser>");

const quote = "EGT temperature exceeded 650C";
const pageSize = { width: 794, height: 1122 };
const quoteBox = { left: 90, top: 300, width: 400, height: 40 };
const user = { sub: "alice", name: "Alice", groups: ["platform-admin"], org_id: "default" };
const ontology = { apiName: "fleet", version: 1, objectTypes: {}, linkTypes: {}, actionTypes: {}, functionTypes: {} };
const hit = {
  chunkId: "quote",
  mediaSetId: "manuals",
  mediaSetName: "Manuals",
  documentId: "manual",
  filename: "manual.pdf",
  chunkIndex: 0,
  content: quote,
  sourceLocator: "p. 2",
  citation: "manual.pdf, p. 2",
  bboxes: [
    {
      page: 2,
      x: quoteBox.left / pageSize.width,
      y: quoteBox.top / pageSize.height,
      w: quoteBox.width / pageSize.width,
      h: quoteBox.height / pageSize.height,
    },
  ],
  score: 1,
};

/** Two pages with an embedded font. The second one has nothing but the quote. */
async function printManual(browser) {
  const page = await browser.newPage();
  const { left, top, width, height } = quoteBox;
  await page.setContent(`
    <style>
      @page { margin: 0; size: ${pageSize.width}px ${pageSize.height}px }
      body { margin: 0 }
      p { position: absolute; margin: 0; left: ${left}px; width: ${width}px; font: 24px/${height}px sans-serif; white-space: nowrap }
    </style>
    <p style="top: 100px">Cover page</p>
    <p style="top: ${pageSize.height + top}px">${quote}</p>`);
  const pdf = await page.pdf({ preferCSSPageSize: true });
  await page.close();
  return pdf;
}

/** Stands in for the services. What the check does not need is answered with 404, as by a service that is not there. */
function answerRequests(context, manual) {
  const mediaSets = "/query/api/v1/ontologies/fleet/media-sets";
  const replies = {
    "/iam/oauth/userinfo": user,
    "/oms/api/v1/ontologies": { ontologies: [ontology] },
    "/oms/api/v1/ontologies/fleet/compiled": ontology,
    [`${mediaSets}/search`]: { query: quote, mode: "hybrid", hits: [hit] },
  };
  const toService = (url) => /^\/(oms|action|query|graphql|workbench|agent|iam)\b/.test(url.pathname);
  return context.route(toService, (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === `${mediaSets}/manuals/documents/manual/content`) {
      return route.fulfill({ contentType: "application/pdf", body: manual });
    }
    return replies[path] ? route.fulfill({ json: replies[path] }) : route.fulfill({ status: 404, json: {} });
  });
}

/** How many dark pixels the page of the PDF has, and how many of them are in the highlighted box. */
function measureHighlight() {
  const canvas = document.querySelector("[data-testid=pdf-page-stage] canvas");
  const shown = canvas.getBoundingClientRect();
  const box = document.querySelector("[data-testid=pdf-citation-bbox-overlay]").getBoundingClientRect();
  const scale = canvas.width / shown.width;
  const dark = (x, y, w, h) => {
    const { data } = canvas.getContext("2d").getImageData(x, y, w, h);
    let count = 0;
    for (let i = 0; i < data.length; i += 4) if (data[i + 3] > 0 && data[i] < 128) count++;
    return count;
  };
  return {
    page: dark(0, 0, canvas.width, canvas.height),
    box: dark((box.left - shown.left) * scale, (box.top - shown.top) * scale, box.width * scale, box.height * scale),
  };
}

async function checkConsole(browser, url) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  await answerRequests(context, await printManual(browser));
  await context.addInitScript((signedIn) => {
    localStorage.setItem("ontology_console_lang", "en-US");
    localStorage.setItem("onto_iam_oidc:ontology-console", signedIn);
  }, JSON.stringify({ clientId: "ontology-console", accessToken: "token", expiresAt: Date.now() + 3_600_000, user }));

  const page = await context.newPage();
  page.setDefaultTimeout(15_000);
  const problems = [];
  page.on("pageerror", (err) => problems.push(String(err)));
  // PDF.js only warns when it cannot draw a part of the page.
  page.on("console", (msg) => /^Warning: /.test(msg.text()) && problems.push(msg.text()));
  try {
    await page.goto(`${url}?ontology=fleet`);
    await page.getByTestId("group-rail-data").click();
    await page.getByTestId("module-nav-media-sets").click();
    await page.getByPlaceholder(/CFM56/).fill(quote);
    await page.keyboard.press("Enter");
    await page.getByTestId("rag-hit-locate-quote").click();
    await page.getByTestId("pdf-citation-bbox-overlay").waitFor();
    assert.equal(await page.getByTestId("pdf-page-indicator").textContent(), "Page 2 / 2");

    let dark = { page: 0, box: 0 };
    for (let tries = 0; tries < 50 && dark.page === 0 && problems.length === 0; tries++) {
      await page.waitForTimeout(100);
      dark = await page.evaluate(measureHighlight);
    }
    assert.deepEqual(problems, []);
    assert(dark.page > 0, "the page of the PDF is blank");
    assert(dark.box === dark.page, `the highlight misses the quote: ${dark.box} of ${dark.page} dark pixels are in it`);
  } catch (err) {
    throw new Error(`The console does not work. The browser reported: ${problems.join("\n") || "nothing"}`, { cause: err });
  } finally {
    await context.close();
  }
}

async function checkNotice(browser, url) {
  const context = await browser.newContext({
    locale: "zh-CN",
    userAgent: "Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/110.0.0.0 Safari/537.36",
  });
  const page = await context.newPage();
  await page.goto(url);
  assert.match(await page.locator("body").innerText(), /当前浏览器内核：Chromium 110。/);
  await context.close();
}

const server = await preview({ preview: { host: "127.0.0.1", port: 4174, proxy: {} } });
const browser = await chromium.launch({ executablePath });
try {
  const [url] = server.resolvedUrls.local;
  await checkConsole(browser, url);
  await checkNotice(browser, url);
  console.log(`The console opens in Chromium ${browser.version()}, and so does a PDF.`);
} finally {
  await browser.close();
  await new Promise((done) => server.httpServer.close(done));
}
