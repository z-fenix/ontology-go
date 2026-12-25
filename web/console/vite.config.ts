import { fileURLToPath } from "node:url";
import { defineConfig, loadEnv } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

const dir = fileURLToPath(new URL(".", import.meta.url));
const env = { ...loadEnv("development", dir, "VITE_"), ...process.env };
const omsTarget = env.VITE_OMS_TARGET || "http://localhost:8080";
const actionTarget = env.VITE_ACTION_TARGET || "http://localhost:8081";
const queryTarget = env.VITE_QUERY_TARGET || "http://localhost:8082";
const graphqlTarget = env.VITE_GRAPHQL_TARGET || "http://localhost:8084";
const workbenchTarget = env.VITE_WORKBENCH_TARGET || "http://127.0.0.1:8085";
const agentTarget = env.VITE_AGENT_TARGET || "http://127.0.0.1:8086";
const iamTarget = env.VITE_IAM_TARGET || "http://127.0.0.1:8087";

export default defineConfig({
  plugins: [react(), tailwindcss()],
  // The oldest supported browser engine, which public/browser-support.js checks as well.
  build: { target: "chrome111" },
  worker: { format: "es" },
  server: {
    port: 5174,
    proxy: {
      "/oms": {
        target: omsTarget,
        changeOrigin: true,
        rewrite: (path: string) => path.slice("/oms".length),
      },
      "/action": {
        target: actionTarget,
        changeOrigin: true,
        rewrite: (path: string) => path.slice("/action".length),
      },
      "/query": {
        target: queryTarget,
        changeOrigin: true,
        rewrite: (path: string) => path.slice("/query".length),
      },
      "/graphql": {
        target: graphqlTarget,
        changeOrigin: true,
      },
      "/workbench": {
        target: workbenchTarget,
        changeOrigin: true,
        rewrite: (path: string) => path.slice("/workbench".length),
      },
      "/agent": {
        target: agentTarget,
        changeOrigin: true,
        rewrite: (path: string) => path.slice("/agent".length),
      },
      "/iam": {
        target: iamTarget,
        changeOrigin: true,
        rewrite: (path: string) => path.slice("/iam".length),
      },
    },
  },
});
