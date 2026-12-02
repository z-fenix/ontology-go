import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// MRO demo app (Spec 7.1): talks directly to the GraphQL gateway (object reads, links, actions)
// and to query-service's REST semantic search (the GraphQL gateway does not expose it, Spec 4.2).
// See README.md for the three services this needs running.
export default defineConfig({
  plugins: [react()],
  server: { port: 5173 },
});
