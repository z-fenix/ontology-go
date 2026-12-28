import { fileURLToPath } from "node:url";
import { defineConfig, loadEnv } from "vite";
import react from "@vitejs/plugin-react";

const dir = fileURLToPath(new URL(".", import.meta.url));
const env = { ...loadEnv("development", dir, "VITE_"), ...process.env };
const omsTarget = env.VITE_OMS_TARGET || "http://127.0.0.1:8080";
const actionTarget = env.VITE_ACTION_TARGET || "http://127.0.0.1:8081";
const queryTarget = env.VITE_QUERY_TARGET || "http://127.0.0.1:8082";
const wbTarget = env.VITE_WORKBENCH_TARGET || "http://127.0.0.1:8085";
const agentTarget = env.VITE_AGENT_TARGET || "http://127.0.0.1:8086";
const iamTarget = env.VITE_IAM_TARGET || "http://127.0.0.1:8087";

export default defineConfig({
  plugins: [react()],
  build: {
    target: "chrome111",
  },
  server: {
    port: 5176,
    proxy: {
      "/oms": { target: omsTarget, changeOrigin: true, rewrite: (p: string) => p.slice("/oms".length) },
      "/action": { target: actionTarget, changeOrigin: true, rewrite: (p: string) => p.slice("/action".length) },
      "/query": { target: queryTarget, changeOrigin: true, rewrite: (p: string) => p.slice("/query".length) },
      "/wb": { target: wbTarget, changeOrigin: true, rewrite: (p: string) => p.slice("/wb".length) },
      "/agent": { target: agentTarget, changeOrigin: true, rewrite: (p: string) => p.slice("/agent".length) },
      "/iam": { target: iamTarget, changeOrigin: true, rewrite: (p: string) => p.slice("/iam".length) },
    },
  },
});
