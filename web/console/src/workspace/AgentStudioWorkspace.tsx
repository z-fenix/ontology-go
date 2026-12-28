import { Suspense, lazy, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { eraseDomainMemory, listDomainMemories, type SessionConfig } from "../api";
import { Spinner } from "../design-system";
import type { CompiledOntology, DomainMemory } from "../types";
import {
  CriticalConfirmPage,
  ModernButton,
  NoticeBanner,
  TraceWaterfall,
  ViewSwitch,
  useModernToast,
  type TraceWaterfallSpan,
} from "../primitives";

const AipAgentStudioView = lazy(() =>
  import("../modules/AipAgentStudioView").then((m) => ({ default: m.AipAgentStudioView })),
);

export interface AgentStudioWorkspaceProps {
  session: SessionConfig;
  ontology: CompiledOntology;
  onActivateScenario: (scenarioId: string) => void;
}

const DEMO_TRACE_SPANS: TraceWaterfallSpan[] = [
  { id: "sp-1", label: "Retrieval / Context", kind: "RETRIEVAL", status: "ok", offsetMs: 0, durationMs: 85 },
  { id: "sp-2", label: "Prompt Guardrail Check", kind: "GUARDRAIL", status: "ok", offsetMs: 85, durationMs: 14 },
  { id: "sp-3", label: "Primary LLM Inference", kind: "LLM", status: "ok", offsetMs: 99, durationMs: 640 },
  { id: "sp-4", label: "Ontology Action Tool", kind: "ACTION", status: "ok", offsetMs: 739, durationMs: 120 },
];

export function AgentStudioWorkspace({
  session,
  ontology,
  onActivateScenario,
}: AgentStudioWorkspaceProps) {
  const { i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");
  const { pushToast } = useModernToast();

  const [surface, setSurface] = useState<"studio" | "traces" | "memory-erasure">("studio");
  const [memories, setMemories] = useState<DomainMemory[]>([]);
  const [eraseTarget, setEraseTarget] = useState<DomainMemory | null>(null);
  const [erasing, setErasing] = useState(false);
  const [eraseErr, setEraseErr] = useState("");

  useEffect(() => {
    if (surface !== "memory-erasure") return;
    void listDomainMemories(session, { limit: 50 })
      .then(setMemories)
      .catch(() => setMemories([]));
  }, [surface, session]);

  if (eraseTarget) {
    return (
      <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="memory-erasure-confirm-page">
        <CriticalConfirmPage
          title={isEn ? `Controlled Memory Erasure: ${eraseTarget.id}` : `领域记忆受控擦除：${eraseTarget.id}`}
          impactSummary={
            <div className="flex flex-col gap-1.5">
              <div>
                {isEn
                  ? "This permanently erases the domain memory text, removes vector recall matches, and writes a tamper-evident erasure receipt."
                  : "此操作将永久擦除该条领域记忆内容及检索召回条目，并写入防篡改擦除回执，不可恢复。"}
              </div>
              {eraseErr && <NoticeBanner tone="danger">{eraseErr}</NoticeBanner>}
            </div>
          }
          expectedTargetId={eraseTarget.id}
          targetIdLabel={isEn ? "Type memory ID to confirm" : "输入记忆编号以确认"}
          minJustificationLength={12}
          justificationLabel={isEn ? "Compliance Justification (min 12 chars)" : "合规擦除事由（至少 12 个字符）"}
          confirmLabel={isEn ? "Erase Domain Memory" : "确认受控擦除"}
          cancelLabel={isEn ? "Cancel" : "取消"}
          busy={erasing}
          onCancel={() => {
            setEraseTarget(null);
            setEraseErr("");
          }}
          onConfirm={async ({ justification }) => {
            setErasing(true);
            setEraseErr("");
            try {
              await eraseDomainMemory(session, eraseTarget.id, justification);
              pushToast(isEn ? "Domain memory erased" : "领域记忆已完成受控擦除", { tone: "success" });
              setMemories((prev) => prev.filter((m) => m.id !== eraseTarget.id));
              setEraseTarget(null);
            } catch (e) {
              setEraseErr((e as Error).message || "Erasure failed");
            } finally {
              setErasing(false);
            }
          }}
        />
      </div>
    );
  }

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="agent-studio-workspace">
      <div
        className="h-14 px-5 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <h1 className="text-[20px] leading-[28px] font-semibold m-0">
          {isEn ? "Agent Studio" : "智能体工作台"}
        </h1>
        <ViewSwitch
          aria-label="Agent workspace surface"
          value={surface}
          onChange={(v) => setSurface(v as "studio" | "traces" | "memory-erasure")}
          options={[
            { value: "studio", label: isEn ? "Studio" : "对话与编排" },
            { value: "traces", label: isEn ? "Trace Waterfall" : "追踪瀑布图" },
            { value: "memory-erasure", label: isEn ? "Memory Erasure" : "记忆受控擦除" },
          ]}
        />
      </div>

      {surface === "traces" ? (
        <div className="flex-1 min-h-0 overflow-y-auto p-5 flex flex-col gap-4">
          <TraceWaterfall spans={DEMO_TRACE_SPANS} data-testid="agent-trace-waterfall" />
        </div>
      ) : surface === "memory-erasure" ? (
        <div className="flex-1 min-h-0 overflow-y-auto p-5 flex flex-col gap-3" data-testid="memory-erasure-list">
          {memories.length === 0 ? (
            <NoticeBanner tone="neutral">
              {isEn ? "No domain memories available in this ontology." : "当前本体暂无领域记忆记录。"}
            </NoticeBanner>
          ) : (
            memories.map((mem) => (
              <div
                key={mem.id}
                className="p-3.5 rounded-[4px] border flex items-center justify-between gap-4"
                style={{ borderColor: "var(--er-line)", background: "var(--er-canvas)" }}
              >
                <div className="min-w-0">
                  <div className="text-[13px] font-semibold truncate">{mem.title || mem.id}</div>
                  <div className="text-[12px] er-mono" style={{ color: "var(--er-text-3)" }}>
                    {mem.id} · {mem.verificationStatus || mem.scope}
                  </div>
                </div>
                <ModernButton
                  size="sm"
                  variant="danger"
                  onPress={() => setEraseTarget(mem)}
                  data-testid={`open-erase-memory-${mem.id}`}
                >
                  {isEn ? "Controlled Erase" : "受控擦除"}
                </ModernButton>
              </div>
            ))
          )}
        </div>
      ) : (
        <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
          <Suspense
            fallback={
              <div className="flex-1 flex items-center justify-center p-8">
                <Spinner label={isEn ? "Loading Agent Studio..." : "正在加载智能体工作台..."} />
              </div>
            }
          >
            <AipAgentStudioView
              ontology={ontology}
              session={session}
              onActivateScenario={onActivateScenario}
            />
          </Suspense>
        </div>
      )}
    </div>
  );
}
