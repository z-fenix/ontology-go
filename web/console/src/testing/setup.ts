import { cleanup, configure } from "@testing-library/react";
import { afterEach, beforeEach } from "vitest";
import i18n from "../i18n";

// The default of one second is short for rendering the whole console on a busy build machine.
configure({ asyncUtilTimeout: 5_000 });

// Layout and scrolling are not part of jsdom.
class NoLayoutObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
}
globalThis.ResizeObserver ??= NoLayoutObserver as unknown as typeof ResizeObserver;
Element.prototype.scrollIntoView ??= () => {};

beforeEach(async () => {
  localStorage.clear();
  localStorage.setItem("ontology_console_lang", "en-US");
  await i18n.changeLanguage("en-US");
});

afterEach(cleanup);
