// Package workbench implements deterministic Excel (.xlsx) parsing, financial reconciliation,
// bilingual customer questionnaire knowledge matching, lossless workbook writeback, and
// report generation backed by github.com/xuri/excelize/v2.
package workbench

import (
	"bytes"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/xuri/excelize/v2"
)

// ReconSide distinguishes inbound warehouse detail rows from workshop consumption output rows.
type ReconSide string

const (
	SideInbound     ReconSide = "INBOUND"
	SideConsumption ReconSide = "CONSUMPTION"
)

// ColumnMapping maps semantic reconciliation fields to 0-based column indexes or header labels.
type ColumnMapping struct {
	HeaderRow   int    `json:"headerRow"` // 1-based row number; 0 means auto-detect
	Period      string `json:"period"`
	Workshop    string `json:"workshop"`
	ProductCode string `json:"productCode"`
	BatchNo     string `json:"batchNo"`
	Quantity    string `json:"quantity"`
	Unit        string `json:"unit"`
}

// SheetParseReport reports detected headers, sample rows, missing required fields, and parsed lines per worksheet.
type SheetParseReport struct {
	FileName      string            `json:"fileName"`
	SheetName     string            `json:"sheetName"`
	Side          ReconSide         `json:"side"`
	HeaderRow     int               `json:"headerRow"`
	Headers       []string          `json:"headers"`
	MappedColumns map[string]string `json:"mappedColumns"`
	MissingFields []string          `json:"missingFields,omitempty"`
	RowCount      int               `json:"rowCount"`
	SampleRows    [][]string        `json:"sampleRows,omitempty"`
	Lines         []ReconSourceLine `json:"lines,omitempty"`
}

// ReconSourceLine represents a single parsed spreadsheet row with full provenance and empty-vs-zero fidelity.
type ReconSourceLine struct {
	Side        ReconSide `json:"side"`
	FileName    string    `json:"fileName"`
	SheetName   string    `json:"sheetName"`
	RowNumber   int       `json:"rowNumber"`
	Period      string    `json:"period"`
	Workshop    string    `json:"workshop"`
	ProductCode string    `json:"productCode"`
	BatchNo     string    `json:"batchNo"` // Strictly preserved as text (keeps leading zeros such as "001")
	RawQty      string    `json:"rawQty"`
	Qty         *float64  `json:"qty"` // nil = blank cell (NEVER treated as 0); non-nil 0 = explicit numeric zero
	Unit        string    `json:"unit"`
}

// WorkshopScope records file completeness per workshop so missing files are never misclassified as missing batch rows.
type WorkshopScope struct {
	Workshop              string `json:"workshop"`
	HasInboundFile        bool   `json:"hasInboundFile"`
	HasConsumptionFile    bool   `json:"hasConsumptionFile"`
	DeclaredNoConsumption bool   `json:"declaredNoConsumption"`
	Note                  string `json:"note,omitempty"`
}

// ReconRuleConfig controls deterministic financial reconciliation calculation.
type ReconRuleConfig struct {
	RuleID         string             `json:"ruleId"`
	RuleVersion    int                `json:"ruleVersion"`
	AllowLineMerge bool               `json:"allowLineMerge"`
	Tolerance      float64            `json:"tolerance"`
	DiffDirection  string             `json:"diffDirection"` // INBOUND_MINUS_CONSUMPTION (default)
	UnitFactors    map[string]float64 `json:"unitFactors,omitempty"`
}

// ReconciliationResultItem is one grouped reconciliation object (period + workshop + productCode + batchNo).
type ReconciliationResultItem struct {
	ItemKey          string            `json:"itemKey"`
	Period           string            `json:"period"`
	Workshop         string            `json:"workshop"`
	ProductCode      string            `json:"productCode"`
	BatchNo          string            `json:"batchNo"`
	InboundQty       *float64          `json:"inboundQty"`
	InboundUnit      string            `json:"inboundUnit"`
	ConsumptionQty   *float64          `json:"consumptionQty"`
	ConsumptionUnit  string            `json:"consumptionUnit"`
	DiffQty          *float64          `json:"diffQty"`
	Conclusion       string            `json:"conclusion"` // MATCHED | QTY_DIFF | SUSPECTED_MISSING | UNABLE_TO_RECONCILE | CONSUMPTION_ONLY
	ReasonDetail     string            `json:"reasonDetail"`
	RuleVersion      int               `json:"ruleVersion"`
	InboundLines     []ReconSourceLine `json:"inboundLines"`
	ConsumptionLines []ReconSourceLine `json:"consumptionLines"`
	ReviewStatus     string            `json:"reviewStatus,omitempty"`
	ReviewerID       string            `json:"reviewerId,omitempty"`
	DispositionNote  string            `json:"dispositionNote,omitempty"`
}

// ReconSummary aggregates object-level counts separately from raw line counts (F06/F08).
type ReconSummary struct {
	TotalObjects        int  `json:"totalObjects"`
	MatchedCount        int  `json:"matchedCount"`
	ExceptionCount      int  `json:"exceptionCount"` // QTY_DIFF + SUSPECTED_MISSING + CONSUMPTION_ONLY
	UnableCount         int  `json:"unableCount"`    // UNABLE_TO_RECONCILE
	RawInboundLines     int  `json:"rawInboundLines"`
	RawConsumptionLines int  `json:"rawConsumptionLines"`
	HasUnresolvedGaps   bool `json:"hasUnresolvedGaps"`
}

var headerAliases = map[string][]string{
	"period":      {"期间", "月份", "账期", "period", "month"},
	"workshop":    {"车间", "生产车间", "部门", "workshop"},
	"productCode": {"产品编码", "产品", "物料编码", "品号", "product", "product_code", "productcode", "sku"},
	"batchNo":     {"批号", "批次", "批次号", "入库批号", "batch", "batch_no", "batchno", "lot"},
	"quantity":    {"数量", "入库数量", "入库", "耗用产出", "产出数量", "耗用数量", "qty", "quantity", "amount"},
	"unit":        {"单位", "计量单位", "unit", "uom"},
}

// ParseReconciliationWorkbook parses every worksheet of an uploaded .xlsx file using excelize/v2.
// Missing required columns are reported per sheet without discarding valid data from other sheets (T01).
func ParseReconciliationWorkbook(data []byte, fileName string, side ReconSide, override *ColumnMapping) ([]SheetParseReport, error) {
	f, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("open xlsx %q: %w", fileName, err)
	}
	defer f.Close()

	sheets := f.GetSheetList()
	reports := make([]SheetParseReport, 0, len(sheets))

	for _, sheet := range sheets {
		rows, err := f.GetRows(sheet)
		if err != nil {
			return nil, fmt.Errorf("read sheet %q: %w", sheet, err)
		}
		rep := SheetParseReport{
			FileName:      fileName,
			SheetName:     sheet,
			Side:          side,
			MappedColumns: map[string]string{},
		}
		if len(rows) == 0 {
			rep.MissingFields = []string{"period", "workshop", "productCode", "batchNo", "quantity", "unit"}
			reports = append(reports, rep)
			continue
		}

		headerIdx := detectHeaderRow(rows)
		if override != nil && override.HeaderRow > 0 && override.HeaderRow <= len(rows) {
			headerIdx = override.HeaderRow - 1
		}
		rep.HeaderRow = headerIdx + 1
		rep.Headers = append([]string(nil), rows[headerIdx]...)

		colIdx := resolveColumnIndexes(rep.Headers, override)
		for field, idx := range colIdx {
			if idx >= 0 && idx < len(rep.Headers) {
				rep.MappedColumns[field] = rep.Headers[idx]
			}
		}

		required := []string{"period", "workshop", "productCode", "batchNo", "quantity", "unit"}
		for _, req := range required {
			if _, ok := colIdx[req]; !ok {
				rep.MissingFields = append(rep.MissingFields, req)
			}
		}

		// Collect up to 3 sample rows for mapping review (F02).
		for r := headerIdx + 1; r < len(rows) && len(rep.SampleRows) < 3; r++ {
			if isRowBlank(rows[r]) {
				continue
			}
			rep.SampleRows = append(rep.SampleRows, append([]string(nil), rows[r]...))
		}

		if len(rep.MissingFields) == 0 {
			for r := headerIdx + 1; r < len(rows); r++ {
				row := rows[r]
				if isRowBlank(row) {
					continue
				}
				rawQty := strings.TrimSpace(cellAt(row, colIdx["quantity"]))
				var parsedQty *float64
				if rawQty != "" {
					clean := strings.ReplaceAll(rawQty, ",", "")
					if v, perr := strconv.ParseFloat(clean, 64); perr == nil {
						parsedQty = &v
					}
				}
				line := ReconSourceLine{
					Side:        side,
					FileName:    fileName,
					SheetName:   sheet,
					RowNumber:   r + 1, // 1-based Excel row index
					Period:      strings.TrimSpace(cellAt(row, colIdx["period"])),
					Workshop:    strings.TrimSpace(cellAt(row, colIdx["workshop"])),
					ProductCode: strings.TrimSpace(cellAt(row, colIdx["productCode"])),
					// BatchNo strictly preserves leading zeros (e.g., "001" != "1") (F02/T04).
					BatchNo: strings.TrimSpace(cellAt(row, colIdx["batchNo"])),
					RawQty:  rawQty,
					Qty:     parsedQty,
					Unit:    strings.TrimSpace(cellAt(row, colIdx["unit"])),
				}
				rep.Lines = append(rep.Lines, line)
			}
			rep.RowCount = len(rep.Lines)
		}
		reports = append(reports, rep)
	}
	return reports, nil
}

func detectHeaderRow(rows [][]string) int {
	bestIdx := 0
	bestScore := -1
	limit := len(rows)
	if limit > 10 {
		limit = 10
	}
	for i := 0; i < limit; i++ {
		score := len(resolveColumnIndexes(rows[i], nil))
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	return bestIdx
}

func resolveColumnIndexes(headers []string, override *ColumnMapping) map[string]int {
	out := map[string]int{}
	normHeaders := make([]string, len(headers))
	for i, h := range headers {
		normHeaders[i] = strings.ToLower(strings.TrimSpace(h))
	}

	matchOverride := func(field, specVal string) {
		specVal = strings.TrimSpace(specVal)
		if specVal == "" {
			return
		}
		low := strings.ToLower(specVal)
		for i, nh := range normHeaders {
			if nh == low {
				out[field] = i
				return
			}
		}
	}
	if override != nil {
		matchOverride("period", override.Period)
		matchOverride("workshop", override.Workshop)
		matchOverride("productCode", override.ProductCode)
		matchOverride("batchNo", override.BatchNo)
		matchOverride("quantity", override.Quantity)
		matchOverride("unit", override.Unit)
	}

	for field, aliases := range headerAliases {
		if _, set := out[field]; set {
			continue
		}
		for i, nh := range normHeaders {
			if nh == "" {
				continue
			}
			for _, al := range aliases {
				if nh == al || strings.Contains(nh, al) {
					out[field] = i
					break
				}
			}
			if _, set := out[field]; set {
				break
			}
		}
	}
	return out
}

func cellAt(row []string, idx int) string {
	if idx < 0 || idx >= len(row) {
		return ""
	}
	return row[idx]
}

func isRowBlank(row []string) bool {
	for _, c := range row {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

// ComputeReconciliation runs deterministic financial reconciliation per F03–F06 & T02–T07.
func ComputeReconciliation(
	inbound []ReconSourceLine,
	consumption []ReconSourceLine,
	scopes []WorkshopScope,
	rule ReconRuleConfig,
) ([]ReconciliationResultItem, ReconSummary) {
	if rule.RuleVersion <= 0 {
		rule.RuleVersion = 1
	}
	scopeMap := map[string]WorkshopScope{}
	for _, sc := range scopes {
		scopeMap[sc.Workshop] = sc
	}

	type bucket struct {
		period, workshop, productCode, batchNo string
		inLines                                []ReconSourceLine
		outLines                               []ReconSourceLine
	}
	buckets := map[string]*bucket{}
	var order []string
	keyOf := func(l ReconSourceLine) string {
		// Exact key preserving workshop separation and leading zeros on batchNo (T04).
		return strings.Join([]string{l.Period, l.Workshop, l.ProductCode, l.BatchNo}, "|")
	}
	getBucket := func(l ReconSourceLine) *bucket {
		k := keyOf(l)
		b, ok := buckets[k]
		if !ok {
			b = &bucket{period: l.Period, workshop: l.Workshop, productCode: l.ProductCode, batchNo: l.BatchNo}
			buckets[k] = b
			order = append(order, k)
		}
		return b
	}
	for _, l := range inbound {
		b := getBucket(l)
		b.inLines = append(b.inLines, l)
	}
	for _, l := range consumption {
		b := getBucket(l)
		b.outLines = append(b.outLines, l)
	}
	sort.Strings(order)

	items := make([]ReconciliationResultItem, 0, len(order))
	summary := ReconSummary{
		RawInboundLines:     len(inbound),
		RawConsumptionLines: len(consumption),
	}

	for _, k := range order {
		b := buckets[k]
		item := ReconciliationResultItem{
			ItemKey:          k,
			Period:           b.period,
			Workshop:         b.workshop,
			ProductCode:      b.productCode,
			BatchNo:          b.batchNo,
			RuleVersion:      rule.RuleVersion,
			InboundLines:     b.inLines,
			ConsumptionLines: b.outLines,
			ReviewStatus:     "PENDING",
		}

		// Missing match key -> UNABLE_TO_RECONCILE (T04).
		if b.period == "" || b.workshop == "" || b.productCode == "" || b.batchNo == "" {
			item.Conclusion = "UNABLE_TO_RECONCILE"
			item.ReasonDetail = "匹配关键字段缺失（期间/车间/产品编码/批号），请补充源表关键键后重跑。"
			items = append(items, item)
			summary.UnableCount++
			continue
		}

		// Consumption-only records listed separately for ownership verification (F06).
		if len(b.inLines) == 0 && len(b.outLines) > 0 {
			sumOut, unitOut, errMsg := aggregateSide(b.outLines, rule.AllowLineMerge)
			item.ConsumptionQty = sumOut
			item.ConsumptionUnit = unitOut
			if errMsg != "" {
				item.Conclusion = "UNABLE_TO_RECONCILE"
				item.ReasonDetail = errMsg
				summary.UnableCount++
			} else {
				item.Conclusion = "CONSUMPTION_ONLY"
				item.ReasonDetail = "仅出现在耗用表，无对应入库明细，请核实批号归属或跨月入库。"
				summary.ExceptionCount++
			}
			items = append(items, item)
			continue
		}

		sumIn, unitIn, inErr := aggregateSide(b.inLines, rule.AllowLineMerge)
		item.InboundQty = sumIn
		item.InboundUnit = unitIn

		// Check workshop scope completeness before flagging missing consumption (F03/T03).
		if len(b.outLines) == 0 {
			sc, hasScope := scopeMap[b.workshop]
			if hasScope && !sc.HasConsumptionFile && !sc.DeclaredNoConsumption {
				item.Conclusion = "UNABLE_TO_RECONCILE"
				item.ReasonDetail = fmt.Sprintf("车间 %s 耗用文件未上传，补交文件前不得认定整车间或该批号漏填。", b.workshop)
				summary.UnableCount++
			} else if inErr != "" {
				item.Conclusion = "UNABLE_TO_RECONCILE"
				item.ReasonDetail = inErr
				summary.UnableCount++
			} else {
				item.Conclusion = "SUSPECTED_MISSING"
				item.ReasonDetail = fmt.Sprintf("车间 %s 耗用范围已核齐，但批号 %s 无对应耗用产出记录，疑似漏填。", b.workshop, b.batchNo)
				summary.ExceptionCount++
			}
			items = append(items, item)
			continue
		}

		sumOut, unitOut, outErr := aggregateSide(b.outLines, rule.AllowLineMerge)
		item.ConsumptionQty = sumOut
		item.ConsumptionUnit = unitOut

		if inErr != "" {
			item.Conclusion = "UNABLE_TO_RECONCILE"
			item.ReasonDetail = inErr
			summary.UnableCount++
			items = append(items, item)
			continue
		}
		if outErr != "" {
			item.Conclusion = "UNABLE_TO_RECONCILE"
			item.ReasonDetail = outErr
			summary.UnableCount++
			items = append(items, item)
			continue
		}

		// Blank numeric field must NEVER be treated as zero (F02/T06).
		if sumIn == nil || sumOut == nil {
			item.Conclusion = "UNABLE_TO_RECONCILE"
			item.ReasonDetail = "一侧数量字段为空白（空值不视作零），请补充有效数值后重跑。"
			summary.UnableCount++
			items = append(items, item)
			continue
		}

		// Unit mismatch without approved conversion -> UNABLE_TO_RECONCILE (F06/T06).
		inVal, outVal := *sumIn, *sumOut
		if !strings.EqualFold(unitIn, unitOut) {
			factorKey := strings.ToLower(unitOut) + "->" + strings.ToLower(unitIn)
			if factor, ok := rule.UnitFactors[factorKey]; ok && factor > 0 {
				outVal = outVal * factor
			} else {
				item.Conclusion = "UNABLE_TO_RECONCILE"
				item.ReasonDetail = fmt.Sprintf("单位不一致（入库 %q vs 耗用 %q）且无已批准换算口径，需补充单位或维护换算规则。", unitIn, unitOut)
				summary.UnableCount++
				items = append(items, item)
				continue
			}
		}

		diff := math.Round((inVal-outVal)*10000) / 10000
		item.DiffQty = &diff
		// Strictly greater than tolerance flags QTY_DIFF (T07: tolerance=2 -> |diff|==2 MATCHED, |diff|==3 QTY_DIFF).
		if math.Abs(diff) > rule.Tolerance+1e-9 {
			item.Conclusion = "QTY_DIFF"
			sign := ""
			if diff > 0 {
				sign = "+"
			}
			item.ReasonDetail = fmt.Sprintf("入库减耗用产出差额 %s%g %s（容差 %g），请定位两侧源行核实并记录处置意见。", sign, diff, unitIn, rule.Tolerance)
			summary.ExceptionCount++
		} else {
			item.Conclusion = "MATCHED"
			if len(b.inLines) > 1 || len(b.outLines) > 1 {
				item.ReasonDetail = fmt.Sprintf("同键多行按规则 v%d 汇总一致（保留 %d 条入库原行、%d 条耗用原行可展开追溯）。", rule.RuleVersion, len(b.inLines), len(b.outLines))
			} else {
				item.ReasonDetail = fmt.Sprintf("入库与耗用产出在规则 v%d 容差（%g）内一致。", rule.RuleVersion, rule.Tolerance)
			}
			summary.MatchedCount++
		}
		items = append(items, item)
	}

	summary.TotalObjects = len(items)
	summary.HasUnresolvedGaps = summary.UnableCount > 0 || summary.ExceptionCount > 0
	return items, summary
}

func aggregateSide(lines []ReconSourceLine, allowMerge bool) (*float64, string, string) {
	if len(lines) == 0 {
		return nil, "", ""
	}
	if len(lines) > 1 && !allowMerge {
		return nil, lines[0].Unit, fmt.Sprintf("同键存在 %d 条明细行，当前规则未允许同键汇总，请切换规则或人工复核。", len(lines))
	}
	unit := strings.TrimSpace(lines[0].Unit)
	if unit == "" {
		return nil, "", "源行缺少单位字段，无法参与确定性核对。"
	}
	var sum float64
	for _, l := range lines {
		if l.Qty == nil {
			return nil, unit, fmt.Sprintf("%s/%s 第 %d 行数量为空（空值不视作零），无法核对。", l.FileName, l.SheetName, l.RowNumber)
		}
		if !strings.EqualFold(strings.TrimSpace(l.Unit), unit) {
			return nil, unit, fmt.Sprintf("同侧多行存在不同单位（%q 与 %q），无已批准换算口径。", unit, l.Unit)
		}
		sum += *l.Qty
	}
	sum = math.Round(sum*10000) / 10000
	return &sum, unit, ""
}

// ExportReconciliationReport generates a real 3-sheet formatted .xlsx discrepancy report (F08/R04/T10).
// Draft exports carry prominent draft warnings; reports with unresolved gaps NEVER display "全部通过".
func ExportReconciliationReport(
	taskID, taskTitle, period string,
	ruleVersion int,
	isDraft bool,
	confirmedBy string,
	scopes []WorkshopScope,
	items []ReconciliationResultItem,
	summary ReconSummary,
) ([]byte, string, error) {
	f := excelize.NewFile()
	defer f.Close()

	// Sheet 1: 概览与范围完整性
	const shOverview = "概览与范围完整性"
	_ = f.SetSheetName("Sheet1", shOverview)

	banner := "正式核对报告（已锁定）"
	if isDraft {
		banner = "【草稿 DRAFT — 包含未确认项或待补资料，不作为正式交付依据】"
	} else if summary.UnableCount > 0 {
		banner = "正式核对报告（含已披露缺口/无法核对项 — 非完整核齐）"
	} else if summary.ExceptionCount > 0 {
		banner = "正式核对报告（存在已确认差异项 — 原差额已保留）"
	}

	overviewRows := [][]any{
		{"财务耗用核对差异报告", banner},
		{"任务号", taskID},
		{"任务名称", taskTitle},
		{"核对期间", period},
		{"规则版本", fmt.Sprintf("v%d", ruleVersion)},
		{"交付类型", map[bool]string{true: "草稿 (DRAFT)", false: "正式版 (OFFICIAL)"}[isDraft]},
		{"最终确认人", confirmedBy},
		{},
		{"统计指标", "数值"},
		{"核对对象总数", summary.TotalObjects},
		{"一致项", summary.MatchedCount},
		{"异常项（数量差异/疑似漏填/仅耗用侧）", summary.ExceptionCount},
		{"无法核对项（缺文件/单位冲突/空值）", summary.UnableCount},
		{"入库明细原始行数", summary.RawInboundLines},
		{"耗用产出原始行数", summary.RawConsumptionLines},
		{},
		{"车间范围", "入库文件", "耗用文件", "声明无耗用", "备注"},
	}
	for _, sc := range scopes {
		overviewRows = append(overviewRows, []any{sc.Workshop, sc.HasInboundFile, sc.HasConsumptionFile, sc.DeclaredNoConsumption, sc.Note})
	}
	for rIdx, row := range overviewRows {
		cell, _ := excelize.CoordinatesToCellName(1, rIdx+1)
		_ = f.SetSheetRow(shOverview, cell, &row)
	}

	// Sheet 2: 核对差异明细
	const shDetail = "核对差异明细"
	_, _ = f.NewSheet(shDetail)
	headers := []any{"期间", "车间", "产品编码", "批号(文本)", "入库数量", "入库单位", "耗用产出", "耗用单位", "原差额(保留)", "结论", "审核状态", "审核人", "处置意见", "规则版本", "处理依据"}
	_ = f.SetSheetRow(shDetail, "A1", &headers)

	// Sort exceptions & unable-to-reconcile first (F06/Q22).
	sorted := append([]ReconciliationResultItem(nil), items...)
	rankConc := func(c string) int {
		switch c {
		case "QTY_DIFF", "SUSPECTED_MISSING", "CONSUMPTION_ONLY":
			return 0
		case "UNABLE_TO_RECONCILE":
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		return rankConc(sorted[i].Conclusion) < rankConc(sorted[j].Conclusion)
	})

	for i, it := range sorted {
		r := i + 2
		row := []any{
			it.Period, it.Workshop, it.ProductCode, it.BatchNo,
			nullableNum(it.InboundQty), it.InboundUnit,
			nullableNum(it.ConsumptionQty), it.ConsumptionUnit,
			nullableNum(it.DiffQty), it.Conclusion, it.ReviewStatus,
			it.ReviewerID, it.DispositionNote, fmt.Sprintf("v%d", it.RuleVersion), it.ReasonDetail,
		}
		cell, _ := excelize.CoordinatesToCellName(1, r)
		_ = f.SetSheetRow(shDetail, cell, &row)
		// Explicitly enforce string type on BatchNo column D to preserve leading zeros.
		batchCell, _ := excelize.CoordinatesToCellName(4, r)
		_ = f.SetCellStr(shDetail, batchCell, it.BatchNo)
	}

	// Sheet 3: 原始行溯源清单
	const shTrace = "原始行溯源清单"
	_, _ = f.NewSheet(shTrace)
	traceHeaders := []any{"核对对象键", "批号", "数据侧", "源文件", "工作表", "行号", "原始值", "参与计算值", "单位"}
	_ = f.SetSheetRow(shTrace, "A1", &traceHeaders)
	tr := 2
	for _, it := range sorted {
		for _, ln := range append(append([]ReconSourceLine(nil), it.InboundLines...), it.ConsumptionLines...) {
			row := []any{it.ItemKey, ln.BatchNo, string(ln.Side), ln.FileName, ln.SheetName, ln.RowNumber, ln.RawQty, nullableNum(ln.Qty), ln.Unit}
			cell, _ := excelize.CoordinatesToCellName(1, tr)
			_ = f.SetSheetRow(shTrace, cell, &row)
			tr++
		}
	}

	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, "", fmt.Errorf("write recon report xlsx: %w", err)
	}
	return buf.Bytes(), banner, nil
}

func nullableNum(v *float64) any {
	if v == nil {
		return ""
	}
	return *v
}
