import {
  CheckCircle2,
  Code2,
  Copy,
  Database,
  Play,
  RefreshCw,
  ShieldAlert,
  Sparkles,
  Terminal,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  callPlaygroundMCP,
  closePlaygroundMCPSession,
  executePlaygroundGraphQL,
  executePlaygroundRest,
  subscribePlaygroundGraphQL,
  type PlaygroundGraphQLResponse,
  type PlaygroundGraphQLSubscriptionEvent,
  type PlaygroundMCPPrompt,
  type PlaygroundMCPResponse,
  type PlaygroundMCPTool,
  type PlaygroundMCPVersion,
  type PlaygroundRestResponse,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  FieldLabel,
  Input,
  SegmentedControl,
  Select,
  Spinner,
  Textarea,
  useToast,
} from "../design-system";
import type { CompiledOntology } from "../types";

interface ProtocolPlaygroundPanelProps {
  session: SessionConfig;
  ontology: CompiledOntology | null;
}

type ProtocolTab = "rest" | "graphql" | "mcp";
type RestTemplate = "search" | "aggregate" | "export" | "validate" | "apply";

interface GraphQLIntrospectionField {
  name: string;
  description?: string | null;
  args?: Array<{ name: string }>;
}

const INTROSPECTION_QUERY = `query PlaygroundSchemaIntrospection {
  __schema {
    queryType { name fields { name description args { name } } }
    mutationType { name fields { name description args { name } } }
    subscriptionType { name fields { name description args { name } } }
  }
}`;

function buildSampleFromSchema(schema?: PlaygroundMCPTool["inputSchema"]): Record<string, unknown> {
  if (!schema?.properties) return {};
  const sample: Record<string, unknown> = {};
  const req = new Set(schema.required ?? []);
  for (const [k, def] of Object.entries(schema.properties)) {
    if (!req.has(k) && Object.keys(sample).length >= 3) continue;
    if (def.enum && def.enum.length > 0) {
      sample[k] = def.enum[0];
    } else if (def.type === "integer" || def.type === "number") {
      sample[k] = k.toLowerCase().includes("size") || k.toLowerCase().includes("limit") ? 10 : 1;
    } else if (def.type === "boolean") {
      sample[k] = false;
    } else if (def.type === "array") {
      sample[k] = [];
    } else if (def.type === "object") {
      sample[k] = {};
    } else {
      sample[k] = "";
    }
  }
  return sample;
}

export function ProtocolPlaygroundPanel({ session, ontology }: ProtocolPlaygroundPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [protocol, setProtocol] = useState<ProtocolTab>("rest");

  const objectTypes = useMemo(() => Object.keys(ontology?.objectTypes ?? {}).sort(), [ontology]);
  const actionTypes = useMemo(() => Object.keys(ontology?.actionTypes ?? {}).sort(), [ontology]);

  // ---------- REST State ----------
  const [restTemplate, setRestTemplate] = useState<RestTemplate>("search");
  const [targetOT, setTargetOT] = useState<string>(objectTypes[0] || "WorkOrder");
  const [targetAction, setTargetAction] = useState<string>(actionTypes[0] || "");
  const [restService, setRestService] = useState<"query" | "action" | "oms">("query");
  const [restMethod, setRestMethod] = useState<"GET" | "POST" | "PUT" | "DELETE">("POST");
  const [restPath, setRestPath] = useState<string>("");
  const [restBody, setRestBody] = useState<string>(`{\n  "pageSize": 10\n}`);
  const [restJust, setRestJust] = useState<string>("");
  const [restBusy, setRestBusy] = useState<boolean>(false);
  const [restErr, setRestErr] = useState<string>("");
  const [restRes, setRestRes] = useState<PlaygroundRestResponse | null>(null);

  useEffect(() => {
    if (objectTypes.length > 0 && !objectTypes.includes(targetOT)) {
      setTargetOT(objectTypes[0]);
    }
    if (actionTypes.length > 0 && !actionTypes.includes(targetAction)) {
      setTargetAction(actionTypes[0]);
    }
  }, [objectTypes, actionTypes, targetOT, targetAction]);

  const applyRestTemplate = useCallback(
    (tpl: RestTemplate, otName: string, actName: string) => {
      const ont = session.ontology || ontology?.apiName || "mro";
      setRestTemplate(tpl);
      setRestErr("");
      if (tpl === "search") {
        setRestService("query");
        setRestMethod("POST");
        setRestPath(`/api/v1/ontologies/${ont}/objects/${otName}/search`);
        setRestBody(JSON.stringify({ pageSize: 10 }, null, 2));
      } else if (tpl === "aggregate") {
        const props = ontology?.objectTypes?.[otName]?.propertyOrder ?? [];
        const groupProp = props[1] || props[0] || "";
        setRestService("query");
        setRestMethod("POST");
        setRestPath(`/api/v1/ontologies/${ont}/objects/${otName}/aggregate`);
        setRestBody(
          JSON.stringify(
            { groupBy: groupProp ? [groupProp] : [], metrics: [{ op: "count", alias: "total" }] },
            null,
            2,
          ),
        );
      } else if (tpl === "export") {
        setRestService("query");
        setRestMethod("POST");
        setRestPath(`/api/v1/ontologies/${ont}/objects/${otName}/export`);
        setRestBody(JSON.stringify({ format: "csv", maxRows: 100 }, null, 2));
      } else if (tpl === "validate" || tpl === "apply") {
        const at = ontology?.actionTypes?.[actName];
        const params: Record<string, unknown> = {};
        for (const pn of at?.paramOrder ?? []) {
          const p = at?.parameters?.[pn];
          params[pn] = p?.default ?? "";
        }
        setRestService("action");
        setRestMethod("POST");
        setRestPath(`/api/v1/ontologies/${ont}/actions/${actName}/${tpl}`);
        setRestBody(JSON.stringify({ parameters: params }, null, 2));
      }
    },
    [session.ontology, ontology],
  );

  useEffect(() => {
    if (targetOT) {
      applyRestTemplate(restTemplate, targetOT, targetAction);
    }
  }, [session.ontology, targetOT, targetAction, applyRestTemplate]);

  const handleSendRest = async () => {
    setRestErr("");
    let parsedBody: unknown = undefined;
    if (restMethod !== "GET" && restMethod !== "DELETE" && restBody.trim()) {
      try {
        parsedBody = JSON.parse(restBody);
      } catch {
        setRestErr(t("playground.invalidJsonErr"));
        return;
      }
    }
    setRestBusy(true);
    try {
      const res = await executePlaygroundRest(session, {
        service: restService,
        method: restMethod,
        path: restPath,
        body: parsedBody,
        justification: restJust.trim() || undefined,
      });
      setRestRes(res);
    } catch (e) {
      setRestErr((e as Error).message);
    } finally {
      setRestBusy(false);
    }
  };

  const handleCopyCurl = () => {
    const basePrefix =
      restService === "action" ? "/action" : restService === "oms" ? "/oms" : "/query";
    const origin = typeof window !== "undefined" ? window.location.origin : "http://127.0.0.1:5174";
    const lines = [
      `curl -X ${restMethod} "${origin}${basePrefix}${restPath}" \\`,
      `  -H "Authorization: Bearer $ONTO_TOKEN" \\`,
      `  -H "Content-Type: application/json"`,
    ];
    if (session.branch && session.branch !== "main") {
      lines[lines.length - 1] += " \\";
      lines.push(`  -H "X-Onto-Branch: ${session.branch}"`);
    }
    if (session.scenarioId) {
      lines[lines.length - 1] += " \\";
      lines.push(`  -H "X-Onto-Scenario: ${session.scenarioId}"`);
    }
    if (restJust.trim()) {
      lines[lines.length - 1] += " \\";
      lines.push(`  -H "X-Onto-Checkpoint-Justification: ${restJust.trim().replace(/"/g, '\\"')}"`);
    }
    if (restMethod !== "GET" && restMethod !== "DELETE" && restBody.trim()) {
      lines[lines.length - 1] += " \\";
      lines.push(`  -d '${restBody.replace(/'/g, "'\\''")}'`);
    }
    void navigator.clipboard?.writeText(lines.join("\n"));
    toast(t("playground.toastCopiedCurl"), { tone: "info" });
  };

  // ---------- GraphQL State ----------
  const [gqlQuery, setGqlQuery] = useState<string>(
    `query InspectOntology {\n  ontology {\n    apiName\n    version\n  }\n}`,
  );
  const [gqlVars, setGqlVars] = useState<string>(`{}`);
  const [gqlBusy, setGqlBusy] = useState<boolean>(false);
  const [gqlErr, setGqlErr] = useState<string>("");
  const [gqlRes, setGqlRes] = useState<PlaygroundGraphQLResponse | null>(null);
  const [gqlLoadingSchema, setGqlLoadingSchema] = useState<boolean>(false);
  const [gqlQueryFields, setGqlQueryFields] = useState<GraphQLIntrospectionField[]>([]);
  const [gqlMutationFields, setGqlMutationFields] = useState<GraphQLIntrospectionField[]>([]);
  const [gqlSubscriptionFields, setGqlSubscriptionFields] = useState<GraphQLIntrospectionField[]>([]);
  const [gqlSubActive, setGqlSubActive] = useState<boolean>(false);
  const [gqlSubEvents, setGqlSubEvents] = useState<PlaygroundGraphQLSubscriptionEvent[]>([]);
  const [gqlSubNotice, setGqlSubNotice] = useState<string>("");
  const gqlSubAbortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    return () => {
      gqlSubAbortRef.current?.abort();
      gqlSubAbortRef.current = null;
    };
  }, []);

  const loadGraphQLSchema = useCallback(async () => {
    setGqlLoadingSchema(true);
    try {
      const res = await executePlaygroundGraphQL(session, INTROSPECTION_QUERY);
      const schema = (res.data as {
        __schema?: {
          queryType?: { fields?: GraphQLIntrospectionField[] };
          mutationType?: { fields?: GraphQLIntrospectionField[] };
          subscriptionType?: { fields?: GraphQLIntrospectionField[] };
        };
      })?.__schema;
      setGqlQueryFields(schema?.queryType?.fields ?? []);
      setGqlMutationFields(schema?.mutationType?.fields ?? []);
      setGqlSubscriptionFields(schema?.subscriptionType?.fields ?? []);
    } catch {
      setGqlQueryFields([]);
      setGqlMutationFields([]);
      setGqlSubscriptionFields([]);
    } finally {
      setGqlLoadingSchema(false);
    }
  }, [session]);

  useEffect(() => {
    if (protocol === "graphql") {
      void loadGraphQLSchema();
    }
  }, [protocol, loadGraphQLSchema]);

  const gqlPresetDocs = useMemo(() => {
    const lowerFirst = (s: string) => (s ? s.charAt(0).toLowerCase() + s.slice(1) : s);
    const primaryOT = objectTypes.includes("WorkOrder") ? "WorkOrder" : (objectTypes[0] || "WorkOrder");
    const otLower = lowerFirst(primaryOT);
    const primaryOTDef = ontology?.objectTypes?.[primaryOT];
    const pkProp = primaryOTDef?.primaryKey || "id";
    const numProp =
      (primaryOTDef?.propertyOrder ?? []).find((p) => {
        const b = primaryOTDef?.properties?.[p]?.type?.base;
        return b === "integer" || b === "long" || b === "double" || b === "decimal";
      }) || pkProp;
    // Discover a 1-hop single-valued FK linked field if present in ontology (matching CompiledOntology.Navigate).
    let linkedGroupField = (primaryOTDef?.propertyOrder ?? [])[1] || pkProp;
    const sortedLinkNames = Object.keys(ontology?.linkTypes ?? {}).sort();
    for (const ln of sortedLinkNames) {
      const lt = ontology?.linkTypes?.[ln];
      if (!lt || !lt.foreignKey || lt.viaObjectType) continue;
      let navName = "";
      let tgtType = "";
      if (lt.from?.objectType === primaryOT && lt.from?.cardinality === "ONE") {
        navName = lt.from.apiName || "";
        tgtType = lt.to?.objectType || "";
      } else if (lt.to?.objectType === primaryOT && lt.to?.cardinality === "ONE") {
        navName = lt.to.apiName || "";
        tgtType = lt.from?.objectType || "";
      }
      if (!navName || !tgtType) continue;
      const tgt = ontology?.objectTypes?.[tgtType];
      if (!tgt) continue;
      const order = tgt.propertyOrder ?? Object.keys(tgt.properties ?? {});
      const tgtProp =
        (order.includes("baseAirport") ? "baseAirport" : "") ||
        order.find((p) => p !== tgt.primaryKey && !["struct", "array", "vector", "geoPoint", "geoShape", "attachment", "timeseries"].includes(tgt.properties?.[p]?.type?.base || "")) ||
        tgt.primaryKey;
      if (tgtProp) {
        linkedGroupField = `${navName}_${tgtProp}`;
        break;
      }
    }
    const primaryAction = actionTypes.includes("assignWorkOrder") ? "assignWorkOrder" : (actionTypes[0] || "assignWorkOrder");
    const actLower = lowerFirst(primaryAction);
    const nowIso = new Date().toISOString();

    return {
      ontology: `query InspectOntology {\n  ontology {\n    apiName\n    version\n  }\n}`,
      linkedAgg: `query LinkedHigherOrderAggregate {\n  ${otLower}Aggregate(\n    groupBy: [${linkedGroupField}]\n    metrics: [\n      { op: COUNT, name: "total" }\n      { op: COUNT_DISTINCT, field: "${pkProp}", name: "uniqueCount" }\n      { op: PERCENTILE, field: "${numProp}", percentile: 0.95, name: "p95" }\n    ]\n  ) {\n    ontologyVersion\n    groups {\n      group\n      metrics\n    }\n  }\n}`,
      asOf: `query PointInTimeSnapshot {\n  ${otLower}Search(asOf: "${nowIso}", pageSize: 5) {\n    ontologyVersion\n    data {\n      pk\n      version\n    }\n  }\n}`,
      savedSets: `query ListSavedObjectSets {\n  savedObjectSets {\n    objectSetId\n    name\n    kind\n    visibility\n    resultType\n  }\n}`,
      tsFormula: `query EvaluateTimeSeriesFormula {\n  timeseriesFormula(\n    series: [\n      { alias: "egt", objectType: "Aircraft", pk: "B-1234", property: "engineEgtSeries", interval: "1h", agg: "avg" }\n    ]\n    steps: [\n      { output: "avg6", op: "rollingMean", input: "egt", window: 6 }\n    ]\n    limit: 50\n  ) {\n    ontologyVersion\n    series {\n      alias\n      op\n      points { ts value }\n    }\n  }\n}`,
      batchAction: `mutation AtomicBatchAction {\n  ${actLower}Batch(\n    atomic: true\n    inputs: [{}]\n  ) {\n    atomic\n    results {\n      index\n      result {\n        actionRid\n        status\n      }\n    }\n  }\n}`,
      undoAction: `mutation UndoCommittedAction {\n  undoAction(actionRid: "ri.ontology.action-run.replace-me", reason: "Revert via GraphQL Playground") {\n    undoActionRid\n    revertedActionRid\n    status\n    ontologyVersion\n  }\n}`,
      watchSub: `subscription WatchLiveObjects {\n  watchObjectSet(objectType: "${primaryOT}") {\n    seq\n    op\n    type\n    pk\n    object\n  }\n}`,
    };
  }, [objectTypes, actionTypes, ontology]);

  const insertGraphQLSample = (fieldName: string, isMutation: boolean) => {
    if (fieldName === "ontology") {
      setGqlQuery(gqlPresetDocs.ontology);
      return;
    }
    if (fieldName === "savedObjectSets") {
      setGqlQuery(gqlPresetDocs.savedSets);
      return;
    }
    if (fieldName === "timeseriesFormula") {
      setGqlQuery(gqlPresetDocs.tsFormula);
      return;
    }
    if (fieldName === "undoAction") {
      setGqlQuery(gqlPresetDocs.undoAction);
      return;
    }
    if (isMutation) {
      if (fieldName.endsWith("Batch")) {
        setGqlQuery(`mutation Run_${fieldName} {\n  ${fieldName}(atomic: true, inputs: [{}]) {\n    atomic\n    results {\n      index\n      result {\n        actionRid\n        status\n      }\n    }\n  }\n}`);
        return;
      }
      setGqlQuery(`mutation Run_${fieldName} {\n  ${fieldName}(parameters: {}) {\n    status\n    actionRid\n  }\n}`);
      return;
    }
    if (fieldName.endsWith("Aggregate")) {
      setGqlQuery(`query Agg_${fieldName} {\n  ${fieldName}(metrics: [{ op: COUNT, name: "total" }]) {\n    ontologyVersion\n    groups {\n      group\n      metrics\n    }\n  }\n}`);
      return;
    }
    setGqlQuery(`query Query_${fieldName} {\n  ${fieldName}(pageSize: 5) {\n    data {\n      pk\n      version\n    }\n    ontologyVersion\n  }\n}`);
  };

  const handleStopGraphQLSub = useCallback(() => {
    gqlSubAbortRef.current?.abort();
    gqlSubAbortRef.current = null;
    setGqlSubActive(false);
  }, []);

  const handleStartGraphQLSub = async () => {
    setGqlErr("");
    setGqlSubNotice("");
    let parsedVars: Record<string, unknown> | undefined = undefined;
    if (gqlVars.trim() && gqlVars.trim() !== "{}") {
      try {
        parsedVars = JSON.parse(gqlVars) as Record<string, unknown>;
      } catch {
        setGqlErr(t("playground.invalidJsonErr"));
        return;
      }
    }
    gqlSubAbortRef.current?.abort();
    const ac = new AbortController();
    gqlSubAbortRef.current = ac;
    setGqlSubActive(true);
    try {
      await subscribePlaygroundGraphQL(
        session,
        gqlQuery,
        parsedVars,
        {
          onEvent: (ev) => {
            setGqlSubEvents((prev) => [ev, ...prev].slice(0, 100));
          },
          onComplete: () => {
            setGqlSubActive(false);
            setGqlSubNotice(t("kineticOps.gqlSubCompleteMsg"));
          },
          onError: (msg) => {
            setGqlSubActive(false);
            setGqlErr(msg);
          },
        },
        ac.signal,
      );
    } catch (e) {
      if ((e as Error)?.name !== "AbortError") {
        setGqlErr((e as Error).message);
      }
      setGqlSubActive(false);
    }
  };

  const isSubscriptionQuery = useMemo(
    () => /^\s*subscription\b/i.test(gqlQuery),
    [gqlQuery],
  );

  const handleRunGraphQL = async () => {
    if (isSubscriptionQuery) {
      await handleStartGraphQLSub();
      return;
    }
    setGqlErr("");
    let parsedVars: Record<string, unknown> | undefined = undefined;
    if (gqlVars.trim() && gqlVars.trim() !== "{}") {
      try {
        parsedVars = JSON.parse(gqlVars) as Record<string, unknown>;
      } catch {
        setGqlErr(t("playground.invalidJsonErr"));
        return;
      }
    }
    setGqlBusy(true);
    try {
      const res = await executePlaygroundGraphQL(session, gqlQuery, parsedVars);
      setGqlRes(res);
    } catch (e) {
      setGqlErr((e as Error).message);
    } finally {
      setGqlBusy(false);
    }
  };

  // ---------- MCP State ----------
  const [mcpVersion, setMcpVersion] = useState<PlaygroundMCPVersion>("2026-07-28");
  const [mcpSessionId, setMcpSessionId] = useState<string>("");
  const [mcpMode, setMcpMode] = useState<"tools" | "prompts">("tools");
  const [mcpTools, setMcpTools] = useState<PlaygroundMCPTool[]>([]);
  const [mcpPrompts, setMcpPrompts] = useState<PlaygroundMCPPrompt[]>([]);
  const [mcpLoadingTools, setMcpLoadingTools] = useState<boolean>(false);
  const [mcpFilter, setMcpFilter] = useState<string>("");
  const [selectedToolName, setSelectedToolName] = useState<string>("");
  const [selectedPromptName, setSelectedPromptName] = useState<string>("");
  const [mcpArgsText, setMcpArgsText] = useState<string>(`{}`);
  const [mcpPromptArgsText, setMcpPromptArgsText] = useState<string>(`{}`);
  const [mcpSubUri, setMcpSubUri] = useState<string>(
    () => `ontology://${session.ontology || ontology?.apiName || "mro"}/schema`,
  );
  const [mcpBusy, setMcpBusy] = useState<boolean>(false);
  const [mcpErr, setMcpErr] = useState<string>("");
  const [mcpRes, setMcpRes] = useState<PlaygroundMCPResponse | null>(null);
  const [pendingElicit, setPendingElicit] = useState<{
    toolName: string;
    args: Record<string, unknown>;
    requestState: string;
    message: string;
  } | null>(null);

  const ensureMCPSession = useCallback(
    async (ver: PlaygroundMCPVersion, currentSid: string): Promise<string | undefined> => {
      if (ver === "2026-07-28") return undefined;
      if (currentSid) return currentSid;
      const initRes = await callPlaygroundMCP(session, "initialize", {}, { protocolVersion: ver });
      if (initRes.error || !initRes.sessionId) {
        throw new Error(initRes.error ? `${initRes.error.code}: ${initRes.error.message}` : "MCP initialize failed");
      }
      await callPlaygroundMCP(
        session,
        "notifications/initialized",
        {},
        { protocolVersion: ver, sessionId: initRes.sessionId },
      );
      setMcpSessionId(initRes.sessionId);
      setMcpRes(initRes);
      return initRes.sessionId;
    },
    [session],
  );

  const buildSampleForPrompt = (p: PlaygroundMCPPrompt): Record<string, unknown> => {
    const out: Record<string, unknown> = {};
    for (const arg of p.arguments ?? []) {
      if (arg.required) {
        out[arg.name] = arg.name === "task" ? "Summarize current high-priority items" : "";
      }
    }
    return out;
  };

  const loadMCPTools = useCallback(
    async (verOverride?: PlaygroundMCPVersion, sidOverride?: string) => {
      const activeVer = verOverride ?? mcpVersion;
      setMcpLoadingTools(true);
      setMcpErr("");
      try {
        const activeSid = await ensureMCPSession(activeVer, sidOverride ?? mcpSessionId);
        const callOpts = activeVer === "2026-07-28" && !activeSid ? undefined : { protocolVersion: activeVer, sessionId: activeSid };
        const toolsRes = callOpts
          ? await callPlaygroundMCP(session, "tools/list", {}, callOpts)
          : await callPlaygroundMCP(session, "tools/list", {});
        if (toolsRes.error) {
          setMcpErr(`${toolsRes.error.code}: ${toolsRes.error.message}`);
          setMcpTools([]);
        } else {
          const list = ((toolsRes.result?.tools as PlaygroundMCPTool[] | undefined) ?? []).slice();
          setMcpTools(list);
          if (list.length > 0) {
            setSelectedToolName((prev) => {
              if (prev && list.some((x) => x.name === prev)) return prev;
              const first = list.find((x) => x.name === "ontology_describe") ?? list[0];
              setMcpArgsText(JSON.stringify(buildSampleFromSchema(first.inputSchema), null, 2));
              return first.name;
            });
          }
        }
      } catch (e) {
        setMcpErr((e as Error).message);
        setMcpTools([]);
      } finally {
        setMcpLoadingTools(false);
      }
    },
    [session, mcpVersion, mcpSessionId, ensureMCPSession],
  );

  const loadMCPPrompts = useCallback(
    async (verOverride?: PlaygroundMCPVersion, sidOverride?: string) => {
      const activeVer = verOverride ?? mcpVersion;
      setMcpLoadingTools(true);
      setMcpErr("");
      try {
        const activeSid = await ensureMCPSession(activeVer, sidOverride ?? mcpSessionId);
        const callOpts = activeVer === "2026-07-28" && !activeSid ? undefined : { protocolVersion: activeVer, sessionId: activeSid };
        const promptsRes = callOpts
          ? await callPlaygroundMCP(session, "prompts/list", {}, callOpts)
          : await callPlaygroundMCP(session, "prompts/list", {});
        if (promptsRes.error) {
          setMcpErr(`${promptsRes.error.code}: ${promptsRes.error.message}`);
          setMcpPrompts([]);
        } else {
          const plist = ((promptsRes.result?.prompts as PlaygroundMCPPrompt[] | undefined) ?? []).slice();
          setMcpPrompts(plist);
          if (plist.length > 0) {
            setSelectedPromptName((prev) => {
              if (prev && plist.some((x) => x.name === prev)) return prev;
              setMcpPromptArgsText(JSON.stringify(buildSampleForPrompt(plist[0]), null, 2));
              return plist[0].name;
            });
          }
        }
      } catch (e) {
        setMcpErr((e as Error).message);
        setMcpPrompts([]);
      } finally {
        setMcpLoadingTools(false);
      }
    },
    [session, mcpVersion, mcpSessionId, ensureMCPSession],
  );

  useEffect(() => {
    if (protocol === "mcp") {
      if (mcpMode === "prompts") {
        void loadMCPPrompts();
      } else {
        void loadMCPTools();
      }
    }
  }, [protocol, mcpMode, session.ontology]);

  const handleChangeMCPVersion = (nextVer: PlaygroundMCPVersion) => {
    setMcpVersion(nextVer);
    setMcpSessionId("");
    setPendingElicit(null);
    setMcpErr("");
    if (mcpMode === "prompts") {
      void loadMCPPrompts(nextVer, "");
    } else {
      void loadMCPTools(nextVer, "");
    }
  };

  const handleInitMCPSession = async () => {
    setMcpBusy(true);
    setMcpErr("");
    try {
      const sid = await ensureMCPSession(mcpVersion, "");
      if (sid) {
        await loadMCPTools(mcpVersion, sid);
      }
    } catch (e) {
      setMcpErr((e as Error).message);
    } finally {
      setMcpBusy(false);
    }
  };

  const handlePingMCP = async () => {
    setMcpBusy(true);
    setMcpErr("");
    try {
      const sid = await ensureMCPSession(mcpVersion, mcpSessionId);
      const res = await callPlaygroundMCP(session, "ping", {}, { protocolVersion: mcpVersion, sessionId: sid });
      setMcpRes(res);
      if (res.error) setMcpErr(`${res.error.code}: ${res.error.message}`);
    } catch (e) {
      setMcpErr((e as Error).message);
    } finally {
      setMcpBusy(false);
    }
  };

  const handleCloseMCPSession = async () => {
    if (!mcpSessionId) return;
    setMcpBusy(true);
    setMcpErr("");
    try {
      const res = await closePlaygroundMCPSession(session, mcpSessionId);
      setMcpSessionId("");
      setMcpRes({
        status: res.status,
        ok: res.ok,
        durationMs: res.durationMs,
        result: { closed: res.ok },
        rawText: "",
      });
      if (res.ok) {
        toast(t("playground.mcpToastSessionClosed"), { tone: "info" });
      }
    } catch (e) {
      setMcpErr((e as Error).message);
    } finally {
      setMcpBusy(false);
    }
  };

  const selectedTool = useMemo(
    () => mcpTools.find((x) => x.name === selectedToolName) ?? null,
    [mcpTools, selectedToolName],
  );

  const selectedPrompt = useMemo(
    () => mcpPrompts.find((x) => x.name === selectedPromptName) ?? null,
    [mcpPrompts, selectedPromptName],
  );

  const filteredTools = useMemo(() => {
    const q = mcpFilter.trim().toLowerCase();
    if (!q) return mcpTools;
    return mcpTools.filter(
      (tool) =>
        tool.name.toLowerCase().includes(q) ||
        (tool.description ?? "").toLowerCase().includes(q),
    );
  }, [mcpTools, mcpFilter]);

  const filteredPrompts = useMemo(() => {
    const q = mcpFilter.trim().toLowerCase();
    if (!q) return mcpPrompts;
    return mcpPrompts.filter(
      (p) =>
        p.name.toLowerCase().includes(q) ||
        (p.title ?? "").toLowerCase().includes(q) ||
        (p.description ?? "").toLowerCase().includes(q),
    );
  }, [mcpPrompts, mcpFilter]);

  const handleSelectMCPTool = (tool: PlaygroundMCPTool) => {
    setSelectedToolName(tool.name);
    setMcpArgsText(JSON.stringify(buildSampleFromSchema(tool.inputSchema), null, 2));
    setPendingElicit(null);
    setMcpErr("");
  };

  const handleSelectMCPPrompt = (p: PlaygroundMCPPrompt) => {
    setSelectedPromptName(p.name);
    setMcpPromptArgsText(JSON.stringify(buildSampleForPrompt(p), null, 2));
    setMcpErr("");
  };

  const handleGetSelectedMCPPrompt = async () => {
    if (!selectedPrompt) return;
    let parsedArgs: Record<string, unknown> = {};
    if (mcpPromptArgsText.trim()) {
      try {
        parsedArgs = JSON.parse(mcpPromptArgsText) as Record<string, unknown>;
      } catch {
        setMcpErr(t("playground.invalidJsonErr"));
        return;
      }
    }
    setMcpBusy(true);
    setMcpErr("");
    try {
      const sid = await ensureMCPSession(mcpVersion, mcpSessionId);
      const res = await callPlaygroundMCP(
        session,
        "prompts/get",
        { name: selectedPrompt.name, arguments: parsedArgs },
        { protocolVersion: mcpVersion, sessionId: sid },
      );
      setMcpRes(res);
      if (res.error) setMcpErr(`${res.error.code}: ${res.error.message}`);
    } catch (e) {
      setMcpErr((e as Error).message);
    } finally {
      setMcpBusy(false);
    }
  };

  const runMCPToolCall = async (
    toolName: string,
    args: Record<string, unknown>,
    confirmPayload?: { requestState: string; accept: boolean },
  ) => {
    setMcpBusy(true);
    setMcpErr("");
    try {
      const sid = await ensureMCPSession(mcpVersion, mcpSessionId);
      const params: Record<string, unknown> = { name: toolName, arguments: args };
      if (confirmPayload) {
        params.requestState = confirmPayload.requestState;
        params.inputResponses = {
          confirm: {
            action: confirmPayload.accept ? "accept" : "decline",
            content: { confirm: confirmPayload.accept },
          },
        };
      }
      const res =
        mcpVersion === "2026-07-28" && !sid
          ? await callPlaygroundMCP(session, "tools/call", params)
          : await callPlaygroundMCP(session, "tools/call", params, {
              protocolVersion: mcpVersion,
              sessionId: sid,
            });
      setMcpRes(res);
      if (
        res.result?.resultType === "input_required" &&
        typeof res.result.requestState === "string"
      ) {
        const reqs = res.result.inputRequests as
          | { confirm?: { params?: { message?: string } } }
          | undefined;
        setPendingElicit({
          toolName,
          args,
          requestState: res.result.requestState,
          message: reqs?.confirm?.params?.message || toolName,
        });
      } else {
        setPendingElicit(null);
      }
    } catch (e) {
      setMcpErr((e as Error).message);
    } finally {
      setMcpBusy(false);
    }
  };

  const handleCallSelectedMCPTool = async () => {
    if (!selectedTool) return;
    let parsedArgs: Record<string, unknown> = {};
    if (mcpArgsText.trim()) {
      try {
        parsedArgs = JSON.parse(mcpArgsText) as Record<string, unknown>;
      } catch {
        setMcpErr(t("playground.invalidJsonErr"));
        return;
      }
    }
    await runMCPToolCall(selectedTool.name, parsedArgs);
  };

  return (
    <div className="flex flex-col gap-4" data-testid="protocol-playground-panel">
      {/* Live Identity Context Header */}
      <Card>
        <CardBody className="py-3 flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-col gap-1 min-w-0">
            <div className="flex items-center gap-2 font-semibold text-[14px]">
              <Terminal size={15} />
              <span>{t("playground.title")}</span>
            </div>
            <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("playground.subtitle")}
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-2 text-[11px]">
            <Badge tone="blue" mono>
              {t("playground.ctxActor")}: {session.actor || "—"}
            </Badge>
            <Badge tone="green" mono>
              {t("playground.ctxOntology")}: {session.ontology || "—"}
            </Badge>
            <Badge tone="neutral" mono>
              {t("playground.ctxBranch")}: {session.branch || "main"}
            </Badge>
            <Badge tone={session.scenarioId ? "amber" : "neutral"} mono>
              {t("playground.ctxScenario")}: {session.scenarioId || t("playground.ctxNone")}
            </Badge>
          </div>
        </CardBody>
      </Card>

      {/* Protocol Switcher */}
      <div className="flex items-center justify-between flex-wrap gap-2">
        <SegmentedControl
          value={protocol}
          onChange={setProtocol}
          options={[
            { value: "rest", label: t("playground.tabRest"), icon: <Code2 size={13} /> },
            { value: "graphql", label: t("playground.tabGraphql"), icon: <Database size={13} /> },
            { value: "mcp", label: t("playground.tabMcp"), icon: <Sparkles size={13} /> },
          ]}
        />
      </div>

      {/* TAB 1: REST DEBUGGER */}
      {protocol === "rest" && (
        <div className="grid grid-cols-1 lg:grid-cols-12 gap-4" data-testid="playground-rest-pane">
          <Card className="lg:col-span-6">
            <CardHeader
              title={t("playground.tabRest")}
              action={
                <Button
                  size="xs"
                  icon={<Copy size={12} />}
                  onClick={handleCopyCurl}
                  data-testid="playground-copy-curl"
                >
                  {t("playground.btnCopyCurl")}
                </Button>
              }
            />
            <CardBody className="flex flex-col gap-3">
              {restErr && <Callout tone="danger">{restErr}</Callout>}

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <FieldLabel>{t("playground.restTemplateLabel")}</FieldLabel>
                  <Select
                    className="w-full"
                    value={restTemplate}
                    onChange={(e) =>
                      applyRestTemplate(e.target.value as RestTemplate, targetOT, targetAction)
                    }
                    data-testid="playground-rest-template"
                  >
                    <option value="search">{t("playground.restTplSearch")}</option>
                    <option value="aggregate">{t("playground.restTplAggregate")}</option>
                    <option value="export">{t("playground.restTplExport")}</option>
                    {actionTypes.length > 0 && (
                      <>
                        <option value="validate">{t("playground.restTplValidate")}</option>
                        <option value="apply">{t("playground.restTplApply")}</option>
                      </>
                    )}
                  </Select>
                </div>

                {restTemplate === "validate" || restTemplate === "apply" ? (
                  <div>
                    <FieldLabel>{t("playground.restTargetAction")}</FieldLabel>
                    <Select
                      className="w-full font-mono"
                      value={targetAction}
                      onChange={(e) => {
                        setTargetAction(e.target.value);
                        applyRestTemplate(restTemplate, targetOT, e.target.value);
                      }}
                    >
                      {actionTypes.map((a) => (
                        <option key={a} value={a}>
                          {a}
                        </option>
                      ))}
                    </Select>
                  </div>
                ) : (
                  <div>
                    <FieldLabel>{t("playground.restTargetObject")}</FieldLabel>
                    <Select
                      className="w-full font-mono"
                      value={targetOT}
                      onChange={(e) => {
                        setTargetOT(e.target.value);
                        applyRestTemplate(restTemplate, e.target.value, targetAction);
                      }}
                    >
                      {objectTypes.map((o) => (
                        <option key={o} value={o}>
                          {o}
                        </option>
                      ))}
                    </Select>
                  </div>
                )}
              </div>

              <div className="grid grid-cols-12 gap-2">
                <div className="col-span-3">
                  <FieldLabel>{t("playground.restServiceLabel")}</FieldLabel>
                  <Select
                    className="w-full font-mono"
                    value={restService}
                    onChange={(e) => setRestService(e.target.value as "query" | "action" | "oms")}
                  >
                    <option value="query">query</option>
                    <option value="action">action</option>
                    <option value="oms">oms</option>
                  </Select>
                </div>
                <div className="col-span-3">
                  <FieldLabel>{t("playground.restMethodLabel")}</FieldLabel>
                  <Select
                    className="w-full font-mono"
                    value={restMethod}
                    onChange={(e) =>
                      setRestMethod(e.target.value as "GET" | "POST" | "PUT" | "DELETE")
                    }
                  >
                    <option value="GET">GET</option>
                    <option value="POST">POST</option>
                    <option value="PUT">PUT</option>
                    <option value="DELETE">DELETE</option>
                  </Select>
                </div>
                <div className="col-span-6">
                  <FieldLabel>{t("playground.restPathLabel")}</FieldLabel>
                  <Input
                    className="w-full font-mono"
                    value={restPath}
                    onChange={(e) => setRestPath(e.target.value)}
                    data-testid="playground-rest-path"
                  />
                </div>
              </div>

              <div>
                <FieldLabel>{t("playground.restJustLabel")}</FieldLabel>
                <Input
                  className="w-full"
                  value={restJust}
                  onChange={(e) => setRestJust(e.target.value)}
                  placeholder={t("playground.restJustPlaceholder")}
                />
              </div>

              <div>
                <FieldLabel>{t("playground.restBodyLabel")}</FieldLabel>
                <Textarea
                  className="w-full font-mono text-[12px]"
                  rows={8}
                  value={restBody}
                  onChange={(e) => setRestBody(e.target.value)}
                  data-testid="playground-rest-body"
                />
              </div>

              <div className="flex justify-end">
                <Button
                  variant="primary"
                  icon={<Play size={13} />}
                  loading={restBusy}
                  onClick={() => void handleSendRest()}
                  data-testid="playground-rest-send"
                >
                  {t("playground.btnSend")}
                </Button>
              </div>
            </CardBody>
          </Card>

          <Card className="lg:col-span-6">
            <CardHeader
              title={t("playground.responseTitle")}
              action={
                restRes && (
                  <div className="flex items-center gap-2">
                    <Badge tone={restRes.ok ? "green" : "red"} mono data-testid="playground-rest-status">
                      HTTP {restRes.status}
                    </Badge>
                    <Badge tone="neutral" mono>
                      {restRes.durationMs} ms
                    </Badge>
                  </div>
                )
              }
            />
            <CardBody>
              {!restRes ? (
                <EmptyState title={t("playground.responseEmpty")} />
              ) : (
                <pre
                  className="rounded-lg border p-3 text-[11.5px] font-mono overflow-auto max-h-[420px] m-0 whitespace-pre-wrap break-all"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                  data-testid="playground-rest-output"
                >
                  {restRes.bodyJson !== undefined
                    ? JSON.stringify(restRes.bodyJson, null, 2)
                    : restRes.bodyText}
                </pre>
              )}
            </CardBody>
          </Card>
        </div>
      )}

      {/* TAB 2: GRAPHQL DEBUGGER */}
      {protocol === "graphql" && (
        <div className="grid grid-cols-1 lg:grid-cols-12 gap-4" data-testid="playground-graphql-pane">
          <Card className="lg:col-span-4">
            <CardHeader
              title={t("playground.gqlSchemaTitle")}
              action={
                <Button
                  size="xs"
                  icon={<RefreshCw size={12} />}
                  loading={gqlLoadingSchema}
                  onClick={() => void loadGraphQLSchema()}
                >
                  {t("playground.gqlRefreshSchema")}
                </Button>
              }
            />
            <CardBody className="flex flex-col gap-3 max-h-[480px] overflow-y-auto">
              {gqlLoadingSchema ? (
                <div className="py-6 flex justify-center">
                  <Spinner />
                </div>
              ) : gqlQueryFields.length === 0 && gqlMutationFields.length === 0 ? (
                <EmptyState title={t("playground.gqlSchemaEmpty")} />
              ) : (
                <>
                  <div>
                    <div className="text-[11px] font-semibold uppercase tracking-wide mb-1.5" style={{ color: "var(--text-muted)" }}>
                      {t("playground.gqlQueriesLabel")} ({gqlQueryFields.length})
                    </div>
                    <div className="flex flex-wrap gap-1.5">
                      {gqlQueryFields.map((f) => (
                        <button
                          key={`q-${f.name}`}
                          type="button"
                          title={t("playground.gqlInsertTooltip")}
                          onClick={() => insertGraphQLSample(f.name, false)}
                          className="px-2 py-1 rounded-md border text-[11px] font-mono hover:border-[var(--accent)] transition-colors cursor-pointer"
                          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)", color: "var(--text-primary)" }}
                        >
                          {f.name}
                        </button>
                      ))}
                    </div>
                  </div>
                  {gqlMutationFields.length > 0 && (
                    <div>
                      <div className="text-[11px] font-semibold uppercase tracking-wide mb-1.5" style={{ color: "var(--text-muted)" }}>
                        {t("playground.gqlMutationsLabel")} ({gqlMutationFields.length})
                      </div>
                      <div className="flex flex-wrap gap-1.5">
                        {gqlMutationFields.map((f) => (
                          <button
                            key={`m-${f.name}`}
                            type="button"
                            title={t("playground.gqlInsertTooltip")}
                            onClick={() => insertGraphQLSample(f.name, true)}
                            className="px-2 py-1 rounded-md border text-[11px] font-mono hover:border-[var(--accent)] transition-colors cursor-pointer"
                            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)", color: "var(--text-primary)" }}
                          >
                            {f.name}
                          </button>
                        ))}
                      </div>
                    </div>
                  )}
                  {gqlSubscriptionFields.length > 0 && (
                    <div data-testid="playground-graphql-schema-subscriptions">
                      <div className="text-[11px] font-semibold uppercase tracking-wide mb-1.5" style={{ color: "var(--text-muted)" }}>
                        {t("kineticOps.gqlSubscriptionsLabel")} ({gqlSubscriptionFields.length})
                      </div>
                      <div className="flex flex-wrap gap-1.5">
                        {gqlSubscriptionFields.map((f) => (
                          <button
                            key={`s-${f.name}`}
                            type="button"
                            title={t("playground.gqlInsertTooltip")}
                            onClick={() => setGqlQuery(gqlPresetDocs.watchSub)}
                            className="px-2 py-1 rounded-md border text-[11px] font-mono hover:border-[var(--accent)] transition-colors cursor-pointer"
                            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)", color: "var(--accent)" }}
                          >
                            {f.name}
                          </button>
                        ))}
                      </div>
                    </div>
                  )}
                </>
              )}
            </CardBody>
          </Card>

          <div className="lg:col-span-8 flex flex-col gap-4">
            <Card>
              <CardHeader title={t("playground.tabGraphql")} />
              <CardBody className="flex flex-col gap-3">
                {gqlErr && <Callout tone="danger">{gqlErr}</Callout>}
                <div>
                  <FieldLabel>{t("playground.gqlPresetsLabel")}</FieldLabel>
                  <div className="flex flex-wrap gap-1.5">
                    {(
                      [
                        { id: "ontology", label: t("playground.gqlPresetOntology"), doc: gqlPresetDocs.ontology },
                        { id: "linked-agg", label: t("playground.gqlPresetLinkedAgg"), doc: gqlPresetDocs.linkedAgg },
                        { id: "as-of", label: t("playground.gqlPresetAsOf"), doc: gqlPresetDocs.asOf },
                        { id: "saved-sets", label: t("playground.gqlPresetSavedSets"), doc: gqlPresetDocs.savedSets },
                        { id: "ts-formula", label: t("playground.gqlPresetTsFormula"), doc: gqlPresetDocs.tsFormula },
                        { id: "batch-action", label: t("playground.gqlPresetBatchAction"), doc: gqlPresetDocs.batchAction },
                        { id: "undo-action", label: t("playground.gqlPresetUndoAction"), doc: gqlPresetDocs.undoAction },
                        { id: "watch-sub", label: t("kineticOps.gqlPresetWatchSub"), doc: gqlPresetDocs.watchSub },
                      ] as const
                    ).map((preset) => (
                      <Button
                        key={preset.id}
                        size="xs"
                        onClick={() => setGqlQuery(preset.doc)}
                        data-testid={`gql-preset-${preset.id}`}
                      >
                        {preset.label}
                      </Button>
                    ))}
                  </div>
                </div>
                <div>
                  <FieldLabel>{t("playground.gqlQueryLabel")}</FieldLabel>
                  <Textarea
                    className="w-full font-mono text-[12px]"
                    rows={7}
                    value={gqlQuery}
                    onChange={(e) => setGqlQuery(e.target.value)}
                    data-testid="playground-graphql-query"
                  />
                </div>
                <div>
                  <FieldLabel>{t("playground.gqlVarsLabel")}</FieldLabel>
                  <Textarea
                    className="w-full font-mono text-[12px]"
                    rows={2}
                    value={gqlVars}
                    onChange={(e) => setGqlVars(e.target.value)}
                  />
                </div>
                <div className="flex items-center justify-end gap-2">
                  {gqlSubActive ? (
                    <Button
                      variant="danger"
                      icon={<XCircle size={13} />}
                      onClick={handleStopGraphQLSub}
                      data-testid="playground-graphql-sub-stop"
                    >
                      {t("kineticOps.gqlSubStopBtn")}
                    </Button>
                  ) : isSubscriptionQuery ? (
                    <Button
                      variant="primary"
                      icon={<Play size={13} />}
                      onClick={() => void handleStartGraphQLSub()}
                      data-testid="playground-graphql-sub-start"
                    >
                      {t("kineticOps.gqlSubStartBtn")}
                    </Button>
                  ) : (
                    <Button
                      variant="primary"
                      icon={<Play size={13} />}
                      loading={gqlBusy}
                      onClick={() => void handleRunGraphQL()}
                      data-testid="playground-graphql-run"
                    >
                      {t("playground.btnRunGraphql")}
                    </Button>
                  )}
                </div>
              </CardBody>
            </Card>

            {(isSubscriptionQuery || gqlSubActive || gqlSubEvents.length > 0) && (
              <Card data-testid="playground-graphql-sub-panel">
                <CardHeader
                  title={t("kineticOps.gqlSubEventsTitle")}
                  action={
                    <div className="flex items-center gap-2">
                      <Badge
                        tone={gqlSubActive ? "green" : "neutral"}
                        mono
                        data-testid="playground-graphql-sub-status"
                      >
                        {gqlSubActive ? t("kineticOps.gqlSubActiveBadge") : t("kineticOps.gqlSubIdleBadge")}
                      </Badge>
                      {gqlSubEvents.length > 0 && (
                        <Button size="xs" onClick={() => setGqlSubEvents([])}>
                          {t("kineticOps.gqlSubClearBtn")}
                        </Button>
                      )}
                    </div>
                  }
                />
                <CardBody className="flex flex-col gap-2">
                  {gqlSubNotice && <Callout tone="info">{gqlSubNotice}</Callout>}
                  {gqlSubEvents.length === 0 ? (
                    <EmptyState title={t("kineticOps.gqlSubEventsEmpty")} />
                  ) : (
                    <div className="flex flex-col gap-2 max-h-[300px] overflow-y-auto" data-testid="playground-graphql-sub-events">
                      {gqlSubEvents.map((ev) => {
                        const watch = (ev.data as { watchObjectSet?: { seq?: number; op?: string; type?: string; pk?: string; object?: unknown } })?.watchObjectSet;
                        const opTone = watch?.op === "CREATED" ? "green" : watch?.op === "DELETED" ? "red" : "blue";
                        return (
                          <div
                            key={ev.id}
                            className="rounded-lg border p-2.5 flex flex-col gap-1.5"
                            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                            data-testid={`playground-graphql-sub-event-${ev.id}`}
                          >
                            <div className="flex items-center justify-between gap-2 flex-wrap">
                              <div className="flex items-center gap-1.5">
                                <Badge tone={ev.event === "error" ? "red" : opTone} mono>
                                  {watch?.op || ev.event.toUpperCase()}
                                </Badge>
                                {watch?.type && (
                                  <span className="font-mono text-[11.5px] font-semibold">
                                    {watch.type}/{watch.pk}
                                  </span>
                                )}
                                {watch?.seq !== undefined && (
                                  <Badge tone="neutral" mono>seq:{watch.seq}</Badge>
                                )}
                              </div>
                              <span className="font-mono text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                {new Date(ev.receivedAt).toLocaleTimeString()}
                              </span>
                            </div>
                            <pre
                              className="text-[11px] font-mono m-0 overflow-x-auto whitespace-pre-wrap break-all"
                              style={{ color: "var(--text-secondary)" }}
                            >
                              {JSON.stringify(ev.errors ? { data: ev.data, errors: ev.errors } : ev.data, null, 2)}
                            </pre>
                          </div>
                        );
                      })}
                    </div>
                  )}
                </CardBody>
              </Card>
            )}

            <Card>
              <CardHeader
                title={t("playground.responseTitle")}
                action={
                  gqlRes && (
                    <div className="flex items-center gap-2">
                      <Badge tone={gqlRes.ok ? "green" : "red"} mono data-testid="playground-graphql-status">
                        HTTP {gqlRes.status}
                      </Badge>
                      <Badge tone="neutral" mono>
                        {gqlRes.durationMs} ms
                      </Badge>
                    </div>
                  )
                }
              />
              <CardBody>
                {!gqlRes ? (
                  <EmptyState title={t("playground.responseEmpty")} />
                ) : (
                  <pre
                    className="rounded-lg border p-3 text-[11.5px] font-mono overflow-auto max-h-[320px] m-0 whitespace-pre-wrap break-all"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                    data-testid="playground-graphql-output"
                  >
                    {JSON.stringify(
                      { ...(gqlRes.data !== undefined ? { data: gqlRes.data } : {}), ...(gqlRes.errors ? { errors: gqlRes.errors } : {}) },
                      null,
                      2,
                    )}
                  </pre>
                )}
              </CardBody>
            </Card>
          </div>
        </div>
      )}

      {/* TAB 3: MCP TOOL & PROMPT DEBUGGER (4 PROTOCOL VERSIONS) */}
      {protocol === "mcp" && (
        <div className="flex flex-col gap-3" data-testid="playground-mcp-pane">
          <Card>
            <CardBody className="py-2.5 flex flex-wrap items-center justify-between gap-2.5">
              <div className="flex items-center gap-2 flex-wrap">
                <span className="text-[11.5px] font-medium" style={{ color: "var(--text-muted)" }}>
                  {t("playground.mcpVersionLabel")}:
                </span>
                <Select
                  className="h-7 text-[11.5px] font-mono"
                  value={mcpVersion}
                  onChange={(e) => handleChangeMCPVersion(e.target.value as PlaygroundMCPVersion)}
                  data-testid="playground-mcp-version"
                >
                  <option value="2026-07-28">{t("playground.mcpVersionStateless")}</option>
                  <option value="2025-11-25">{t("playground.mcpVersionHandshake", { version: "2025-11-25" })}</option>
                  <option value="2025-03-26">{t("playground.mcpVersionHandshake", { version: "2025-03-26" })}</option>
                  <option value="2024-11-05">{t("playground.mcpVersionHandshake", { version: "2024-11-05" })}</option>
                </Select>
                <Badge tone="ai" mono>
                  {t("playground.mcpProtocolBadge", { version: mcpVersion })}
                </Badge>
              </div>
              {mcpVersion !== "2026-07-28" && (
                <div className="flex items-center gap-1.5 flex-wrap">
                  <Badge tone={mcpSessionId ? "green" : "amber"} mono data-testid="playground-mcp-session-badge">
                    {mcpSessionId
                      ? `${t("playground.mcpSessionActive")}: ${mcpSessionId.slice(0, 14)}…`
                      : t("playground.mcpSessionNone")}
                  </Badge>
                  <Button size="xs" loading={mcpBusy} onClick={() => void handleInitMCPSession()} data-testid="playground-mcp-init">
                    {t("playground.mcpBtnInitialize")}
                  </Button>
                  <Button size="xs" loading={mcpBusy} onClick={() => void handlePingMCP()} data-testid="playground-mcp-ping">
                    {t("playground.mcpBtnPing")}
                  </Button>
                  {mcpSessionId && (
                    <Button size="xs" variant="danger" loading={mcpBusy} onClick={() => void handleCloseMCPSession()} data-testid="playground-mcp-close">
                      {t("playground.mcpBtnCloseSession")}
                    </Button>
                  )}
                </div>
              )}
              <div className="w-full flex items-center gap-2 flex-wrap pt-2 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                <Input
                  className="flex-1 min-w-[240px] h-7 font-mono text-[11.5px]"
                  value={mcpSubUri}
                  onChange={(e) => setMcpSubUri(e.target.value)}
                  placeholder={`ontology://${session.ontology || ontology?.apiName || "mro"}/schema`}
                  data-testid="playground-mcp-sub-uri"
                />
                <Button
                  size="xs"
                  loading={mcpBusy}
                  data-testid="playground-mcp-subscribe"
                  onClick={async () => {
                    setMcpBusy(true);
                    setMcpErr("");
                    try {
                      const sid = await ensureMCPSession(mcpVersion, mcpSessionId);
                      const opts = mcpVersion === "2026-07-28" && !sid ? undefined : { protocolVersion: mcpVersion, sessionId: sid };
                      const res = await callPlaygroundMCP(session, "resources/subscribe", { uri: mcpSubUri.trim() }, opts);
                      setMcpRes(res);
                      if (res.error) setMcpErr(`${res.error.code}: ${res.error.message}`);
                    } catch (e) {
                      setMcpErr((e as Error).message);
                    } finally {
                      setMcpBusy(false);
                    }
                  }}
                >
                  {t("aipSubgraphMatrix.mcpSubscribePreset")}
                </Button>
                <Button
                  size="xs"
                  loading={mcpBusy}
                  data-testid="playground-mcp-unsubscribe"
                  onClick={async () => {
                    setMcpBusy(true);
                    setMcpErr("");
                    try {
                      const sid = await ensureMCPSession(mcpVersion, mcpSessionId);
                      const opts = mcpVersion === "2026-07-28" && !sid ? undefined : { protocolVersion: mcpVersion, sessionId: sid };
                      const res = await callPlaygroundMCP(session, "resources/unsubscribe", { uri: mcpSubUri.trim() }, opts);
                      setMcpRes(res);
                      if (res.error) setMcpErr(`${res.error.code}: ${res.error.message}`);
                    } catch (e) {
                      setMcpErr((e as Error).message);
                    } finally {
                      setMcpBusy(false);
                    }
                  }}
                >
                  {t("aipSubgraphMatrix.mcpUnsubscribePreset")}
                </Button>
              </div>
            </CardBody>
          </Card>

          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
          <Card className="lg:col-span-4">
            <CardHeader
              title={t("playground.mcpToolsTitle")}
              action={
                <Button
                  size="xs"
                  icon={<RefreshCw size={12} />}
                  loading={mcpLoadingTools}
                  onClick={() => void (mcpMode === "prompts" ? loadMCPPrompts() : loadMCPTools())}
                >
                  {t("playground.mcpRefreshTools")}
                </Button>
              }
            />
            <CardBody className="flex flex-col gap-2.5">
              <div className="flex items-center justify-between gap-2">
                <SegmentedControl
                  value={mcpMode}
                  onChange={setMcpMode}
                  options={[
                    { value: "tools", label: `${t("playground.mcpModeTools")}${mcpTools.length > 0 ? ` (${mcpTools.length})` : ""}` },
                    { value: "prompts", label: `${t("playground.mcpModePrompts")}${mcpPrompts.length > 0 ? ` (${mcpPrompts.length})` : ""}` },
                  ]}
                />
              </div>
              <Input
                className="w-full"
                value={mcpFilter}
                onChange={(e) => setMcpFilter(e.target.value)}
                placeholder={t("playground.mcpSearchTools")}
              />
              <div className="flex flex-col gap-1.5 max-h-[380px] overflow-y-auto">
                {mcpLoadingTools ? (
                  <div className="py-6 flex justify-center">
                    <Spinner />
                  </div>
                ) : mcpMode === "tools" ? (
                  filteredTools.map((tool) => {
                    const active = tool.name === selectedToolName;
                    return (
                      <button
                        key={tool.name}
                        type="button"
                        onClick={() => handleSelectMCPTool(tool)}
                        className="text-left rounded-lg border px-2.5 py-2 transition-colors cursor-pointer"
                        style={{
                          borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                          background: active ? "var(--accent-soft)" : "var(--bg-subtle)",
                        }}
                        data-testid={`mcp-tool-item-${tool.name}`}
                      >
                        <div className="font-mono text-[12px] font-semibold">{tool.name}</div>
                        {tool.description && (
                          <div
                            className="text-[11px] line-clamp-2 mt-0.5"
                            style={{ color: "var(--text-muted)" }}
                          >
                            {tool.description}
                          </div>
                        )}
                      </button>
                    );
                  })
                ) : filteredPrompts.length === 0 ? (
                  <EmptyState title={t("playground.mcpPromptsEmpty")} />
                ) : (
                  filteredPrompts.map((p) => {
                    const active = p.name === selectedPromptName;
                    return (
                      <button
                        key={p.name}
                        type="button"
                        onClick={() => handleSelectMCPPrompt(p)}
                        className="text-left rounded-lg border px-2.5 py-2 transition-colors cursor-pointer"
                        style={{
                          borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                          background: active ? "var(--accent-soft)" : "var(--bg-subtle)",
                        }}
                        data-testid={`mcp-prompt-item-${p.name}`}
                      >
                        <div className="font-mono text-[12px] font-semibold">{p.name}</div>
                        {(p.title || p.description) && (
                          <div
                            className="text-[11px] line-clamp-2 mt-0.5"
                            style={{ color: "var(--text-muted)" }}
                          >
                            {p.title || p.description}
                          </div>
                        )}
                      </button>
                    );
                  })
                )}
              </div>
            </CardBody>
          </Card>

          <div className="lg:col-span-8 flex flex-col gap-4">
            {mcpMode === "prompts" ? (
              <Card>
                <CardHeader
                  title={selectedPrompt ? selectedPrompt.name : t("playground.mcpModePrompts")}
                  subtitle={selectedPrompt?.description}
                />
                <CardBody className="flex flex-col gap-3">
                  {mcpErr && <Callout tone="danger">{mcpErr}</Callout>}
                  {!selectedPrompt ? (
                    <EmptyState title={t("playground.mcpSelectPromptTemplate")} />
                  ) : (
                    <>
                      {selectedPrompt.arguments && selectedPrompt.arguments.length > 0 && (
                        <div
                          className="rounded-lg border p-2.5 text-[11px]"
                          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                        >
                          <div className="font-semibold mb-1">{t("playground.mcpSchemaLabel")}</div>
                          <div className="flex flex-wrap gap-1.5">
                            {selectedPrompt.arguments.map((arg) => (
                              <Badge key={arg.name} tone={arg.required ? "amber" : "neutral"} mono>
                                {arg.name}
                                {arg.required ? "*" : ""}
                              </Badge>
                            ))}
                          </div>
                        </div>
                      )}
                      <div>
                        <FieldLabel>{t("playground.mcpPromptArgsLabel")}</FieldLabel>
                        <Textarea
                          className="w-full font-mono text-[12px]"
                          rows={6}
                          value={mcpPromptArgsText}
                          onChange={(e) => setMcpPromptArgsText(e.target.value)}
                          data-testid="playground-mcp-prompt-args"
                        />
                      </div>
                      <div className="flex justify-end">
                        <Button
                          variant="primary"
                          icon={<Play size={13} />}
                          loading={mcpBusy}
                          onClick={() => void handleGetSelectedMCPPrompt()}
                          data-testid="playground-mcp-get-prompt"
                        >
                          {t("playground.mcpBtnGetPrompt")}
                        </Button>
                      </div>
                    </>
                  )}
                </CardBody>
              </Card>
            ) : (
            <Card>
              <CardHeader
                title={selectedTool ? selectedTool.name : t("playground.tabMcp")}
                subtitle={selectedTool?.description}
              />
              <CardBody className="flex flex-col gap-3">
                {mcpErr && <Callout tone="danger">{mcpErr}</Callout>}

                {!selectedTool ? (
                  <EmptyState title={t("playground.mcpSelectPrompt")} />
                ) : (
                  <>
                    {selectedTool.inputSchema?.properties &&
                      Object.keys(selectedTool.inputSchema.properties).length > 0 && (
                        <div
                          className="rounded-lg border p-2.5 text-[11px]"
                          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                        >
                          <div className="font-semibold mb-1">{t("playground.mcpSchemaLabel")}</div>
                          <div className="flex flex-wrap gap-1.5">
                            {Object.entries(selectedTool.inputSchema.properties).map(([k, v]) => (
                              <Badge
                                key={k}
                                tone={selectedTool.inputSchema?.required?.includes(k) ? "amber" : "neutral"}
                                mono
                              >
                                {k}: {v.type || "any"}
                                {selectedTool.inputSchema?.required?.includes(k) ? "*" : ""}
                              </Badge>
                            ))}
                          </div>
                        </div>
                      )}

                    <div>
                      <FieldLabel>{t("playground.mcpArgsLabel")}</FieldLabel>
                      <Textarea
                        className="w-full font-mono text-[12px]"
                        rows={6}
                        value={mcpArgsText}
                        onChange={(e) => setMcpArgsText(e.target.value)}
                        data-testid="playground-mcp-args"
                      />
                    </div>

                    {pendingElicit && (
                      <Callout tone="warning">
                        <div className="flex flex-col gap-2" data-testid="playground-mcp-elicitation">
                          <div className="flex items-center gap-1.5 font-semibold text-[12px]">
                            <ShieldAlert size={14} />
                            <span>{t("playground.mcpElicitTitle")}</span>
                          </div>
                          <div className="text-[12px]">
                            {t("playground.mcpElicitDesc")} <strong className="font-mono">{pendingElicit.message}</strong>
                          </div>
                          <div className="flex items-center gap-2 pt-1">
                            <Button
                              size="xs"
                              variant="primary"
                              icon={<CheckCircle2 size={12} />}
                              loading={mcpBusy}
                              onClick={() =>
                                void runMCPToolCall(pendingElicit.toolName, pendingElicit.args, {
                                  requestState: pendingElicit.requestState,
                                  accept: true,
                                })
                              }
                              data-testid="playground-mcp-confirm-elicit"
                            >
                              {t("playground.mcpBtnConfirm")}
                            </Button>
                            <Button
                              size="xs"
                              icon={<XCircle size={12} />}
                              loading={mcpBusy}
                              onClick={() =>
                                void runMCPToolCall(pendingElicit.toolName, pendingElicit.args, {
                                  requestState: pendingElicit.requestState,
                                  accept: false,
                                })
                              }
                            >
                              {t("playground.mcpBtnDecline")}
                            </Button>
                          </div>
                        </div>
                      </Callout>
                    )}

                    <div className="flex justify-end">
                      <Button
                        variant="primary"
                        icon={<Play size={13} />}
                        loading={mcpBusy}
                        onClick={() => void handleCallSelectedMCPTool()}
                        data-testid="playground-mcp-call"
                      >
                        {t("playground.btnCallTool")}
                      </Button>
                    </div>
                  </>
                )}
              </CardBody>
            </Card>
            )}

            <Card>
              <CardHeader
                title={t("playground.responseTitle")}
                action={
                  mcpRes && (
                    <div className="flex items-center gap-2">
                      <Badge tone={mcpRes.ok ? "green" : "red"} mono data-testid="playground-mcp-status">
                        HTTP {mcpRes.status}
                      </Badge>
                      <Badge tone="neutral" mono>
                        {mcpRes.durationMs} ms
                      </Badge>
                    </div>
                  )
                }
              />
              <CardBody>
                {!mcpRes ? (
                  <EmptyState title={t("playground.responseEmpty")} />
                ) : (
                  <pre
                    className="rounded-lg border p-3 text-[11.5px] font-mono overflow-auto max-h-[320px] m-0 whitespace-pre-wrap break-all"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                    data-testid="playground-mcp-output"
                  >
                    {JSON.stringify(mcpRes.result ?? mcpRes.error ?? mcpRes.rawText, null, 2)}
                  </pre>
                )}
              </CardBody>
            </Card>
          </div>
        </div>
        </div>
      )}
    </div>
  );
}
