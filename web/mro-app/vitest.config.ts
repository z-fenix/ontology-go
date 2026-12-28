import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
    pool: "forks",
    execArgv: ["--no-experimental-webstorage"],
    restoreMocks: true,
    unstubGlobals: true,
  },
});
