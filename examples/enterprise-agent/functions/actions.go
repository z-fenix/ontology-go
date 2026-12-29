package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/acme/ontology/pkg/functionsdk"
)

func shortUID() string {
	return strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:8])
}

func defaultStr(v, fb string) string {
	if strings.TrimSpace(v) == "" {
		return fb
	}
	return v
}

func mapVal(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	sub, _ := m[key].(map[string]any)
	return sub
}

func createWorkbenchTask(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	app := req.Objects["app"]
	if app == nil {
		return nil, functionsdk.Reject("APP_REQUIRED", "app parameter is required")
	}
	title := strings.TrimSpace(functionsdk.StringVal(req.Params, "title"))
	if title == "" {
		return nil, functionsdk.Reject("TITLE_REQUIRED", "title is required")
	}
	ownerID := strings.TrimSpace(req.Actor.ID)
	if ownerID == "" {
		return nil, functionsdk.Forbidden("UNAUTHENTICATED", "authenticated actor is required to create a task")
	}

	category := functionsdk.StringVal(app.Props, "category")
	prefix := "TASK-FIN-"
	if category == "QUESTIONNAIRE" {
		prefix = "TASK-QST-"
	}
	taskID := prefix + shortUID()
	ruleID := functionsdk.StringVal(req.Params, "ruleId")
	ruleVer := int64(1)
	if ruleID != "" && req.Reader != nil {
		if rObj, err := req.Reader.Get(ctx, "ReconciliationRule", ruleID); err == nil && rObj != nil {
			ruleVer = functionsdk.Int64Val(rObj.Props, "versionNumber")
		}
	}
	tplID := functionsdk.StringVal(req.Params, "templateId")
	tplVer := int64(1)
	if tplID != "" && req.Reader != nil {
		if tObj, err := req.Reader.Get(ctx, "TemplateMapping", tplID); err == nil && tObj != nil {
			tplVer = functionsdk.Int64Val(tObj.Props, "versionNumber")
		}
	}

	dataLevel := functionsdk.StringVal(req.Params, "dataClassification")
	if dataLevel == "" {
		dataLevel = functionsdk.StringVal(app.Props, "dataClassification")
	}
	nowISO := time.Now().UTC().Format(time.RFC3339)
	expISO := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	reviewerID := strings.TrimSpace(functionsdk.StringVal(req.Params, "reviewerId"))

	runID := "RUN-" + shortUID()
	return []functionsdk.Edit{
		{
			Op:   functionsdk.OpCreate,
			Type: "WorkbenchTask",
			PK:   taskID,
			Changes: map[string]any{
				"taskId":             taskID,
				"title":              title,
				"appId":              app.PK,
				"taskType":           category,
				"status":             "DRAFT",
				"period":             functionsdk.StringVal(req.Params, "period"),
				"entityCode":         functionsdk.StringVal(req.Params, "entityCode"),
				"targetLang":         functionsdk.StringVal(req.Params, "targetLang"),
				"dataClassification": dataLevel,
				"department":         functionsdk.StringVal(req.Params, "department"),
				"ownerId":            ownerID,
				"reviewerId":         reviewerID,
				"ruleId":             ruleID,
				"ruleVersion":        ruleVer,
				"templateId":         tplID,
				"templateVersion":    tplVer,
				"modelBindingId":     functionsdk.StringVal(app.Props, "modelBindingId"),
				"kbIds":              functionsdk.StringVal(req.Params, "kbIds"),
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
			Op:   functionsdk.OpCreate,
			Type: "TaskRun",
			PK:   runID,
			Changes: map[string]any{
				"runId":        runID,
				"taskId":       taskID,
				"runNumber":    int64(1),
				"triggerKind":  "INITIAL_CREATE",
				"status":       "DRAFT",
				"ruleVersion":  ruleVer,
				"modelVersion": functionsdk.StringVal(app.Props, "modelBindingId"),
				"costCny":      0.0,
				"operatorId":   ownerID,
				"startedAt":    nowISO,
			},
		},
	}, nil
}

func copyWorkbenchTask(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	src := req.Objects["sourceTask"]
	if src == nil {
		return nil, functionsdk.Reject("SOURCE_TASK_REQUIRED", "sourceTask is required")
	}
	newTitle := strings.TrimSpace(functionsdk.StringVal(req.Params, "newTitle"))
	if newTitle == "" {
		newTitle = functionsdk.StringVal(src.Props, "title") + " (配置复制)"
	}
	newPeriod := strings.TrimSpace(functionsdk.StringVal(req.Params, "newPeriod"))
	if newPeriod == "" {
		newPeriod = functionsdk.StringVal(src.Props, "period")
	}

	// Re-verify rule version on copy (Q44/T09).
	ruleID := functionsdk.StringVal(src.Props, "ruleId")
	ruleVer := functionsdk.Int64Val(src.Props, "ruleVersion")
	if ruleID != "" && req.Reader != nil {
		rObj, err := req.Reader.Get(ctx, "ReconciliationRule", ruleID)
		if err != nil || rObj == nil {
			return nil, functionsdk.Reject("RULE_NOT_FOUND", "referenced rule %s no longer exists", ruleID)
		}
		if functionsdk.StringVal(rObj.Props, "status") != "PUBLISHED" {
			return nil, functionsdk.Reject("RULE_NOT_PUBLISHED", "rule %s is %s (must be PUBLISHED before copying)", ruleID, functionsdk.StringVal(rObj.Props, "status"))
		}
		ruleVer = functionsdk.Int64Val(rObj.Props, "versionNumber")
	}

	taskType := functionsdk.StringVal(src.Props, "taskType")
	prefix := "TASK-FIN-"
	if taskType == "QUESTIONNAIRE" {
		prefix = "TASK-QST-"
	}
	newID := prefix + shortUID()
	runID := "RUN-" + shortUID()
	nowISO := time.Now().UTC().Format(time.RFC3339)

	// Explicitly omit sourceAttachmentId, secondaryAttachmentId, lockedBy, lockedAt, answers, conclusions.
	return []functionsdk.Edit{
		{
			Op:   functionsdk.OpCreate,
			Type: "WorkbenchTask",
			PK:   newID,
			Changes: map[string]any{
				"taskId":             newID,
				"title":              newTitle,
				"appId":              functionsdk.StringVal(src.Props, "appId"),
				"taskType":           taskType,
				"status":             "DRAFT",
				"period":             newPeriod,
				"entityCode":         functionsdk.StringVal(src.Props, "entityCode"),
				"targetLang":         functionsdk.StringVal(src.Props, "targetLang"),
				"dataClassification": functionsdk.StringVal(src.Props, "dataClassification"),
				"department":         functionsdk.StringVal(src.Props, "department"),
				"ownerId":            req.Actor.ID,
				"reviewerId":         functionsdk.StringVal(src.Props, "reviewerId"),
				"ruleId":             ruleID,
				"ruleVersion":        ruleVer,
				"templateId":         functionsdk.StringVal(src.Props, "templateId"),
				"templateVersion":    functionsdk.Int64Val(src.Props, "templateVersion"),
				"modelBindingId":     functionsdk.StringVal(src.Props, "modelBindingId"),
				"kbIds":              functionsdk.StringVal(src.Props, "kbIds"),
				"sourceTaskId":       src.PK,
				"currentStep":        fmt.Sprintf("已从 %s 复制配置（未复制业务文件、历史答案与审核签名）", src.PK),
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
			Op:   functionsdk.OpCreate,
			Type: "TaskRun",
			PK:   runID,
			Changes: map[string]any{
				"runId":       runID,
				"taskId":      newID,
				"runNumber":   int64(1),
				"triggerKind": "CONFIG_COPY",
				"status":      "DRAFT",
				"ruleVersion": ruleVer,
				"costCny":     0.0,
				"operatorId":  req.Actor.ID,
				"startedAt":   nowISO,
			},
		},
	}, nil
}

func transitionTaskState(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	task := req.Objects["task"]
	if task == nil {
		return nil, functionsdk.Reject("TASK_REQUIRED", "task is required")
	}
	curStatus := functionsdk.StringVal(task.Props, "status")
	op := functionsdk.StringVal(req.Params, "operation")
	if curStatus == "CANCELLED" && op != "CANCEL" {
		return nil, functionsdk.Reject("TASK_CANCELLED", "任务 %s 已取消，迟到的运行结果或状态推进不得覆盖已取消状态（如需重新执行请复制配置新建）", task.PK)
	}
	if curStatus == "COMPLETED" && op != "RETRY" {
		return nil, functionsdk.Reject("TASK_COMPLETED", "任务 %s 已最终确认并锁定，不可直接修改状态（请通过正式交付发起修订新版）", task.PK)
	}

	changes := map[string]any{}
	var edits []functionsdk.Edit
	nowISO := time.Now().UTC().Format(time.RFC3339)

	costMap := mapVal(task.Props, "costSummary")
	runCount := functionsdk.Int64Val(costMap, "runCount")
	retryCount := functionsdk.Int64Val(costMap, "retryCount")
	totalCost := functionsdk.FloatVal(costMap, "totalCostCny")
	savedMin := functionsdk.Int64Val(costMap, "savedMinutes")
	if runCount < 1 {
		runCount = 1
	}

	switch op {
	case "QUEUE":
		changes["status"] = "QUEUED"
		changes["currentStep"] = "已通过提交校验，进入后台队列等待处理"
	case "START":
		changes["status"] = "RUNNING"
		changes["currentStep"] = defaultStr(functionsdk.StringVal(req.Params, "stepName"), "正在执行确定性规则计算")
	case "MARK_NEEDS_INPUT":
		changes["status"] = "NEEDS_INPUT"
		changes["currentStep"] = defaultStr(functionsdk.StringVal(req.Params, "stepName"), "待人工补充缺省文件、映射或未匹配项")
	case "READY_FOR_REVIEW":
		changes["status"] = "PENDING_REVIEW"
		changes["currentStep"] = defaultStr(functionsdk.StringVal(req.Params, "stepName"), "处理完成，等待授权审核人复核与最终确认")
	case "MARK_FAILED":
		changes["status"] = "FAILED"
		changes["currentStep"] = defaultStr(functionsdk.StringVal(req.Params, "stepName"), "规则/模型调用步骤异常")
		changes["failureReason"] = defaultStr(functionsdk.StringVal(req.Params, "failureReason"), "处理步骤异常中断")
		changes["recoveryHint"] = defaultStr(functionsdk.StringVal(req.Params, "recoveryHint"), "已保留前序成功项与运行记录，修正后点击重试重新排队")
		noticeID := "NTC-" + shortUID()
		edits = append(edits, functionsdk.Edit{
			Op:   functionsdk.OpCreate,
			Type: "WorkbenchNotification",
			PK:   noticeID,
			Changes: map[string]any{
				"noticeId":    noticeID,
				"recipientId": functionsdk.StringVal(task.Props, "ownerId"),
				"category":    "TASK_FAILED",
				"title":       fmt.Sprintf("任务 %s 处理失败，等待重试恢复", task.PK),
				"body":        fmt.Sprintf("失败原因：%s；恢复方式：%s", changes["failureReason"], changes["recoveryHint"]),
				"targetType":  "WorkbenchTask",
				"targetPk":    task.PK,
				"isRead":      false,
				"createdAt":   nowISO,
			},
		})
	case "RETRY":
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
		edits = append(edits, functionsdk.Edit{
			Op:   functionsdk.OpCreate,
			Type: "TaskRun",
			PK:   runID,
			Changes: map[string]any{
				"runId":        runID,
				"taskId":       task.PK,
				"runNumber":    runCount,
				"triggerKind":  "RETRY",
				"status":       "QUEUED",
				"ruleVersion":  functionsdk.Int64Val(task.Props, "ruleVersion"),
				"modelVersion": functionsdk.StringVal(task.Props, "modelBindingId"),
				"costCny":      retryCost,
				"operatorId":   req.Actor.ID,
				"startedAt":    nowISO,
			},
		})
	case "CANCEL":
		changes["status"] = "CANCELLED"
		changes["currentStep"] = "用户已终止运行（迟到运行结果不得覆盖）"
	default:
		return nil, functionsdk.Reject("UNSUPPORTED_OPERATION", "unsupported operation %q", op)
	}

	out := append([]functionsdk.Edit{{
		Op:              functionsdk.OpModify,
		Type:            task.Type,
		PK:              task.PK,
		ExpectedVersion: functionsdk.Ptr(task.Version),
		Changes:         changes,
	}}, edits...)
	return out, nil
}

func reviewReconciliationItem(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	item := req.Objects["item"]
	if item == nil {
		return nil, functionsdk.Reject("ITEM_REQUIRED", "item is required")
	}
	decision := functionsdk.StringVal(req.Params, "decision")
	note := strings.TrimSpace(functionsdk.StringVal(req.Params, "dispositionNote"))
	changes := map[string]any{
		"reviewStatus":    decision,
		"reviewerId":      req.Actor.ID,
		"dispositionNote": note,
	}
	edits := []functionsdk.Edit{{
		Op:              functionsdk.OpModify,
		Type:            item.Type,
		PK:              item.PK,
		ExpectedVersion: functionsdk.Ptr(item.Version),
		Changes:         changes,
	}}
	if decision == "RETURNED" {
		recipient := ""
		taskID := functionsdk.StringVal(item.Props, "taskId")
		if taskID != "" && req.Reader != nil {
			if taskObj, err := req.Reader.Get(ctx, "WorkbenchTask", taskID); err == nil && taskObj != nil {
				recipient = functionsdk.StringVal(taskObj.Props, "ownerId")
			}
		}
		if recipient != "" {
			noticeID := "NTC-" + shortUID()
			edits = append(edits, functionsdk.Edit{
				Op:   functionsdk.OpCreate,
				Type: "WorkbenchNotification",
				PK:   noticeID,
				Changes: map[string]any{
					"noticeId":    noticeID,
					"recipientId": recipient,
					"category":    "RETURNED",
					"title":       fmt.Sprintf("批号 %s 核对项已被审核退回补资料", functionsdk.StringVal(item.Props, "batchNo")),
					"body":        fmt.Sprintf("审核人 %s 退回意见：%s", req.Actor.ID, note),
					"targetType":  "ReconciliationItem",
					"targetPk":    item.PK,
					"isRead":      false,
					"createdAt":   time.Now().UTC().Format(time.RFC3339),
				},
			})
		}
	}
	return edits, nil
}

func batchConfirmItems(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	task := req.Objects["task"]
	if task == nil {
		return nil, functionsdk.Reject("TASK_REQUIRED", "task is required")
	}
	rawIDs := strings.Split(functionsdk.StringVal(req.Params, "itemIds"), ",")
	note := defaultStr(strings.TrimSpace(functionsdk.StringVal(req.Params, "note")), "批量确认符合规则的标准一致项")
	taskType := functionsdk.StringVal(task.Props, "taskType")

	var edits []functionsdk.Edit
	var rejected []string

	for _, raw := range rawIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if taskType == "FINANCE_RECON" {
			obj, err := req.Reader.Get(ctx, "ReconciliationItem", id)
			if err != nil || obj == nil {
				rejected = append(rejected, id+"(不存在)")
				continue
			}
			if functionsdk.StringVal(obj.Props, "taskId") != task.PK {
				rejected = append(rejected, id+"(非当前任务)")
				continue
			}
			conc := functionsdk.StringVal(obj.Props, "conclusion")
			if conc != "MATCHED" {
				rejected = append(rejected, fmt.Sprintf("%s(%s不可批量确认)", functionsdk.StringVal(obj.Props, "batchNo"), conc))
				continue
			}
			edits = append(edits, functionsdk.Edit{
				Op:              functionsdk.OpModify,
				Type:            obj.Type,
				PK:              obj.PK,
				ExpectedVersion: functionsdk.Ptr(obj.Version),
				Changes: map[string]any{
					"reviewStatus":    "CONFIRMED",
					"reviewerId":      req.Actor.ID,
					"dispositionNote": note,
				},
			})
		} else {
			obj, err := req.Reader.Get(ctx, "QuestionItem", id)
			if err != nil || obj == nil {
				rejected = append(rejected, id+"(不存在)")
				continue
			}
			if functionsdk.StringVal(obj.Props, "taskId") != task.PK {
				rejected = append(rejected, id+"(非当前任务)")
				continue
			}
			ms := functionsdk.StringVal(obj.Props, "matchStatus")
			blocked := functionsdk.BoolVal(obj.Props, "hasFormula") ||
				functionsdk.BoolVal(obj.Props, "isProtected") ||
				functionsdk.BoolVal(obj.Props, "isMerged") ||
				strings.TrimSpace(functionsdk.StringVal(obj.Props, "existingCellValue")) != ""
			if ms != "AUTO_FILLED" || blocked {
				rejected = append(rejected, fmt.Sprintf("%s(%s不可批量确认)", functionsdk.StringVal(obj.Props, "questionNo"), ms))
				continue
			}
			edits = append(edits, functionsdk.Edit{
				Op:              functionsdk.OpModify,
				Type:            obj.Type,
				PK:              obj.PK,
				ExpectedVersion: functionsdk.Ptr(obj.Version),
				Changes: map[string]any{
					"reviewStatus": "CONFIRMED",
					"reviewerId":   req.Actor.ID,
				},
			})
		}
	}

	if len(edits) == 0 {
		return nil, functionsdk.Reject("BATCH_CONFIRM_INELIGIBLE", "R01 资格校验拦截：所选记录中无符合批量确认条件的标准一致项（已排除：%s）", strings.Join(rejected, "、"))
	}
	return edits, nil
}

func reviewQuestionItem(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	item := req.Objects["item"]
	if item == nil {
		return nil, functionsdk.Reject("ITEM_REQUIRED", "item is required")
	}
	decision := functionsdk.StringVal(req.Params, "decision")
	newAns := functionsdk.StringVal(req.Params, "newAnswer")
	reason := strings.TrimSpace(functionsdk.StringVal(req.Params, "editReason"))

	changes := map[string]any{
		"reviewStatus": decision,
	}
	if decision == "CONFIRMED" || decision == "RETURNED" {
		changes["reviewerId"] = req.Actor.ID
	}
	if decision == "MODIFIED" {
		if strings.TrimSpace(newAns) == "" {
			return nil, functionsdk.Reject("ANSWER_REQUIRED", "人工修订必须提供新答案内容")
		}
		changes["currentAnswer"] = newAns
		changes["editedBy"] = req.Actor.ID
		changes["editReason"] = defaultStr(reason, "经办人依据最新业务口径修订草稿")
	} else if strings.TrimSpace(newAns) != "" {
		changes["currentAnswer"] = newAns
	}
	if reason != "" && decision != "MODIFIED" {
		changes["editReason"] = reason
	}

	edits := []functionsdk.Edit{{
		Op:              functionsdk.OpModify,
		Type:            item.Type,
		PK:              item.PK,
		ExpectedVersion: functionsdk.Ptr(item.Version),
		Changes:         changes,
	}}

	if functionsdk.BoolVal(req.Params, "submitKnowledgeRequest") {
		propID := "PROP-" + shortUID()
		lang := strings.ToLower(functionsdk.StringVal(item.Props, "targetLang"))
		finalAns := defaultStr(newAns, functionsdk.StringVal(item.Props, "currentAnswer"))
		pZh, pEn := "", ""
		if lang == "en" {
			pEn = finalAns
		} else {
			pZh = finalAns
		}
		edits = append(edits, functionsdk.Edit{
			Op:   functionsdk.OpCreate,
			Type: "KnowledgeProposal",
			PK:   propID,
			Changes: map[string]any{
				"proposalId":       propID,
				"proposalKind":     "IMPROVEMENT_FEEDBACK",
				"kbId":             "KB-ENT-01",
				"targetEntryId":    functionsdk.StringVal(item.Props, "matchedEntryId"),
				"sourceTaskId":     functionsdk.StringVal(item.Props, "taskId"),
				"sourceItemId":     item.PK,
				"standardQuestion": functionsdk.StringVal(item.Props, "questionText"),
				"entityCode":       functionsdk.StringVal(item.Props, "entityCode"),
				"proposedZh":       pZh,
				"proposedEn":       pEn,
				"sourceSummary":    defaultStr(reason, "源自客户问卷人工修改建议（待业务审核）"),
				"effectiveFrom":    time.Now().UTC().Format("2006-01-02"),
				"effectiveTo":      time.Now().UTC().AddDate(1, 0, 0).Format("2006-01-02"),
				"proposerId":       req.Actor.ID,
				"status":           "PENDING_APPROVAL",
				"createdAt":        time.Now().UTC().Format(time.RFC3339),
			},
		})
	}
	return edits, nil
}

func assignQuestionCollaboration(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	item := req.Objects["item"]
	if item == nil {
		return nil, functionsdk.Reject("ITEM_REQUIRED", "item is required")
	}
	assignee := strings.TrimSpace(functionsdk.StringVal(req.Params, "assigneeId"))
	dept := strings.TrimSpace(functionsdk.StringVal(req.Params, "assigneeDept"))
	preview := strings.TrimSpace(functionsdk.StringVal(req.Params, "sharedPreview"))
	if assignee == "" {
		return nil, functionsdk.Reject("ASSIGNEE_REQUIRED", "assigneeId is required")
	}

	collabID := "COLLAB-" + shortUID()
	noticeID := "NTC-" + shortUID()
	nowISO := time.Now().UTC().Format(time.RFC3339)

	return []functionsdk.Edit{
		{
			Op:              functionsdk.OpModify,
			Type:            item.Type,
			PK:              item.PK,
			ExpectedVersion: functionsdk.Ptr(item.Version),
			Changes: map[string]any{
				"assignedCollaboratorId": assignee,
				"reviewStatus":           "COLLABORATING",
			},
		},
		{
			Op:   functionsdk.OpCreate,
			Type: "CollaborationRequest",
			PK:   collabID,
			Changes: map[string]any{
				"collabId":        collabID,
				"taskId":          functionsdk.StringVal(item.Props, "taskId"),
				"questionItemId":  item.PK,
				"questionNo":      functionsdk.StringVal(item.Props, "questionNo"),
				"questionSummary": functionsdk.StringVal(item.Props, "questionText"),
				"sharedPreview":   preview,
				"requesterId":     req.Actor.ID,
				"assigneeId":      assignee,
				"assigneeDept":    dept,
				"status":          "OPEN",
				"createdAt":       nowISO,
				"updatedAt":       nowISO,
			},
		},
		{
			Op:   functionsdk.OpCreate,
			Type: "WorkbenchNotification",
			PK:   noticeID,
			Changes: map[string]any{
				"noticeId":    noticeID,
				"recipientId": assignee,
				"category":    "COLLAB_ASSIGNED",
				"title":       fmt.Sprintf("收到单题协作分派：%s", functionsdk.StringVal(item.Props, "questionNo")),
				"body":        fmt.Sprintf("经办人 %s 向您分派了一道待补充问题（仅开放该题与必要上下文）。", req.Actor.ID),
				"targetType":  "CollaborationRequest",
				"targetPk":    collabID,
				"isRead":      false,
				"createdAt":   nowISO,
			},
		},
	}, nil
}

func submitCollaborationReply(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	collab := req.Objects["collab"]
	if collab == nil {
		return nil, functionsdk.Reject("COLLAB_REQUIRED", "collab is required")
	}
	decision := functionsdk.StringVal(req.Params, "decision")
	reply := strings.TrimSpace(functionsdk.StringVal(req.Params, "replyText"))
	evidence := strings.TrimSpace(functionsdk.StringVal(req.Params, "evidenceNote"))
	retReason := strings.TrimSpace(functionsdk.StringVal(req.Params, "returnReason"))
	nowISO := time.Now().UTC().Format(time.RFC3339)

	if decision == "ANSWERED" && reply == "" {
		return nil, functionsdk.Reject("REPLY_REQUIRED", "提交协作答复必须填写答复内容")
	}
	if decision == "RETURNED" && retReason == "" {
		return nil, functionsdk.Reject("RETURN_REASON_REQUIRED", "退回协作事项必须说明原因")
	}

	edits := []functionsdk.Edit{{
		Op:              functionsdk.OpModify,
		Type:            collab.Type,
		PK:              collab.PK,
		ExpectedVersion: functionsdk.Ptr(collab.Version),
		Changes: map[string]any{
			"status":       decision,
			"replyText":    reply,
			"evidenceNote": evidence,
			"returnReason": retReason,
			"updatedAt":    nowISO,
		},
	}}

	qID := functionsdk.StringVal(collab.Props, "questionItemId")
	entityCode := "MEIJIA_MED"
	if qObj, err := req.Reader.Get(ctx, "QuestionItem", qID); err == nil && qObj != nil {
		if ec := functionsdk.StringVal(qObj.Props, "entityCode"); ec != "" {
			entityCode = ec
		}
		qChanges := map[string]any{
			"collaboratorReply":    reply,
			"collaboratorEvidence": evidence,
		}
		if decision == "ANSWERED" {
			qChanges["currentAnswer"] = reply
			qChanges["reviewStatus"] = "PENDING"
			qChanges["sourceCitation"] = fmt.Sprintf("跨部门协作答复（%s/%s）：%s", req.Actor.ID, functionsdk.StringVal(collab.Props, "assigneeDept"), evidence)
		} else {
			qChanges["reviewStatus"] = "RETURNED"
			qChanges["editReason"] = "协作退回：" + retReason
		}
		edits = append(edits, functionsdk.Edit{
			Op:              functionsdk.OpModify,
			Type:            qObj.Type,
			PK:              qObj.PK,
			ExpectedVersion: functionsdk.Ptr(qObj.Version),
			Changes:         qChanges,
		})
	}

	noticeID := "NTC-" + shortUID()
	edits = append(edits, functionsdk.Edit{
		Op:   functionsdk.OpCreate,
		Type: "WorkbenchNotification",
		PK:   noticeID,
		Changes: map[string]any{
			"noticeId":    noticeID,
			"recipientId": functionsdk.StringVal(collab.Props, "requesterId"),
			"category":    "TASK_DONE",
			"title":       fmt.Sprintf("协作事项 %s 已%s", functionsdk.StringVal(collab.Props, "questionNo"), map[string]string{"ANSWERED": "答复待审核", "RETURNED": "退回"}[decision]),
			"body":        fmt.Sprintf("协作人 %s 已提交处理结果，请返回任务审核确认。", req.Actor.ID),
			"targetType":  "QuestionItem",
			"targetPk":    qID,
			"isRead":      false,
			"createdAt":   nowISO,
		},
	})

	if decision == "ANSWERED" && functionsdk.BoolVal(req.Params, "proposeKnowledge") {
		propID := "PROP-" + shortUID()
		edits = append(edits, functionsdk.Edit{
			Op:   functionsdk.OpCreate,
			Type: "KnowledgeProposal",
			PK:   propID,
			Changes: map[string]any{
				"proposalId":       propID,
				"proposalKind":     "NEW_KNOWLEDGE",
				"kbId":             "KB-ENT-01",
				"sourceTaskId":     functionsdk.StringVal(collab.Props, "taskId"),
				"sourceItemId":     qID,
				"standardQuestion": functionsdk.StringVal(collab.Props, "questionSummary"),
				"entityCode":       entityCode,
				"proposedZh":       reply,
				"proposedEn":       reply,
				"sourceSummary":    defaultStr(evidence, "协作部门提交的标准口径申请"),
				"effectiveFrom":    time.Now().UTC().Format("2006-01-02"),
				"effectiveTo":      time.Now().UTC().AddDate(1, 0, 0).Format("2006-01-02"),
				"proposerId":       req.Actor.ID,
				"status":           "PENDING_APPROVAL",
				"createdAt":        nowISO,
			},
		})
	}
	return edits, nil
}

func reviewKnowledgeProposal(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	prop := req.Objects["proposal"]
	if prop == nil {
		return nil, functionsdk.Reject("PROPOSAL_REQUIRED", "proposal is required")
	}
	decision := functionsdk.StringVal(req.Params, "decision")
	comment := strings.TrimSpace(functionsdk.StringVal(req.Params, "reviewComment"))
	// P01 strict separation of duties — zero hardcoded actor exemptions.
	if functionsdk.StringVal(prop.Props, "proposerId") == req.Actor.ID {
		return nil, functionsdk.Forbidden("SELF_APPROVAL_FORBIDDEN", "P01 独立审核限制：提报人 %s 不得替自己完成知识发布审批", req.Actor.ID)
	}

	edits := []functionsdk.Edit{{
		Op:              functionsdk.OpModify,
		Type:            prop.Type,
		PK:              prop.PK,
		ExpectedVersion: functionsdk.Ptr(prop.Version),
		Changes: map[string]any{
			"status":        decision,
			"reviewerId":    req.Actor.ID,
			"reviewComment": comment,
		},
	}}

	if decision == "APPROVED" {
		targetID := functionsdk.StringVal(prop.Props, "targetEntryId")
		newVer := int64(1)
		var prevEntry *functionsdk.Object
		if targetID != "" && req.Reader != nil {
			if prev, err := req.Reader.Get(ctx, "KnowledgeEntry", targetID); err == nil && prev != nil {
				prevEntry = prev
				newVer = functionsdk.Int64Val(prev.Props, "versionNumber") + 1
				edits = append(edits, functionsdk.Edit{
					Op:              functionsdk.OpModify,
					Type:            prev.Type,
					PK:              prev.PK,
					ExpectedVersion: functionsdk.Ptr(prev.Version),
					Changes:         map[string]any{"status": "RETIRED"},
				})
			}
		}
		newEntryID := "KE-" + shortUID()
		zh := functionsdk.StringVal(prop.Props, "proposedZh")
		en := functionsdk.StringVal(prop.Props, "proposedEn")
		if prevEntry != nil {
			if zh == "" {
				zh = functionsdk.StringVal(prevEntry.Props, "approvedZh")
			}
			if en == "" {
				en = functionsdk.StringVal(prevEntry.Props, "approvedEn")
			}
		}
		edits = append(edits, functionsdk.Edit{
			Op:   functionsdk.OpCreate,
			Type: "KnowledgeEntry",
			PK:   newEntryID,
			Changes: map[string]any{
				"entryId":          newEntryID,
				"kbId":             defaultStr(functionsdk.StringVal(prop.Props, "kbId"), "KB-ENT-01"),
				"standardQuestion": functionsdk.StringVal(prop.Props, "standardQuestion"),
				"entityCode":       functionsdk.StringVal(prop.Props, "entityCode"),
				"productScope":     "ALL",
				"approvedZh":       zh,
				"approvedEn":       en,
				"sourceSummary":    defaultStr(functionsdk.StringVal(prop.Props, "sourceSummary"), "经业务审批发布的标准口径"),
				"ownerDept":        "业务审核组",
				"maintainerId":     functionsdk.StringVal(prop.Props, "proposerId"),
				"reviewerId":       req.Actor.ID,
				"visibleScope":     "全员可引用（原件受控）",
				"allowExternal":    true,
				"effectiveFrom":    defaultStr(functionsdk.StringVal(prop.Props, "effectiveFrom"), time.Now().UTC().Format("2006-01-02")),
				"effectiveTo":      defaultStr(functionsdk.StringVal(prop.Props, "effectiveTo"), time.Now().UTC().AddDate(1, 0, 0).Format("2006-01-02")),
				"status":           "PUBLISHED",
				"versionNumber":    newVer,
				"previousEntryId":  targetID,
				"updateReason":     comment,
			},
		})
	}
	return edits, nil
}

func impactRecheckTask(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	task := req.Objects["task"]
	if task == nil {
		return nil, functionsdk.Reject("TASK_REQUIRED", "task is required")
	}
	trigger := functionsdk.StringVal(req.Params, "triggerKind")
	changedEntry := strings.TrimSpace(functionsdk.StringVal(req.Params, "changedEntryId"))
	newRuleID := strings.TrimSpace(functionsdk.StringVal(req.Params, "newRuleId"))
	forceAll := functionsdk.BoolVal(req.Params, "forceExpandAll")
	taskType := functionsdk.StringVal(task.Props, "taskType")

	var edits []functionsdk.Edit
	invalidated, preserved := 0, 0

	if taskType == "QUESTIONNAIRE" {
		items, err := req.Reader.Find(ctx, "QuestionItem", map[string]any{"taskId": task.PK}, 0)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			cited := functionsdk.StringVal(it.Props, "matchedEntryId")
			affected := forceAll || trigger == "FILE_REPLACED" || (changedEntry != "" && cited == changedEntry)
			if affected {
				invalidated++
				edits = append(edits, functionsdk.Edit{
					Op:              functionsdk.OpModify,
					Type:            it.Type,
					PK:              it.PK,
					ExpectedVersion: functionsdk.Ptr(it.Version),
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
		items, err := req.Reader.Find(ctx, "ReconciliationItem", map[string]any{"taskId": task.PK}, 0)
		if err != nil {
			return nil, err
		}
		var newRule *functionsdk.Object
		if newRuleID != "" {
			newRule, _ = req.Reader.Get(ctx, "ReconciliationRule", newRuleID)
		}
		for _, it := range items {
			affected := forceAll || trigger == "FILE_REPLACED"
			if !affected && trigger == "RULE_CHANGED" && newRule != nil {
				inLines := functionsdk.Int64Val(it.Props, "inboundLineCount")
				diff := functionsdk.FloatVal(it.Props, "diffQty")
				if inLines > 1 || diff != 0 {
					affected = true
				}
			}
			if affected {
				invalidated++
				ch := map[string]any{"reviewStatus": "NEEDS_RECHECK"}
				if newRule != nil {
					ch["ruleVersion"] = functionsdk.Int64Val(newRule.Props, "versionNumber")
				}
				edits = append(edits, functionsdk.Edit{
					Op:              functionsdk.OpModify,
					Type:            it.Type,
					PK:              it.PK,
					ExpectedVersion: functionsdk.Ptr(it.Version),
					Changes:         ch,
				})
			} else {
				preserved++
			}
		}
		if newRule != nil {
			edits = append(edits, functionsdk.Edit{
				Op:              functionsdk.OpModify,
				Type:            task.Type,
				PK:              task.PK,
				ExpectedVersion: functionsdk.Ptr(task.Version),
				Changes: map[string]any{
					"ruleId":      newRule.PK,
					"ruleVersion": functionsdk.Int64Val(newRule.Props, "versionNumber"),
					"status":      "PENDING_REVIEW",
					"currentStep": fmt.Sprintf("规则已切换至 %s v%d：失效重核 %d 项，保留 %d 项", newRule.PK, functionsdk.Int64Val(newRule.Props, "versionNumber"), invalidated, preserved),
				},
			})
			return edits, nil
		}
	}

	edits = append(edits, functionsdk.Edit{
		Op:              functionsdk.OpModify,
		Type:            task.Type,
		PK:              task.PK,
		ExpectedVersion: functionsdk.Ptr(task.Version),
		Changes: map[string]any{
			"status":      "PENDING_REVIEW",
			"currentStep": fmt.Sprintf("局部重跑完成（%s）：需重新确认 %d 项，保留已审 %d 项", trigger, invalidated, preserved),
		},
	})
	return edits, nil
}

func finalizeTaskDelivery(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	task := req.Objects["task"]
	if task == nil {
		return nil, functionsdk.Reject("TASK_REQUIRED", "task is required")
	}
	kind := functionsdk.StringVal(req.Params, "deliveryKind")
	allowGap := functionsdk.BoolVal(req.Params, "allowGapException")
	exceptionNote := strings.TrimSpace(functionsdk.StringVal(req.Params, "exceptionNote"))
	taskType := functionsdk.StringVal(task.Props, "taskType")

	unconfirmed, unableGaps, totalItems := 0, 0, 0

	if taskType == "FINANCE_RECON" {
		items, err := req.Reader.Find(ctx, "ReconciliationItem", map[string]any{"taskId": task.PK}, 0)
		if err != nil {
			return nil, err
		}
		totalItems = len(items)
		for _, it := range items {
			if functionsdk.StringVal(it.Props, "reviewStatus") != "CONFIRMED" {
				unconfirmed++
			}
			if functionsdk.StringVal(it.Props, "conclusion") == "UNABLE_TO_RECONCILE" {
				unableGaps++
			}
		}
	} else {
		items, err := req.Reader.Find(ctx, "QuestionItem", map[string]any{"taskId": task.PK}, 0)
		if err != nil {
			return nil, err
		}
		totalItems = len(items)
		for _, it := range items {
			if functionsdk.StringVal(it.Props, "reviewStatus") != "CONFIRMED" {
				unconfirmed++
			}
			if strings.TrimSpace(functionsdk.StringVal(it.Props, "currentAnswer")) == "" {
				unableGaps++
			}
		}
	}

	hasGaps := unconfirmed > 0 || unableGaps > 0
	if kind == "OFFICIAL" {
		taskReviewer := functionsdk.StringVal(task.Props, "reviewerId")
		// Policy-driven reviewer gate: must match assigned task reviewer OR hold "approvers" group (no hardcoded usernames).
		isReviewer := (taskReviewer != "" && req.Actor.ID == taskReviewer) || req.Actor.HasGroup("approvers")
		if !isReviewer {
			return nil, functionsdk.Forbidden("OFFICIAL_DELIVERY_REVIEWER_ONLY", "R04/R05 权限拦截：业务经办人仅可生成草稿文件，正式锁定交付必须由授权业务审核人（%s 或 approvers 角色组）执行", defaultStr(taskReviewer, "授权审核人"))
		}
		if unconfirmed > 0 {
			return nil, functionsdk.Reject("DELIVERY_UNCONFIRMED_ITEMS", "R05 拦截：仍有 %d 项未完成审核确认，仅允许导出草稿（DRAFT），不得正式交付", unconfirmed)
		}
		if unableGaps > 0 && (!allowGap || exceptionNote == "") {
			return nil, functionsdk.Reject("DELIVERY_UNAPPROVED_GAPS", "T10/F08 拦截：存在 %d 项缺失资料/无法核对缺口且无已批准例外说明，当前仅允许导出草稿（DRAFT）", unableGaps)
		}
	}

	rev := functionsdk.Int64Val(task.Props, "revisionNumber")
	if rev < 1 {
		rev = 1
	}
	if kind == "OFFICIAL" && functionsdk.StringVal(task.Props, "status") == "COMPLETED" {
		rev++
	}

	banner := strings.TrimSpace(functionsdk.StringVal(req.Params, "reportBanner"))
	if banner == "" {
		if kind == "DRAFT" {
			banner = fmt.Sprintf("【草稿 DRAFT】共 %d 项，其中待确认 %d 项、缺口 %d 项（不触发已完成）", totalItems, unconfirmed, unableGaps)
		} else if unableGaps > 0 {
			banner = fmt.Sprintf("正式交付 v%d（含 %d 项已批准例外披露缺口，非完整核齐；说明：%s）", rev, unableGaps, exceptionNote)
		} else {
			banner = fmt.Sprintf("正式交付 v%d（已由 %s 最终确认锁定，平台仅交付文件）", rev, req.Actor.ID)
		}
	}

	delID := "DEL-" + shortUID()
	nowISO := time.Now().UTC().Format(time.RFC3339)
	versionLabel := fmt.Sprintf("v%d-%s", rev, kind)

	delChanges := map[string]any{
		"deliveryId":        delID,
		"taskId":            task.PK,
		"versionLabel":      versionLabel,
		"deliveryKind":      kind,
		"fileName":          functionsdk.StringVal(req.Params, "fileName"),
		"hasUnresolvedGaps": hasGaps,
		"reportBanner":      banner,
		"summaryMetrics":    fmt.Sprintf("总计 %d 项 | 未确认 %d | 缺口 %d", totalItems, unconfirmed, unableGaps),
		"createdBy":         req.Actor.ID,
		"createdAt":         nowISO,
		"isLocked":          kind == "OFFICIAL",
		"isExpired":         false,
		"fallbackUsed":      functionsdk.BoolVal(req.Params, "fallbackUsed"),
	}
	if att := strings.TrimSpace(functionsdk.StringVal(req.Params, "fileAttachmentId")); att != "" {
		delChanges["fileAttachmentId"] = att
	}
	if kind == "OFFICIAL" {
		delChanges["confirmedBy"] = req.Actor.ID
	}

	edits := []functionsdk.Edit{{
		Op:      functionsdk.OpCreate,
		Type:    "TaskDelivery",
		PK:      delID,
		Changes: delChanges,
	}}

	if kind == "OFFICIAL" {
		edits = append(edits, functionsdk.Edit{
			Op:              functionsdk.OpModify,
			Type:            task.Type,
			PK:              task.PK,
			ExpectedVersion: functionsdk.Ptr(task.Version),
			Changes: map[string]any{
				"status":         "COMPLETED",
				"revisionNumber": rev,
				"lockedBy":       req.Actor.ID,
				"lockedAt":       nowISO,
				"currentStep":    fmt.Sprintf("已由 %s 正式确认交付（版本 %s 已锁定）", req.Actor.ID, versionLabel),
			},
		})
	}
	return edits, nil
}

func toggleAppOrModel(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	kind := functionsdk.StringVal(req.Params, "targetKind")
	id := functionsdk.StringVal(req.Params, "targetId")
	newStatus := functionsdk.StringVal(req.Params, "newStatus")
	objType := "WorkbenchApp"
	if kind == "MODEL" {
		objType = "ModelBinding"
	}
	obj, err := req.Reader.Get(ctx, objType, id)
	if err != nil || obj == nil {
		return nil, functionsdk.Reject("OBJECT_NOT_FOUND", "%s/%s not found", objType, id)
	}
	return []functionsdk.Edit{{
		Op:              functionsdk.OpModify,
		Type:            obj.Type,
		PK:              obj.PK,
		ExpectedVersion: functionsdk.Ptr(obj.Version),
		Changes:         map[string]any{"status": newStatus},
	}}, nil
}

func runRetentionCleanup(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	task := req.Objects["task"]
	if task == nil {
		return nil, functionsdk.Reject("TASK_REQUIRED", "task is required")
	}
	note := defaultStr(strings.TrimSpace(functionsdk.StringVal(req.Params, "note")), "保留期届满，已清理临时上传原件，不承诺复原完整源行。")
	noticeID := "NTC-" + shortUID()
	return []functionsdk.Edit{
		{
			Op:              functionsdk.OpModify,
			Type:            task.Type,
			PK:              task.PK,
			ExpectedVersion: functionsdk.Ptr(task.Version),
			Changes: map[string]any{
				"sourceAttachmentId":    nil,
				"secondaryAttachmentId": nil,
				"attachmentExpired":     true,
				"currentStep":           note,
			},
		},
		{
			Op:   functionsdk.OpCreate,
			Type: "WorkbenchNotification",
			PK:   noticeID,
			Changes: map[string]any{
				"noticeId":    noticeID,
				"recipientId": functionsdk.StringVal(task.Props, "ownerId"),
				"category":    "RETENTION_REMINDER",
				"title":       fmt.Sprintf("任务 %s 临时文件保留期届满已清理", task.PK),
				"body":        note + " 历史运行记录、审核结论与任务成本已按审计制度独立保留。",
				"targetType":  "WorkbenchTask",
				"targetPk":    task.PK,
				"isRead":      false,
				"createdAt":   time.Now().UTC().Format(time.RFC3339),
			},
		},
	}, nil
}

type reconUpsertPayload struct {
	ItemID               string         `json:"itemId"`
	Period               string         `json:"period"`
	Workshop             string         `json:"workshop"`
	ProductCode          string         `json:"productCode"`
	BatchNo              string         `json:"batchNo"`
	InboundQty           *float64       `json:"inboundQty"`
	InboundUnit          string         `json:"inboundUnit"`
	ConsumptionQty       *float64       `json:"consumptionQty"`
	ConsumptionUnit      string         `json:"consumptionUnit"`
	DiffQty              *float64       `json:"diffQty"`
	Conclusion           string         `json:"conclusion"`
	ReasonDetail         string         `json:"reasonDetail"`
	RuleVersion          int64          `json:"ruleVersion"`
	InboundLineCount     int64          `json:"inboundLineCount"`
	ConsumptionLineCount int64          `json:"consumptionLineCount"`
	SourceTrace          map[string]any `json:"sourceTrace"`
}

func upsertReconciliationItems(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	task := req.Objects["task"]
	if task == nil {
		return nil, functionsdk.Reject("TASK_REQUIRED", "task is required")
	}
	raw := strings.TrimSpace(functionsdk.StringVal(req.Params, "itemsJson"))
	var items []reconUpsertPayload
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, functionsdk.Reject("INVALID_ITEMS_JSON", "itemsJson must be valid JSON array: %v", err)
	}
	existing := map[string]*functionsdk.Object{}
	if req.Reader != nil {
		rows, err := req.Reader.Find(ctx, "ReconciliationItem", map[string]any{"taskId": task.PK}, 0)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			existing[r.PK] = r
		}
	}

	edits := make([]functionsdk.Edit, 0, len(items)+1)
	for _, it := range items {
		if strings.TrimSpace(it.ItemID) == "" {
			continue
		}
		changes := map[string]any{
			"itemId":               it.ItemID,
			"taskId":               task.PK,
			"period":               it.Period,
			"workshop":             it.Workshop,
			"productCode":          it.ProductCode,
			"batchNo":              it.BatchNo,
			"inboundQty":           it.InboundQty,
			"inboundUnit":          it.InboundUnit,
			"consumptionQty":       it.ConsumptionQty,
			"consumptionUnit":      it.ConsumptionUnit,
			"diffQty":              it.DiffQty,
			"conclusion":           it.Conclusion,
			"reasonDetail":         it.ReasonDetail,
			"ruleVersion":          it.RuleVersion,
			"inboundLineCount":     it.InboundLineCount,
			"consumptionLineCount": it.ConsumptionLineCount,
			"sourceTrace":          it.SourceTrace,
		}
		if prev := existing[it.ItemID]; prev != nil {
			edits = append(edits, functionsdk.Edit{
				Op:              functionsdk.OpModify,
				Type:            "ReconciliationItem",
				PK:              it.ItemID,
				ExpectedVersion: functionsdk.Ptr(prev.Version),
				Changes:         changes,
			})
		} else {
			changes["reviewStatus"] = "PENDING"
			changes["reviewerId"] = ""
			changes["dispositionNote"] = ""
			edits = append(edits, functionsdk.Edit{
				Op:      functionsdk.OpCreate,
				Type:    "ReconciliationItem",
				PK:      it.ItemID,
				Changes: changes,
			})
		}
	}

	step := defaultStr(functionsdk.StringVal(req.Params, "stepSummary"),
		fmt.Sprintf("确定性核对完成：共 %d 个核对对象，待审核确认", len(items)))
	edits = append(edits, functionsdk.Edit{
		Op:              functionsdk.OpModify,
		Type:            task.Type,
		PK:              task.PK,
		ExpectedVersion: functionsdk.Ptr(task.Version),
		Changes: map[string]any{
			"status":         "PENDING_REVIEW",
			"processedCount": int64(len(items)),
			"totalCount":     int64(len(items)),
			"currentStep":    step,
		},
	})
	return edits, nil
}

type questionUpsertPayload struct {
	ItemID              string `json:"itemId"`
	SheetName           string `json:"sheetName"`
	QuestionNo          string `json:"questionNo"`
	QuestionCell        string `json:"questionCell"`
	AnswerCell          string `json:"answerCell"`
	QuestionText        string `json:"questionText"`
	TargetLang          string `json:"targetLang"`
	EntityCode          string `json:"entityCode"`
	ExistingCellValue   string `json:"existingCellValue"`
	HasFormula          bool   `json:"hasFormula"`
	IsProtected         bool   `json:"isProtected"`
	IsMerged            bool   `json:"isMerged"`
	PrefillAnswer       string `json:"prefillAnswer"`
	CurrentAnswer       string `json:"currentAnswer"`
	MatchedEntryID      string `json:"matchedEntryId"`
	MatchedEntryVersion int64  `json:"matchedEntryVersion"`
	SourceCitation      string `json:"sourceCitation"`
	MatchStatus         string `json:"matchStatus"`
	MatchReason         string `json:"matchReason"`
	WritebackMode       string `json:"writebackMode"`
}

func upsertQuestionItems(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	task := req.Objects["task"]
	if task == nil {
		return nil, functionsdk.Reject("TASK_REQUIRED", "task is required")
	}
	raw := strings.TrimSpace(functionsdk.StringVal(req.Params, "itemsJson"))
	var items []questionUpsertPayload
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, functionsdk.Reject("INVALID_ITEMS_JSON", "itemsJson must be valid JSON array: %v", err)
	}
	existing := map[string]*functionsdk.Object{}
	if req.Reader != nil {
		rows, err := req.Reader.Find(ctx, "QuestionItem", map[string]any{"taskId": task.PK}, 0)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			existing[r.PK] = r
		}
	}

	edits := make([]functionsdk.Edit, 0, len(items)+1)
	for _, it := range items {
		if strings.TrimSpace(it.ItemID) == "" {
			continue
		}
		changes := map[string]any{
			"itemId":              it.ItemID,
			"taskId":              task.PK,
			"sheetName":           it.SheetName,
			"questionNo":          it.QuestionNo,
			"questionCell":        it.QuestionCell,
			"answerCell":          it.AnswerCell,
			"questionText":        it.QuestionText,
			"targetLang":          it.TargetLang,
			"entityCode":          it.EntityCode,
			"existingCellValue":   it.ExistingCellValue,
			"hasFormula":          it.HasFormula,
			"isProtected":         it.IsProtected,
			"isMerged":            it.IsMerged,
			"prefillAnswer":       it.PrefillAnswer,
			"currentAnswer":       it.CurrentAnswer,
			"matchedEntryId":      it.MatchedEntryID,
			"matchedEntryVersion": it.MatchedEntryVersion,
			"sourceCitation":      it.SourceCitation,
			"matchStatus":         it.MatchStatus,
			"matchReason":         it.MatchReason,
			"writebackMode":       it.WritebackMode,
		}
		if prev := existing[it.ItemID]; prev != nil {
			edits = append(edits, functionsdk.Edit{
				Op:              functionsdk.OpModify,
				Type:            "QuestionItem",
				PK:              it.ItemID,
				ExpectedVersion: functionsdk.Ptr(prev.Version),
				Changes:         changes,
			})
		} else {
			changes["reviewStatus"] = "PENDING"
			changes["assignedCollaboratorId"] = ""
			edits = append(edits, functionsdk.Edit{
				Op:      functionsdk.OpCreate,
				Type:    "QuestionItem",
				PK:      it.ItemID,
				Changes: changes,
			})
		}
	}

	var source any
	if id := strings.TrimSpace(functionsdk.StringVal(req.Params, "sourceAttachmentId")); id != "" {
		source = id
	}
	step := defaultStr(functionsdk.StringVal(req.Params, "stepSummary"),
		fmt.Sprintf("双语问卷解析与匹配完成：共 %d 题，待人工审核确认", len(items)))
	edits = append(edits, functionsdk.Edit{
		Op:              functionsdk.OpModify,
		Type:            task.Type,
		PK:              task.PK,
		ExpectedVersion: functionsdk.Ptr(task.Version),
		Changes: map[string]any{
			"status":         "PENDING_REVIEW",
			"processedCount": int64(len(items)),
			"totalCount":     int64(len(items)),
			"currentStep":    step,
			// The export writes the answers back into this file.
			"sourceAttachmentId": source,
		},
	})
	return edits, nil
}

func bindKnowledgeSourceAttachment(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	entry := req.Objects["entry"]
	if entry == nil {
		return nil, functionsdk.Reject("ENTRY_REQUIRED", "entry is required")
	}
	attID := strings.TrimSpace(functionsdk.StringVal(req.Params, "attachmentId"))
	if attID == "" {
		return nil, functionsdk.Reject("ATTACHMENT_ID_REQUIRED", "attachmentId is required")
	}
	return []functionsdk.Edit{{
		Op:              functionsdk.OpModify,
		Type:            entry.Type,
		PK:              entry.PK,
		ExpectedVersion: functionsdk.Ptr(entry.Version),
		Changes: map[string]any{
			"sourceAttachmentId": attID,
		},
	}}, nil
}
