import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

export default defineConfig({
  plugins: [react()],
  test: {
    environment: "jsdom",
    environmentOptions: { jsdom: { url: "http://localhost:5174/" } },
    include: ["src/**/*.test.{ts,tsx}"],
    setupFiles: ["src/testing/setup.ts"],
    // Newer Node versions have a localStorage of their own, which would hide the one of jsdom.
    poolOptions: { forks: { execArgv: ["--no-experimental-webstorage"] } },
    testTimeout: 20_000,
    restoreMocks: true,
    unstubGlobals: true,
  },
});
