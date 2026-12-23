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
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  callPlaygroundMCP,
  executePlaygroundGraphQL,
  executePlaygroundRest,
  type PlaygroundGraphQLResponse,
  type PlaygroundMCPResponse,
  type PlaygroundMCPTool,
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

  const loadGraphQLSchema = useCallback(async () => {
    setGqlLoadingSchema(true);
    try {
      const res = await executePlaygroundGraphQL(session, INTROSPECTION_QUERY);
      const schema = (res.data as {
        __schema?: {
          queryType?: { fields?: GraphQLIntrospectionField[] };
          mutationType?: { fields?: GraphQLIntrospectionField[] };
        };
      })?.__schema;
      setGqlQueryFields(schema?.queryType?.fields ?? []);
      setGqlMutationFields(schema?.mutationType?.fields ?? []);
    } catch {
      setGqlQueryFields([]);
      setGqlMutationFields([]);
    } finally {
      setGqlLoadingSchema(false);
    }
  }, [session]);

  useEffect(() => {
    if (protocol === "graphql") {
      void loadGraphQLSchema();
    }
  }, [protocol, loadGraphQLSchema]);

  const insertGraphQLSample = (fieldName: string, isMutation: boolean) => {
    if (fieldName === "ontology") {
      setGqlQuery(`query InspectOntology {\n  ontology {\n    apiName\n    version\n  }\n}`);
      return;
    }
    if (isMutation) {
      setGqlQuery(`mutation Run_${fieldName} {\n  ${fieldName}(parameters: {}) {\n    status\n    actionRid\n  }\n}`);
      return;
    }
    setGqlQuery(`query Query_${fieldName} {\n  ${fieldName}(pageSize: 5) {\n    data {\n      pk\n      type\n    }\n    ontologyVersion\n  }\n}`);
  };

  const handleRunGraphQL = async () => {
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
  const [mcpTools, setMcpTools] = useState<PlaygroundMCPTool[]>([]);
  const [mcpLoadingTools, setMcpLoadingTools] = useState<boolean>(false);
  const [mcpFilter, setMcpFilter] = useState<string>("");
  const [selectedToolName, setSelectedToolName] = useState<string>("");
  const [mcpArgsText, setMcpArgsText] = useState<string>(`{}`);
  const [mcpBusy, setMcpBusy] = useState<boolean>(false);
  const [mcpErr, setMcpErr] = useState<string>("");
  const [mcpRes, setMcpRes] = useState<PlaygroundMCPResponse | null>(null);
  const [pendingElicit, setPendingElicit] = useState<{
    toolName: string;
    args: Record<string, unknown>;
    requestState: string;
    message: string;
  } | null>(null);

  const loadMCPTools = useCallback(async () => {
    setMcpLoadingTools(true);
    setMcpErr("");
    try {
      const res = await callPlaygroundMCP(session, "tools/list", {});
      if (res.error) {
        setMcpErr(`${res.error.code}: ${res.error.message}`);
        setMcpTools([]);
      } else {
        const list = ((res.result?.tools as PlaygroundMCPTool[] | undefined) ?? []).slice();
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
  }, [session]);

  useEffect(() => {
    if (protocol === "mcp") {
      void loadMCPTools();
    }
  }, [protocol, loadMCPTools]);

  const selectedTool = useMemo(
    () => mcpTools.find((x) => x.name === selectedToolName) ?? null,
    [mcpTools, selectedToolName],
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

  const handleSelectMCPTool = (tool: PlaygroundMCPTool) => {
    setSelectedToolName(tool.name);
    setMcpArgsText(JSON.stringify(buildSampleFromSchema(tool.inputSchema), null, 2));
    setPendingElicit(null);
    setMcpErr("");
  };

  const runMCPToolCall = async (
    toolName: string,
    args: Record<string, unknown>,
    confirmPayload?: { requestState: string; accept: boolean },
  ) => {
    setMcpBusy(true);
    setMcpErr("");
    try {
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
      const res = await callPlaygroundMCP(session, "tools/call", params);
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
                <div className="flex justify-end">
                  <Button
                    variant="primary"
                    icon={<Play size={13} />}
                    loading={gqlBusy}
                    onClick={() => void handleRunGraphQL()}
                    data-testid="playground-graphql-run"
                  >
                    {t("playground.btnRunGraphql")}
                  </Button>
                </div>
              </CardBody>
            </Card>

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

      {/* TAB 3: MCP TOOL DEBUGGER */}
      {protocol === "mcp" && (
        <div className="grid grid-cols-1 lg:grid-cols-12 gap-4" data-testid="playground-mcp-pane">
          <Card className="lg:col-span-4">
            <CardHeader
              title={t("playground.mcpToolsTitle")}
              action={
                <Button
                  size="xs"
                  icon={<RefreshCw size={12} />}
                  loading={mcpLoadingTools}
                  onClick={() => void loadMCPTools()}
                >
                  {t("playground.mcpRefreshTools")}
                </Button>
              }
            />
            <CardBody className="flex flex-col gap-2.5">
              <div className="flex items-center justify-between gap-2">
                <Badge tone="ai" mono>
                  {t("playground.mcpProtocolBadge")}
                </Badge>
                <Badge tone="neutral" mono>
                  {mcpTools.length}
                </Badge>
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
                ) : (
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
                )}
              </div>
            </CardBody>
          </Card>

          <div className="lg:col-span-8 flex flex-col gap-4">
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
      )}
    </div>
  );
}
