package workbench

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

func TestReconciliationScenariosT01ThroughT07AndT10(t *testing.T) {
	inBytes, err := BuildSampleInboundWorkbook()
	if err != nil {
		t.Fatalf("BuildSampleInboundWorkbook: %v", err)
	}
	outBytes, err := BuildSampleConsumptionWorkbook()
	if err != nil {
		t.Fatalf("BuildSampleConsumptionWorkbook: %v", err)
	}

	// T01: Multi-sheet workbook where sheet 2 lacks BatchNo column; sheet 1 preserved.
	inReps, err := ParseReconciliationWorkbook(inBytes, "inbound_2026_11.xlsx", SideInbound, nil)
	if err != nil {
		t.Fatalf("ParseReconciliationWorkbook inbound: %v", err)
	}
	if len(inReps) != 2 {
		t.Fatalf("expected 2 inbound sheets, got %d", len(inReps))
	}
	if len(inReps[0].MissingFields) != 0 || inReps[0].RowCount != 12 {
		t.Fatalf("sheet 1 unexpected: missing=%v rows=%d", inReps[0].MissingFields, inReps[0].RowCount)
	}
	if len(inReps[1].MissingFields) != 1 || inReps[1].MissingFields[0] != "batchNo" {
		t.Fatalf("T01 expected sheet 2 missing [batchNo], got %v", inReps[1].MissingFields)
	}

	outReps, err := ParseReconciliationWorkbook(outBytes, "consumption_2026_11.xlsx", SideConsumption, nil)
	if err != nil {
		t.Fatalf("ParseReconciliationWorkbook consumption: %v", err)
	}

	scopes := []WorkshopScope{
		{Workshop: "一车间", HasInboundFile: true, HasConsumptionFile: true},
		{Workshop: "二车间", HasInboundFile: true, HasConsumptionFile: true},
		{Workshop: "三车间", HasInboundFile: true, HasConsumptionFile: false},
	}

	// Run with tolerance = 0, allowLineMerge = true
	items, summary := ComputeReconciliation(inReps[0].Lines, outReps[0].Lines, scopes, ReconRuleConfig{
		RuleID: "RULE-STD", RuleVersion: 1, AllowLineMerge: true, Tolerance: 0,
	})
	byKey := map[string]ReconciliationResultItem{}
	for _, it := range items {
		byKey[it.ItemKey] = it
	}

	// T02: P001 1000 vs 980 -> QTY_DIFF +20
	p001 := byKey["2026-11|一车间|PRD-100|P001"]
	if p001.Conclusion != "QTY_DIFF" || p001.DiffQty == nil || *p001.DiffQty != 20 {
		t.Fatalf("T02 P001 = %+v", p001)
	}
	// T03: P002 missing in complete workshop -> SUSPECTED_MISSING; P005 missing workshop file -> UNABLE_TO_RECONCILE
	if byKey["2026-11|一车间|PRD-100|P002"].Conclusion != "SUSPECTED_MISSING" {
		t.Fatalf("T03 P002 expected SUSPECTED_MISSING, got %s", byKey["2026-11|一车间|PRD-100|P002"].Conclusion)
	}
	if byKey["2026-11|三车间|PRD-300|P005"].Conclusion != "UNABLE_TO_RECONCILE" {
		t.Fatalf("T03 P005 expected UNABLE_TO_RECONCILE, got %s", byKey["2026-11|三车间|PRD-300|P005"].Conclusion)
	}
	// T04: leading zero "001" vs "1", and Workshop 1 vs Workshop 2 kept strictly separate
	if _, ok := byKey["2026-11|一车间|PRD-100|001"]; !ok {
		t.Fatalf("T04 leading-zero batch 001 missing")
	}
	if _, ok := byKey["2026-11|一车间|PRD-100|1"]; !ok {
		t.Fatalf("T04 batch 1 missing")
	}
	if _, ok := byKey["2026-11|二车间|PRD-100|001"]; !ok {
		t.Fatalf("T04 cross-workshop batch 001 merged erroneously")
	}
	// T05: P003 500 + 300 = 800 -> MATCHED with 2 preserved inbound lines
	p003 := byKey["2026-11|一车间|PRD-100|P003"]
	if p003.Conclusion != "MATCHED" || len(p003.InboundLines) != 2 {
		t.Fatalf("T05 P003 = %+v", p003)
	}
	// T05b: disallow merge -> UNABLE_TO_RECONCILE
	noMergeItems, _ := ComputeReconciliation(inReps[0].Lines, outReps[0].Lines, scopes, ReconRuleConfig{
		RuleID: "RULE-STRICT", RuleVersion: 2, AllowLineMerge: false, Tolerance: 0,
	})
	for _, it := range noMergeItems {
		if it.BatchNo == "P003" && it.Conclusion != "UNABLE_TO_RECONCILE" {
			t.Fatalf("T05 no-merge P003 expected UNABLE_TO_RECONCILE, got %s", it.Conclusion)
		}
	}
	// T06: P006 (0 vs blank) -> UNABLE_TO_RECONCILE; P004 (kg vs 箱) -> UNABLE_TO_RECONCILE
	if byKey["2026-11|二车间|PRD-200|P006"].Conclusion != "UNABLE_TO_RECONCILE" {
		t.Fatalf("T06 blank treated as zero erroneously")
	}
	if byKey["2026-11|二车间|PRD-200|P004"].Conclusion != "UNABLE_TO_RECONCILE" {
		t.Fatalf("T06 unit mismatch not flagged UNABLE_TO_RECONCILE")
	}
	// T07: tolerance = 2 -> P007 (|diff|=2) MATCHED, P008 (|diff|=3) QTY_DIFF
	tolItems, _ := ComputeReconciliation(inReps[0].Lines, outReps[0].Lines, scopes, ReconRuleConfig{
		RuleID: "RULE-TOL2", RuleVersion: 2, AllowLineMerge: true, Tolerance: 2,
	})
	for _, it := range tolItems {
		if it.BatchNo == "P007" && it.Conclusion != "MATCHED" {
			t.Fatalf("T07 P007 |diff|==tolerance expected MATCHED, got %s", it.Conclusion)
		}
		if it.BatchNo == "P008" && it.Conclusion != "QTY_DIFF" {
			t.Fatalf("T07 P008 |diff|>tolerance expected QTY_DIFF, got %s", it.Conclusion)
		}
	}

	// F08/T10: Exported report with unresolved gaps must NEVER say "全部通过"
	reportBytes, banner, err := ExportReconciliationReport("TASK-FIN-01", "11月车间核对", "2026-11", 1, false, "reviewer_chen", scopes, items, summary)
	if err != nil {
		t.Fatalf("ExportReconciliationReport: %v", err)
	}
	if strings.Contains(banner, "全部通过") {
		t.Fatalf("F08 report with gaps must not say 全部通过: %q", banner)
	}
	rf, err := excelize.OpenReader(bytes.NewReader(reportBytes))
	if err != nil {
		t.Fatalf("reopen exported report: %v", err)
	}
	defer rf.Close()
	if len(rf.GetSheetList()) != 3 {
		t.Fatalf("expected 3 sheets in report, got %v", rf.GetSheetList())
	}
}

func TestQuestionnaireScenariosT11ThroughT13AndT19(t *testing.T) {
	wbBytes, err := BuildSampleQuestionnaireWorkbook()
	if err != nil {
		t.Fatalf("BuildSampleQuestionnaireWorkbook: %v", err)
	}
	parsed, err := ParseQuestionnaireWorkbook(wbBytes)
	if err != nil {
		t.Fatalf("ParseQuestionnaireWorkbook: %v", err)
	}
	if len(parsed) != 8 {
		t.Fatalf("expected 8 parsed questions across 2 sheets, got %d", len(parsed))
	}

	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	knowledge := []KnowledgeCandidate{
		{
			EntryID: "KE-001", StandardQuestion: "What is your annual GMP production capacity?",
			Aliases: "年产能;annual GMP production capacity", EntityCode: "MEIJIA_MED",
			ApprovedZh:    "美加医康年核准 GMP 产能为 12,000 万支（2026 核准口径）。",
			ApprovedEn:    "Meijia Medtech annual approved GMP production capacity is 120 million units (FY2026).",
			SourceSummary: "生产年报摘要 2026 §3.2", OwnerDept: "生产部", AllowExternal: true,
			EffectiveFrom: "2026-01-01", EffectiveTo: "2026-12-31", Status: "PUBLISHED", VersionNumber: 3,
		},
		// T12: Missing English translation
		{
			EntryID: "KE-002", StandardQuestion: "Does the facility hold ISO 13485 quality certification?",
			EntityCode: "MEIJIA_MED", ApprovedZh: "已通过 ISO 13485:2016 认证。", ApprovedEn: "",
			SourceSummary: "质量体系证书清单", OwnerDept: "质量部", AllowExternal: true,
			EffectiveFrom: "2026-01-01", EffectiveTo: "2026-12-31", Status: "PUBLISHED", VersionNumber: 1,
		},
		// T12: Expired entry
		{
			EntryID: "KE-003", StandardQuestion: "What is your clinical batch release turnaround time?",
			EntityCode: "MEIJIA_MED", ApprovedZh: "14 个工作日", ApprovedEn: "14 business days",
			SourceSummary: "旧版放行SOP", OwnerDept: "质量部", AllowExternal: true,
			EffectiveFrom: "2024-01-01", EffectiveTo: "2025-12-31", Status: "PUBLISHED", VersionNumber: 1,
		},
		// T12: Conflicting entries (two valid published entries for same entity)
		{
			EntryID: "KE-004A", StandardQuestion: "What is your raw material dual-sourcing policy?",
			EntityCode: "MEIJIA_MED", ApprovedZh: "关键原料双供应商", ApprovedEn: "Dual-sourcing for Tier-1 APIs.",
			SourceSummary: "采购政策A", OwnerDept: "采购部", AllowExternal: true,
			EffectiveFrom: "2026-01-01", EffectiveTo: "2026-12-31", Status: "PUBLISHED", VersionNumber: 1,
		},
		{
			EntryID: "KE-004B", StandardQuestion: "What is your raw material dual-sourcing policy?",
			EntityCode: "MEIJIA_MED", ApprovedZh: "全部原料双供应商", ApprovedEn: "Dual-sourcing for all raw materials.",
			SourceSummary: "采购政策B", OwnerDept: "质量部", AllowExternal: true,
			EffectiveFrom: "2026-01-01", EffectiveTo: "2026-12-31", Status: "PUBLISHED", VersionNumber: 2,
		},
		// T12: Wrong entity (GROUP_HQ instead of MEIJIA_MED)
		{
			EntryID: "KE-005", StandardQuestion: "Provide the subsidiary tax registration exemption scope.",
			EntityCode: "GROUP_HQ", ApprovedZh: "集团汇总免税口径", ApprovedEn: "Group HQ tax scope.",
			SourceSummary: "集团税务备忘", OwnerDept: "财务部", AllowExternal: true,
			EffectiveFrom: "2026-01-01", EffectiveTo: "2026-12-31", Status: "PUBLISHED", VersionNumber: 1,
		},
		// T13: Matching entry for existing value cell Q06
		{
			EntryID: "KE-006", StandardQuestion: "What is your cold-chain excursion response SLA?",
			EntityCode: "MEIJIA_MED", ApprovedZh: "24小时内响应", ApprovedEn: "Within 24 hours with QA excursion report.",
			SourceSummary: "冷链SOP v2", OwnerDept: "质量部", AllowExternal: true,
			EffectiveFrom: "2026-01-01", EffectiveTo: "2026-12-31", Status: "PUBLISHED", VersionNumber: 2,
		},
	}

	byNo := map[string]MatchDecision{}
	var exportItems []QuestionnaireWritebackItem
	for _, pq := range parsed {
		dec := MatchQuestionWithKnowledge(pq, "MEIJIA_MED", "en", knowledge, now)
		byNo[pq.QuestionNo] = dec
		exportItems = append(exportItems, QuestionnaireWritebackItem{
			SheetName: pq.SheetName, QuestionNo: pq.QuestionNo, QuestionCell: pq.QuestionCell,
			AnswerCell: pq.AnswerCell, QuestionText: pq.QuestionText, PrefillAnswer: dec.PrefillAnswer,
			FinalAnswer: dec.PrefillAnswer, ReviewStatus: "CONFIRMED", WritebackMode: pq.WritebackMode,
			HasFormula: pq.HasFormula, IsProtected: pq.IsProtected, IsMerged: pq.IsMerged,
			SourceCitation: dec.SourceCitation, KnowledgeVersion: dec.MatchedEntryVersion, ReviewerID: "reviewer_chen",
		})
	}

	if byNo["Q01"].MatchStatus != "AUTO_FILLED" || !strings.Contains(byNo["Q01"].PrefillAnswer, "120 million") {
		t.Fatalf("T11 Q01 = %+v", byNo["Q01"])
	}
	if byNo["Q02"].MatchStatus != "MISSING_TRANSLATION" || byNo["Q02"].EligibleBatchConfirm {
		t.Fatalf("T12 Q02 = %+v", byNo["Q02"])
	}
	if byNo["Q03"].MatchStatus != "EXPIRED" || byNo["Q03"].EligibleBatchConfirm {
		t.Fatalf("T12 Q03 = %+v", byNo["Q03"])
	}
	if byNo["Q04"].MatchStatus != "CONFLICT" || byNo["Q04"].EligibleBatchConfirm {
		t.Fatalf("T12 Q04 = %+v", byNo["Q04"])
	}
	if byNo["Q05"].MatchStatus != "ENTITY_MISMATCH" || byNo["Q05"].EligibleBatchConfirm {
		t.Fatalf("T12 Q05 = %+v", byNo["Q05"])
	}
	if byNo["Q06"].MatchStatus != "CELL_BLOCKED" {
		t.Fatalf("T13 Q06 existing value expected CELL_BLOCKED, got %+v", byNo["Q06"])
	}
	if !parsed[6].HasFormula || parsed[6].WritebackMode != "MAPPING_SHEET_FALLBACK" {
		t.Fatalf("T13 Q07 formula cell not flagged: %+v", parsed[6])
	}
	if !parsed[7].IsMerged || parsed[7].WritebackMode != "MAPPING_SHEET_FALLBACK" {
		t.Fatalf("T13 Q08 merged cell not flagged: %+v", parsed[7])
	}

	// W05/T11/T13: Export preserves original sheet, writes Q01 directly, keeps Q07 formula untouched, writes mapping sheet
	outBytes, directN, fallbackN, err := ExportQuestionnaireDelivery(wbBytes, "TASK-QST-01", false, "reviewer_chen", exportItems)
	if err != nil {
		t.Fatalf("ExportQuestionnaireDelivery: %v", err)
	}
	if directN < 1 || fallbackN < 1 {
		t.Fatalf("expected both direct writeback and mapping fallback, got direct=%d fallback=%d", directN, fallbackN)
	}
	xf, err := excelize.OpenReader(bytes.NewReader(outBytes))
	if err != nil {
		t.Fatalf("reopen questionnaire export: %v", err)
	}
	defer xf.Close()
	vQ1, _ := xf.GetCellValue("Quality_Compliance", "C2")
	if !strings.Contains(vQ1, "120 million") {
		t.Fatalf("Q01 not written to copy cell C2: %q", vQ1)
	}
	fQ7, _ := xf.GetCellFormula("Operations_Details", "C3")
	if fQ7 != "SUM(1200,800)" {
		t.Fatalf("T13 Q07 formula overwritten! got %q", fQ7)
	}
	if idx, _ := xf.GetSheetIndex("问答对照表"); idx < 0 {
		t.Fatalf("expected 问答对照表 fallback sheet")
	}
}
