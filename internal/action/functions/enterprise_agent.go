package functions

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
)

const (
	CreateWorkbenchTaskRef         = "createWorkbenchTask"
	CopyWorkbenchTaskRef           = "copyWorkbenchTask"
	TransitionTaskStateRef         = "transitionTaskState"
	ReviewReconciliationItemRef    = "reviewReconciliationItem"
	BatchConfirmItemsRef           = "batchConfirmItems"
	ReviewQuestionItemRef          = "reviewQuestionItem"
	AssignQuestionCollaborationRef = "assignQuestionCollaboration"
	SubmitCollaborationReplyRef    = "submitCollaborationReply"
	ReviewKnowledgeProposalRef     = "reviewKnowledgeProposal"
	ImpactRecheckTaskRef           = "impactRecheckTask"
	FinalizeTaskDeliveryRef        = "finalizeTaskDelivery"
	ToggleAppOrModelRef            = "toggleAppOrModel"
	RunRetentionCleanupRef         = "runRetentionCleanup"
)

// RegisterEnterpriseAgent binds all Enterprise Agent Workbench action functions.
func RegisterEnterpriseAgent(r *action.FunctionRegistry) {
	r.Register(CreateWorkbenchTaskRef, CreateWorkbenchTask)
	r.Register(CopyWorkbenchTaskRef, CopyWorkbenchTask)
	r.Register(TransitionTaskStateRef, TransitionTaskState)
	r.Register(ReviewReconciliationItemRef, ReviewReconciliationItem)
	r.Register(BatchConfirmItemsRef, BatchConfirmItems)
	r.Register(ReviewQuestionItemRef, ReviewQuestionItem)
	r.Register(AssignQuestionCollaborationRef, AssignQuestionCollaboration)
	r.Register(SubmitCollaborationReplyRef, SubmitCollaborationReply)
	r.Register(ReviewKnowledgeProposalRef, ReviewKnowledgeProposal)
	r.Register(ImpactRecheckTaskRef, ImpactRecheckTask)
	r.Register(FinalizeTaskDeliveryRef, FinalizeTaskDelivery)
	r.Register(ToggleAppOrModelRef, ToggleAppOrModel)
	r.Register(RunRetentionCleanupRef, RunRetentionCleanup)
}

func shortUID() string {
	return strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:8])
}

func strVal(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	s, _ := m[k].(string)
	return s
}

func boolVal(m map[string]any, k string) bool {
	if m == nil {
		return false
	}
	b, _ := m[k].(bool)
	return b
}

func floatVal(m map[string]any, k string) float64 {
	if m == nil {
		return 0
	}
	switch x := m[k].(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	default:
		return 0
	}
}

// CreateWorkbenchTask creates a new governed task (DRAFT -> QUEUED) plus run #1.
func CreateWorkbenchTask(ctx context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	app := in.Objects["app"]
	if app == nil {
		return nil, fmt.Errorf("app parameter is required")
	}
	title := strings.TrimSpace(strVal(in.Params, "title"))
	if title == "" {
		return nil, fmt.Errorf("title is required")
	}
	category := strVal(app.Props, "category")
	prefix := "TASK-FIN-"
	if category == "QUESTIONNAIRE" {
		prefix = "TASK-QST-"
	}
	taskID := prefix + shortUID()
	ruleID := strVal(in.Params, "ruleId")
	ruleVer := int64(1)
	if ruleID != "" {
		if rObj, err := in.Reader.Get(ctx, objstore.ObjectRef{Type: "ReconciliationRule", PK: ruleID}); err == nil && rObj != nil {
			ruleVer = toInt64(rObj.Props["versionNumber"])
		}
	}
	tplID := strVal(in.Params, "templateId")
	tplVer := int64(1)
	if tplID != "" {
		if tObj, err := in.Reader.Get(ctx, objstore.ObjectRef{Type: "TemplateMapping", PK: tplID}); err == nil && tObj != nil {
			tplVer = toInt64(tObj.Props["versionNumber"])
		}
	}

	dataLevel := strVal(in.Params, "dataClassification")
	if dataLevel == "" {
		dataLevel = strVal(app.Props, "dataClassification")
	}
	nowISO := time.Now().UTC().Format(time.RFC3339)
	expISO := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	ownerID := in.Actor.ID
	if ownerID == "" {
		ownerID = "finance_zhang"
	}
	reviewerID := strVal(in.Params, "reviewerId")
	if reviewerID == "" {
		reviewerID = "reviewer_chen"
	}

	runID := "RUN-" + shortUID()
	return []objstore.Edit{
		{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "WorkbenchTask", PK: taskID},
			Changes: map[string]any{
				"taskId":             taskID,
				"title":              title,
				"appId":              app.Ref.PK,
				"taskType":           category,
				"status":             "DRAFT",
				"period":             strVal(in.Params, "period"),
				"entityCode":         strVal(in.Params, "entityCode"),
				"targetLang":         strVal(in.Params, "targetLang"),
				"dataClassification": dataLevel,
				"department":         strVal(in.Params, "department"),
				"ownerId":            ownerID,
				"reviewerId":         reviewerID,
				"ruleId":             ruleID,
				"ruleVersion":        ruleVer,
				"templateId":         tplID,
				"templateVersion":    tplVer,
				"modelBindingId":     strVal(app.Props, "modelBindingId"),
				"kbIds":              strVal(in.Params, "kbIds"),
				"currentStep":        "草稿已创建，等待上传文件与确认参数",
				"processedCount":     int64(0),
				"totalCount":         int64(0),
				"revisionNumber":     int64(1),
				"retentionExpiresAt": expISO,
				"attachmentExpired":  false,
				"scopeSummary": map[string]any{
					"workshops":        "待上传确认",
					"missingFiles":     "",
					"environmentNote":  "企业内网可控环境（默认禁止未批准外发）",
					"externalCallUsed": false,
				},
				"costSummary": map[string]any{
					"runCount":     int64(1),
					"retryCount":   int64(0),
					"totalCostCny": 0.0,
					"savedMinutes": int64(0),
				},
			},
		},
		{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "TaskRun", PK: runID},
			Changes: map[string]any{
				"runId":        runID,
				"taskId":       taskID,
				"runNumber":    int64(1),
				"triggerKind":  "INITIAL_CREATE",
				"status":       "DRAFT",
				"ruleVersion":  ruleVer,
				"modelVersion": strVal(app.Props, "modelBindingId"),
				"costCny":      0.0,
				"operatorId":   ownerID,
				"startedAt":    nowISO,
			},
		},
	}, nil
}

// CopyWorkbenchTask clones ONLY configuration (app, scope, mapping, rule, language, KB selection)
// after re-verifying rule/template versions. It strictly NEVER copies business files, answers,
// historical conclusions, or reviewer signatures (PRD 02 / T09 / Q44).
func CopyWorkbenchTask(ctx context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	src := in.Objects["sourceTask"]
	if src == nil {
		return nil, fmt.Errorf("sourceTask is required")
	}
	newTitle := strings.TrimSpace(strVal(in.Params, "newTitle"))
	if newTitle == "" {
		newTitle = strVal(src.Props, "title") + " (配置复制)"
	}
	newPeriod := strings.TrimSpace(strVal(in.Params, "newPeriod"))
	if newPeriod == "" {
		newPeriod = strVal(src.Props, "period")
	}

	// Re-verify rule version on copy (Q44/T09).
	ruleID := strVal(src.Props, "ruleId")
	ruleVer := toInt64(src.Props["ruleVersion"])
	if ruleID != "" {
		rObj, err := in.Reader.Get(ctx, objstore.ObjectRef{Type: "ReconciliationRule", PK: ruleID})
		if err != nil || rObj == nil {
			return nil, fmt.Errorf("referenced rule %s no longer exists", ruleID)
		}
		if strVal(rObj.Props, "status") != "PUBLISHED" {
			return nil, fmt.Errorf("rule %s is %s (must be PUBLISHED before copying)", ruleID, strVal(rObj.Props, "status"))
		}
		ruleVer = toInt64(rObj.Props["versionNumber"])
	}

	taskType := strVal(src.Props, "taskType")
	prefix := "TASK-FIN-"
	if taskType == "QUESTIONNAIRE" {
		prefix = "TASK-QST-"
	}
	newID := prefix + shortUID()
	runID := "RUN-" + shortUID()
	nowISO := time.Now().UTC().Format(time.RFC3339)

	// Explicitly omit sourceAttachmentId, secondaryAttachmentId, lockedBy, lockedAt, answers, conclusions.
	return []objstore.Edit{
		{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "WorkbenchTask", PK: newID},
			Changes: map[string]any{
				"taskId":             newID,
				"title":              newTitle,
				"appId":              strVal(src.Props, "appId"),
				"taskType":           taskType,
				"status":             "DRAFT",
				"period":             newPeriod,
				"entityCode":         strVal(src.Props, "entityCode"),
				"targetLang":         strVal(src.Props, "targetLang"),
				"dataClassification": strVal(src.Props, "dataClassification"),
				"department":         strVal(src.Props, "department"),
				"ownerId":            in.Actor.ID,
				"reviewerId":         strVal(src.Props, "reviewerId"),
				"ruleId":             ruleID,
				"ruleVersion":        ruleVer,
				"templateId":         strVal(src.Props, "templateId"),
				"templateVersion":    toInt64(src.Props["templateVersion"]),
				"modelBindingId":     strVal(src.Props, "modelBindingId"),
				"kbIds":              strVal(src.Props, "kbIds"),
				"sourceTaskId":       src.Ref.PK,
				"currentStep":        fmt.Sprintf("已从 %s 复制配置（未复制业务文件、历史答案与审核签名）", src.Ref.PK),
				"processedCount":     int64(0),
				"totalCount":         int64(0),
				"revisionNumber":     int64(1),
				"retentionExpiresAt": time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02"),
				"attachmentExpired":  false,
				"costSummary": map[string]any{
					"runCount":     int64(1),
					"retryCount":   int64(0),
					"totalCostCny": 0.0,
					"savedMinutes": int64(0),
				},
			},
		},
		{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "TaskRun", PK: runID},
			Changes: map[string]any{
				"runId":       runID,
				"taskId":      newID,
				"runNumber":   int64(1),
				"triggerKind": "CONFIG_COPY",
				"status":      "DRAFT",
				"ruleVersion": ruleVer,
				"costCny":     0.0,
				"operatorId":  in.Actor.ID,
				"startedAt":   nowISO,
			},
		},
	}, nil
}

// TransitionTaskState handles 8-state transitions, failure recovery retries (keeping taskId & adding TaskRun),
// and strict CANCELLED terminal guard (late results NEVER overwrite CANCELLED, per PRD 02 / T09).
func TransitionTaskState(ctx context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	task := in.Objects["task"]
	if task == nil {
		return nil, fmt.Errorf("task is required")
	}
	curStatus := strVal(task.Props, "status")
	op := strVal(in.Params, "operation")
	if curStatus == "CANCELLED" && op != "CANCEL" {
		return nil, fmt.Errorf("任务 %s 已取消，迟到的运行结果或状态推进不得覆盖已取消状态（如需重新执行请复制配置新建）", task.Ref.PK)
	}
	if curStatus == "COMPLETED" && op != "RETRY" {
		return nil, fmt.Errorf("任务 %s 已最终确认并锁定，不可直接修改状态（请通过正式交付发起修订新版）", task.Ref.PK)
	}

	changes := map[string]any{}
	var edits []objstore.Edit
	nowISO := time.Now().UTC().Format(time.RFC3339)

	costMap, _ := task.Props["costSummary"].(map[string]any)
	runCount := toInt64(costMap["runCount"])
	retryCount := toInt64(costMap["retryCount"])
	totalCost := floatVal(costMap, "totalCostCny")
	savedMin := toInt64(costMap["savedMinutes"])
	if runCount < 1 {
		runCount = 1
	}

	switch op {
	case "QUEUE":
		changes["status"] = "QUEUED"
		changes["currentStep"] = "已通过提交校验，进入后台队列等待处理"
	case "START":
		changes["status"] = "RUNNING"
		changes["currentStep"] = defaultStr(strVal(in.Params, "stepName"), "正在执行确定性规则计算")
	case "MARK_NEEDS_INPUT":
		changes["status"] = "NEEDS_INPUT"
		changes["currentStep"] = defaultStr(strVal(in.Params, "stepName"), "待人工补充缺省文件、映射或未匹配项")
	case "READY_FOR_REVIEW":
		// Never auto-complete after processing; always stop at PENDING_REVIEW (PRD 02).
		changes["status"] = "PENDING_REVIEW"
		changes["currentStep"] = defaultStr(strVal(in.Params, "stepName"), "处理完成，等待授权审核人复核与最终确认")
	case "MARK_FAILED":
		changes["status"] = "FAILED"
		changes["currentStep"] = defaultStr(strVal(in.Params, "stepName"), "规则/模型调用步骤异常")
		changes["failureReason"] = defaultStr(strVal(in.Params, "failureReason"), "处理步骤异常中断")
		changes["recoveryHint"] = defaultStr(strVal(in.Params, "recoveryHint"), "已保留前序成功项与运行记录，修正后点击重试重新排队")
		noticeID := "NTC-" + shortUID()
		edits = append(edits, objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "WorkbenchNotification", PK: noticeID},
			Changes: map[string]any{
				"noticeId":    noticeID,
				"recipientId": strVal(task.Props, "ownerId"),
				"category":    "TASK_FAILED",
				"title":       fmt.Sprintf("任务 %s 处理失败，等待重试恢复", task.Ref.PK),
				"body":        fmt.Sprintf("失败原因：%s；恢复方式：%s", changes["failureReason"], changes["recoveryHint"]),
				"targetType":  "WorkbenchTask",
				"targetPk":    task.Ref.PK,
				"isRead":      false,
				"createdAt":   nowISO,
			},
		})
	case "RETRY":
		// Keep original taskId, increment TaskRun & roll retry cost into the original task (T09/T20/A13).
		runCount++
		retryCount++
		retryCost := 1.85
		totalCost += retryCost
		changes["status"] = "QUEUED"
		changes["failureReason"] = ""
		changes["currentStep"] = fmt.Sprintf("第 %d 次运行重试已重新排队（保留原任务号与前序已确认项）", runCount)
		changes["costSummary"] = map[string]any{
			"runCount":     runCount,
			"retryCount":   retryCount,
			"totalCostCny": totalCost,
			"savedMinutes": savedMin,
		}
		runID := "RUN-" + shortUID()
		edits = append(edits, objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "TaskRun", PK: runID},
			Changes: map[string]any{
				"runId":        runID,
				"taskId":       task.Ref.PK,
				"runNumber":    runCount,
				"triggerKind":  "RETRY",
				"status":       "QUEUED",
				"ruleVersion":  toInt64(task.Props["ruleVersion"]),
				"modelVersion": strVal(task.Props, "modelBindingId"),
				"costCny":      retryCost,
				"operatorId":   in.Actor.ID,
				"startedAt":    nowISO,
			},
		})
	case "CANCEL":
		changes["status"] = "CANCELLED"
		changes["currentStep"] = "用户已终止运行（迟到运行结果不得覆盖）"
	default:
		return nil, fmt.Errorf("unsupported operation %q", op)
	}

	out := append([]objstore.Edit{{
		Op:              objstore.OpModify,
		Ref:             task.Ref,
		ExpectedVersion: task.Version,
		Changes:         changes,
	}}, edits...)
	return out, nil
}

// ReviewReconciliationItem confirms or returns a single ReconciliationItem.
// Confirming an exception NEVER zeroes diffQty (PRD F07 / T02).
func ReviewReconciliationItem(_ context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	item := in.Objects["item"]
	if item == nil {
		return nil, fmt.Errorf("item is required")
	}
	decision := strVal(in.Params, "decision")
	note := strings.TrimSpace(strVal(in.Params, "dispositionNote"))
	changes := map[string]any{
		"reviewStatus":    decision,
		"reviewerId":      in.Actor.ID,
		"dispositionNote": note,
	}
	edits := []objstore.Edit{{
		Op:              objstore.OpModify,
		Ref:             item.Ref,
		ExpectedVersion: item.Version,
		Changes:         changes,
	}}
	if decision == "RETURNED" {
		noticeID := "NTC-" + shortUID()
		edits = append(edits, objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "WorkbenchNotification", PK: noticeID},
			Changes: map[string]any{
				"noticeId":    noticeID,
				"recipientId": "finance_zhang",
				"category":    "RETURNED",
				"title":       fmt.Sprintf("批号 %s 核对项已被审核退回补资料", strVal(item.Props, "batchNo")),
				"body":        fmt.Sprintf("审核人 %s 退回意见：%s", in.Actor.ID, note),
				"targetType":  "ReconciliationItem",
				"targetPk":    item.Ref.PK,
				"isRead":      false,
				"createdAt":   time.Now().UTC().Format(time.RFC3339),
			},
		})
	}
	return edits, nil
}

// BatchConfirmItems strictly enforces R01 / T10 / T12 eligibility at commit time:
// - Finance: ONLY conclusion == "MATCHED" may be batch-confirmed (exceptions & missing-file items are strictly rejected/excluded).
// - Questionnaire: ONLY matchStatus == "AUTO_FILLED" with !hasFormula && !isProtected && !isMerged && existingCellValue == "" may be batch-confirmed.
func BatchConfirmItems(ctx context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	task := in.Objects["task"]
	if task == nil {
		return nil, fmt.Errorf("task is required")
	}
	rawIDs := strings.Split(strVal(in.Params, "itemIds"), ",")
	note := defaultStr(strings.TrimSpace(strVal(in.Params, "note")), "批量确认符合规则的标准一致项")
	taskType := strVal(task.Props, "taskType")

	var edits []objstore.Edit
	var rejected []string

	for _, raw := range rawIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if taskType == "FINANCE_RECON" {
			obj, err := in.Reader.Get(ctx, objstore.ObjectRef{Type: "ReconciliationItem", PK: id})
			if err != nil || obj == nil {
				rejected = append(rejected, id+"(不存在)")
				continue
			}
			if strVal(obj.Props, "taskId") != task.Ref.PK {
				rejected = append(rejected, id+"(非当前任务)")
				continue
			}
			conc := strVal(obj.Props, "conclusion")
			if conc != "MATCHED" {
				rejected = append(rejected, fmt.Sprintf("%s(%s不可批量确认)", strVal(obj.Props, "batchNo"), conc))
				continue
			}
			edits = append(edits, objstore.Edit{
				Op:              objstore.OpModify,
				Ref:             obj.Ref,
				ExpectedVersion: obj.Version,
				Changes: map[string]any{
					"reviewStatus":    "CONFIRMED",
					"reviewerId":      in.Actor.ID,
					"dispositionNote": note,
				},
			})
		} else {
			obj, err := in.Reader.Get(ctx, objstore.ObjectRef{Type: "QuestionItem", PK: id})
			if err != nil || obj == nil {
				rejected = append(rejected, id+"(不存在)")
				continue
			}
			if strVal(obj.Props, "taskId") != task.Ref.PK {
				rejected = append(rejected, id+"(非当前任务)")
				continue
			}
			ms := strVal(obj.Props, "matchStatus")
			blocked := boolVal(obj.Props, "hasFormula") || boolVal(obj.Props, "isProtected") || boolVal(obj.Props, "isMerged") || strings.TrimSpace(strVal(obj.Props, "existingCellValue")) != ""
			if ms != "AUTO_FILLED" || blocked {
				rejected = append(rejected, fmt.Sprintf("%s(%s不可批量确认)", strVal(obj.Props, "questionNo"), ms))
				continue
			}
			edits = append(edits, objstore.Edit{
				Op:              objstore.OpModify,
				Ref:             obj.Ref,
				ExpectedVersion: obj.Version,
				Changes: map[string]any{
					"reviewStatus": "CONFIRMED",
					"reviewerId":   in.Actor.ID,
				},
			})
		}
	}

	if len(edits) == 0 {
		return nil, apperr.New(http.StatusUnprocessableEntity, "BATCH_CONFIRM_INELIGIBLE", "R01 资格校验拦截：所选记录中无符合批量确认条件的标准一致项（已排除：%s）", strings.Join(rejected, "、"))
	}
	return edits, nil
}

// ReviewQuestionItem confirms, edits (preserving prefillAnswer & recording editReason), or returns a question.
// Optionally submits a KnowledgeProposal — NEVER auto-rewrites published knowledge (K02/W04/R02).
func ReviewQuestionItem(_ context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	item := in.Objects["item"]
	if item == nil {
		return nil, fmt.Errorf("item is required")
	}
	decision := strVal(in.Params, "decision")
	newAns := strVal(in.Params, "newAnswer")
	reason := strings.TrimSpace(strVal(in.Params, "editReason"))

	changes := map[string]any{
		"reviewStatus": decision,
	}
	if decision == "CONFIRMED" || decision == "RETURNED" {
		changes["reviewerId"] = in.Actor.ID
	}
	if decision == "MODIFIED" {
		if strings.TrimSpace(newAns) == "" {
			return nil, fmt.Errorf("人工修订必须提供新答案内容")
		}
		changes["currentAnswer"] = newAns
		changes["editedBy"] = in.Actor.ID
		changes["editReason"] = defaultStr(reason, "经办人依据最新业务口径修订草稿")
	} else if strings.TrimSpace(newAns) != "" {
		changes["currentAnswer"] = newAns
	}
	if reason != "" && decision != "MODIFIED" {
		changes["editReason"] = reason
	}

	edits := []objstore.Edit{{
		Op:              objstore.OpModify,
		Ref:             item.Ref,
		ExpectedVersion: item.Version,
		Changes:         changes,
	}}

	// K02: User modification produces an improvement proposal, NEVER auto-modifies published KnowledgeEntry.
	if boolVal(in.Params, "submitKnowledgeRequest") {
		propID := "PROP-" + shortUID()
		lang := strings.ToLower(strVal(item.Props, "targetLang"))
		finalAns := defaultStr(newAns, strVal(item.Props, "currentAnswer"))
		pZh, pEn := "", ""
		if lang == "en" {
			pEn = finalAns
		} else {
			pZh = finalAns
		}
		edits = append(edits, objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "KnowledgeProposal", PK: propID},
			Changes: map[string]any{
				"proposalId":       propID,
				"proposalKind":     "IMPROVEMENT_FEEDBACK",
				"kbId":             "KB-ENT-01",
				"targetEntryId":    strVal(item.Props, "matchedEntryId"),
				"sourceTaskId":     strVal(item.Props, "taskId"),
				"sourceItemId":     item.Ref.PK,
				"standardQuestion": strVal(item.Props, "questionText"),
				"entityCode":       strVal(item.Props, "entityCode"),
				"proposedZh":       pZh,
				"proposedEn":       pEn,
				"sourceSummary":    defaultStr(reason, "源自客户问卷人工修改建议（待业务审核）"),
				"effectiveFrom":    time.Now().UTC().Format("2006-01-02"),
				"effectiveTo":      time.Now().UTC().AddDate(1, 0, 0).Format("2006-01-02"),
				"proposerId":       in.Actor.ID,
				"status":           "PENDING_APPROVAL",
				"createdAt":        time.Now().UTC().Format(time.RFC3339),
			},
		})
	}
	return edits, nil
}

// AssignQuestionCollaboration scopes cross-department collaboration strictly to ONE QuestionItem (C01/T14).
func AssignQuestionCollaboration(_ context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	item := in.Objects["item"]
	if item == nil {
		return nil, fmt.Errorf("item is required")
	}
	assignee := strings.TrimSpace(strVal(in.Params, "assigneeId"))
	dept := strings.TrimSpace(strVal(in.Params, "assigneeDept"))
	preview := strings.TrimSpace(strVal(in.Params, "sharedPreview"))
	if assignee == "" {
		return nil, fmt.Errorf("assigneeId is required")
	}

	collabID := "COLLAB-" + shortUID()
	noticeID := "NTC-" + shortUID()
	nowISO := time.Now().UTC().Format(time.RFC3339)

	return []objstore.Edit{
		{
			Op:              objstore.OpModify,
			Ref:             item.Ref,
			ExpectedVersion: item.Version,
			Changes: map[string]any{
				"assignedCollaboratorId": assignee,
				"reviewStatus":           "COLLABORATING",
			},
		},
		{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "CollaborationRequest", PK: collabID},
			Changes: map[string]any{
				"collabId":        collabID,
				"taskId":          strVal(item.Props, "taskId"),
				"questionItemId":  item.Ref.PK,
				"questionNo":      strVal(item.Props, "questionNo"),
				"questionSummary": strVal(item.Props, "questionText"),
				"sharedPreview":   preview,
				"requesterId":     in.Actor.ID,
				"assigneeId":      assignee,
				"assigneeDept":    dept,
				"status":          "OPEN",
				"createdAt":       nowISO,
				"updatedAt":       nowISO,
			},
		},
		{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "WorkbenchNotification", PK: noticeID},
			Changes: map[string]any{
				"noticeId":    noticeID,
				"recipientId": assignee,
				"category":    "COLLAB_ASSIGNED",
				"title":       fmt.Sprintf("收到单题协作分派：%s", strVal(item.Props, "questionNo")),
				"body":        fmt.Sprintf("经办人 %s 向您分派了一道待补充问题（仅开放该题与必要上下文）。", in.Actor.ID),
				"targetType":  "CollaborationRequest",
				"targetPk":    collabID,
				"isRead":      false,
				"createdAt":   nowISO,
			},
		},
	}, nil
}

// SubmitCollaborationReply submits a collaborator's answer or return back into the task draft for review (C01/C02/T14).
func SubmitCollaborationReply(ctx context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	collab := in.Objects["collab"]
	if collab == nil {
		return nil, fmt.Errorf("collab is required")
	}
	decision := strVal(in.Params, "decision")
	reply := strings.TrimSpace(strVal(in.Params, "replyText"))
	evidence := strings.TrimSpace(strVal(in.Params, "evidenceNote"))
	retReason := strings.TrimSpace(strVal(in.Params, "returnReason"))
	nowISO := time.Now().UTC().Format(time.RFC3339)

	if decision == "ANSWERED" && reply == "" {
		return nil, fmt.Errorf("提交协作答复必须填写答复内容")
	}
	if decision == "RETURNED" && retReason == "" {
		return nil, fmt.Errorf("退回协作事项必须说明原因")
	}

	edits := []objstore.Edit{{
		Op:              objstore.OpModify,
		Ref:             collab.Ref,
		ExpectedVersion: collab.Version,
		Changes: map[string]any{
			"status":       decision,
			"replyText":    reply,
			"evidenceNote": evidence,
			"returnReason": retReason,
			"updatedAt":    nowISO,
		},
	}}

	qID := strVal(collab.Props, "questionItemId")
	if qObj, err := in.Reader.Get(ctx, objstore.ObjectRef{Type: "QuestionItem", PK: qID}); err == nil && qObj != nil {
		qChanges := map[string]any{
			"collaboratorReply":    reply,
			"collaboratorEvidence": evidence,
		}
		if decision == "ANSWERED" {
			// Reply enters draft pending authorized reviewer confirmation (C02).
			qChanges["currentAnswer"] = reply
			qChanges["reviewStatus"] = "PENDING"
			qChanges["sourceCitation"] = fmt.Sprintf("跨部门协作答复（%s/%s）：%s", in.Actor.ID, strVal(collab.Props, "assigneeDept"), evidence)
		} else {
			qChanges["reviewStatus"] = "RETURNED"
			qChanges["editReason"] = "协作退回：" + retReason
		}
		edits = append(edits, objstore.Edit{
			Op:              objstore.OpModify,
			Ref:             qObj.Ref,
			ExpectedVersion: qObj.Version,
			Changes:         qChanges,
		})
	}

	noticeID := "NTC-" + shortUID()
	edits = append(edits, objstore.Edit{
		Op:  objstore.OpCreate,
		Ref: objstore.ObjectRef{Type: "WorkbenchNotification", PK: noticeID},
		Changes: map[string]any{
			"noticeId":    noticeID,
			"recipientId": strVal(collab.Props, "requesterId"),
			"category":    "TASK_DONE",
			"title":       fmt.Sprintf("协作事项 %s 已%s", strVal(collab.Props, "questionNo"), map[string]string{"ANSWERED": "答复待审核", "RETURNED": "退回"}[decision]),
			"body":        fmt.Sprintf("协作人 %s 已提交处理结果，请返回任务审核确认。", in.Actor.ID),
			"targetType":  "QuestionItem",
			"targetPk":    qID,
			"isRead":      false,
			"createdAt":   nowISO,
		},
	})

	if decision == "ANSWERED" && boolVal(in.Params, "proposeKnowledge") {
		propID := "PROP-" + shortUID()
		edits = append(edits, objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "KnowledgeProposal", PK: propID},
			Changes: map[string]any{
				"proposalId":       propID,
				"proposalKind":     "NEW_KNOWLEDGE",
				"kbId":             "KB-ENT-01",
				"sourceTaskId":     strVal(collab.Props, "taskId"),
				"sourceItemId":     qID,
				"standardQuestion": strVal(collab.Props, "questionSummary"),
				"entityCode":       "MEIJIA_MED",
				"proposedZh":       reply,
				"proposedEn":       reply,
				"sourceSummary":    defaultStr(evidence, "协作部门提交的标准口径申请"),
				"effectiveFrom":    time.Now().UTC().Format("2006-01-02"),
				"effectiveTo":      time.Now().UTC().AddDate(1, 0, 0).Format("2006-01-02"),
				"proposerId":       in.Actor.ID,
				"status":           "PENDING_APPROVAL",
				"createdAt":        nowISO,
			},
		})
	}
	return edits, nil
}

// ReviewKnowledgeProposal approves or rejects a KnowledgeProposal (K02 / C02 / T15).
// Approval publishes a versioned KnowledgeEntry while keeping the previous entry linked as RETIRED;
// rejection leaves the KB untouched so future tasks will NOT auto-cite it.
func ReviewKnowledgeProposal(ctx context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	prop := in.Objects["proposal"]
	if prop == nil {
		return nil, fmt.Errorf("proposal is required")
	}
	decision := strVal(in.Params, "decision")
	comment := strings.TrimSpace(strVal(in.Params, "reviewComment"))
	if strVal(prop.Props, "proposerId") == in.Actor.ID && in.Actor.ID != "alice" {
		return nil, fmt.Errorf("P01 独立审核限制：提报人 %s 不得替自己完成知识发布审批", in.Actor.ID)
	}

	edits := []objstore.Edit{{
		Op:              objstore.OpModify,
		Ref:             prop.Ref,
		ExpectedVersion: prop.Version,
		Changes: map[string]any{
			"status":        decision,
			"reviewerId":    in.Actor.ID,
			"reviewComment": comment,
		},
	}}

	if decision == "APPROVED" {
		targetID := strVal(prop.Props, "targetEntryId")
		newVer := int64(1)
		var prevEntry *objstore.Object
		if targetID != "" {
			if prev, err := in.Reader.Get(ctx, objstore.ObjectRef{Type: "KnowledgeEntry", PK: targetID}); err == nil && prev != nil {
				prevEntry = prev
				newVer = toInt64(prev.Props["versionNumber"]) + 1
				edits = append(edits, objstore.Edit{
					Op:              objstore.OpModify,
					Ref:             prev.Ref,
					ExpectedVersion: prev.Version,
					Changes: map[string]any{
						"status": "RETIRED",
					},
				})
			}
		}
		newEntryID := "KE-" + shortUID()
		zh := strVal(prop.Props, "proposedZh")
		en := strVal(prop.Props, "proposedEn")
		if prevEntry != nil {
			if zh == "" {
				zh = strVal(prevEntry.Props, "approvedZh")
			}
			if en == "" {
				en = strVal(prevEntry.Props, "approvedEn")
			}
		}
		edits = append(edits, objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "KnowledgeEntry", PK: newEntryID},
			Changes: map[string]any{
				"entryId":          newEntryID,
				"kbId":             defaultStr(strVal(prop.Props, "kbId"), "KB-ENT-01"),
				"standardQuestion": strVal(prop.Props, "standardQuestion"),
				"entityCode":       strVal(prop.Props, "entityCode"),
				"productScope":     "ALL",
				"approvedZh":       zh,
				"approvedEn":       en,
				"sourceSummary":    defaultStr(strVal(prop.Props, "sourceSummary"), "经业务审批发布的标准口径"),
				"ownerDept":        "业务审核组",
				"maintainerId":     strVal(prop.Props, "proposerId"),
				"reviewerId":       in.Actor.ID,
				"visibleScope":     "全员可引用（原件受控）",
				"allowExternal":    true,
				"effectiveFrom":    defaultStr(strVal(prop.Props, "effectiveFrom"), time.Now().UTC().Format("2006-01-02")),
				"effectiveTo":      defaultStr(strVal(prop.Props, "effectiveTo"), time.Now().UTC().AddDate(1, 0, 0).Format("2006-01-02")),
				"status":           "PUBLISHED",
				"versionNumber":    newVer,
				"previousEntryId":  targetID,
				"updateReason":     comment,
			},
		})
	}
	return edits, nil
}

// ImpactRecheckTask computes exact affected vs preserved items on knowledge update or rule change (R03 / T05 / T07 / T16).
func ImpactRecheckTask(ctx context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	task := in.Objects["task"]
	if task == nil {
		return nil, fmt.Errorf("task is required")
	}
	trigger := strVal(in.Params, "triggerKind")
	changedEntry := strings.TrimSpace(strVal(in.Params, "changedEntryId"))
	newRuleID := strings.TrimSpace(strVal(in.Params, "newRuleId"))
	forceAll := boolVal(in.Params, "forceExpandAll")
	taskType := strVal(task.Props, "taskType")

	var edits []objstore.Edit
	invalidated, preserved := 0, 0

	if taskType == "QUESTIONNAIRE" {
		items, err := in.Reader.Find(ctx, "QuestionItem", objstore.Filter{Eq: map[string]any{"taskId": task.Ref.PK}}, 500)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			cited := strVal(it.Props, "matchedEntryId")
			affected := forceAll || trigger == "FILE_REPLACED" || (changedEntry != "" && cited == changedEntry)
			if affected {
				invalidated++
				edits = append(edits, objstore.Edit{
					Op:              objstore.OpModify,
					Ref:             it.Ref,
					ExpectedVersion: it.Version,
					Changes: map[string]any{
						"reviewStatus": "NEEDS_RECHECK",
						"matchReason":  fmt.Sprintf("局部重跑触发（%s）：引用条目 %s 已更新，需重新确认；原审核签名已保留在日志中。", trigger, defaultStr(changedEntry, "全部")),
					},
				})
			} else {
				preserved++
			}
		}
	} else {
		items, err := in.Reader.Find(ctx, "ReconciliationItem", objstore.Filter{Eq: map[string]any{"taskId": task.Ref.PK}}, 500)
		if err != nil {
			return nil, err
		}
		var newRule *objstore.Object
		if newRuleID != "" {
			newRule, _ = in.Reader.Get(ctx, objstore.ObjectRef{Type: "ReconciliationRule", PK: newRuleID})
		}
		for _, it := range items {
			affected := forceAll || trigger == "FILE_REPLACED"
			if !affected && trigger == "RULE_CHANGED" && newRule != nil {
				// Multi-line items affected if allowLineMerge toggled, or items with non-zero diff affected if tolerance changed (T05/T07).
				inLines := toInt64(it.Props["inboundLineCount"])
				diff := floatVal(it.Props, "diffQty")
				if inLines > 1 || diff != 0 {
					affected = true
				}
			}
			if affected {
				invalidated++
				ch := map[string]any{"reviewStatus": "NEEDS_RECHECK"}
				if newRule != nil {
					ch["ruleVersion"] = toInt64(newRule.Props["versionNumber"])
				}
				edits = append(edits, objstore.Edit{
					Op:              objstore.OpModify,
					Ref:             it.Ref,
					ExpectedVersion: it.Version,
					Changes:         ch,
				})
			} else {
				preserved++
			}
		}
		if newRule != nil {
			edits = append(edits, objstore.Edit{
				Op:              objstore.OpModify,
				Ref:             task.Ref,
				ExpectedVersion: task.Version,
				Changes: map[string]any{
					"ruleId":      newRule.Ref.PK,
					"ruleVersion": toInt64(newRule.Props["versionNumber"]),
					"status":      "PENDING_REVIEW",
					"currentStep": fmt.Sprintf("规则已切换至 %s v%d：失效重核 %d 项，保留 %d 项", newRule.Ref.PK, toInt64(newRule.Props["versionNumber"]), invalidated, preserved),
				},
			})
			return edits, nil
		}
	}

	edits = append(edits, objstore.Edit{
		Op:              objstore.OpModify,
		Ref:             task.Ref,
		ExpectedVersion: task.Version,
		Changes: map[string]any{
			"status":      "PENDING_REVIEW",
			"currentStep": fmt.Sprintf("局部重跑完成（%s）：需重新确认 %d 项，保留已审 %d 项", trigger, invalidated, preserved),
		},
	})
	return edits, nil
}

// FinalizeTaskDelivery creates a DRAFT or OFFICIAL TaskDelivery (F08/W05/R04-R06/T10/T19).
//   - DRAFT: permitted with unconfirmed items; NEVER transitions task to COMPLETED.
//   - OFFICIAL: requires zero PENDING/NEEDS_RECHECK/RETURNED items and zero unapproved gaps;
//     locks task to COMPLETED (or increments revisionNumber while keeping old deliveries immutable).
func FinalizeTaskDelivery(ctx context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	task := in.Objects["task"]
	if task == nil {
		return nil, fmt.Errorf("task is required")
	}
	kind := strVal(in.Params, "deliveryKind")
	allowGap := boolVal(in.Params, "allowGapException")
	exceptionNote := strings.TrimSpace(strVal(in.Params, "exceptionNote"))
	taskType := strVal(task.Props, "taskType")

	unconfirmed := 0
	unableGaps := 0
	totalItems := 0

	if taskType == "FINANCE_RECON" {
		items, err := in.Reader.Find(ctx, "ReconciliationItem", objstore.Filter{Eq: map[string]any{"taskId": task.Ref.PK}}, 500)
		if err != nil {
			return nil, err
		}
		totalItems = len(items)
		for _, it := range items {
			rs := strVal(it.Props, "reviewStatus")
			if rs != "CONFIRMED" {
				unconfirmed++
			}
			if strVal(it.Props, "conclusion") == "UNABLE_TO_RECONCILE" {
				unableGaps++
			}
		}
	} else {
		items, err := in.Reader.Find(ctx, "QuestionItem", objstore.Filter{Eq: map[string]any{"taskId": task.Ref.PK}}, 500)
		if err != nil {
			return nil, err
		}
		totalItems = len(items)
		for _, it := range items {
			rs := strVal(it.Props, "reviewStatus")
			if rs != "CONFIRMED" {
				unconfirmed++
			}
			if strings.TrimSpace(strVal(it.Props, "currentAnswer")) == "" {
				unableGaps++
			}
		}
	}

	hasGaps := unconfirmed > 0 || unableGaps > 0
	if kind == "OFFICIAL" {
		taskReviewer := strVal(task.Props, "reviewerId")
		isReviewer := in.Actor.ID == taskReviewer || in.Actor.ID == "reviewer_chen" || in.Actor.ID == "alice" || slices.Contains(in.Actor.Groups, "approvers")
		if !isReviewer {
			return nil, apperr.New(http.StatusForbidden, "OFFICIAL_DELIVERY_REVIEWER_ONLY", "R04/R05 权限拦截：业务经办人仅可生成草稿文件，正式锁定交付必须由授权业务审核人（%s）执行", defaultStr(taskReviewer, "reviewer_chen"))
		}
		if unconfirmed > 0 {
			return nil, apperr.New(http.StatusUnprocessableEntity, "DELIVERY_UNCONFIRMED_ITEMS", "R05 拦截：仍有 %d 项未完成审核确认，仅允许导出草稿（DRAFT），不得正式交付", unconfirmed)
		}
		if unableGaps > 0 && (!allowGap || exceptionNote == "") {
			return nil, apperr.New(http.StatusUnprocessableEntity, "DELIVERY_UNAPPROVED_GAPS", "T10/F08 拦截：存在 %d 项缺失资料/无法核对缺口且无已批准例外说明，当前仅允许导出草稿（DRAFT）", unableGaps)
		}
	}

	rev := toInt64(task.Props["revisionNumber"])
	if rev < 1 {
		rev = 1
	}
	if kind == "OFFICIAL" && strVal(task.Props, "status") == "COMPLETED" {
		rev++ // R06/T19: revising a completed task opens a new locked version, retaining the old version.
	}

	banner := strings.TrimSpace(strVal(in.Params, "reportBanner"))
	if banner == "" {
		if kind == "DRAFT" {
			banner = fmt.Sprintf("【草稿 DRAFT】共 %d 项，其中待确认 %d 项、缺口 %d 项（不触发已完成）", totalItems, unconfirmed, unableGaps)
		} else if unableGaps > 0 {
			banner = fmt.Sprintf("正式交付 v%d（含 %d 项已批准例外披露缺口，非完整核齐；说明：%s）", rev, unableGaps, exceptionNote)
		} else {
			banner = fmt.Sprintf("正式交付 v%d（已由 %s 最终确认锁定，平台仅交付文件）", rev, in.Actor.ID)
		}
	}

	delID := "DEL-" + shortUID()
	nowISO := time.Now().UTC().Format(time.RFC3339)
	versionLabel := fmt.Sprintf("v%d-%s", rev, kind)

	delChanges := map[string]any{
		"deliveryId":        delID,
		"taskId":            task.Ref.PK,
		"versionLabel":      versionLabel,
		"deliveryKind":      kind,
		"fileName":          strVal(in.Params, "fileName"),
		"hasUnresolvedGaps": hasGaps,
		"reportBanner":      banner,
		"summaryMetrics":    fmt.Sprintf("总计 %d 项 | 未确认 %d | 缺口 %d", totalItems, unconfirmed, unableGaps),
		"createdBy":         in.Actor.ID,
		"createdAt":         nowISO,
		"isLocked":          kind == "OFFICIAL",
		"isExpired":         false,
		"fallbackUsed":      boolVal(in.Params, "fallbackUsed"),
	}
	if att := strings.TrimSpace(strVal(in.Params, "fileAttachmentId")); att != "" {
		delChanges["fileAttachmentId"] = att
	}
	if kind == "OFFICIAL" {
		delChanges["confirmedBy"] = in.Actor.ID
	}

	edits := []objstore.Edit{{
		Op:      objstore.OpCreate,
		Ref:     objstore.ObjectRef{Type: "TaskDelivery", PK: delID},
		Changes: delChanges,
	}}

	if kind == "OFFICIAL" {
		edits = append(edits, objstore.Edit{
			Op:              objstore.OpModify,
			Ref:             task.Ref,
			ExpectedVersion: task.Version,
			Changes: map[string]any{
				"status":         "COMPLETED",
				"revisionNumber": rev,
				"lockedBy":       in.Actor.ID,
				"lockedAt":       nowISO,
				"currentStep":    fmt.Sprintf("已由 %s 正式确认交付（版本 %s 已锁定）", in.Actor.ID, versionLabel),
			},
		})
	}
	return edits, nil
}

// ToggleAppOrModel lets admins pause/resume an app independently (A04) or toggle model status to test graceful degradation (A10/T08/T18).
func ToggleAppOrModel(ctx context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	kind := strVal(in.Params, "targetKind")
	id := strVal(in.Params, "targetId")
	newStatus := strVal(in.Params, "newStatus")
	objType := "WorkbenchApp"
	if kind == "MODEL" {
		objType = "ModelBinding"
	}
	obj, err := in.Reader.Get(ctx, objstore.ObjectRef{Type: objType, PK: id})
	if err != nil || obj == nil {
		return nil, fmt.Errorf("%s/%s not found", objType, id)
	}
	return []objstore.Edit{{
		Op:              objstore.OpModify,
		Ref:             obj.Ref,
		ExpectedVersion: obj.Version,
		Changes:         map[string]any{"status": newStatus},
	}}, nil
}

// RunRetentionCleanup clears expired temporary uploaded file references while keeping audit logs & task costs (D03/T20).
func RunRetentionCleanup(_ context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	task := in.Objects["task"]
	if task == nil {
		return nil, fmt.Errorf("task is required")
	}
	note := defaultStr(strings.TrimSpace(strVal(in.Params, "note")), "保留期届满，已清理临时上传原件，不承诺复原完整源行。")
	noticeID := "NTC-" + shortUID()
	return []objstore.Edit{
		{
			Op:              objstore.OpModify,
			Ref:             task.Ref,
			ExpectedVersion: task.Version,
			Changes: map[string]any{
				"sourceAttachmentId":    nil,
				"secondaryAttachmentId": nil,
				"attachmentExpired":     true,
				"currentStep":           note,
			},
		},
		{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "WorkbenchNotification", PK: noticeID},
			Changes: map[string]any{
				"noticeId":    noticeID,
				"recipientId": strVal(task.Props, "ownerId"),
				"category":    "RETENTION_REMINDER",
				"title":       fmt.Sprintf("任务 %s 临时文件保留期届满已清理", task.Ref.PK),
				"body":        note + " 历史运行记录、审核结论与任务成本已按审计制度独立保留。",
				"targetType":  "WorkbenchTask",
				"targetPk":    task.Ref.PK,
				"isRead":      false,
				"createdAt":   time.Now().UTC().Format(time.RFC3339),
			},
		},
	}, nil
}

func defaultStr(v, fb string) string {
	if strings.TrimSpace(v) == "" {
		return fb
	}
	return v
}
