package main

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/acme/ontology/pkg/functionsdk"
)

// explainTaskContext implements R07 strictly under the caller's OpenFGA permissions via OSDK callbacks.
func explainTaskContext(ctx context.Context, req *functionsdk.Request) (any, error) {
	task := req.Objects["task"]
	if task == nil {
		return nil, functionsdk.Reject("TASK_REQUIRED", "task parameter is required")
	}
	prompt := strings.TrimSpace(functionsdk.StringVal(req.Params, "prompt"))
	itemID := strings.TrimSpace(functionsdk.StringVal(req.Params, "itemId"))
	taskType := functionsdk.StringVal(task.Props, "taskType")
	dataLevel := functionsdk.StringVal(task.Props, "dataClassification")
	modelID := functionsdk.StringVal(task.Props, "modelBindingId")

	externalAllowed := dataLevel == "L1_PUBLIC"
	mode := "DETERMINISTIC_RULE_ENGINE"
	degradedNotice := ""

	if modelID != "" && req.OSDK != nil {
		if mb, err := req.OSDK.Get(ctx, "ModelBinding", modelID); err == nil && mb != nil {
			mbStatus := functionsdk.StringVal(mb.Props, "status")
			mbExternal := functionsdk.BoolVal(mb.Props, "isExternalService")
			if mbExternal && (dataLevel == "L3_SENSITIVE" || dataLevel == "L4_CORE") {
				externalAllowed = false
				degradedNotice = fmt.Sprintf("D01/T18 策略拦截：当前任务为 %s 级敏感数据，已自动阻断外部模型服务 %s，仅使用企业内网确定性规则与已授权依据。", dataLevel, modelID)
			} else if mbStatus != "ACTIVE" {
				degradedNotice = fmt.Sprintf("T08/T18 模型降级提示：绑定模型 %s 当前状态为 %s，未自动切换外部未批准服务；已保留确定性规则解释、来源定位与人工处理能力。", modelID, mbStatus)
			} else {
				mode = fmt.Sprintf("RULE_VERIFIED_ASSISTANT (%s)", functionsdk.StringVal(mb.Props, "modelVersion"))
			}
		}
	}

	evidenceCount := 0
	var summaryParts []string
	suggestedNote := ""

	if taskType == "FINANCE_RECON" && req.OSDK != nil {
		rows, err := req.OSDK.Search(ctx, "ReconciliationItem", map[string]any{
			"where":    map[string]any{"eq": map[string]any{"field": "taskId", "value": task.PK}},
			"pageSize": 200,
		})
		if err == nil {
			var matched, diffN, missingN, unableN int
			var focused *functionsdk.Object
			for _, row := range rows {
				evidenceCount++
				if itemID != "" && row.PK == itemID {
					focused = row
				}
				switch functionsdk.StringVal(row.Props, "conclusion") {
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
				task.PK, functionsdk.Int64Val(task.Props, "ruleVersion"), len(rows), matched, diffN, missingN, unableN))
			if focused != nil {
				trace := mapVal(focused.Props, "sourceTrace")
				summaryParts = append(summaryParts, fmt.Sprintf("聚焦批号 %s（%s / %s）：结论=%s，差额=%v，依据=%s；入库源行=[%s]，耗用源行=[%s]。",
					functionsdk.StringVal(focused.Props, "batchNo"), functionsdk.StringVal(focused.Props, "workshop"),
					functionsdk.StringVal(focused.Props, "productCode"), functionsdk.StringVal(focused.Props, "conclusion"),
					focused.Props["diffQty"], functionsdk.StringVal(focused.Props, "reasonDetail"),
					functionsdk.StringVal(trace, "inboundDetail"), functionsdk.StringVal(trace, "consumptionDetail")))
				suggestedNote = fmt.Sprintf("已核实批号 %s 两侧源行明细，确认结论为 %s（原差额保留不清零），按规则 v%d 记录处置意见。",
					functionsdk.StringVal(focused.Props, "batchNo"), functionsdk.StringVal(focused.Props, "conclusion"),
					functionsdk.Int64Val(task.Props, "ruleVersion"))
			} else {
				suggestedNote = fmt.Sprintf("建议先对 %d 项一致记录执行批量确认，再逐项复核 %d 项异常与 %d 项无法核对记录（需补齐缺省文件或换算口径后再正式交付）。",
					matched, diffN+missingN, unableN)
			}
		}
	} else if req.OSDK != nil {
		rows, err := req.OSDK.Search(ctx, "QuestionItem", map[string]any{
			"where":    map[string]any{"eq": map[string]any{"field": "taskId", "value": task.PK}},
			"pageSize": 200,
		})
		if err == nil {
			var autoN, blockedN, manualN int
			var focused *functionsdk.Object
			for _, row := range rows {
				evidenceCount++
				if itemID != "" && row.PK == itemID {
					focused = row
				}
				switch functionsdk.StringVal(row.Props, "matchStatus") {
				case "AUTO_FILLED":
					autoN++
				case "CELL_BLOCKED":
					blockedN++
				default:
					manualN++
				}
			}
			summaryParts = append(summaryParts, fmt.Sprintf("客户问卷 %s（主体 %s / 目标语种 %s）共 %d 题：已自动匹配 %d 题、单元格阻断/需人工回填 %d 题、待人工或跨部门补充 %d 题。",
				task.PK, functionsdk.StringVal(task.Props, "entityCode"), functionsdk.StringVal(task.Props, "targetLang"),
				len(rows), autoN, blockedN, manualN))
			if focused != nil {
				summaryParts = append(summaryParts, fmt.Sprintf("聚焦题目 %s（%s!%s）：匹配状态=%s，说明=%s，来源依据=%s。",
					functionsdk.StringVal(focused.Props, "questionNo"), functionsdk.StringVal(focused.Props, "sheetName"),
					functionsdk.StringVal(focused.Props, "answerCell"), functionsdk.StringVal(focused.Props, "matchStatus"),
					functionsdk.StringVal(focused.Props, "matchReason"), functionsdk.StringVal(focused.Props, "sourceCitation")))
				suggestedNote = fmt.Sprintf("建议基于 %s 核准版本复核 %s 答案；如涉及主体差异或缺少译文，请单题分派至对应责任部门补充（严禁猜测）。",
					defaultStr(functionsdk.StringVal(focused.Props, "sourceCitation"), "责任部门确认底稿"),
					functionsdk.StringVal(focused.Props, "questionNo"))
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

// computePlatformMetrics computes A01 Operations Overview & A13 Cost/Usage metrics using SQL-pushed
// OSDK Aggregate queries under the caller's exact permissions (zero hardcoded identity impersonation).
func computePlatformMetrics(ctx context.Context, req *functionsdk.Request) (any, error) {
	dept := strings.TrimSpace(functionsdk.StringVal(req.Params, "department"))
	if dept == "" {
		dept = "ALL"
	}

	var totalTasks, completed, pendingReview, failedOrCancelled int64
	var reconMatched, reconExc, reconUnable int64
	var qTotal, qAuto int64
	var expiredKB, openProposals, retryRuns int64
	var totalCost float64

	if req.OSDK != nil {
		taskAggBody := map[string]any{
			"groupBy": []string{"status"},
			"metrics": []map[string]any{{"op": "count", "name": "cnt"}},
		}
		if dept != "ALL" {
			taskAggBody["where"] = map[string]any{"eq": map[string]any{"field": "department", "value": dept}}
		}
		if groups, err := req.OSDK.Aggregate(ctx, "WorkbenchTask", taskAggBody); err == nil {
			for _, g := range groups {
				cnt := functionsdk.Int64Val(g.Metrics, "cnt")
				totalTasks += cnt
				switch functionsdk.StringVal(g.Group, "status") {
				case "COMPLETED":
					completed += cnt
				case "PENDING_REVIEW", "NEEDS_INPUT":
					pendingReview += cnt
				case "FAILED", "CANCELLED":
					failedOrCancelled += cnt
				}
			}
		}

		// Task cost/retry rollup via visible WorkbenchTask rows (or anonymized TaskRun operational ledger for admin roles
		// who are isolated from task content per P01).
		taskSearchBody := map[string]any{"pageSize": 500}
		if dept != "ALL" {
			taskSearchBody["where"] = map[string]any{"eq": map[string]any{"field": "department", "value": dept}}
		}
		if tasks, err := req.OSDK.Search(ctx, "WorkbenchTask", taskSearchBody); err == nil && len(tasks) > 0 {
			for _, t := range tasks {
				if cs := mapVal(t.Props, "costSummary"); cs != nil {
					totalCost += functionsdk.FloatVal(cs, "totalCostCny")
					retryRuns += functionsdk.Int64Val(cs, "retryCount")
				}
			}
		} else if runs, err := req.OSDK.Search(ctx, "TaskRun", map[string]any{"pageSize": 500}); err == nil && len(runs) > 0 {
			seenTasks := map[string]string{}
			for _, r := range runs {
				tid := functionsdk.StringVal(r.Props, "taskId")
				st := functionsdk.StringVal(r.Props, "status")
				totalCost += functionsdk.FloatVal(r.Props, "costCny")
				if functionsdk.StringVal(r.Props, "triggerKind") == "RETRY" {
					retryRuns++
				}
				seenTasks[tid] = st
			}
			if totalTasks == 0 {
				totalTasks = int64(len(seenTasks))
				for _, st := range seenTasks {
					switch st {
					case "SUCCEEDED":
						pendingReview++
					case "FAILED", "CANCELLED":
						failedOrCancelled++
					}
				}
			}
		}

		if groups, err := req.OSDK.Aggregate(ctx, "ReconciliationItem", map[string]any{
			"groupBy": []string{"conclusion"},
			"metrics": []map[string]any{{"op": "count", "name": "cnt"}},
		}); err == nil {
			for _, g := range groups {
				cnt := functionsdk.Int64Val(g.Metrics, "cnt")
				switch functionsdk.StringVal(g.Group, "conclusion") {
				case "MATCHED":
					reconMatched += cnt
				case "UNABLE_TO_RECONCILE":
					reconUnable += cnt
				default:
					reconExc += cnt
				}
			}
		}

		if groups, err := req.OSDK.Aggregate(ctx, "QuestionItem", map[string]any{
			"groupBy": []string{"matchStatus"},
			"metrics": []map[string]any{{"op": "count", "name": "cnt"}},
		}); err == nil {
			for _, g := range groups {
				cnt := functionsdk.Int64Val(g.Metrics, "cnt")
				qTotal += cnt
				if functionsdk.StringVal(g.Group, "matchStatus") == "AUTO_FILLED" {
					qAuto += cnt
				}
			}
		}

		if groups, err := req.OSDK.Aggregate(ctx, "KnowledgeEntry", map[string]any{
			"where":   map[string]any{"eq": map[string]any{"field": "status", "value": "EXPIRED"}},
			"metrics": []map[string]any{{"op": "count", "name": "cnt"}},
		}); err == nil && len(groups) > 0 {
			expiredKB = functionsdk.Int64Val(groups[0].Metrics, "cnt")
		}

		if groups, err := req.OSDK.Aggregate(ctx, "KnowledgeProposal", map[string]any{
			"where":   map[string]any{"eq": map[string]any{"field": "status", "value": "PENDING_APPROVAL"}},
			"metrics": []map[string]any{{"op": "count", "name": "cnt"}},
		}); err == nil && len(groups) > 0 {
			openProposals = functionsdk.Int64Val(groups[0].Metrics, "cnt")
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
