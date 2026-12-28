import { fileURLToPath } from "node:url";
import { defineConfig, loadEnv } from "vite";
import react from "@vitejs/plugin-react";

// MRO demo app (Spec 7.1). The Go services do not send CORS headers, so the browser talks to
// same-origin paths and the dev server proxies them:
//   /graphql       -> the GraphQL gateway        (VITE_GRAPHQL_TARGET, default http://localhost:8084)
//   /query/api/v1  -> query-service's REST API    (VITE_QUERY_TARGET, default http://localhost:8082)
// Targets come from .env / .env.local (or the process environment). The export stays a plain
// object so .claude/skills/run-ontology-go/vite.config.mjs can spread it and override the proxy.
const dir = fileURLToPath(new URL(".", import.meta.url));
const env = { ...loadEnv("development", dir, "VITE_"), ...process.env };
const graphqlTarget = env.VITE_GRAPHQL_TARGET || "http://localhost:8084";
const queryTarget = env.VITE_QUERY_TARGET || "http://localhost:8082";
const iamTarget = env.VITE_IAM_TARGET || "http://127.0.0.1:8087";

export default defineConfig({
  plugins: [react()],
  build: {
    target: "chrome111",
  },
  server: {
    port: 5173,
    proxy: {
      "/graphql": { target: graphqlTarget, changeOrigin: true },
      "/query/api/v1": {
        target: queryTarget,
        changeOrigin: true,
        rewrite: (path: string) => path.slice("/query".length),
      },
      "/iam": {
        target: iamTarget,
        changeOrigin: true,
        rewrite: (path: string) => path.slice("/iam".length),
      },
    },
  },
});
