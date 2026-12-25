import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import page from "../index.html?raw";
import script from "../public/browser-support.js?raw";
import buildConfig from "../vite.config.ts?raw";

const chromium = (version: string, rest = "") =>
  `Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/${version} Safari/537.36${rest}`;

/** Runs the script the way the page does and returns the notice, or null when the console may start. */
function open(userAgent: string): string | null {
  vi.spyOn(navigator, "userAgent", "get").mockReturnValue(userAgent);
  document.body.innerHTML = '<div id="root"></div>';
  new Function(script)();
  const notice = document.getElementById("browser-too-old");
  // Exactly one of the two is there: main.tsx starts the console where #root is.
  expect(document.getElementById("root") === null).toBe(notice !== null);
  return notice && notice.textContent;
}

describe("browser support check", () => {
  let title: string;
  beforeEach(() => {
    title = document.title;
  });
  afterEach(() => {
    document.title = title;
    document.body.innerHTML = "";
  });

  it.each([
    ["Chromium 111", chromium("111.0.0.0")],
    ["a current Chrome", chromium("159.0.0.0")],
    ["a current Edge", chromium("159.0.0.0", " Edg/159.0.0.0")],
    ["a Chinese browser on Chromium 111", chromium("111.0.5563.19", " QIHU 360ENT")],
    ["a browser with another engine", "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"],
  ])("lets %s through", (_, userAgent) => {
    expect(open(userAgent)).toBeNull();
  });

  it.each([
    ["Chromium 110", chromium("110.0.5481.38")],
    ["Chromium 86", chromium("86.0.4240.198", " QIHU 360SE")],
    ["Chromium 9", chromium("9.0.597.0")],
  ])("names the engine and what the console needs in %s", (engine, userAgent) => {
    const notice = open(userAgent);
    expect(notice).toContain(`当前浏览器内核：${engine}。控制台需要 Chromium 111 或更高版本的内核。`);
    expect(notice).toContain(`Current browser engine: ${engine}. The console needs Chromium 111 or later.`);
    expect(notice).toContain("Chrome 或 Edge 的最近两个主版本");
    expect(notice).not.toContain("极速模式");
    expect(document.title).toContain("浏览器版本过旧");
  });

  it.each([
    ["Internet Explorer 11", "Mozilla/5.0 (Windows NT 10.0; WOW64; Trident/7.0; rv:11.0) like Gecko"],
    ["a compatibility mode", "Mozilla/4.0 (compatible; MSIE 7.0; Windows NT 10.0; WOW64; Trident/7.0; .NET4.0C)"],
  ])("tells users of %s to leave the compatibility mode", (_, userAgent) => {
    const notice = open(userAgent);
    expect(notice).toContain("当前浏览器内核：Internet Explorer。");
    expect(notice).toContain("极速模式");
  });

  it("runs ahead of the bundle, in engines that know neither modules nor modern syntax", () => {
    const check = page.indexOf('<script src="/browser-support.js"></script>');
    expect(check).toBeGreaterThan(page.indexOf('id="root"'));
    expect(check).toBeLessThan(page.indexOf('type="module"'));
    const code = script.replace(/\/\/.*|"[^"]*"|'[^']*'/g, "");
    expect(code).not.toMatch(/`|=>|\?\.|\?\?|\b(?:const|let|class|async|import|export)\b/);
  });

  it("asks for the version that the bundle is built for", () => {
    const target = /target: "chrome(\d+)"/.exec(buildConfig)?.[1];
    expect(target).toBeDefined();
    expect(script).toContain(`var minimum = ${target};`);
  });
});
