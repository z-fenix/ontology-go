package workbench

import (
	"bytes"

	"github.com/xuri/excelize/v2"
)

// BuildSampleInboundWorkbook creates a realistic multi-sheet Inbound Detail .xlsx covering
// PRD F06 & T01–T07 (P001 diff, P002 missing consumption, P003 multi-row sum 500+300,
// P004 unit mismatch, P005 missing workshop file, 001 vs 1 leading zeros, explicit 0 vs blank,
// plus Sheet2 intentionally missing BatchNo column for T01 verification).
func BuildSampleInboundWorkbook() ([]byte, error) {
	f := excelize.NewFile()
	defer f.Close()

	_ = f.SetSheetName("Sheet1", "一车间与二车间入库")
	hdr := []any{"期间", "车间", "产品编码", "批号", "入库数量", "单位"}
	_ = f.SetSheetRow("一车间与二车间入库", "A1", &hdr)
	rows := [][]any{
		{"2026-11", "一车间", "PRD-100", "P001", 1000, "kg"},
		{"2026-11", "一车间", "PRD-100", "P002", 500, "kg"},
		{"2026-11", "一车间", "PRD-100", "P003", 500, "kg"},
		{"2026-11", "一车间", "PRD-100", "P003", 300, "kg"},
		{"2026-11", "二车间", "PRD-200", "P004", 600, "kg"},
		{"2026-11", "三车间", "PRD-300", "P005", 320, "kg"},
		{"2026-11", "一车间", "PRD-100", "001", 120, "kg"},
		{"2026-11", "一车间", "PRD-100", "1", 150, "kg"},
		{"2026-11", "二车间", "PRD-100", "001", 200, "kg"},
		{"2026-11", "二车间", "PRD-200", "P006", 0, "kg"},
		{"2026-11", "一车间", "PRD-100", "P007", 102, "kg"},
		{"2026-11", "一车间", "PRD-100", "P008", 103, "kg"},
	}
	for i, r := range rows {
		cell, _ := excelize.CoordinatesToCellName(1, i+2)
		_ = f.SetSheetRow("一车间与二车间入库", cell, &r)
		// Preserve leading zeros explicitly as string cell in column D.
		bc, _ := excelize.CoordinatesToCellName(4, i+2)
		_ = f.SetCellStr("一车间与二车间入库", bc, r[3].(string))
	}

	// Second worksheet intentionally missing "批号" column (T01).
	_, _ = f.NewSheet("附表_缺批号列")
	hdr2 := []any{"期间", "车间", "产品编码", "入库数量", "单位"}
	_ = f.SetSheetRow("附表_缺批号列", "A1", &hdr2)
	row2 := []any{"2026-11", "四车间", "PRD-400", 88, "kg"}
	_ = f.SetSheetRow("附表_缺批号列", "A2", &row2)

	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// BuildSampleConsumptionWorkbook creates the matching Consumption Output .xlsx for Workshop 1 & 2
// (deliberately omitting Workshop 3 to exercise F03/T03).
func BuildSampleConsumptionWorkbook() ([]byte, error) {
	f := excelize.NewFile()
	defer f.Close()

	_ = f.SetSheetName("Sheet1", "车间耗用产出表")
	hdr := []any{"期间", "车间", "产品编码", "批号", "耗用产出", "单位"}
	_ = f.SetSheetRow("车间耗用产出表", "A1", &hdr)
	rows := [][]any{
		{"2026-11", "一车间", "PRD-100", "P001", 980, "kg"},
		{"2026-11", "一车间", "PRD-100", "P003", 800, "kg"},
		{"2026-11", "二车间", "PRD-200", "P004", 600, "箱"},
		{"2026-11", "一车间", "PRD-100", "001", 120, "kg"},
		{"2026-11", "一车间", "PRD-100", "1", 150, "kg"},
		{"2026-11", "二车间", "PRD-100", "001", 200, "kg"},
		{"2026-11", "二车间", "PRD-200", "P006", "", "kg"},  // blank cell != 0 (T06)
		{"2026-11", "一车间", "PRD-100", "P007", 100, "kg"}, // diff = +2 (T07)
		{"2026-11", "一车间", "PRD-100", "P008", 100, "kg"}, // diff = +3 (T07)
	}
	for i, r := range rows {
		cell, _ := excelize.CoordinatesToCellName(1, i+2)
		_ = f.SetSheetRow("车间耗用产出表", cell, &r)
		bc, _ := excelize.CoordinatesToCellName(4, i+2)
		_ = f.SetCellStr("车间耗用产出表", bc, r[3].(string))
	}

	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// BuildSampleQuestionnaireWorkbook creates a 2-sheet bilingual customer questionnaire .xlsx
// covering T11 (multi-sheet bilingual), T12 (wrong entity / conflict / expired / missing EN),
// and T13 (pre-filled existing value, Excel formula cell, and merged answer cells).
func BuildSampleQuestionnaireWorkbook() ([]byte, error) {
	f := excelize.NewFile()
	defer f.Close()

	// Sheet 1: Quality & Capacity (EN)
	const s1 = "Quality_Compliance"
	_ = f.SetSheetName("Sheet1", s1)
	hdr1 := []any{"No", "Question", "Answer"}
	_ = f.SetSheetRow(s1, "A1", &hdr1)
	s1Rows := [][]any{
		{"Q01", "What is your annual GMP production capacity?", ""},
		{"Q02", "Does the facility hold ISO 13485 quality certification?", ""},
		{"Q03", "What is your clinical batch release turnaround time?", ""},
		{"Q04", "What is your raw material dual-sourcing policy?", ""},
		{"Q05", "Provide the subsidiary tax registration exemption scope.", ""},
	}
	for i, r := range s1Rows {
		cell, _ := excelize.CoordinatesToCellName(1, i+2)
		_ = f.SetSheetRow(s1, cell, &r)
	}

	// Sheet 2: Operations & Protected/Formula/Merged Edge Cases (T13)
	const s2 = "Operations_Details"
	_, _ = f.NewSheet(s2)
	hdr2 := []any{"No", "Question", "Answer"}
	_ = f.SetSheetRow(s2, "A1", &hdr2)
	s2Rows := [][]any{
		{"Q06", "What is your cold-chain excursion response SLA?", "Customer Draft: 48h"},
		{"Q07", "Total validated cleanroom area (sqm)?", ""},
		{"Q08", "Describe your annual GMP production capacity backup plan.", ""},
	}
	for i, r := range s2Rows {
		cell, _ := excelize.CoordinatesToCellName(1, i+2)
		_ = f.SetSheetRow(s2, cell, &r)
	}
	// Q07 has an Excel formula in C3 (T13: must NOT be silently overwritten).
	_ = f.SetCellFormula(s2, "C3", "SUM(1200,800)")
	// Q08 has a merged cell range C4:D4 (T13: fallback to mapping sheet).
	_ = f.MergeCell(s2, "C4", "D4")

	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
