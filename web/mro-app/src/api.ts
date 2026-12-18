// Talks to the two backends the app needs:
// - the GraphQL gateway (object reads, links, actions) — one query language for everything an
//   ontology exposes, generated from the active ontology (internal/graphqlgw).
// - query-service's REST semantic search directly, since the gateway does not expose it
//   (Spec 4.2's vector search is intentionally out of GraphQL's generated schema for now).
//
// Both get the access token of the signed-in user, renewed as needed (oidc.ts). Without a sign-in the app sends dev
// headers, which services only accept with ONTO_AUTH_DEV_HEADERS=true.

// Same-origin by default: vite.config.ts proxies these paths, because the Go services do not
// send CORS headers. Set absolute URLs only when the backends are behind a CORS-aware proxy.
import { authorizedFetch, OIDC_CLIENT_ID, readStoredSession } from "./oidc";

const GRAPHQL_URL = import.meta.env.VITE_GRAPHQL_URL || "/graphql";
const QUERY_URL = import.meta.env.VITE_QUERY_URL || "/query";
const ACTOR = import.meta.env.VITE_ACTOR || "alice";
const ACTOR_GROUPS = import.meta.env.VITE_ACTOR_GROUPS || "";

function authHeaders(): Record<string, string> {
  const h: Record<string, string> = { "Content-Type": "application/json" };
  const tok = readStoredSession(OIDC_CLIENT_ID)?.accessToken;
  if (tok) {
    h["Authorization"] = `Bearer ${tok}`;
  } else {
    h["X-Actor"] = ACTOR;
    if (ACTOR_GROUPS) h["X-Actor-Groups"] = ACTOR_GROUPS;
  }
  return h;
}

export class ApiError extends Error {
  code?: string;
  constructor(message: string, code?: string) {
    super(message);
    this.code = code;
  }
}

interface GraphQLResponse<T> {
  data?: T;
  errors?: { message: string; extensions?: { code?: string } }[];
}

export async function gql<T>(query: string, variables?: Record<string, unknown>): Promise<T> {
  const resp = await authorizedFetch(GRAPHQL_URL, {
    method: "POST",
    headers: authHeaders(),
    body: JSON.stringify({ query, variables }),
  });
  let body: GraphQLResponse<T>;
  try {
    body = await resp.json();
  } catch {
    throw new ApiError(`GraphQL gateway returned HTTP ${resp.status} with a non-JSON body`);
  }
  if (body.errors && body.errors.length > 0) {
    throw new ApiError(body.errors.map((e) => e.message).join("; "), body.errors[0].extensions?.code);
  }
  if (!body.data) {
    throw new ApiError("GraphQL response had neither data nor errors");
  }
  return body.data;
}

// semanticSearch calls query-service directly. `typ` must be an object type with
// search.enabled and a vector(N)+derivedFrom property (Spec 4.2); the example ontology does not
// turn this on for WorkOrder by default — see README.md for enabling it before this works.
export async function semanticSearch(typ: string, query: string, k = 10): Promise<import("./types").SemanticHit[]> {
  const resp = await authorizedFetch(`${QUERY_URL}/api/v1/ontologies/mro/objects/${typ}/search/semantic`, {
    method: "POST",
    headers: authHeaders(),
    body: JSON.stringify({ query, k }),
  });
  const raw = await resp.text();
  if (!resp.ok) {
    let code: string | undefined;
    try {
      code = JSON.parse(raw).errorCode;
    } catch {
      /* not JSON */
    }
    throw new ApiError(`semantic search failed (HTTP ${resp.status}): ${raw}`, code);
  }
  const body = JSON.parse(raw) as { data: import("./types").SemanticHit[] };
  return body.data ?? [];
}
