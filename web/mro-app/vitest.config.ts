import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
    // Newer Node versions have a localStorage of their own, which would hide the one of jsdom.
    poolOptions: { forks: { execArgv: ["--no-experimental-webstorage"] } },
    restoreMocks: true,
    unstubGlobals: true,
  },
});
