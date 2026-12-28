import { useState } from "react";
import {
  Button,
  Callout,
  Checkbox,
  Drawer,
  FormGroup,
  HTMLSelect,
  HTMLTable,
  InputGroup,
  Intent,
  Tag,
} from "../components/LedgerPrimitives";
import {
  applyAction,
  computeRecon,
  parseQuestionnaireExcel,
  parseReconExcel,
} from "../api";
import { DataLevelTag } from "../components/StatusTags";
import type { KnowledgeBaseProps, ObjectView, Persona, WorkbenchAppProps } from "../types";

interface Props {
  persona: Persona;
  apps: ObjectView<WorkbenchAppProps>[];
  rules: ObjectView<Record<string, unknown>>[];
  kbs: ObjectView<KnowledgeBaseProps>[];
  initialWizardAppId?: string | null;
  onClearInitialWizard: () => void;
  onRefresh: () => Promise<void>;
  onOpenTaskById: (taskId: string) => Promise<void>;
  onNotice: (msg: string, intent?: Intent) => void;
}

interface ParsedSheet {
  sheetName: string;
  headerRow: number;
  missingColumns?: string[];
  warning?: string;
  lines?: Array<Record<string, unknown>>;
}

export function AppCenterView({
  persona,
  apps,
  rules,
  kbs,
  initialWizardAppId,
  onClearInitialWizard,
  onRefresh,
  onOpenTaskById,
  onNotice,
}: Props) {
  const [detailApp, setDetailApp] = useState<ObjectView<WorkbenchAppProps> | null>(null);
  const [wizardMode, setWizardMode] = useState<"FINANCE" | "QUESTIONNAIRE" | null>(
    initialWizardAppId === "APP-FIN-RECON"
      ? "FINANCE"
      : initialWizardAppId === "APP-CUST-QST"
        ? "QUESTIONNAIRE"
        : null,
  );

  // Finance wizard state (U05/U06/U07/F01-F05/T01/T03/T08)
  const [finTitle, setFinTitle] = useState("2026年12月 车间入库与耗用实测核对");
  const [finPeriod, setFinPeriod] = useState("2026-12");
  const [finRuleId, setFinRuleId] = useState("RULE-FIN-STD-V1");
  const [finReviewerId, setFinReviewerId] = useState(persona.userId === "reviewer_chen" ? "kb_admin_zhao" : "reviewer_chen");
  const [finDataLevel, setFinDataLevel] = useState("L3_SENSITIVE");
  const [finUseSample, setFinUseSample] = useState(true);
  const [inboundSheets, setInboundSheets] = useState<ParsedSheet[]>([]);
  const [consumptionSheets, setConsumptionSheets] = useState<ParsedSheet[]>([]);
  const [selectedInSheet, setSelectedInSheet] = useState(0);
  const [selectedOutSheet, setSelectedOutSheet] = useState(0);
  const [ws1Done, setWs1Done] = useState(true);
  const [ws2Done, setWs2Done] = useState(true);
  const [ws3Done, setWs3Done] = useState(false); // T03 missing workshop file simulation
  const [submitting, setSubmitting] = useState(false);
  const [wizardErr, setWizardErr] = useState<string | null>(null);

  // Questionnaire wizard state (U09/U10/W01/W02/T11-T13)
  const [qTitle, setQTitle] = useState("2026 国际客户质量与合规双语问卷实测");
  const [qEntity, setQEntity] = useState("MEIJIA_MED");
  const [qLang, setQLang] = useState("en");
  const [qReviewerId, setQReviewerId] = useState(persona.userId === "reviewer_chen" ? "kb_admin_zhao" : "reviewer_chen");
  const [qDataLevel, setQDataLevel] = useState("L3_SENSITIVE");
  const [qUseSample, setQUseSample] = useState(true);
  const [qFile, setQFile] = useState<File | null>(null);
  const [qPreview, setQPreview] = useState<Array<{ parsed: Record<string, unknown>; decision: Record<string, unknown> }>>([]);

  function openWizard(appId: string) {
    setWizardErr(null);
    if (appId === "APP-FIN-RECON") {
      setWizardMode("FINANCE");
    } else {
      setWizardMode("QUESTIONNAIRE");
    }
    onClearInitialWizard();
  }

  async function handleUploadRecon(side: "INBOUND" | "CONSUMPTION", file: File | null) {
    if (!file) return;
    setWizardErr(null);
    try {
      const res = (await parseReconExcel(persona, file, side)) as { sheets?: ParsedSheet[] };
      const sheets = res.sheets ?? [];
      if (side === "INBOUND") {
        setInboundSheets(sheets);
        setSelectedInSheet(0);
      } else {
        setConsumptionSheets(sheets);
        setSelectedOutSheet(0);
      }
      setFinUseSample(false);
      onNotice(`已通过 excelize 解析 ${file.name}（共 ${sheets.length} 个工作表）`, Intent.SUCCESS);
    } catch (e) {
      setWizardErr(e instanceof Error ? e.message : String(e));
    }
  }

  async function submitFinanceTask() {
    if (finReviewerId === persona.userId) {
      setWizardErr("职责分离：任务审核人不能与发起人为同一人，请指定其他业务审核人。");
      return;
    }
    setSubmitting(true);
    setWizardErr(null);
    try {
      const activeIn = inboundSheets[selectedInSheet];
      const activeOut = consumptionSheets[selectedOutSheet];
      if (!finUseSample) {
        if (!activeIn || !activeOut) {
          throw new Error("请上传入库与耗用两侧 .xlsx 文件，或勾选使用内置真实样例工作簿。");
        }
        if ((activeIn.missingColumns?.length ?? 0) > 0 || (activeOut.missingColumns?.length ?? 0) > 0) {
          throw new Error(
            `T01 字段缺失阻断：所选工作表缺少必需列（入库缺：${(activeIn.missingColumns ?? []).join("、") || "无"}；耗用缺：${(activeOut.missingColumns ?? []).join("、") || "无"}），请切换正确工作表或修正表头后再提交。`,
          );
        }
      }

      const idempKey = `fin-${Date.now()}`;
      const actRes = await applyAction(
        persona,
        "createWorkbenchTask",
        {
          title: finTitle,
          app: "APP-FIN-RECON",
          period: finPeriod,
          entityCode: "MEIJIA_MED",
          targetLang: "zh",
          dataClassification: finDataLevel,
          department: persona.department,
          reviewerId: finReviewerId,
          ruleId: finRuleId,
          templateId: "TPL-FIN-STD-V1",
          l4Approved: false,
        },
        idempKey,
      );
      const created = ((actRes.edits as { created?: Array<{ type: string; pk: string }> })?.created ?? []).find(
        (c) => c.type === "WorkbenchTask",
      );
      if (!created) throw new Error("未返回新建任务主键");

      const ruleObj = rules.find((r) => r.pk === finRuleId)?.properties;
      await computeRecon(persona, {
        taskId: created.pk,
        useSample: finUseSample,
        inboundLines: finUseSample ? [] : activeIn?.lines ?? [],
        consumptionLines: finUseSample ? [] : activeOut?.lines ?? [],
        scopes: [
          { workshop: "一车间", hasInboundFile: true, hasConsumptionFile: ws1Done, note: ws1Done ? "" : "一车间耗用文件未交" },
          { workshop: "二车间", hasInboundFile: true, hasConsumptionFile: ws2Done, note: ws2Done ? "" : "二车间耗用文件未交" },
          { workshop: "三车间", hasInboundFile: true, hasConsumptionFile: ws3Done, note: ws3Done ? "" : "三车间耗用文件未交" },
        ],
        rule: {
          ruleVersion: Number(ruleObj?.versionNumber ?? 1),
          allowLineMerge: Boolean(ruleObj?.allowLineMerge ?? true),
          tolerance: Number(ruleObj?.tolerance ?? 0),
        },
      });
      await onRefresh();
      setWizardMode(null);
      onNotice(`已创建财务核对任务 ${created.pk} 并完成确定性核对计算`, Intent.SUCCESS);
      await onOpenTaskById(created.pk);
    } catch (e) {
      setWizardErr(e instanceof Error ? e.message : String(e));
    } finally {
      setSubmitting(false);
    }
  }

  async function previewQuestionnaire() {
    setWizardErr(null);
    try {
      const res = (await parseQuestionnaireExcel(persona, {
        file: qUseSample ? undefined : qFile ?? undefined,
        useSample: qUseSample,
        entityCode: qEntity,
        targetLang: qLang,
      })) as { items?: Array<{ parsed: Record<string, unknown>; decision: Record<string, unknown> }> };
      setQPreview(res.items ?? []);
      onNotice(`已解析问卷并完成主体/有效期/冲突预检（共 ${res.items?.length ?? 0} 题）`, Intent.PRIMARY);
    } catch (e) {
      setWizardErr(e instanceof Error ? e.message : String(e));
    }
  }

  async function submitQuestionnaireTask() {
    if (qReviewerId === persona.userId) {
      setWizardErr("职责分离：任务审核人不能与发起人为同一人，请指定其他业务审核人。");
      return;
    }
    setSubmitting(true);
    setWizardErr(null);
    try {
      const actRes = await applyAction(
        persona,
        "createWorkbenchTask",
        {
          title: qTitle,
          app: "APP-CUST-QST",
          period: "2026-12",
          entityCode: qEntity,
          targetLang: qLang,
          dataClassification: qDataLevel,
          department: persona.department,
          reviewerId: qReviewerId,
          templateId: "TPL-QST-BILINGUAL-V1",
          kbIds: kbs.map((k) => k.pk).join(","),
          l4Approved: false,
        },
        `qst-${Date.now()}`,
      );
      const created = ((actRes.edits as { created?: Array<{ type: string; pk: string }> })?.created ?? []).find(
        (c) => c.type === "WorkbenchTask",
      );
      if (!created) throw new Error("未返回新建问卷任务主键");

      await parseQuestionnaireExcel(persona, {
        file: qUseSample ? undefined : qFile ?? undefined,
        useSample: qUseSample,
        entityCode: qEntity,
        targetLang: qLang,
        taskId: created.pk,
      });
      await onRefresh();
      setWizardMode(null);
      onNotice(`已创建客户问卷任务 ${created.pk} 并完成标准库双语匹配`, Intent.SUCCESS);
      await onOpenTaskById(created.pk);
    } catch (e) {
      setWizardErr(e instanceof Error ? e.message : String(e));
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div className="ea-scroll">
      <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", marginBottom: 12 }}>
        <div>
          <h3 style={{ margin: 0, fontSize: 16 }}>应用中心 (U03 / U04)</h3>
          <div className="ea-muted" style={{ fontSize: 12, marginTop: 2 }}>
            面向财务与客服/质量岗位的受控智能体应用；支持真实 Excel (.xlsx) 多工作表上传解析、范围核齐与确定性规则执行。
          </div>
        </div>
        <div style={{ display: "flex", gap: 6 }}>
          <a className="wb-btn small" style={{ textDecoration: "none" }} href="/wb/api/workbench/samples/inbound.xlsx" download>
            样例：入库明细.xlsx
          </a>
          <a className="wb-btn small" style={{ textDecoration: "none" }} href="/wb/api/workbench/samples/consumption.xlsx" download>
            样例：耗用产出.xlsx
          </a>
          <a className="wb-btn small" style={{ textDecoration: "none" }} href="/wb/api/workbench/samples/questionnaire.xlsx" download>
            样例：双语客户问卷.xlsx
          </a>
        </div>
      </div>

      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(380px, 1fr))", gap: 12 }}>
        {apps.map((app) => {
          const p = app.properties;
          const paused = p.status !== "ACTIVE";
          return (
            <div key={app.pk} className="ea-card" style={{ marginBottom: 0 }}>
              <div className="ea-card-title">
                <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                  <span style={{ fontSize: 15 }}>{p.appName}</span>
                  <Tag minimal>{p.versionLabel}</Tag>
                  <Tag minimal intent={paused ? Intent.WARNING : Intent.SUCCESS}>
                    {p.status === "ACTIVE" ? "运行中" : "已暂停"}
                  </Tag>
                </div>
                <DataLevelTag level={p.dataClassification} />
              </div>
              <p style={{ margin: "0 0 10px", lineHeight: 1.55 }}>{p.description}</p>
              <div style={{ fontSize: 12, color: "#4f5f75", marginBottom: 10 }}>
                <div>
                  <strong>责任部门：</strong>
                  {p.ownerDept}（{p.ownerName}）
                </div>
                <div style={{ marginTop: 3 }}>
                  <strong>数据与模型策略：</strong>
                  {p.dataPolicySummary}
                </div>
                <div style={{ marginTop: 3 }}>
                  <strong>绑定推理环境：</strong>
                  <span className="ea-mono">{p.modelBindingId}</span>
                </div>
              </div>
              <div style={{ display: "flex", gap: 8 }}>
                <Button
                  intent={Intent.PRIMARY}
                  icon="play"
                  disabled={paused || persona.role === "COLLABORATOR"}
                  onClick={() => openWizard(p.appId)}
                >
                  {paused ? "应用已暂停（仅管理后台可恢复）" : "新建任务并上传 Excel"}
                </Button>
                <Button minimal icon="info-sign" onClick={() => setDetailApp(app)}>
                  查看说明与样例 (U04)
                </Button>
              </div>
            </div>
          );
        })}
      </div>

      {wizardMode === "FINANCE" && (
        <div className="ea-card" style={{ marginTop: 14, borderColor: "#2d72d2" }}>
          <div className="ea-card-title">
            <span>财务核对助手 · 新建任务与真实 Excel (.xlsx) 解析向导 (U05 / U06 / U07 / T01 / T03 / T08)</span>
            <Button minimal small icon="cross" onClick={() => setWizardMode(null)} />
          </div>
          {wizardErr && (
            <Callout intent={Intent.DANGER} style={{ marginBottom: 10 }}>
              {wizardErr}
            </Callout>
          )}
          <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr 1fr", gap: 10 }}>
            <FormGroup label="任务标题">
              <InputGroup value={finTitle} onChange={(e) => setFinTitle(e.target.value)} />
            </FormGroup>
            <FormGroup label="核对期间">
              <InputGroup value={finPeriod} onChange={(e) => setFinPeriod(e.target.value)} />
            </FormGroup>
            <FormGroup label="受控核对规则 (F04 / T05 / T07)">
              <HTMLSelect fill value={finRuleId} onChange={(e) => setFinRuleId(e.target.value)}>
                {rules.map((r) => (
                  <option key={r.pk} value={r.pk}>
                    {String(r.properties.ruleName)} (v{String(r.properties.versionNumber)})
                  </option>
                ))}
              </HTMLSelect>
            </FormGroup>
          </div>

          <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 12, marginTop: 6 }}>
            <div style={{ background: "#f7f9fc", padding: 10, borderRadius: 4, border: "1px solid #e1e8f0" }}>
              <div style={{ fontWeight: 600, marginBottom: 6 }}>1. 数据源选择（支持真实多工作表 .xlsx 上传与 T01 缺列拦截）</div>
              <Checkbox
                checked={finUseSample}
                label="使用内置真实 .xlsx 样例工作簿（含 P001–P008、前导零 001/1、三车间缺文件场景）"
                onChange={(e) => setFinUseSample(e.currentTarget.checked)}
              />
              <div style={{ display: "flex", gap: 10, marginTop: 8, flexWrap: "wrap" }}>
                <label style={{ fontSize: 12 }}>
                  上传入库表 (.xlsx)：{" "}
                  <input
                    type="file"
                    accept=".xlsx"
                    onChange={(e) => handleUploadRecon("INBOUND", e.target.files?.[0] ?? null)}
                  />
                </label>
                <label style={{ fontSize: 12 }}>
                  上传耗用表 (.xlsx)：{" "}
                  <input
                    type="file"
                    accept=".xlsx"
                    onChange={(e) => handleUploadRecon("CONSUMPTION", e.target.files?.[0] ?? null)}
                  />
                </label>
              </div>
              {inboundSheets.length > 0 && (
                <div style={{ marginTop: 8 }}>
                  <div style={{ fontSize: 11.5, fontWeight: 600 }}>入库表工作表检查 (T01)：</div>
                  <HTMLSelect
                    value={selectedInSheet}
                    onChange={(e) => setSelectedInSheet(Number(e.target.value))}
                    style={{ marginTop: 4 }}
                  >
                    {inboundSheets.map((s, idx) => (
                      <option key={s.sheetName} value={idx}>
                        {s.sheetName}（表头第 {s.headerRow} 行 · {s.lines?.length ?? 0} 行
                        {s.missingColumns?.length ? ` · 缺少: ${s.missingColumns.join(",")}` : " · 列齐备"}）
                      </option>
                    ))}
                  </HTMLSelect>
                  {inboundSheets[selectedInSheet]?.warning && (
                    <Callout intent={Intent.DANGER} style={{ marginTop: 6, padding: "6px 10px" }}>
                      {inboundSheets[selectedInSheet].warning}
                    </Callout>
                  )}
                </div>
              )}
              {consumptionSheets.length > 0 && (
                <div style={{ marginTop: 8 }}>
                  <div style={{ fontSize: 11.5, fontWeight: 600 }}>耗用表工作表检查：</div>
                  <HTMLSelect
                    value={selectedOutSheet}
                    onChange={(e) => setSelectedOutSheet(Number(e.target.value))}
                    style={{ marginTop: 4 }}
                  >
                    {consumptionSheets.map((s, idx) => (
                      <option key={s.sheetName} value={idx}>
                        {s.sheetName}（表头第 {s.headerRow} 行 · {s.lines?.length ?? 0} 行
                        {s.missingColumns?.length ? ` · 缺少: ${s.missingColumns.join(",")}` : " · 列齐备"}）
                      </option>
                    ))}
                  </HTMLSelect>
                </div>
              )}
            </div>

            <div style={{ background: "#f7f9fc", padding: 10, borderRadius: 4, border: "1px solid #e1e8f0" }}>
              <div style={{ fontWeight: 600, marginBottom: 6 }}>2. 车间范围齐备声明 (F03 / T03) 与数据密级 (D01)</div>
              <Checkbox checked={ws1Done} label="一车间：入库与耗用文件均已齐备" onChange={(e) => setWs1Done(e.currentTarget.checked)} />
              <Checkbox checked={ws2Done} label="二车间：入库与耗用文件均已齐备" onChange={(e) => setWs2Done(e.currentTarget.checked)} />
              <Checkbox
                checked={ws3Done}
                label="三车间：耗用表已交（不勾选则按 T03 标为「无法核对」，严禁误判漏填）"
                onChange={(e) => setWs3Done(e.currentTarget.checked)}
              />
            <FormGroup label="指定业务审核人（不可与发起人相同）" labelInfo="必填" style={{ marginTop: 8 }}>
              <HTMLSelect fill value={finReviewerId} onChange={(e) => setFinReviewerId(e.target.value)}>
                <option value="reviewer_chen">陈静 (reviewer_chen · 业务审核人)</option>
                <option value="kb_admin_zhao">赵明 (kb_admin_zhao · 质量中心)</option>
                <option value={persona.userId}>{persona.displayName}（本人 · 禁止自审）</option>
              </HTMLSelect>
            </FormGroup>
            <FormGroup label="数据密级（选择 L4 可实测未审批硬阻断）" style={{ marginTop: 8, marginBottom: 0 }}>
                <HTMLSelect fill value={finDataLevel} onChange={(e) => setFinDataLevel(e.target.value)}>
                  <option value="L3_SENSITIVE">L3 敏感财务数据（企业内网隔离处理）</option>
                  <option value="L2_INTERNAL">L2 内部一般数据</option>
                  <option value="L4_CORE">L4 核心机密（测试 D01 未审批硬拦截）</option>
                </HTMLSelect>
              </FormGroup>
            </div>
          </div>

          <div style={{ marginTop: 12, display: "flex", gap: 8 }}>
            <Button intent={Intent.PRIMARY} loading={submitting} icon="calculator" onClick={submitFinanceTask}>
              创建任务并执行确定性核对
            </Button>
            <Button minimal onClick={() => setWizardMode(null)}>
              取消
            </Button>
          </div>
        </div>
      )}

      {wizardMode === "QUESTIONNAIRE" && (
        <div className="ea-card" style={{ marginTop: 14, borderColor: "#2d72d2" }}>
          <div className="ea-card-title">
            <span>客户问卷助手 · 双语 Excel 解析与企业标准库匹配向导 (U09 / U10 / W01 / W02 / T11–T13)</span>
            <Button minimal small icon="cross" onClick={() => setWizardMode(null)} />
          </div>
          {wizardErr && (
            <Callout intent={Intent.DANGER} style={{ marginBottom: 10 }}>
              {wizardErr}
            </Callout>
          )}
          <div style={{ display: "grid", gridTemplateColumns: "1.4fr 1fr 0.8fr 1fr", gap: 10 }}>
            <FormGroup label="问卷任务标题">
              <InputGroup value={qTitle} onChange={(e) => setQTitle(e.target.value)} />
            </FormGroup>
            <FormGroup label="目标适用主体 (防串主体 W02)">
              <HTMLSelect fill value={qEntity} onChange={(e) => setQEntity(e.target.value)}>
                <option value="MEIJIA_MED">美加医康 (MEIJIA_MED)</option>
                <option value="GROUP_HQ">集团总部 (GROUP_HQ)</option>
              </HTMLSelect>
            </FormGroup>
            <FormGroup label="目标作答语种">
              <HTMLSelect fill value={qLang} onChange={(e) => setQLang(e.target.value)}>
                <option value="en">英文 (en)</option>
                <option value="zh">中文 (zh)</option>
              </HTMLSelect>
            </FormGroup>
            <FormGroup label="指定业务审核人（不可与发起人相同）" labelInfo="必填">
              <HTMLSelect fill value={qReviewerId} onChange={(e) => setQReviewerId(e.target.value)}>
                <option value="reviewer_chen">陈静 (reviewer_chen · 业务审核人)</option>
                <option value="kb_admin_zhao">赵明 (kb_admin_zhao · 质量中心)</option>
                <option value={persona.userId}>{persona.displayName}（本人 · 禁止自审）</option>
              </HTMLSelect>
            </FormGroup>
            <FormGroup label="数据密级">
              <HTMLSelect fill value={qDataLevel} onChange={(e) => setQDataLevel(e.target.value)}>
                <option value="L3_SENSITIVE">L3 敏感客户资料</option>
                <option value="L2_INTERNAL">L2 内部一般</option>
                <option value="L4_CORE">L4 核心机密（测试拦截）</option>
              </HTMLSelect>
            </FormGroup>
          </div>

          <div style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap", marginBottom: 10 }}>
            <Checkbox
              style={{ marginBottom: 0 }}
              checked={qUseSample}
              label="使用内置 2-Sheet 中英文实测问卷样例（含公式格/合并格/已有值/过期/冲突/缺译文/主体不符）"
              onChange={(e) => setQUseSample(e.currentTarget.checked)}
            />
            {!qUseSample && (
              <input type="file" accept=".xlsx" onChange={(e) => setQFile(e.target.files?.[0] ?? null)} />
            )}
            <Button small icon="eye-open" onClick={previewQuestionnaire}>
              先解析预检工作表与匹配边界
            </Button>
          </div>

          {qPreview.length > 0 && (
            <div className="ea-table-wrap" style={{ marginBottom: 10, maxHeight: 210 }}>
              <HTMLTable compact striped>
                <thead>
                  <tr>
                    <th>工作表 / 题号</th>
                    <th>单元格</th>
                    <th>问题</th>
                    <th>结构检测 (T13)</th>
                    <th>匹配结论 (T11/T12)</th>
                  </tr>
                </thead>
                <tbody>
                  {qPreview.map((r, i) => (
                    <tr key={i}>
                      <td className="ea-mono">
                        {String(r.parsed.sheetName)} / {String(r.parsed.questionNo)}
                      </td>
                      <td className="ea-mono">{String(r.parsed.answerCell)}</td>
                      <td>{String(r.parsed.questionText)}</td>
                      <td>
                        {Boolean(r.parsed.hasFormula) && <Tag minimal intent={Intent.WARNING}>含公式</Tag>}{" "}
                        {Boolean(r.parsed.isMerged) && <Tag minimal intent={Intent.WARNING}>合并格</Tag>}{" "}
                        {Boolean(r.parsed.existingCellValue) && <Tag minimal intent={Intent.PRIMARY}>已有原值</Tag>}
                        {!r.parsed.hasFormula && !r.parsed.isMerged && !r.parsed.existingCellValue && "普通单元格"}
                      </td>
                      <td>
                        <Tag minimal>{String(r.decision.matchStatus)}</Tag>
                        <div className="ea-muted" style={{ fontSize: 11 }}>{String(r.decision.reason)}</div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </HTMLTable>
            </div>
          )}

          <div style={{ display: "flex", gap: 8 }}>
            <Button intent={Intent.PRIMARY} loading={submitting} icon="play" onClick={submitQuestionnaireTask}>
              创建问卷任务并进入三栏审核
            </Button>
            <Button minimal onClick={() => setWizardMode(null)}>
              取消
            </Button>
          </div>
        </div>
      )}

      <Drawer
        isOpen={Boolean(detailApp)}
        onClose={() => setDetailApp(null)}
        title={detailApp ? `${detailApp.properties.appName} · 应用说明与安全策略 (U04)` : ""}
        size="440px"
      >
        {detailApp && (
          <div style={{ padding: 16 }}>
            <div style={{ marginBottom: 10 }}>
              <DataLevelTag level={detailApp.properties.dataClassification} />{" "}
              <Tag minimal>{detailApp.properties.versionLabel}</Tag>
            </div>
            <p style={{ lineHeight: 1.6 }}>{detailApp.properties.description}</p>
            <Callout intent={Intent.PRIMARY} title="数据分级与模型隔离说明 (D01 / A10)" style={{ marginBottom: 12 }}>
              {detailApp.properties.dataPolicySummary}
            </Callout>
            <Callout intent={Intent.NONE} title="内置实测样例说明 (U21)" style={{ marginBottom: 12 }}>
              {detailApp.properties.sampleHint}
            </Callout>
            <div style={{ fontSize: 12, color: "#5c687a" }}>
              <div>责任部门：{detailApp.properties.ownerDept}</div>
              <div style={{ marginTop: 4 }}>业务负责人：{detailApp.properties.ownerName}</div>
              <div style={{ marginTop: 4 }}>绑定推理服务：{detailApp.properties.modelBindingId}</div>
            </div>
          </div>
        )}
      </Drawer>
    </div>
  );
}
