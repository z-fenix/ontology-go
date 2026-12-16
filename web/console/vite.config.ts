import { fileURLToPath } from "node:url";
import { defineConfig, loadEnv } from "vite";
import react from "@vitejs/plugin-react";

const dir = fileURLToPath(new URL(".", import.meta.url));
const env = { ...loadEnv("development", dir, "VITE_"), ...process.env };
const omsTarget = env.VITE_OMS_TARGET || "http://localhost:8080";
const actionTarget = env.VITE_ACTION_TARGET || "http://localhost:8081";
const queryTarget = env.VITE_QUERY_TARGET || "http://localhost:8082";
const graphqlTarget = env.VITE_GRAPHQL_TARGET || "http://localhost:8084";

export default defineConfig({
  plugins: [react()],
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
    },
  },
});
