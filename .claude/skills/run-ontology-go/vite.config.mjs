import appConfig from "../../../web/mro-app/vite.config.ts";

// Keep the app and its APIs on one origin; the Go services do not serve CORS headers.
const port = Number(process.env.MRO_PORT);
export default {
  ...appConfig,
  server: {
    ...appConfig.server,
    host: "127.0.0.1",
    port,
    strictPort: true,
    proxy: {
      "/graphql": `http://127.0.0.1:${port + 4}`,
      "/query/api/v1": {
        target: `http://127.0.0.1:${port + 3}`,
        rewrite: (path) => path.slice("/query".length),
      },
    },
  },
};
