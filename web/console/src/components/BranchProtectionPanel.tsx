import { RefreshCw, Save, ShieldCheck } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { getBranchProtection, isForbidden, updateBranchProtection, type SessionConfig } from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  FieldLabel,
  Input,
  SegmentedControl,
  Spinner,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { BranchProtection, BranchProtectionMode, EvalGateMode, FunctionTestGateMode } from "../types";

export interface BranchProtectionPanelProps {
  session: SessionConfig;
  onUpdated?: (policy: BranchProtection) => void;
}

function parseGroupCSV(raw: string): string[] {
  return raw
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
}

export function BranchProtectionPanel({ session, onUpdated }: BranchProtectionPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [policy, setPolicy] = useState<BranchProtection | null>(null);
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [readOnly, setReadOnly] = useState(false);

  const [mode, setMode] = useState<BranchProtectionMode>("OPTIONAL");
  const [minApprovals, setMinApprovals] = useState(1);
  const [minApprovalsForBreaking, setMinApprovalsForBreaking] = useState(2);
  const [requireBreakingAck, setRequireBreakingAck] = useState(true);
  const [disallowSelfApproval, setDisallowSelfApproval] = useState(true);
  const [dismissStaleApprovals, setDismissStaleApprovals] = useState(true);
  const [requireSdkCompat, setRequireSdkCompat] = useState(true);
  const [requireCleanSunset, setRequireCleanSunset] = useState(false);
  const [usageLookbackDays, setUsageLookbackDays] = useState(14);
  const [evalGateMode, setEvalGateMode] = useState<EvalGateMode>("replay");
  const [functionTestGateMode, setFunctionTestGateMode] = useState<FunctionTestGateMode>("WARN");
  const [contributorGroups, setContributorGroups] = useState("");
  const [reviewerGroups, setReviewerGroups] = useState("");
  const [mergerGroups, setMergerGroups] = useState("");
  const [bypassGroups, setBypassGroups] = useState("");

  const hydrate = useCallback((p: BranchProtection) => {
    setPolicy(p);
    setMode(p.mode === "PROTECTED" ? "PROTECTED" : "OPTIONAL");
    setMinApprovals(p.minApprovals ?? 1);
    setMinApprovalsForBreaking(p.minApprovalsForBreaking ?? 2);
    setRequireBreakingAck(Boolean(p.requireBreakingAck));
    setDisallowSelfApproval(Boolean(p.disallowSelfApproval));
    setDismissStaleApprovals(Boolean(p.dismissStaleApprovals));
    setRequireSdkCompat(p.requireSdkCompat !== false);
    setRequireCleanSunset(Boolean(p.requireCleanSunset));
    setUsageLookbackDays(p.usageLookbackDays && p.usageLookbackDays > 0 ? p.usageLookbackDays : 14);
    setEvalGateMode(
      p.evalGateMode === "live" || p.evalGateMode === "off" ? p.evalGateMode : "replay",
    );
    setFunctionTestGateMode(
      p.functionTestGateMode === "OFF" || p.functionTestGateMode === "BLOCK"
        ? p.functionTestGateMode
        : "WARN",
    );
    setContributorGroups((p.contributorGroups ?? []).join(", "));
    setReviewerGroups((p.reviewerGroups ?? []).join(", "));
    setMergerGroups((p.mergerGroups ?? []).join(", "));
    setBypassGroups((p.bypassGroups ?? []).join(", "));
  }, []);

  const loadPolicy = useCallback(async () => {
    setLoading(true);
    setReadOnly(false);
    try {
      const p = await getBranchProtection(session);
      hydrate(p);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setLoading(false);
    }
  }, [session, hydrate, toast, t]);

  useEffect(() => {
    void loadPolicy();
  }, [loadPolicy]);

  const handleSave = async () => {
    setSaving(true);
    try {
      const saved = await updateBranchProtection(session, {
        mode,
        minApprovals: Math.max(0, Number(minApprovals) || 0),
        minApprovalsForBreaking: Math.max(0, Number(minApprovalsForBreaking) || 0),
        requireBreakingAck,
        disallowSelfApproval,
        dismissStaleApprovals,
        requireSdkCompat,
        requireCleanSunset,
        usageLookbackDays: Math.min(365, Math.max(1, Number(usageLookbackDays) || 14)),
        evalGateMode,
        functionTestGateMode,
        contributorGroups: parseGroupCSV(contributorGroups),
        reviewerGroups: parseGroupCSV(reviewerGroups),
        mergerGroups: parseGroupCSV(mergerGroups),
        bypassGroups: parseGroupCSV(bypassGroups),
      });
      hydrate(saved);
      toast(t("governance.protectionSavedToast"), { tone: "success" });
      onUpdated?.(saved);
    } catch (e) {
      if (isForbidden(e)) {
        setReadOnly(true);
      }
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSaving(false);
    }
  };

  return (
    <div data-testid="branch-protection-panel">
    <Card>
      <CardHeader
        title={
          <span className="flex items-center gap-2">
            <ShieldCheck size={15} style={{ color: "var(--accent)" }} />
            {t("governance.protectionTitle")}
          </span>
        }
        action={
          <div className="flex items-center gap-2">
            {policy && (
              <Badge tone={policy.mode === "PROTECTED" ? "amber" : "neutral"}>
                {policy.mode === "PROTECTED" ? t("governance.protectionModeProtected") : t("governance.protectionModeOptional")}
              </Badge>
            )}
            <Button size="xs" icon={<RefreshCw size={12} />} loading={loading} onClick={() => void loadPolicy()} />
          </div>
        }
      />
      <CardBody className="flex flex-col gap-4">
        <p className="m-0 text-[12.5px]" style={{ color: "var(--text-secondary)" }}>
          {t("governance.protectionSubtitle")}
        </p>

        {readOnly && <Callout tone="warning">{t("governance.protectionReadOnlyNotice")}</Callout>}

        {loading && !policy ? (
          <div className="py-8 text-center">
            <Spinner />
          </div>
        ) : (
          <>
            <div>
              <FieldLabel>{t("governance.protectionModeLabel")}</FieldLabel>
              <SegmentedControl
                value={mode}
                onChange={(v) => setMode(v as BranchProtectionMode)}
                options={[
                  { value: "OPTIONAL", label: t("governance.protectionModeOptional") },
                  { value: "PROTECTED", label: t("governance.protectionModeProtected") },
                ]}
              />
            </div>

            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              <div>
                <FieldLabel>{t("governance.protectionMinApprovals")}</FieldLabel>
                <Input
                  type="number"
                  min={0}
                  max={10}
                  value={minApprovals}
                  onChange={(e) => setMinApprovals(Number(e.target.value))}
                  className="w-full"
                  disabled={readOnly}
                  data-testid="protection-min-approvals"
                />
              </div>
              <div>
                <FieldLabel>{t("governance.protectionMinApprovalsBreaking")}</FieldLabel>
                <Input
                  type="number"
                  min={0}
                  max={10}
                  value={minApprovalsForBreaking}
                  onChange={(e) => setMinApprovalsForBreaking(Number(e.target.value))}
                  className="w-full"
                  disabled={readOnly}
                  data-testid="protection-min-approvals-breaking"
                />
              </div>
            </div>

            <div className="flex flex-col gap-2 rounded-lg border p-3" style={{ borderColor: "var(--border-subtle)" }}>
              <label className="flex items-center gap-2 text-[12.5px] cursor-pointer">
                <input
                  type="checkbox"
                  checked={requireBreakingAck}
                  onChange={(e) => setRequireBreakingAck(e.target.checked)}
                  disabled={readOnly}
                />
                <span>{t("governance.protectionRequireBreakingAck")}</span>
              </label>
              <label className="flex items-center gap-2 text-[12.5px] cursor-pointer">
                <input
                  type="checkbox"
                  checked={disallowSelfApproval}
                  onChange={(e) => setDisallowSelfApproval(e.target.checked)}
                  disabled={readOnly}
                />
                <span>{t("governance.protectionDisallowSelfApproval")}</span>
              </label>
              <label className="flex items-center gap-2 text-[12.5px] cursor-pointer">
                <input
                  type="checkbox"
                  checked={dismissStaleApprovals}
                  onChange={(e) => setDismissStaleApprovals(e.target.checked)}
                  disabled={readOnly}
                />
                <span>{t("governance.protectionDismissStale")}</span>
              </label>
              <label className="flex items-center gap-2 text-[12.5px] cursor-pointer">
                <input
                  type="checkbox"
                  checked={requireSdkCompat}
                  onChange={(e) => setRequireSdkCompat(e.target.checked)}
                  disabled={readOnly}
                  data-testid="protection-require-sdk-compat"
                />
                <span>{t("governance.protectionRequireSdkCompat")}</span>
              </label>
              <label className="flex items-center gap-2 text-[12.5px] cursor-pointer">
                <input
                  type="checkbox"
                  checked={requireCleanSunset}
                  onChange={(e) => setRequireCleanSunset(e.target.checked)}
                  disabled={readOnly}
                  data-testid="protection-require-clean-sunset"
                />
                <span>{t("governance.protectionRequireCleanSunset")}</span>
              </label>
              <div className="pt-1 max-w-[260px]">
                <FieldLabel>{t("governance.protectionUsageLookbackDays")}</FieldLabel>
                <Input
                  type="number"
                  min={1}
                  max={365}
                  value={usageLookbackDays}
                  onChange={(e) => setUsageLookbackDays(Number(e.target.value))}
                  className="w-full"
                  disabled={readOnly}
                  data-testid="protection-usage-lookback-days"
                />
              </div>
            </div>

            <div data-testid="protection-eval-gate-mode">
              <FieldLabel>{t("governance.protectionEvalGateModeLabel")}</FieldLabel>
              <SegmentedControl
                value={evalGateMode}
                onChange={(v) => setEvalGateMode(v as EvalGateMode)}
                options={[
                  { value: "replay", label: t("governance.protectionEvalModeReplay") },
                  { value: "live", label: t("governance.protectionEvalModeLive") },
                  { value: "off", label: t("governance.protectionEvalModeOff") },
                ]}
              />
            </div>

            <div data-testid="protection-function-test-gate-mode">
              <FieldLabel>{t("governance.protectionFunctionTestGateModeLabel")}</FieldLabel>
              <SegmentedControl
                value={functionTestGateMode}
                onChange={(v) => setFunctionTestGateMode(v as FunctionTestGateMode)}
                options={[
                  { value: "OFF", label: t("governance.protectionFunctionTestGateOff") },
                  { value: "WARN", label: t("governance.protectionFunctionTestGateWarn") },
                  { value: "BLOCK", label: t("governance.protectionFunctionTestGateBlock") },
                ]}
              />
            </div>

            <div className="flex flex-col gap-2.5">
              <div className="text-[12px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                {t("governance.protectionRoleGroupsTitle")}
              </div>
              <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                <div>
                  <FieldLabel>{t("governance.protectionContributors")}</FieldLabel>
                  <Input
                    value={contributorGroups}
                    onChange={(e) => setContributorGroups(e.target.value)}
                    placeholder="developers, modelers"
                    className="w-full font-mono-num text-[12px]"
                    disabled={readOnly}
                  />
                </div>
                <div>
                  <FieldLabel>{t("governance.protectionReviewers")}</FieldLabel>
                  <Input
                    value={reviewerGroups}
                    onChange={(e) => setReviewerGroups(e.target.value)}
                    placeholder="architects, approvers"
                    className="w-full font-mono-num text-[12px]"
                    disabled={readOnly}
                  />
                </div>
                <div>
                  <FieldLabel>{t("governance.protectionMergers")}</FieldLabel>
                  <Input
                    value={mergerGroups}
                    onChange={(e) => setMergerGroups(e.target.value)}
                    placeholder="sys_admin, release_managers"
                    className="w-full font-mono-num text-[12px]"
                    disabled={readOnly}
                  />
                </div>
                <div>
                  <FieldLabel>{t("governance.protectionBypass")}</FieldLabel>
                  <Input
                    value={bypassGroups}
                    onChange={(e) => setBypassGroups(e.target.value)}
                    placeholder="ci_bot"
                    className="w-full font-mono-num text-[12px]"
                    disabled={readOnly}
                  />
                </div>
              </div>
            </div>

            <div className="flex items-center justify-between pt-2 border-t" style={{ borderColor: "var(--border-subtle)" }}>
              <span className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                {policy?.updatedBy ? t("governance.protectionUpdatedMeta", { actor: policy.updatedBy }) : ""}
              </span>
              <Button
                variant="primary"
                icon={<Save size={13} />}
                loading={saving}
                disabled={readOnly}
                onClick={() => void handleSave()}
                data-testid="protection-save-btn"
              >
                {t("governance.protectionSaveBtn")}
              </Button>
            </div>
          </>
        )}
      </CardBody>
    </Card>
    </div>
  );
}
