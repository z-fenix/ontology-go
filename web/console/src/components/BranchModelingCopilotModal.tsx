import { AlertTriangle, CheckCircle2, FileCode2, GitBranch, ShieldCheck, Sparkles } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { proposeBranchCopilot, type SessionConfig } from "../api";
import {
  Badge,
  Button,
  Callout,
  FieldLabel,
  Input,
  Modal,
  Select,
  Textarea,
  useConsoleEdition,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { BranchCopilotResponse, SourceFile } from "../types";

interface Props {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  branch: string;
  onApplyToEditor: (proposedFiles: SourceFile[], changedFiles: string[]) => void;
}

function riskTone(level?: string): BadgeTone {
  if (level === "CRITICAL" || level === "HIGH") return "red";
  if (level === "MEDIUM") return "amber";
  return "green";
}

export function BranchModelingCopilotModal({ open, onClose, session, branch, onApplyToEditor }: Props) {
  const { t } = useTranslation();
  const edition = useConsoleEdition();
  const [prompt, setPrompt] = useState("");
  const [providerMode, setProviderMode] = useState<"live" | "replay">("live");
  const [model, setModel] = useState("");
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");
  const [result, setResult] = useState<BranchCopilotResponse | null>(null);

  const handleGenerate = async () => {
    if (!prompt.trim()) return;
    setLoading(true);
    setErr("");
    setResult(null);
    try {
      const res = await proposeBranchCopilot(session, branch, {
        prompt: prompt.trim(),
        providerMode,
        model: model.trim() || undefined,
      });
      setResult(res);
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t("modelingCopilot.modalTitle")}
      width={780}
      footer={
        <div className="flex items-center justify-between gap-2 w-full">
          <Button variant="ghost" onClick={onClose}>
            {t("modelingCopilot.btnClose")}
          </Button>
          <div className="flex items-center gap-2">
            <Button
              variant="primary"
              icon={<Sparkles size={13} />}
              loading={loading}
              disabled={!prompt.trim()}
              onClick={() => void handleGenerate()}
              data-testid="studio-copilot-generate-btn"
            >
              {loading ? t("modelingCopilot.generating") : t("modelingCopilot.btnGenerate")}
            </Button>
            {result && result.proposedFiles?.length > 0 && (
              <Button
                variant="primary"
                icon={<CheckCircle2 size={13} />}
                onClick={() => {
                  onApplyToEditor(result.proposedFiles, result.changedFiles ?? []);
                  onClose();
                }}
                data-testid="studio-copilot-apply-btn"
              >
                {t("modelingCopilot.btnApplyToEditor")}
              </Button>
            )}
          </div>
        </div>
      }
    >
      <div className="flex flex-col gap-3.5" data-testid="studio-copilot-modal">
        <p className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
          {t("modelingCopilot.modalSubtitle")}
        </p>

        <div className="flex items-center gap-2 flex-wrap">
          <Badge tone="blue" mono>
            <GitBranch size={11} />
            {t("modelingCopilot.targetBranchLabel")}: {branch}
          </Badge>
          <Badge tone="green">
            <ShieldCheck size={11} />
            {t("modelingCopilot.zeroAutoSaveBadge")}
          </Badge>
        </div>

        <div>
          <FieldLabel>{t("modelingCopilot.promptLabel")}</FieldLabel>
          <Textarea
            className="w-full"
            rows={3}
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            placeholder={t("modelingCopilot.promptPlaceholder")}
            data-testid="studio-copilot-prompt-input"
          />
        </div>

        <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div>
            <FieldLabel>{t("modelingCopilot.providerModeLabel")}</FieldLabel>
            <Select
              className="w-full"
              value={providerMode}
              onChange={(e) => setProviderMode(e.target.value as "live" | "replay")}
              data-testid="studio-copilot-mode-select"
            >
              <option value="live">{t("modelingCopilot.modeLive")}</option>
              {edition !== "modern" && <option value="replay">{t("modelingCopilot.modeReplay")}</option>}
            </Select>
          </div>
          <div>
            <FieldLabel>{t("modelingCopilot.modelLabel")}</FieldLabel>
            <Input
              className="w-full"
              value={model}
              onChange={(e) => setModel(e.target.value)}
              placeholder={t("modelingCopilot.modelPlaceholder")}
              data-testid="studio-copilot-model-input"
            />
          </div>
        </div>

        {err && <Callout tone="danger">{err}</Callout>}

        {result && (
          <div
            className="rounded-lg border p-3 flex flex-col gap-3"
            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            data-testid="studio-copilot-result"
          >
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <strong className="text-[12.5px]" style={{ color: "var(--text-primary)" }}>
                {t("modelingCopilot.resultTitle")}
              </strong>
              <div className="flex items-center gap-1.5 flex-wrap">
                <Badge tone={result.valid ? "green" : "amber"}>
                  {result.valid ? t("modelingCopilot.validBadge") : t("modelingCopilot.invalidBadge")}
                </Badge>
                <Badge tone="blue" mono>
                  {t("modelingCopilot.attemptsBadge", { count: result.attempts })}
                </Badge>
                {result.blastRadius && (
                  <Badge tone={riskTone(result.blastRadius.riskLevel)}>
                    {t("modelingCopilot.blastRadiusLabel")}: {result.blastRadius.riskLevel}
                  </Badge>
                )}
              </div>
            </div>

            {result.summary && (
              <div className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
                {result.summary}
              </div>
            )}

            {result.changedFiles?.length > 0 && (
              <div className="flex items-center gap-1.5 flex-wrap">
                <span className="text-[11px] font-semibold" style={{ color: "var(--text-muted)" }}>
                  {t("modelingCopilot.changedFilesLabel")}:
                </span>
                {result.changedFiles.map((f) => (
                  <Badge key={f} tone="neutral" mono>
                    <FileCode2 size={11} />
                    {f}
                  </Badge>
                ))}
              </div>
            )}

            {result.diagnostics && result.diagnostics.length > 0 && (
              <div className="flex flex-col gap-1">
                <div className="text-[11px] font-semibold flex items-center gap-1" style={{ color: "var(--warning-text)" }}>
                  <AlertTriangle size={12} />
                  {t("modelingCopilot.diagnosticsTitle")} ({result.diagnostics.length})
                </div>
                {result.diagnostics.map((d, idx) => (
                  <div
                    key={`${d.code}-${idx}`}
                    className="rounded border px-2.5 py-1.5 text-[11.5px] font-mono-num"
                    style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", color: "var(--text-primary)" }}
                  >
                    [{d.code}] {d.path || "-"}: {d.message}
                  </div>
                ))}
              </div>
            )}

            <div>
              <div className="text-[11.5px] font-semibold mb-1" style={{ color: "var(--text-secondary)" }}>
                {t("modelingCopilot.diffTitle")}
              </div>
              <pre
                data-testid="studio-copilot-diff"
                className="rounded-lg border p-3 font-mono-num text-[11.5px] overflow-auto max-h-[260px] whitespace-pre"
                style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", color: "var(--text-primary)" }}
              >
                {result.unifiedDiff}
              </pre>
            </div>
          </div>
        )}
      </div>
    </Modal>
  );
}
