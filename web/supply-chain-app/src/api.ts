import { authorizedFetch } from "./oidc";
import type {
  ContextResult,
  DisruptionImpactOutput,
  InventoryPositionProps,
  MaterialProps,
  ObjectView,
  PlantProps,
  ResilienceKpisOutput,
  ScenarioDetail,
  ScenarioMeta,
  ShipmentProps,
  SupplyAlertProps,
  SupplyOrderProps,
  WarehouseProps,
} from "./types";

const QUERY_URL = import.meta.env.VITE_QUERY_URL || "/query";
const ACTION_URL = import.meta.env.VITE_ACTION_URL || "/action";
export const ONTOLOGY = import.meta.env.VITE_ONTOLOGY || "supply_chain";

export interface ControlTowerSession {
  actor: string;
  groups: string;
  token?: string;
  scenarioId: string;
}

function makeHeaders(session: ControlTowerSession, includeScenario: boolean): Record<string, string> {
  const h: Record<string, string> = {
    Accept: "application/json",
  };
  if (session.token) {
    h["Authorization"] = `Bearer ${session.token}`;
  } else {
    h["X-Actor"] = session.actor || "alice";
    if (session.groups.trim()) {
      h["X-Actor-Groups"] = session.groups.trim();
    }
  }
  if (includeScenario && session.scenarioId.trim()) {
    h["X-Onto-Scenario"] = session.scenarioId.trim();
  }
  return h;
}

async function reqJson<T>(
  base: string,
  path: string,
  session: ControlTowerSession,
  opts: { method?: string; body?: unknown; includeScenario?: boolean } = {},
): Promise<T> {
  const headers = makeHeaders(session, opts.includeScenario ?? true);
  if (opts.body !== undefined) {
    headers["Content-Type"] = "application/json";
  }
  const resp = await authorizedFetch(`${base}${path}`, {
    method: opts.method ?? "GET",
    headers,
    body: opts.body === undefined ? undefined : JSON.stringify(opts.body),
  });
  const text = await resp.text();
  let parsed: Record<string, unknown> | undefined;
  if (text) {
    try {
      parsed = JSON.parse(text) as Record<string, unknown>;
    } catch {
      parsed = undefined;
    }
  }
  if (!resp.ok) {
    const code = typeof parsed?.errorCode === "string" ? parsed.errorCode : `HTTP_${resp.status}`;
    const msg = typeof parsed?.message === "string" ? parsed.message : text || resp.statusText;
    throw new Error(`${code}: ${msg}`);
  }
  return (parsed ?? ({} as unknown)) as T;
}

export async function searchType<P>(
  session: ControlTowerSession,
  objectType: string,
  where?: Record<string, unknown>,
  useScenario = true,
): Promise<ObjectView<P>[]> {
  const res = await reqJson<{ data?: ObjectView<P>[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${ONTOLOGY}/objects/${encodeURIComponent(objectType)}/search`,
    session,
    { method: "POST", body: { where, pageSize: 200 }, includeScenario: useScenario },
  );
  return res.data ?? [];
}

export async function searchGeoLocatedInterface(
  session: ControlTowerSession,
  where?: Record<string, unknown>,
): Promise<ObjectView[]> {
  const res = await reqJson<{ data?: ObjectView[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${ONTOLOGY}/interfaces/GeoLocated/search`,
    session,
    { method: "POST", body: { where, pageSize: 200 }, includeScenario: true },
  );
  return res.data ?? [];
}

export async function loadControlTowerSnapshot(session: ControlTowerSession) {
  const [plants, warehouses, materials, inventory, orders, shipments, alerts] = await Promise.all([
    searchType<PlantProps>(session, "Plant"),
    searchType<WarehouseProps>(session, "Warehouse"),
    searchType<MaterialProps>(session, "Material"),
    searchType<InventoryPositionProps>(session, "InventoryPosition"),
    searchType<SupplyOrderProps>(session, "SupplyOrder"),
    searchType<ShipmentProps>(session, "Shipment"),
    searchType<SupplyAlertProps>(session, "SupplyAlert"),
  ]);
  return { plants, warehouses, materials, inventory, orders, shipments, alerts };
}

export async function runAssessDisruptionImpact(
  session: ControlTowerSession,
  alertId: string,
  expediteMode = "AIR_FREIGHT",
): Promise<DisruptionImpactOutput> {
  const res = await reqJson<{ output: DisruptionImpactOutput }>(
    QUERY_URL,
    `/api/v1/ontologies/${ONTOLOGY}/functions/assessDisruptionImpact/execute`,
    session,
    { method: "POST", body: { parameters: { alert: alertId, expediteMode } }, includeScenario: true },
  );
  return res.output;
}

export async function runNetworkResilience(
  session: ControlTowerSession,
  region = "ALL",
  useScenario = true,
): Promise<ResilienceKpisOutput> {
  const res = await reqJson<{ output: ResilienceKpisOutput }>(
    QUERY_URL,
    `/api/v1/ontologies/${ONTOLOGY}/functions/simulateNetworkResilience/execute`,
    session,
    { method: "POST", body: { parameters: { region } }, includeScenario: useScenario },
  );
  return res.output;
}

export async function assembleContext(
  session: ControlTowerSession,
  seeds: Array<{ type: string; pk: string }>,
  maxHops = 2,
): Promise<ContextResult> {
  return reqJson<ContextResult>(
    QUERY_URL,
    `/api/v1/ontologies/${ONTOLOGY}/objects/context`,
    session,
    {
      method: "POST",
      body: { seeds, maxHops, maxTokens: 4096, includeLogs: true, includeAttachments: false },
      includeScenario: true,
    },
  );
}

export async function loadActionLogsForObject(
  session: ControlTowerSession,
  actionTypeLog: string,
): Promise<ObjectView[]> {
  try {
    return await searchType(session, actionTypeLog, undefined, true);
  } catch {
    return [];
  }
}

export async function executeControlTowerAction(
  session: ControlTowerSession,
  actionName: string,
  parameters: Record<string, unknown>,
  targetScenarioId?: string,
) {
  const effective: ControlTowerSession =
    targetScenarioId !== undefined ? { ...session, scenarioId: targetScenarioId } : session;
  return reqJson<Record<string, unknown>>(
    ACTION_URL,
    `/api/v1/ontologies/${ONTOLOGY}/actions/${encodeURIComponent(actionName)}/apply`,
    effective,
    { method: "POST", body: { parameters }, includeScenario: Boolean(effective.scenarioId) },
  );
}

export async function listScenarios(session: ControlTowerSession): Promise<ScenarioMeta[]> {
  const res = await reqJson<{ data?: ScenarioMeta[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${ONTOLOGY}/scenarios`,
    session,
    { includeScenario: false },
  );
  return res.data ?? [];
}

export async function createScenario(
  session: ControlTowerSession,
  name: string,
  description: string,
): Promise<ScenarioMeta> {
  return reqJson<ScenarioMeta>(
    ACTION_URL,
    `/api/v1/ontologies/${ONTOLOGY}/scenarios`,
    session,
    { method: "POST", body: { name, description }, includeScenario: false },
  );
}

export async function getScenarioDetail(session: ControlTowerSession, scenarioId: string): Promise<ScenarioDetail> {
  return reqJson<ScenarioDetail>(
    ACTION_URL,
    `/api/v1/ontologies/${ONTOLOGY}/scenarios/${encodeURIComponent(scenarioId)}`,
    session,
    { includeScenario: false },
  );
}

export async function transitionScenario(
  session: ControlTowerSession,
  scenarioId: string,
  op: "propose" | "commit" | "discard" | "upgrade",
) {
  return reqJson<Record<string, unknown>>(
    ACTION_URL,
    `/api/v1/ontologies/${ONTOLOGY}/scenarios/${encodeURIComponent(scenarioId)}/${op}`,
    session,
    { method: "POST", body: {}, includeScenario: false },
  );
}
