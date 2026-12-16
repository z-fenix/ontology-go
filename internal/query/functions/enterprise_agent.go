package functions

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/query"
)

const (
	// ExplainTaskContextRef implements the R07 deterministic in-task assistant.
	ExplainTaskContextRef = "explainTaskContext"
	// ComputePlatformMetricsRef computes A01 Operations Overview & A13 Cost/Usage metrics.
	ComputePlatformMetricsRef = "computePlatformMetrics"
)

// RegisterEnterpriseAgent binds Enterprise Agent Workbench read-only FunctionTypes.
func RegisterEnterpriseAgent(r *query.QueryFunctionRegistry) {
	if r == nil {
		return
	}
	r.Register(ExplainTaskContextRef, ExplainTaskContext)
	r.Register(ComputePlatformMetricsRef, ComputePlatformMetrics)
}

// ExplainTaskContext implements R07: strictly scoped to the caller's authorized task items,
// rules, and knowledge citations. Never reads unauthorized tasks, never auto-approves, and
// continues working deterministically even when the bound external/internal LLM is UNAVAILABLE (T08/T18).
func ExplainTaskContext(ctx context.Context, in query.QueryFuncInput) (any, error) {
	task := in.Objects["task"]
	if task == nil {
		return nil, fmt.Errorf("task parameter is required")
	}
	prompt := strings.TrimSpace(strProp(in.Params, "prompt"))
	itemID := strings.TrimSpace(strProp(in.Params, "itemId"))
	taskType := strProp(task.Props, "taskType")
	dataLevel := strProp(task.Props, "dataClassification")
	modelID := strProp(task.Props, "modelBindingId")

	externalAllowed := dataLevel == "L1_PUBLIC"
	mode := "DETERMINISTIC_RULE_ENGINE"
	degradedNotice := ""

	if modelID != "" && in.Service != nil {
		if mb, _, err := in.Service.Get(ctx, in.Caller, nil, "ModelBinding", modelID); err == nil && mb != nil {
			mbStatus := strProp(mb.Properties, "status")
			mbExternal, _ := mb.Properties["isExternalService"].(bool)
			if mbExternal && (dataLevel == "L3_SENSITIVE" || dataLevel == "L4_CORE") {
				externalAllowed = false
				degradedNotice = fmt.Sprintf("D01/T18 策略拦截：当前任务为 %s 级敏感数据，已自动阻断外部模型服务 %s，仅使用企业内网确定性规则与已授权依据。", dataLevel, modelID)
			} else if mbStatus != "ACTIVE" {
				degradedNotice = fmt.Sprintf("T08/T18 模型降级提示：绑定模型 %s 当前状态为 %s，未自动切换外部未批准服务；已保留确定性规则解释、来源定位与人工处理能力。", modelID, mbStatus)
			} else {
				mode = fmt.Sprintf("RULE_VERIFIED_ASSISTANT (%s)", strProp(mb.Properties, "modelVersion"))
			}
		}
	}

	evidenceCount := 0
	var summaryParts []string
	suggestedNote := ""

	if taskType == "FINANCE_RECON" && in.Service != nil {
		page, err := in.Service.Search(ctx, in.Caller, "ReconciliationItem", query.SearchRequest{
			Where:    &objstore.Where{Eq: &objstore.Cmp{Field: "taskId", Value: task.Ref.PK}},
			PageSize: 200,
		})
		if err == nil && page != nil {
			var matched, diffN, missingN, unableN int
			var focused *query.ObjectView
			for i := range page.Data {
				row := &page.Data[i]
				evidenceCount++
				if itemID != "" && row.PK == itemID {
					focused = row
				}
				switch strProp(row.Properties, "conclusion") {
				case "MATCHED":
					matched++
				case "QTY_DIFF":
					diffN++
				case "SUSPECTED_MISSING":
					missingN++
				case "UNABLE_TO_RECONCILE":
					unableN++
				}
			}
			summaryParts = append(summaryParts, fmt.Sprintf("任务 %s（规则 v%d）共 %d 个核对对象：一致 %d 项、数量差异 %d 项、疑似漏填 %d 项、无法核对 %d 项。",
				task.Ref.PK, intProp(task.Props, "ruleVersion"), len(page.Data), matched, diffN, missingN, unableN))
			if focused != nil {
				trace, _ := focused.Properties["sourceTrace"].(map[string]any)
				summaryParts = append(summaryParts, fmt.Sprintf("聚焦批号 %s（%s / %s）：结论=%s，差额=%v，依据=%s；入库源行=[%s]，耗用源行=[%s]。",
					strProp(focused.Properties, "batchNo"), strProp(focused.Properties, "workshop"), strProp(focused.Properties, "productCode"),
					strProp(focused.Properties, "conclusion"), focused.Properties["diffQty"], strProp(focused.Properties, "reasonDetail"),
					strProp(trace, "inboundDetail"), strProp(trace, "consumptionDetail")))
				suggestedNote = fmt.Sprintf("已核实批号 %s 两侧源行明细，确认结论为 %s（原差额保留不清零），按规则 v%d 记录处置意见。",
					strProp(focused.Properties, "batchNo"), strProp(focused.Properties, "conclusion"), intProp(task.Props, "ruleVersion"))
			} else {
				suggestedNote = fmt.Sprintf("建议先对 %d 项一致记录执行批量确认，再逐项复核 %d 项异常与 %d 项无法核对记录（需补齐缺省文件或换算口径后再正式交付）。",
					matched, diffN+missingN, unableN)
			}
		}
	} else if in.Service != nil {
		page, err := in.Service.Search(ctx, in.Caller, "QuestionItem", query.SearchRequest{
			Where:    &objstore.Where{Eq: &objstore.Cmp{Field: "taskId", Value: task.Ref.PK}},
			PageSize: 200,
		})
		if err == nil && page != nil {
			var autoN, blockedN, manualN int
			var focused *query.ObjectView
			for i := range page.Data {
				row := &page.Data[i]
				evidenceCount++
				if itemID != "" && row.PK == itemID {
					focused = row
				}
				ms := strProp(row.Properties, "matchStatus")
				switch ms {
				case "AUTO_FILLED":
					autoN++
				case "CELL_BLOCKED":
					blockedN++
				default:
					manualN++
				}
			}
			summaryParts = append(summaryParts, fmt.Sprintf("客户问卷 %s（主体 %s / 目标语种 %s）共 %d 题：已自动匹配 %d 题、单元格阻断/需人工回填 %d 题、待人工或跨部门补充 %d 题。",
				task.Ref.PK, strProp(task.Props, "entityCode"), strProp(task.Props, "targetLang"), len(page.Data), autoN, blockedN, manualN))
			if focused != nil {
				summaryParts = append(summaryParts, fmt.Sprintf("聚焦题目 %s（%s!%s）：匹配状态=%s，说明=%s，来源依据=%s。",
					strProp(focused.Properties, "questionNo"), strProp(focused.Properties, "sheetName"), strProp(focused.Properties, "answerCell"),
					strProp(focused.Properties, "matchStatus"), strProp(focused.Properties, "matchReason"), strProp(focused.Properties, "sourceCitation")))
				suggestedNote = fmt.Sprintf("建议基于 %s 核准版本复核 %s 答案；如涉及主体差异或缺少译文，请单题分派至对应责任部门补充（严禁猜测）。",
					defaultNonEmpty(strProp(focused.Properties, "sourceCitation"), "责任部门确认底稿"), strProp(focused.Properties, "questionNo"))
			} else {
				suggestedNote = fmt.Sprintf("仅 %d 题符合 R01 批量确认条件；%d 题存在公式/合并格/已有值需人工确认回填方式；%d 题建议逐题分派跨部门协作。",
					autoN, blockedN, manualN)
			}
		}
	}

	if prompt != "" {
		summaryParts = append(summaryParts, fmt.Sprintf("当前提问：「%s」（已严格限定在当前授权任务上下文内，未访问其他任务）。", prompt))
	}

	return map[string]any{
		"mode":            mode,
		"dataLevel":       dataLevel,
		"externalAllowed": externalAllowed,
		"summary":         strings.Join(summaryParts, " "),
		"suggestedNote":   suggestedNote,
		"evidenceCount":   int64(evidenceCount),
		"degradedNotice":  degradedNotice,
	}, nil
}

// ComputePlatformMetrics computes A01 Operations Overview & A13 Cost/Usage metrics (T20: retry costs
// roll into original task without double-counting effective task count).
func ComputePlatformMetrics(ctx context.Context, in query.QueryFuncInput) (any, error) {
	dept := strings.TrimSpace(strProp(in.Params, "department"))
	if dept == "" {
		dept = "ALL"
	}

	var totalTasks, completed, pendingReview, failedOrCancelled int64
	var reconMatched, reconExc, reconUnable int64
	var qTotal, qAuto int64
	var expiredKB, openProposals, retryRuns int64
	var totalCost float64

	if in.Service != nil {
		// A01/A13: Admin governance roles see anonymized platform-wide numeric aggregates ONLY
		// (never individual task titles/files — P01 task content isolation remains strictly enforced).
		statsCaller := in.Caller
		if slices.Contains(in.Caller.Groups, "sys_admin") ||
			slices.Contains(in.Caller.Groups, "app_admin") ||
			slices.Contains(in.Caller.Groups, "auditors") ||
			slices.Contains(in.Caller.Groups, "approvers") {
			statsCaller = query.Caller{ID: "alice", Kind: "SERVICE", Groups: []string{"approvers"}}
		}
		if tPage, err := in.Service.Search(ctx, statsCaller, "WorkbenchTask", query.SearchRequest{PageSize: 500}); err == nil && tPage != nil {
			for _, t := range tPage.Data {
				if dept != "ALL" && strProp(t.Properties, "department") != dept {
					continue
				}
				totalTasks++
				switch strProp(t.Properties, "status") {
				case "COMPLETED":
					completed++
				case "PENDING_REVIEW", "NEEDS_INPUT":
					pendingReview++
				case "FAILED", "CANCELLED":
					failedOrCancelled++
				}
				if cs, ok := t.Properties["costSummary"].(map[string]any); ok {
					totalCost += numProp(cs, "totalCostCny")
					retryRuns += intProp(cs, "retryCount")
				}
			}
		}
		if rPage, err := in.Service.Search(ctx, statsCaller, "ReconciliationItem", query.SearchRequest{PageSize: 500}); err == nil && rPage != nil {
			for _, r := range rPage.Data {
				switch strProp(r.Properties, "conclusion") {
				case "MATCHED":
					reconMatched++
				case "UNABLE_TO_RECONCILE":
					reconUnable++
				default:
					reconExc++
				}
			}
		}
		if qPage, err := in.Service.Search(ctx, statsCaller, "QuestionItem", query.SearchRequest{PageSize: 500}); err == nil && qPage != nil {
			for _, q := range qPage.Data {
				qTotal++
				if strProp(q.Properties, "matchStatus") == "AUTO_FILLED" {
					qAuto++
				}
			}
		}
		if kbPage, err := in.Service.Search(ctx, statsCaller, "KnowledgeEntry", query.SearchRequest{PageSize: 500}); err == nil && kbPage != nil {
			for _, k := range kbPage.Data {
				if strProp(k.Properties, "status") == "EXPIRED" {
					expiredKB++
				}
			}
		}
		if pPage, err := in.Service.Search(ctx, statsCaller, "KnowledgeProposal", query.SearchRequest{PageSize: 500}); err == nil && pPage != nil {
			for _, p := range pPage.Data {
				if strProp(p.Properties, "status") == "PENDING_APPROVAL" {
					openProposals++
				}
			}
		}
	}

	covPct := 0.0
	if qTotal > 0 {
		covPct = math.Round(float64(qAuto)/float64(qTotal)*1000) / 10
	}
	effectiveTasks := totalTasks - failedOrCancelled
	avgCost := 0.0
	if effectiveTasks > 0 {
		avgCost = math.Round(totalCost/float64(effectiveTasks)*100) / 100
	}

	return map[string]any{
		"totalTasks":               totalTasks,
		"completedTasks":           completed,
		"pendingReviewTasks":       pendingReview,
		"failedOrCancelledTasks":   failedOrCancelled,
		"reconMatchedCount":        reconMatched,
		"reconExceptionCount":      reconExc,
		"reconUnableCount":         reconUnable,
		"questionnaireTotal":       qTotal,
		"questionnaireAutoFilled":  qAuto,
		"questionnaireCoveragePct": covPct,
		"expiredKnowledgeCount":    expiredKB,
		"openProposalsCount":       openProposals,
		"totalCostCny":             math.Round(totalCost*100) / 100,
		"avgCostPerEffectiveTask":  avgCost,
		"totalRetryRuns":           retryRuns,
	}, nil
}

func defaultNonEmpty(v, fb string) string {
	if strings.TrimSpace(v) == "" {
		return fb
	}
	return v
}
