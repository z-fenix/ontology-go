package query

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/parquet-go/parquet-go"
	"github.com/xuri/excelize/v2"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxAsyncStreamExportRows caps million-row S3 async streaming exports.
	MaxAsyncStreamExportRows = 5_000_000
	// AsyncExportBatchSize is the keyset batch size streamed per page into S3 multipart upload.
	AsyncExportBatchSize = 2_000
)

func (s *Service) exportBlobStorage() attachment.BlobStorage {
	if s.ReportBlobs != nil {
		return s.ReportBlobs
	}
	if s.Attachments != nil && s.Attachments.Blobs != nil {
		return s.Attachments.Blobs
	}
	return nil
}

func exportContentTypeAndExt(format string) (string, string) {
	switch format {
	case "xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", "xlsx"
	case "parquet":
		return "application/vnd.apache.parquet", "parquet"
	default:
		return "text/csv; charset=utf-8", "csv"
	}
}

func exportFilename(ontology, objectType, jobID, ext string) string {
	safeName := strings.NewReplacer(" ", "_", "@", "iface_").Replace(strings.ToLower(objectType))
	if safeName == "" {
		safeName = "objects"
	}
	return fmt.Sprintf("%s_%s_%s.%s", ontology, safeName, jobID, ext)
}

func (s *Service) startAsyncStreamExport(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	format string,
	req ExportRequest,
) (*ExportOutcome, error) {
	blobs := s.exportBlobStorage()
	if blobs == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "EXPORT_STORAGE_UNAVAILABLE",
			"S3 object storage is required for async_stream exports")
	}

	orgID := c.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	est := s.exportStore()
	pol, err := est.GetExportPolicy(ctx, orgID)
	if err != nil {
		return nil, err
	}

	maxRows := MaxAsyncStreamExportRows
	if req.MaxRows > 0 {
		if req.MaxRows > MaxAsyncStreamExportRows {
			return nil, apperr.BadRequest("EXPORT_ROW_LIMIT_EXCEEDED",
				"requested maxRows (%d) exceeds async_stream limit (%d)", req.MaxRows, MaxAsyncStreamExportRows)
		}
		maxRows = req.MaxRows
	}

	// Synchronous preflight: verify target existence, Purpose, Markings, field clearances, and probe first row!
	probePage, targetOTName, iface, err := s.fetchExportPage(ctx, c, ont, req, 1, "")
	if err != nil {
		return nil, err
	}
	ot := ont.ObjectTypes[targetOTName]

	redactedSet := map[string]struct{}{}
	markingSet := map[string]struct{}{}
	bestSens := ""
	inspectOT := func(t *spec.ObjectType) {
		if t == nil {
			return
		}
		bestSens = maxSensitivity(bestSens, objectTypeSensitivity(t))
		for _, m := range t.Markings {
			if m != "" {
				markingSet[m] = struct{}{}
			}
		}
		for _, pn := range t.PropertyOrder {
			if prop := t.Properties[pn]; prop != nil {
				for _, m := range prop.Markings {
					if m != "" {
						markingSet[m] = struct{}{}
					}
				}
			}
		}
	}
	inspectOT(ot)
	for _, r := range probePage.Data {
		if ot == nil && r.Type != "" {
			inspectOT(ont.ObjectTypes[r.Type])
		}
		for _, f := range r.Redacted {
			if f != "" {
				redactedSet[f] = struct{}{}
			}
		}
		for _, m := range r.Markings {
			if m != "" {
				markingSet[m] = struct{}{}
			}
		}
	}
	redactedCols := sortedKeys(redactedSet)
	markingsSeen := sortedKeys(markingSet)

	// Synchronous HTTP 428 checkpoint justification gate before accepting async job!
	requires428 := pol.ExportRequire428OnSensitive && (sensitivityRank(bestSens) >= sensitivityRank("CONFIDENTIAL") || len(markingsSeen) > 0)
	justification := strings.TrimSpace(req.Justification)
	if requires428 && len([]rune(justification)) < MinExportJustificationLen {
		return nil, apperr.New(http.StatusPreconditionRequired, "EXPORT_JUSTIFICATION_REQUIRED",
			"exporting sensitive or marking-protected objects (%s) requires X-Onto-Checkpoint-Justification (>= %d characters)",
			targetOTName, MinExportJustificationLen)
	}

	// Estimate total rows via governed count aggregate for Four-Eyes threshold check & UI progress bar.
	var totalEst int64
	if estCnt, ok := s.estimateExportRowCount(ctx, c, req, targetOTName); ok {
		totalEst = estCnt
	} else {
		totalEst = int64(len(probePage.Data))
	}

	payloadMap := map[string]any{}
	if raw, merr := json.Marshal(req); merr == nil {
		_ = json.Unmarshal(raw, &payloadMap)
	}

	// Synchronous Four-Eyes approval gate when estimated rows exceed organization threshold.
	if req.ApprovedJobID == "" && pol.ExportApprovalThresholdRows > 0 && totalEst > int64(pol.ExportApprovalThresholdRows) {
		job, jerr := est.CreateExportJob(ctx, ExportJob{
			OrgID:           orgID,
			Ontology:        ont.APIName,
			ObjectType:      targetOTName,
			Format:          format,
			Mode:            "async_stream",
			TotalEstimated:  totalEst,
			RedactedColumns: redactedCols,
			MarkingsSeen:    markingsSeen,
			Justification:   justification,
			Status:          "PENDING_APPROVAL",
			RequestedBy:     c.ID,
			RequestPayload:  payloadMap,
		})
		if jerr != nil {
			return nil, jerr
		}
		if s.Notify != nil {
			_, _ = s.Notify.Emit(ctx, notify.Event{
				Ontology:        ont.APIName,
				Category:        "ACTION_APPROVAL",
				Severity:        "WARNING",
				Title:           fmt.Sprintf("Streaming export approval requested: %s (~%d rows)", targetOTName, totalEst),
				Body:            fmt.Sprintf("User %s requested async streaming %s export from %s. Justification: %s", c.ID, strings.ToUpper(format), targetOTName, justification),
				ResourceKind:    "EXPORT_JOB",
				ResourceID:      job.ID,
				RequesterID:     c.ID,
				ExcludeActorID:  c.ID,
				RecipientGroups: []string{"sys_admin", "platform_admin"},
			})
		}
		return &ExportOutcome{
			PendingApproval: true,
			AsyncStream:     true,
			Job:             job,
			OntologyVersion: ont.Version,
			Sensitivity:     bestSens,
		}, nil
	}

	exportID := req.ApprovedJobID
	if exportID == "" {
		exportID = "exp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	job, err := est.CreateExportJob(ctx, ExportJob{
		ID:              exportID,
		OrgID:           orgID,
		Ontology:        ont.APIName,
		ObjectType:      targetOTName,
		Format:          format,
		Mode:            "async_stream",
		TotalEstimated:  totalEst,
		RedactedColumns: redactedCols,
		MarkingsSeen:    markingsSeen,
		Justification:   justification,
		Status:          "RUNNING",
		RequestedBy:     c.ID,
		RequestPayload:  payloadMap,
	})
	if err != nil {
		return nil, err
	}

	bgCtx := s.detachedExportContext(ctx, c, ont.APIName)
	go s.runAsyncStreamExport(bgCtx, c, ont, ot, iface, format, req, job, maxRows, bestSens, blobs)

	return &ExportOutcome{
		AsyncStream:     true,
		Job:             job,
		OntologyVersion: ont.Version,
		Sensitivity:     bestSens,
	}, nil
}

// LaunchApprovedAsyncStreamExport transitions an approved async_stream export job to RUNNING and
// starts the background keyset S3 streaming worker under the caller's security context.
func (s *Service) LaunchApprovedAsyncStreamExport(ctx context.Context, c Caller, ontName string, job *ExportJob) (*ExportJob, error) {
	blobs := s.exportBlobStorage()
	if blobs == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "EXPORT_STORAGE_UNAVAILABLE", "S3 storage unavailable")
	}
	ont, err := s.ontology(omsclient.WithOntology(ctx, ontName), nil)
	if err != nil {
		return nil, err
	}
	var req ExportRequest
	if raw, merr := json.Marshal(job.RequestPayload); merr == nil {
		_ = json.Unmarshal(raw, &req)
	}
	req.ObjectType = job.ObjectType
	req.Format = job.Format
	req.Mode = "async_stream"
	req.Justification = job.Justification
	req.ApprovedJobID = job.ID

	if ss, ok := s.exportStore().(StreamingExportStore); ok {
		if updated, uerr := ss.MarkExportJobRunning(ctx, ontName, job.ID); uerr == nil && updated != nil {
			job = updated
		}
	}
	ot := ont.ObjectTypes[job.ObjectType]
	var iface *spec.InterfaceType
	if strings.HasPrefix(job.ObjectType, "@") {
		iface = ont.InterfaceTypes[strings.TrimPrefix(job.ObjectType, "@")]
	}
	maxRows := MaxAsyncStreamExportRows
	if req.MaxRows > 0 && req.MaxRows < maxRows {
		maxRows = req.MaxRows
	}
	bgCtx := s.detachedExportContext(ctx, c, ontName)
	go s.runAsyncStreamExport(bgCtx, c, ont, ot, iface, job.Format, req, job, maxRows, objectTypeSensitivity(ot), blobs)
	return job, nil
}

func (s *Service) detachedExportContext(src context.Context, c Caller, ontName string) context.Context {
	bg := context.Background()
	bg = omsclient.WithOntology(bg, ontName)
	if br := tenant.BranchFrom(src); br != "" {
		bg = tenant.WithBranch(bg, br)
	}
	if ov := objstore.ScenarioOverlayFromContext(src); ov != nil {
		bg = objstore.WithScenarioOverlay(bg, ov)
	}
	return s.withBranchMain(callerCtx(bg, c))
}

func (s *Service) fetchExportPage(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	req ExportRequest,
	pageSize int,
	pageToken string,
) (*Page, string, *spec.InterfaceType, error) {
	targetOTName := strings.TrimSpace(req.ObjectType)
	var page *Page
	var err error
	switch {
	case req.SavedObjectSetID != "":
		page, err = s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
			ObjectSet:       objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: req.SavedObjectSetID}},
			OrderBy:         req.OrderBy,
			PageSize:        pageSize,
			PageToken:       pageToken,
			OntologyVersion: req.OntologyVersion,
		})
	case req.ObjectSet != nil:
		page, err = s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
			ObjectSet:       *req.ObjectSet,
			OrderBy:         req.OrderBy,
			PageSize:        pageSize,
			PageToken:       pageToken,
			OntologyVersion: req.OntologyVersion,
		})
	default:
		if targetOTName == "" {
			return nil, "", nil, apperr.BadRequest("MISSING_OBJECT_TYPE", "objectType, objectSet, or savedObjectSetId is required")
		}
		page, err = s.Search(ctx, c, targetOTName, SearchRequest{
			Where:           req.Where,
			OrderBy:         req.OrderBy,
			PageSize:        pageSize,
			PageToken:       pageToken,
			OntologyVersion: req.OntologyVersion,
		})
	}
	if err != nil {
		return nil, "", nil, err
	}
	var iface *spec.InterfaceType
	if req.SavedObjectSetID != "" || req.ObjectSet != nil {
		var rawDef objstore.ObjectSetDef
		if req.SavedObjectSetID != "" {
			rawDef = objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: req.SavedObjectSetID}}
		} else {
			rawDef = *req.ObjectSet
		}
		if expanded, eerr := s.expandObjectSet(ctx, ont.APIName, c, &rawDef, 0, nil); eerr == nil {
			if objectSetHasVirtualSpatialJoin(ont, expanded) {
				if target, terr := inspectCrossStorageTarget(ont, expanded, 0); terr == nil {
					if target.Kind == objstore.SetTargetInterface {
						iface = ont.InterfaceTypes[target.Name]
						if targetOTName == "" && iface != nil {
							targetOTName = "@" + iface.APIName
						}
					} else if targetOTName == "" {
						targetOTName = target.Name
					}
				}
			} else if plan, perr := objstore.InspectObjectSet(ont, expanded, nil); perr == nil {
				if plan.Target.Kind == objstore.SetTargetInterface {
					iface = ont.InterfaceTypes[plan.Target.Name]
					if targetOTName == "" && iface != nil {
						targetOTName = "@" + iface.APIName
					}
				} else if targetOTName == "" && plan.Target.Name != "" {
					targetOTName = plan.Target.Name
				}
			}
		}
	}
	if strings.HasPrefix(targetOTName, "@") && iface == nil {
		iface = ont.InterfaceTypes[strings.TrimPrefix(targetOTName, "@")]
	}
	if targetOTName == "" && len(page.Data) > 0 {
		targetOTName = page.Data[0].Type
	}
	return page, targetOTName, iface, nil
}

func (s *Service) estimateExportRowCount(ctx context.Context, c Caller, req ExportRequest, targetOTName string) (int64, bool) {
	metrics := []objstore.Metric{{Op: "count", Name: "cnt"}}
	var res *AggregateResult
	var err error
	switch {
	case req.SavedObjectSetID != "":
		res, err = s.ObjectSetAggregate(ctx, c, ObjectSetAggregateRequest{
			ObjectSet:       objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: req.SavedObjectSetID}},
			Metrics:         metrics,
			OntologyVersion: req.OntologyVersion,
		})
	case req.ObjectSet != nil:
		res, err = s.ObjectSetAggregate(ctx, c, ObjectSetAggregateRequest{
			ObjectSet:       *req.ObjectSet,
			Metrics:         metrics,
			OntologyVersion: req.OntologyVersion,
		})
	case targetOTName != "":
		res, err = s.Aggregate(ctx, c, targetOTName, AggregateRequest{
			Where:           req.Where,
			Metrics:         metrics,
			OntologyVersion: req.OntologyVersion,
		})
	default:
		return 0, false
	}
	if err != nil || res == nil || len(res.Groups) == 0 {
		return 0, false
	}
	switch v := res.Groups[0].Metrics["cnt"].(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case float64:
		return int64(v), true
	}
	return 0, false
}

func (s *Service) runAsyncStreamExport(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	iface *spec.InterfaceType,
	format string,
	req ExportRequest,
	job *ExportJob,
	maxRows int,
	bestSens string,
	blobs attachment.BlobStorage,
) {
	est := s.exportStore()
	fail := func(err error) {
		if ss, ok := est.(StreamingExportStore); ok {
			_ = ss.FailExportJob(ctx, ont.APIName, job.ID, err.Error())
		}
	}

	contentType, ext := exportContentTypeAndExt(format)
	s3Key := fmt.Sprintf("exports/%s/%s/%s.%s", job.OrgID, ont.APIName, job.ID, ext)
	exportedAt := time.Now().UTC()
	digestInput := fmt.Sprintf("%s|%s|%s|%s|%s|%s", job.OrgID, ont.APIName, job.ObjectType, c.ID, job.ID, exportedAt.Format(time.RFC3339Nano))
	sum := sha256.Sum256([]byte(digestInput))
	digestHex := hex.EncodeToString(sum[:])
	watermark := fmt.Sprintf("actor=%s | org=%s | exportId=%s | ts=%s | sha256=%s",
		c.ID, job.OrgID, job.ID, exportedAt.Format(time.RFC3339), digestHex[:16])

	redactedSet := map[string]struct{}{}
	markingSet := map[string]struct{}{}
	for _, r := range job.RedactedColumns {
		redactedSet[r] = struct{}{}
	}
	for _, m := range job.MarkingsSeen {
		markingSet[m] = struct{}{}
	}

	// Fetch first batch to lock export column list (excluding all __redacted and vector properties).
	firstPage, _, _, err := s.fetchExportPage(ctx, c, ont, req, min(AsyncExportBatchSize, maxRows), "")
	if err != nil {
		fail(err)
		return
	}
	for _, r := range firstPage.Data {
		for _, f := range r.Redacted {
			redactedSet[f] = struct{}{}
		}
		for _, m := range r.Markings {
			markingSet[m] = struct{}{}
		}
	}
	columns := resolveExportColumnsWithInterface(ot, iface, firstPage.Data, req.Columns, redactedSet)
	if len(columns) == 0 {
		columns = []string{"_pk"}
	}

	pr, pw := io.Pipe()
	type uploadOutcome struct {
		bytes int64
		err   error
	}
	uploadDone := make(chan uploadOutcome, 1)
	go func() {
		var n int64
		var uerr error
		if sbs, ok := blobs.(attachment.StreamBlobStorage); ok {
			n, uerr = sbs.PutStream(ctx, s3Key, contentType, pr)
		} else {
			data, rerr := io.ReadAll(pr)
			if rerr != nil {
				uerr = rerr
			} else {
				n = int64(len(data))
				uerr = blobs.PutObject(ctx, s3Key, contentType, data)
			}
		}
		_ = pr.Close()
		uploadDone <- uploadOutcome{bytes: n, err: uerr}
	}()

	var processedRows int64
	var lastCursor string
	var samplePKs []string
	writeBatch := func(batch []ObjectView, nextCursor string) error {
		for _, r := range batch {
			if len(samplePKs) < audit.MaxSamplePKs && r.PK != "" {
				samplePKs = append(samplePKs, r.PK)
			}
			for _, f := range r.Redacted {
				redactedSet[f] = struct{}{}
			}
			for _, m := range r.Markings {
				markingSet[m] = struct{}{}
			}
		}
		processedRows += int64(len(batch))
		lastCursor = nextCursor
		if ss, ok := est.(StreamingExportStore); ok {
			_ = ss.UpdateExportJobProgress(ctx, ont.APIName, job.ID, processedRows, lastCursor, sortedKeys(redactedSet), sortedKeys(markingSet))
		}
		return nil
	}

	streamAllBatches := func(emit func(batch []ObjectView) error) error {
		curPage := firstPage
		for {
			if len(curPage.Data) > 0 {
				if err := emit(curPage.Data); err != nil {
					return err
				}
			}
			if err := writeBatch(curPage.Data, curPage.NextPageToken); err != nil {
				return err
			}
			if curPage.NextPageToken == "" || len(curPage.Data) == 0 || int(processedRows) >= maxRows {
				break
			}
			rem := maxRows - int(processedRows)
			nextSize := min(AsyncExportBatchSize, rem)
			nextPage, _, _, perr := s.fetchExportPage(ctx, c, ont, req, nextSize, curPage.NextPageToken)
			if perr != nil {
				return perr
			}
			curPage = nextPage
		}
		return nil
	}

	var writeErr error
	switch format {
	case "parquet":
		writeErr = streamWatermarkedParquet(pw, ont.APIName, job.ObjectType, columns, ot, iface, watermark, c.ID, job.OrgID, job.ID, digestHex, exportedAt, sortedKeys(redactedSet), streamAllBatches)
	case "xlsx":
		writeErr = streamWatermarkedXLSX(pw, job.ObjectType, columns, ot, watermark, c.ID, job.OrgID, job.ID, digestHex, streamAllBatches)
	default:
		writeErr = streamWatermarkedCSV(pw, columns, ot, watermark, streamAllBatches)
	}
	if writeErr != nil {
		_ = pw.CloseWithError(writeErr)
		<-uploadDone
		fail(writeErr)
		return
	}
	if cerr := pw.Close(); cerr != nil {
		<-uploadDone
		fail(cerr)
		return
	}

	up := <-uploadDone
	if up.err != nil {
		fail(up.err)
		return
	}

	redactedCols := sortedKeys(redactedSet)
	markingsSeen := sortedKeys(markingSet)
	if ss, ok := est.(StreamingExportStore); ok {
		if _, err := ss.CompleteStreamExportJob(ctx, ont.APIName, job.ID, int(processedRows), processedRows, redactedCols, markingsSeen, digestHex, s3Key, up.bytes); err != nil {
			fail(err)
			return
		}
	} else {
		_, _ = est.CompleteExportJob(ctx, ont.APIName, job.ID, int(processedRows), redactedCols, markingsSeen, digestHex)
	}

	if s.ReadAudit != nil {
		_, _ = s.ReadAudit.RecordRead(ctx, audit.ReadAuditEvent{
			OrgID:          job.OrgID,
			Ontology:       ont.APIName,
			Channel:        ExportAuditChannel,
			Operation:      "EXPORT",
			Actor:          c.ID,
			ActorRoles:     c.Roles,
			ObjectType:     job.ObjectType,
			ObjectPK:       job.ID,
			Sensitivity:    bestSens,
			Markings:       markingsSeen,
			QueryHash:      audit.QueryHash(req),
			ReturnedCount:  int(processedRows),
			SamplePKs:      samplePKs,
			RedactedFields: redactedCols,
			Outcome:        "ALLOWED",
			Metadata: map[string]any{
				"exportId":        job.ID,
				"mode":            "async_stream",
				"format":          format,
				"s3Key":           s3Key,
				"byteSize":        up.bytes,
				"watermark":       watermark,
				"watermarkDigest": digestHex,
				"justification":   job.Justification,
			},
		})
	}
}

func streamWatermarkedCSV(w io.Writer, columns []string, ot *spec.ObjectType, watermark string, iterate func(func([]ObjectView) error) error) error {
	if _, err := w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "# ONTO_EXPORT_WATERMARK: "+watermark+"\n"); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(columns); err != nil {
		return err
	}
	record := make([]string, len(columns))
	err := iterate(func(batch []ObjectView) error {
		for _, r := range batch {
			for i, col := range columns {
				record[i] = exportCellString(r, col, ot)
			}
			if err := cw.Write(record); err != nil {
				return err
			}
		}
		cw.Flush()
		return cw.Error()
	})
	if err != nil {
		return err
	}
	cw.Flush()
	return cw.Error()
}

func streamWatermarkedParquet(
	w io.Writer,
	ontName, objectType string,
	columns []string,
	ot *spec.ObjectType,
	iface *spec.InterfaceType,
	watermark, actor, orgID, exportID, digest string,
	exportedAt time.Time,
	redactedCols []string,
	iterate func(func([]ObjectView) error) error,
) error {
	group := parquet.Group{}
	colKinds := make(map[string]spec.BaseType, len(columns))
	for _, col := range columns {
		var base spec.BaseType = spec.TString
		if col != "_objectType" && col != "_pk" {
			if ot != nil && ot.Properties[col] != nil && ot.Properties[col].Type.Base != spec.TArray {
				base = ot.Properties[col].Type.Base
			} else if iface != nil && iface.Properties[col] != nil && iface.Properties[col].Type.Base != spec.TArray {
				base = iface.Properties[col].Type.Base
			}
		}
		switch base {
		case spec.TBoolean:
			group[col] = parquet.Optional(parquet.Leaf(parquet.BooleanType))
			colKinds[col] = spec.TBoolean
		case spec.TInteger, spec.TLong:
			group[col] = parquet.Optional(parquet.Leaf(parquet.Int64Type))
			colKinds[col] = spec.TLong
		case spec.TDouble, spec.TDecimal:
			group[col] = parquet.Optional(parquet.Leaf(parquet.DoubleType))
			colKinds[col] = spec.TDouble
		default:
			group[col] = parquet.Optional(parquet.String())
			colKinds[col] = spec.TString
		}
	}
	schema := parquet.NewSchema("onto_export", group)
	type colPlan struct {
		name     string
		baseType spec.BaseType
		colIndex int
	}
	plans := make([]colPlan, len(columns))
	for _, col := range columns {
		leaf, ok := schema.Lookup(col)
		if !ok {
			return fmt.Errorf("parquet export schema lookup failed for column %q", col)
		}
		plans[leaf.ColumnIndex] = colPlan{name: col, baseType: colKinds[col], colIndex: leaf.ColumnIndex}
	}
	cfg, err := parquet.NewWriterConfig(
		schema,
		parquet.MaxRowsPerRowGroup(10_000),
		parquet.KeyValueMetadata(HeaderExportWatermark, watermark),
		parquet.KeyValueMetadata(HeaderExportID, exportID),
		parquet.KeyValueMetadata("X-Onto-Ontology", ontName),
		parquet.KeyValueMetadata("X-Onto-Object-Type", objectType),
		parquet.KeyValueMetadata("X-Onto-Actor", actor),
		parquet.KeyValueMetadata("X-Onto-Org-Id", orgID),
		parquet.KeyValueMetadata("X-Onto-Exported-At", exportedAt.UTC().Format(time.RFC3339)),
		parquet.KeyValueMetadata("X-Onto-Watermark-Digest", digest),
		parquet.KeyValueMetadata(HeaderExportRedacted, strings.Join(redactedCols, ",")),
	)
	if err != nil {
		return err
	}
	pw := parquet.NewWriter(w, cfg)
	err = iterate(func(batch []ObjectView) error {
		pqRows := make([]parquet.Row, len(batch))
		for ri, r := range batch {
			vals := make([]parquet.Value, len(plans))
			for _, p := range plans {
				raw := exportCellValue(r, p.name, ot)
				typed, isNull := coerceParquetCell(raw, p.baseType)
				if isNull {
					vals[p.colIndex] = parquet.NullValue().Level(0, 0, p.colIndex)
				} else {
					vals[p.colIndex] = parquet.ValueOf(typed).Level(0, 1, p.colIndex)
				}
			}
			pqRows[ri] = parquet.Row(vals)
		}
		_, werr := pw.WriteRows(pqRows)
		return werr
	})
	if err != nil {
		_ = pw.Close()
		return err
	}
	return pw.Close()
}

func streamWatermarkedXLSX(
	w io.Writer,
	objectType string,
	columns []string,
	ot *spec.ObjectType,
	watermark, actor, orgID, exportID, digest string,
	iterate func(func([]ObjectView) error) error,
) error {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	sheet := "Export"
	if objectType != "" {
		clean := strings.Map(func(r rune) rune {
			if strings.ContainsRune(`\/?*[]`, r) {
				return '_'
			}
			return r
		}, objectType)
		if len(clean) > 28 {
			clean = clean[:28]
		}
		if clean != "" {
			sheet = clean
		}
	}
	_ = f.SetSheetName(f.GetSheetName(0), sheet)
	_ = f.SetHeaderFooter(sheet, &excelize.HeaderFooterOptions{
		OddHeader:  "&L" + watermark,
		EvenHeader: "&L" + watermark,
		OddFooter:  "&RCONFIDENTIAL - " + exportID,
	})
	_ = f.SetDocProps(&excelize.DocProperties{
		Creator:     actor,
		Title:       fmt.Sprintf("Governed Ontology Export (%s)", objectType),
		Subject:     watermark,
		Description: fmt.Sprintf("org=%s exportId=%s sha256=%s", orgID, exportID, digest),
	})

	sw, err := f.NewStreamWriter(sheet)
	if err != nil {
		return err
	}
	if err := sw.SetRow("A1", []any{"ONTO_EXPORT_WATERMARK: " + watermark}); err != nil {
		return err
	}
	hdrRow := make([]any, len(columns))
	for i, col := range columns {
		hdrRow[i] = col
	}
	if err := sw.SetRow("A2", hdrRow); err != nil {
		return err
	}
	rowIdx := 3
	err = iterate(func(batch []ObjectView) error {
		for _, r := range batch {
			vals := make([]any, len(columns))
			for i, col := range columns {
				vals[i] = exportCellString(r, col, ot)
			}
			cell, _ := excelize.CoordinatesToCellName(1, rowIdx)
			if err := sw.SetRow(cell, vals); err != nil {
				return err
			}
			rowIdx++
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := sw.Flush(); err != nil {
		return err
	}
	_, err = f.WriteTo(w)
	return err
}

func (h *Handler) downloadStreamedExportArtifact(w http.ResponseWriter, r *http.Request, c Caller, job *ExportJob) {
	blobs := h.Service.exportBlobStorage()
	if blobs == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "EXPORT_STORAGE_UNAVAILABLE", "S3 storage is not configured"))
		return
	}
	contentType, ext := exportContentTypeAndExt(job.Format)
	filename := exportFilename(job.Ontology, job.ObjectType, job.ID, ext)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Channel:        ExportAuditChannel,
		Operation:      "EXPORT_DOWNLOAD",
		ObjectType:     job.ObjectType,
		ObjectPK:       job.ID,
		Markings:       job.MarkingsSeen,
		ReturnedCount:  job.RowCount,
		RedactedFields: job.RedactedColumns,
		Outcome:        "ALLOWED",
		Metadata: map[string]any{
			"exportId": job.ID,
			"s3Key":    job.S3Key,
			"byteSize": job.ByteSize,
			"presign":  strings.EqualFold(r.URL.Query().Get("presign"), "true"),
		},
	}) {
		return
	}

	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("presign")), "true") {
		signed, err := blobs.PresignGet(job.S3Key, filename, contentType, 15*time.Minute, time.Now().UTC())
		if err != nil {
			httpx.WriteError(w, r, apperr.New(http.StatusBadGateway, "EXPORT_PRESIGN_FAILED", "presign S3 export: %v", err))
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"jobId":       job.ID,
			"filename":    filename,
			"contentType": contentType,
			"byteSize":    job.ByteSize,
			"rowCount":    job.RowCount,
			"download":    signed,
		})
		return
	}

	maxRead := max(job.ByteSize+1024, 256<<20)
	data, err := blobs.GetObject(r.Context(), job.S3Key, maxRead)
	if err != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusBadGateway, "EXPORT_DOWNLOAD_FAILED", "read streamed export artifact: %v", err))
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set(HeaderExportID, job.ID)
	w.Header().Set(HeaderExportRowCount, strconv.Itoa(job.RowCount))
	if len(job.RedactedColumns) > 0 {
		w.Header().Set(HeaderExportRedacted, strings.Join(job.RedactedColumns, ","))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
