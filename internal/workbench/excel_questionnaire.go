package workbench

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

// ParsedQuestionItem describes one question discovered inside a customer questionnaire .xlsx workbook.
type ParsedQuestionItem struct {
	ItemKey           string `json:"itemKey"`
	SheetName         string `json:"sheetName"`
	RowNumber         int    `json:"rowNumber"`
	QuestionNo        string `json:"questionNo"`
	QuestionCell      string `json:"questionCell"`
	AnswerCell        string `json:"answerCell"`
	QuestionText      string `json:"questionText"`
	ExistingCellValue string `json:"existingCellValue"`
	HasFormula        bool   `json:"hasFormula"`
	IsProtected       bool   `json:"isProtected"`
	IsMerged          bool   `json:"isMerged"`
	WritebackMode     string `json:"writebackMode"` // DIRECT_CELL | MAPPING_SHEET_FALLBACK
	BlockReason       string `json:"blockReason,omitempty"`
}

// KnowledgeCandidate represents one Enterprise/Department standard knowledge record used for deterministic matching (K01/W02).
type KnowledgeCandidate struct {
	EntryID          string `json:"entryId"`
	KBID             string `json:"kbId"`
	StandardQuestion string `json:"standardQuestion"`
	Aliases          string `json:"aliases"`
	EntityCode       string `json:"entityCode"`
	ProductScope     string `json:"productScope"`
	ApprovedZh       string `json:"approvedZh"`
	ApprovedEn       string `json:"approvedEn"`
	SourceSummary    string `json:"sourceSummary"`
	OwnerDept        string `json:"ownerDept"`
	AllowExternal    bool   `json:"allowExternal"`
	EffectiveFrom    string `json:"effectiveFrom"` // YYYY-MM-DD
	EffectiveTo      string `json:"effectiveTo"`   // YYYY-MM-DD
	Status           string `json:"status"`        // DRAFT | PENDING_APPROVAL | PUBLISHED | EXPIRED | RETIRED
	VersionNumber    int    `json:"versionNumber"`
}

// MatchDecision is the deterministic outcome of matching a ParsedQuestionItem against authorized KnowledgeCandidates (W02/W03/T11/T12).
type MatchDecision struct {
	MatchStatus          string `json:"matchStatus"` // AUTO_FILLED | NO_MATCH | CONFLICT | EXPIRED | MISSING_TRANSLATION | ENTITY_MISMATCH | CELL_BLOCKED
	PrefillAnswer        string `json:"prefillAnswer"`
	MatchedEntryID       string `json:"matchedEntryId,omitempty"`
	MatchedEntryVersion  int    `json:"matchedEntryVersion,omitempty"`
	SourceCitation       string `json:"sourceCitation,omitempty"`
	Reason               string `json:"reason"`
	EligibleBatchConfirm bool   `json:"eligibleBatchConfirm"`
}

// QuestionnaireWritebackItem carries the reviewed final answer for one question when exporting the customer workbook copy.
type QuestionnaireWritebackItem struct {
	SheetName        string `json:"sheetName"`
	QuestionNo       string `json:"questionNo"`
	QuestionCell     string `json:"questionCell"`
	AnswerCell       string `json:"answerCell"`
	QuestionText     string `json:"questionText"`
	PrefillAnswer    string `json:"prefillAnswer"`
	FinalAnswer      string `json:"finalAnswer"`
	ReviewStatus     string `json:"reviewStatus"`
	WritebackMode    string `json:"writebackMode"`
	HasFormula       bool   `json:"hasFormula"`
	IsProtected      bool   `json:"isProtected"`
	IsMerged         bool   `json:"isMerged"`
	SourceCitation   string `json:"sourceCitation"`
	KnowledgeVersion int    `json:"knowledgeVersion"`
	ReviewerID       string `json:"reviewerId"`
	OverrideExisting bool   `json:"overrideExisting"`
}

// ParseQuestionnaireWorkbook inspects every sheet of a bilingual Excel questionnaire using excelize/v2,
// detecting existing answers, formulas, sheet protection, and merged cells on target answer cells (W01/W03/T11/T13).
func ParseQuestionnaireWorkbook(data []byte) ([]ParsedQuestionItem, error) {
	f, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("open questionnaire xlsx: %w", err)
	}
	defer f.Close()

	var items []ParsedQuestionItem
	for _, sheet := range f.GetSheetList() {
		rows, err := f.GetRows(sheet)
		if err != nil || len(rows) < 2 {
			continue
		}
		merges, _ := f.GetMergeCells(sheet)
		prot, _ := f.GetSheetProtection(sheet)
		sheetProtected := prot.AlgorithmName != "" || prot.Password != ""

		// Locate question number, question text, and answer columns.
		headerRow := 0
		qNoCol, qCol, aCol := -1, -1, -1
		for r := 0; r < len(rows) && r < 6; r++ {
			for c, h := range rows[r] {
				low := strings.ToLower(strings.TrimSpace(h))
				if qNoCol < 0 && (low == "编号" || low == "题号" || low == "no" || low == "id" || low == "q#") {
					qNoCol = c
				}
				if qCol < 0 && (strings.Contains(low, "问题") || strings.Contains(low, "question") || strings.Contains(low, "item")) {
					qCol = c
				}
				if aCol < 0 && (strings.Contains(low, "答复") || strings.Contains(low, "回答") || strings.Contains(low, "答案") || strings.Contains(low, "answer") || strings.Contains(low, "response")) {
					aCol = c
				}
			}
			if qCol >= 0 {
				headerRow = r
				break
			}
		}
		if qCol < 0 {
			continue
		}
		if aCol < 0 {
			aCol = qCol + 1
		}

		for r := headerRow + 1; r < len(rows); r++ {
			qText := strings.TrimSpace(cellAt(rows[r], qCol))
			if qText == "" {
				continue
			}
			excelRow := r + 1
			qCell, _ := excelize.CoordinatesToCellName(qCol+1, excelRow)
			aCell, _ := excelize.CoordinatesToCellName(aCol+1, excelRow)

			qNo := strings.TrimSpace(cellAt(rows[r], qNoCol))
			if qNo == "" {
				qNo = fmt.Sprintf("%s-R%d", sheet, excelRow)
			}

			existing, _ := f.GetCellValue(sheet, aCell)
			existing = strings.TrimSpace(existing)
			formula, _ := f.GetCellFormula(sheet, aCell)
			hasFormula := strings.TrimSpace(formula) != ""
			isMerged := cellInMerge(aCell, merges)

			isProtected := sheetProtected
			if styleID, serr := f.GetCellStyle(sheet, aCell); serr == nil && styleID > 0 {
				if st, gerr := f.GetStyle(styleID); gerr == nil && st != nil && st.Protection != nil && st.Protection.Locked && sheetProtected {
					isProtected = true
				}
			}
			if strings.Contains(strings.ToLower(existing), "[protected]") {
				isProtected = true
			}

			mode := "DIRECT_CELL"
			var reasons []string
			if hasFormula {
				mode = "MAPPING_SHEET_FALLBACK"
				reasons = append(reasons, fmt.Sprintf("目标单元格 %s 含公式（=%s），禁止静默覆盖", aCell, formula))
			}
			if isProtected {
				mode = "MAPPING_SHEET_FALLBACK"
				reasons = append(reasons, fmt.Sprintf("目标单元格 %s 属于受保护区域，需人工回填", aCell))
			}
			if isMerged {
				mode = "MAPPING_SHEET_FALLBACK"
				reasons = append(reasons, fmt.Sprintf("目标单元格 %s 为复杂合并区域，无法可靠直接写入，改用问答对照表", aCell))
			}
			if existing != "" && !hasFormula && !isProtected && !isMerged {
				reasons = append(reasons, fmt.Sprintf("目标单元格 %s 已有客户填值 %q，禁止静默覆盖，需先比较差异并由人工确认", aCell, existing))
			}

			items = append(items, ParsedQuestionItem{
				ItemKey:           fmt.Sprintf("%s!%s", sheet, aCell),
				SheetName:         sheet,
				RowNumber:         excelRow,
				QuestionNo:        qNo,
				QuestionCell:      qCell,
				AnswerCell:        aCell,
				QuestionText:      qText,
				ExistingCellValue: existing,
				HasFormula:        hasFormula,
				IsProtected:       isProtected,
				IsMerged:          isMerged,
				WritebackMode:     mode,
				BlockReason:       strings.Join(reasons, "；"),
			})
		}
	}
	return items, nil
}

func cellInMerge(cell string, merges []excelize.MergeCell) bool {
	col, row, err := excelize.CellNameToCoordinates(cell)
	if err != nil {
		return false
	}
	for _, m := range merges {
		c1, r1, e1 := excelize.CellNameToCoordinates(m.GetStartAxis())
		c2, r2, e2 := excelize.CellNameToCoordinates(m.GetEndAxis())
		if e1 == nil && e2 == nil && col >= c1 && col <= c2 && row >= r1 && row <= r2 {
			return true
		}
	}
	return false
}

// MatchQuestionWithKnowledge deterministically matches a question against authorized knowledge entries
// following W02, W03, K01, T11, T12, and T13. It NEVER guesses or auto-fills on entity mismatch,
// conflict, expiry, missing translation, or blocked cell.
func MatchQuestionWithKnowledge(
	q ParsedQuestionItem,
	entityCode, targetLang string,
	entries []KnowledgeCandidate,
	now time.Time,
) MatchDecision {
	today := now.Format("2006-01-02")
	qNorm := normalizeQuestion(q.QuestionText)

	var textMatches []KnowledgeCandidate
	for _, e := range entries {
		if !e.AllowExternal {
			continue
		}
		if matchesQuestionText(qNorm, e.StandardQuestion, e.Aliases) {
			textMatches = append(textMatches, e)
		}
	}

	if len(textMatches) == 0 {
		return MatchDecision{
			MatchStatus: "NO_MATCH",
			Reason:      "授权知识库中未检索到匹配的标准条目，已保留空白并可转交责任部门协作补充。",
		}
	}

	// Separate by entity applicability first (K01: never reuse across legal entities).
	var entityMatches []KnowledgeCandidate
	for _, e := range textMatches {
		if strings.EqualFold(strings.TrimSpace(e.EntityCode), strings.TrimSpace(entityCode)) {
			entityMatches = append(entityMatches, e)
		}
	}
	if len(entityMatches) == 0 {
		return MatchDecision{
			MatchStatus: "ENTITY_MISMATCH",
			Reason:      fmt.Sprintf("仅检索到其他主体（%s）的候选条目，与当前选定主体 %s 不符，按规则保留空白。", textMatches[0].EntityCode, entityCode),
		}
	}

	// Check published & effective date window (K01/T12).
	var validPublished []KnowledgeCandidate
	var sawExpired bool
	for _, e := range entityMatches {
		if e.Status == "EXPIRED" || (e.EffectiveTo != "" && e.EffectiveTo < today) {
			sawExpired = true
			continue
		}
		if e.Status != "PUBLISHED" {
			continue
		}
		if e.EffectiveFrom != "" && e.EffectiveFrom > today {
			continue
		}
		validPublished = append(validPublished, e)
	}
	if len(validPublished) == 0 {
		if sawExpired {
			return MatchDecision{
				MatchStatus: "EXPIRED",
				Reason:      "匹配条目已过有效期，已停止自动填报并保留空白，请更新知识版本或转人工补充。",
			}
		}
		return MatchDecision{
			MatchStatus: "NO_MATCH",
			Reason:      "匹配条目尚未经业务审核发布（非 PUBLISHED 状态），禁止自动引用。",
		}
	}

	// Multiple conflicting valid answers -> CONFLICT, leave blank (W02/T12).
	if len(validPublished) > 1 {
		ids := make([]string, len(validPublished))
		for i, c := range validPublished {
			ids[i] = c.EntryID
		}
		return MatchDecision{
			MatchStatus: "CONFLICT",
			Reason:      fmt.Sprintf("检测到 %d 条冲突的有效候选口径（%s），无法唯一判定，已保留空白请人工裁决。", len(validPublished), strings.Join(ids, ", ")),
		}
	}

	chosen := validPublished[0]
	lang := strings.ToLower(strings.TrimSpace(targetLang))
	ans := strings.TrimSpace(chosen.ApprovedZh)
	if lang == "en" {
		ans = strings.TrimSpace(chosen.ApprovedEn)
		if ans == "" {
			return MatchDecision{
				MatchStatus:         "MISSING_TRANSLATION",
				MatchedEntryID:      chosen.EntryID,
				MatchedEntryVersion: chosen.VersionNumber,
				SourceCitation:      fmt.Sprintf("%s v%d · %s (%s)", chosen.EntryID, chosen.VersionNumber, chosen.SourceSummary, chosen.OwnerDept),
				Reason:              fmt.Sprintf("条目 %s 缺少已核准英文译文，按规则保留空白并提示人工补充。", chosen.EntryID),
			}
		}
	} else if ans == "" {
		return MatchDecision{
			MatchStatus:         "MISSING_TRANSLATION",
			MatchedEntryID:      chosen.EntryID,
			MatchedEntryVersion: chosen.VersionNumber,
			Reason:              fmt.Sprintf("条目 %s 缺少已核准中文口径，保留空白。", chosen.EntryID),
		}
	}

	citation := fmt.Sprintf("%s v%d · %s（维护部门：%s，有效期至 %s）",
		chosen.EntryID, chosen.VersionNumber, chosen.SourceSummary, chosen.OwnerDept, chosen.EffectiveTo)

	// Cell-level safety checks: existing content, formula, merged, protected -> never silently overwrite (W03/T13).
	if q.HasFormula || q.IsProtected || q.IsMerged || q.ExistingCellValue != "" {
		return MatchDecision{
			MatchStatus:          "CELL_BLOCKED",
			PrefillAnswer:        ans,
			MatchedEntryID:       chosen.EntryID,
			MatchedEntryVersion:  chosen.VersionNumber,
			SourceCitation:       citation,
			Reason:               q.BlockReason,
			EligibleBatchConfirm: false,
		}
	}

	return MatchDecision{
		MatchStatus:          "AUTO_FILLED",
		PrefillAnswer:        ans,
		MatchedEntryID:       chosen.EntryID,
		MatchedEntryVersion:  chosen.VersionNumber,
		SourceCitation:       citation,
		Reason:               "唯一适用、有效且已批准的标准口径已预填。",
		EligibleBatchConfirm: true,
	}
}

func normalizeQuestion(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	replacer := strings.NewReplacer("?", "", "？", "", "。", "", ".", "", ",", "", "，", "", ":", "", "：", "", "\n", " ")
	return strings.TrimSpace(replacer.Replace(s))
}

func matchesQuestionText(qNorm, stdQ, aliases string) bool {
	if qNorm == "" {
		return false
	}
	candidates := []string{stdQ}
	for _, a := range strings.Split(aliases, "|") {
		for _, p := range strings.Split(a, ";") {
			if t := strings.TrimSpace(p); t != "" {
				candidates = append(candidates, t)
			}
		}
	}
	for _, c := range candidates {
		cn := normalizeQuestion(c)
		if cn == "" {
			continue
		}
		if cn == qNorm || strings.Contains(qNorm, cn) || strings.Contains(cn, qNorm) {
			return true
		}
	}
	return false
}

// ExportQuestionnaireDelivery opens a copy of originalWorkbook (preserving all sheet names,
// original questions, formatting, and untouched cells), writes approved answers to safe cells,
// and creates an indexed "问答对照表" sheet for any blocked/degraded cells or full audit trace (W05/T11/T13/T19).
func ExportQuestionnaireDelivery(
	originalWorkbook []byte,
	taskID string,
	isDraft bool,
	confirmedBy string,
	items []QuestionnaireWritebackItem,
) (xlsxBytes []byte, directWritten int, fallbackCount int, err error) {
	var f *excelize.File
	if len(originalWorkbook) > 0 {
		f, err = excelize.OpenReader(bytes.NewReader(originalWorkbook))
		if err != nil {
			return nil, 0, 0, fmt.Errorf("open original questionnaire copy: %w", err)
		}
	} else {
		f = excelize.NewFile()
	}
	defer f.Close()

	for _, it := range items {
		if strings.TrimSpace(it.FinalAnswer) == "" {
			continue
		}
		blocked := it.HasFormula || it.IsProtected || it.IsMerged || it.WritebackMode == "MAPPING_SHEET_FALLBACK"
		if blocked {
			fallbackCount++
			continue
		}
		if len(originalWorkbook) > 0 && it.SheetName != "" && it.AnswerCell != "" {
			if err := f.SetCellStr(it.SheetName, it.AnswerCell, it.FinalAnswer); err != nil {
				fallbackCount++
				continue
			}
			directWritten++
		} else {
			fallbackCount++
		}
	}

	// Always include indexed Q&A mapping & audit trail sheet (required when degraded/draft, and useful for verification).
	const shMap = "问答对照表"
	if idx, _ := f.GetSheetIndex(shMap); idx >= 0 {
		_ = f.DeleteSheet(shMap)
	}
	_, _ = f.NewSheet(shMap)
	banner := fmt.Sprintf("任务 %s — 正式交付版（确认人：%s，已锁定）", taskID, confirmedBy)
	if isDraft {
		banner = fmt.Sprintf("【草稿 DRAFT】任务 %s — 存在未确认或待补项，仅供内部校核", taskID)
	}
	_ = f.SetCellStr(shMap, "A1", banner)
	hdr := []any{"题号", "工作表", "原题格", "目标答案格", "原题内容", "预填值", "最终答案", "审核状态", "回填方式", "是否需人工回填", "知识版本与来源依据", "审核人"}
	_ = f.SetSheetRow(shMap, "A2", &hdr)

	for i, it := range items {
		needManual := it.HasFormula || it.IsProtected || it.IsMerged || it.WritebackMode == "MAPPING_SHEET_FALLBACK"
		row := []any{
			it.QuestionNo, it.SheetName, it.QuestionCell, it.AnswerCell, it.QuestionText,
			it.PrefillAnswer, it.FinalAnswer, it.ReviewStatus, it.WritebackMode,
			map[bool]string{true: "是（请按表名和单元格位置人工回填）", false: "已回填至副本目标格"}[needManual],
			it.SourceCitation, it.ReviewerID,
		}
		cell, _ := excelize.CoordinatesToCellName(1, i+3)
		_ = f.SetSheetRow(shMap, cell, &row)
	}

	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, 0, 0, fmt.Errorf("write questionnaire export xlsx: %w", err)
	}
	return buf.Bytes(), directWritten, fallbackCount, nil
}
