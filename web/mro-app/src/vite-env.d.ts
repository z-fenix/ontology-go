/// <reference types="vite/client" />

interface ImportMetaEnv {
  readonly VITE_GRAPHQL_URL: string;
  readonly VITE_QUERY_URL: string;
  readonly VITE_ACTOR: string;
  readonly VITE_ACTOR_GROUPS: string;
}

interface ImportMeta {
  readonly env: ImportMetaEnv;
}
