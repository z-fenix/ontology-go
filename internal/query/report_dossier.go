package query

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// ReportDossierAuditChannel identifies parameterized object dossier generations inside audit.read_log.
	ReportDossierAuditChannel = "report_dossier"
	// MaxDossierBatchObjects caps batch ObjectSet ZIP dossier exports to protect memory & PDF latency.
	MaxDossierBatchObjects = 100
	// HeaderDossierJobID surfaces the persisted dossier job ledger ID on download responses.
	HeaderDossierJobID = "X-Onto-Dossier-Job-Id"
)

// LiveReportDossierJob records one single-PDF or batch-ZIP parameterized object dossier run.
type LiveReportDossierJob struct {
	ID              string    `json:"dossierJobId"`
	OrgID           string    `json:"orgId,omitempty"`
	Ontology        string    `json:"ontology"`
	ReportID        string    `json:"reportId"`
	Mode            string    `json:"mode"` // SINGLE_PDF | BATCH_ZIP
	TargetType      string    `json:"targetType,omitempty"`
	ObjectCount     int       `json:"objectCount"`
	RedactedColumns []string  `json:"redactedColumns"`
	MarkingsSeen    []string  `json:"markingsSeen"`
	WatermarkDigest string    `json:"watermarkDigest"`
	Justification   string    `json:"justification,omitempty"`
	Status          string    `json:"status"` // COMPLETED | FAILED
	RequestedBy     string    `json:"requestedBy"`
	ErrorMessage    string    `json:"errorMessage,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
}

// GenerateReportDossiersRequest drives single-object watermarked PDF or batch ObjectSet ZIP generation.
type GenerateReportDossiersRequest struct {
	ParameterName    string                 `json:"parameterName,omitempty"`
	ObjectPK         string                 `json:"objectPk,omitempty"`
	ObjectType       string                 `json:"objectType,omitempty"`
	ObjectPKs        []string               `json:"objectPks,omitempty"`
	ObjectSet        *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	SavedObjectSetID string                 `json:"savedObjectSetId,omitempty"`
	Parameters       map[string]any         `json:"parameters,omitempty"`
	Justification    string                 `json:"justification,omitempty"`
}

// ReportDossierOutcome carries the generated PDF or ZIP bytes alongside audit/watermark metadata.
type ReportDossierOutcome struct {
	Job             LiveReportDossierJob
	ExportID        string
	Watermark       string
	WatermarkDigest string
	Filename        string
	ContentType     string
	Bytes           []byte
	SamplePKs       []string
	Sensitivity     string
	TotalRows       int
}

// LiveReportDossierStore persists dossier generation ledger records under strict PG 19 tenant RLS.
type LiveReportDossierStore interface {
	CreateLiveReportDossierJob(ctx context.Context, job LiveReportDossierJob) error
	ListLiveReportDossierJobs(ctx context.Context, ontology, reportID string, limit int) ([]LiveReportDossierJob, error)
}

func newDossierJobID() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return "dos_" + hex.EncodeToString(b[:])
}

func (s *Service) dossierStore() LiveReportDossierStore {
	if st, ok := s.objectSetStore().(LiveReportDossierStore); ok {
		return st
	}
	s.memSetsMu.Lock()
	defer s.memSetsMu.Unlock()
	if s.memSets == nil {
		s.memSets = NewMemObjectSetStore()
	}
	return s.memSets
}

// ---------- In-memory LiveReportDossierStore on MemObjectSetStore ----------

func (m *MemObjectSetStore) CreateLiveReportDossierJob(ctx context.Context, job LiveReportDossierJob) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dossierJobs == nil {
		m.dossierJobs = map[string][]LiveReportDossierJob{}
	}
	k := tenant.OrgFrom(ctx) + "\x00" + job.Ontology + "\x00" + job.ReportID
	m.dossierJobs[k] = append([]LiveReportDossierJob{job}, m.dossierJobs[k]...)
	return nil
}

func (m *MemObjectSetStore) ListLiveReportDossierJobs(ctx context.Context, ontology, reportID string, limit int) ([]LiveReportDossierJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + reportID
	list := m.dossierJobs[k]
	out := make([]LiveReportDossierJob, 0, min(len(list), limit))
	for i := 0; i < len(list) && i < limit; i++ {
		out = append(out, list[i])
	}
	return out, nil
}

// ---------- PostgreSQL 19 strict-RLS LiveReportDossierStore on PGObjectSetStore ----------

func (p *PGObjectSetStore) CreateLiveReportDossierJob(ctx context.Context, job LiveReportDossierJob) error {
	orgID := tenant.OrgFrom(ctx)
	red := job.RedactedColumns
	if red == nil {
		red = []string{}
	}
	mks := job.MarkingsSeen
	if mks == nil {
		mks = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		_, err := db.Exec(ctx, `
INSERT INTO query.live_report_dossier_job
  (id, org_id, ontology, report_id, mode, target_type, object_count, redacted_columns, markings_seen,
   watermark_digest, justification, status, requested_by, error_message, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
			job.ID, orgID, job.Ontology, job.ReportID, job.Mode, job.TargetType, job.ObjectCount,
			red, mks, job.WatermarkDigest, job.Justification, job.Status, job.RequestedBy,
			job.ErrorMessage, job.CreatedAt)
		return err
	})
}

func (p *PGObjectSetStore) ListLiveReportDossierJobs(ctx context.Context, ontology, reportID string, limit int) ([]LiveReportDossierJob, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	out := []LiveReportDossierJob{}
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		rows, err := db.Query(ctx, `
SELECT id, org_id, ontology, report_id, mode, target_type, object_count, redacted_columns, markings_seen,
       watermark_digest, justification, status, requested_by, error_message, created_at
FROM query.live_report_dossier_job
WHERE org_id = $1 AND ontology = $2 AND report_id = $3
ORDER BY created_at DESC
LIMIT $4`, orgID, ontology, reportID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var j LiveReportDossierJob
			if err := rows.Scan(
				&j.ID, &j.OrgID, &j.Ontology, &j.ReportID, &j.Mode, &j.TargetType, &j.ObjectCount,
				&j.RedactedColumns, &j.MarkingsSeen, &j.WatermarkDigest, &j.Justification,
				&j.Status, &j.RequestedBy, &j.ErrorMessage, &j.CreatedAt,
			); err != nil {
				return err
			}
			if j.RedactedColumns == nil {
				j.RedactedColumns = []string{}
			}
			if j.MarkingsSeen == nil {
				j.MarkingsSeen = []string{}
			}
			out = append(out, j)
		}
		return rows.Err()
	})
	return out, err
}

// ---------- Service Methods ----------

func findPrimaryObjectRefParam(rec *LiveReport, requestedName string) *LiveReportParameter {
	req := strings.TrimSpace(requestedName)
	for i := range rec.Parameters {
		if req != "" && rec.Parameters[i].Name == req {
			return &rec.Parameters[i]
		}
	}
	if req == "" {
		for i := range rec.Parameters {
			if rec.Parameters[i].Kind == "objectRef" {
				return &rec.Parameters[i]
			}
		}
	}
	return nil
}

// ListLiveReportDossierJobs lists recent parameterized dossier export runs for a report visible to c.
func (s *Service) ListLiveReportDossierJobs(ctx context.Context, c Caller, reportID string, limit int) ([]LiveReportDossierJob, error) {
	ctx = callerCtx(ctx, c)
	rec, err := s.GetLiveReport(ctx, c, reportID)
	if err != nil {
		return nil, err
	}
	return s.dossierStore().ListLiveReportDossierJobs(ctx, rec.Ontology, rec.ID, limit)
}

// GenerateLiveReportDossiers renders a parameterized LiveReport either for a single object (watermarked PDF)
// or for a live security-trimmed ObjectSet / PK batch up to 100 objects (watermarked PDF ZIP archive).
func (s *Service) GenerateLiveReportDossiers(ctx context.Context, c Caller, reportID string, req GenerateReportDossiersRequest) (*ReportDossierOutcome, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	rec, err := s.GetLiveReport(ctx, c, reportID)
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	pol, err := s.exportStore().GetExportPolicy(ctx, orgID)
	if err != nil {
		return nil, err
	}

	paramDef := findPrimaryObjectRefParam(rec, req.ParameterName)
	paramName := strings.TrimSpace(req.ParameterName)
	targetType := strings.TrimSpace(req.ObjectType)
	if paramDef != nil {
		paramName = paramDef.Name
		if targetType == "" {
			targetType = paramDef.ObjectType
			if targetType == "" && paramDef.InterfaceType != "" {
				targetType = "@" + paramDef.InterfaceType
			}
		}
	}
	if paramName == "" {
		paramName = "object"
	}

	isBatch := len(req.ObjectPKs) > 0 || req.ObjectSet != nil || strings.TrimSpace(req.SavedObjectSetID) != ""
	type dossierTarget struct {
		objType string
		pk      string
	}
	var targets []dossierTarget

	if !isBatch {
		pk := strings.TrimSpace(req.ObjectPK)
		if pk == "" && req.Parameters != nil {
			if raw, ok := req.Parameters[paramName]; ok {
				ot, parsedPK := parseObjectRefParamValue(raw, targetType)
				if ot != "" {
					targetType = ot
				}
				pk = parsedPK
			}
		}
		if pk == "" {
			return nil, apperr.BadRequest("INVALID_DOSSIER_REQUEST", "objectPk, objectPks, objectSet, or savedObjectSetId is required")
		}
		targets = append(targets, dossierTarget{objType: strings.TrimPrefix(targetType, "@"), pk: pk})
	} else {
		if len(req.ObjectPKs) > 0 {
			if len(req.ObjectPKs) > MaxDossierBatchObjects {
				return nil, apperr.BadRequest("DOSSIER_BATCH_LIMIT_EXCEEDED",
					"batch dossier generation is capped at %d objects (requested %d)", MaxDossierBatchObjects, len(req.ObjectPKs))
			}
			for _, pk := range req.ObjectPKs {
				pk = strings.TrimSpace(pk)
				if pk != "" {
					targets = append(targets, dossierTarget{objType: strings.TrimPrefix(targetType, "@"), pk: pk})
				}
			}
		} else {
			osDef := req.ObjectSet
			if osDef == nil && strings.TrimSpace(req.SavedObjectSetID) != "" {
				saved, serr := s.GetSavedObjectSet(ctx, c, strings.TrimSpace(req.SavedObjectSetID))
				if serr != nil {
					return nil, serr
				}
				osDef = saved.ObjectSet
			}
			if osDef == nil {
				return nil, apperr.BadRequest("INVALID_DOSSIER_REQUEST", "objectSet is required")
			}
			page, serr := s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
				ObjectSet: *osDef,
				PageSize:  MaxDossierBatchObjects + 1,
			})
			if serr != nil {
				return nil, serr
			}
			if len(page.Data) > MaxDossierBatchObjects || page.NextPageToken != "" {
				return nil, apperr.BadRequest("DOSSIER_BATCH_LIMIT_EXCEEDED",
					"batch dossier generation is capped at %d objects (narrow your ObjectSet filter)", MaxDossierBatchObjects)
			}
			for _, row := range page.Data {
				if row.PK != "" {
					targets = append(targets, dossierTarget{objType: row.Type, pk: row.PK})
				}
			}
		}
		if len(targets) == 0 {
			return nil, apperr.BadRequest("DOSSIER_EMPTY_OBJECT_SET", "no visible objects matched the requested dossier batch")
		}
	}

	now := time.Now().UTC()
	jobID := newDossierJobID()
	exportID := "dos_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	just := strings.TrimSpace(req.Justification)

	type renderedEntry struct {
		target   dossierTarget
		eval     *EvaluatedLiveReport
		pdfBytes []byte
		wmDigest string
		filename string
	}

	entries := make([]renderedEntry, 0, len(targets))
	redAll := map[string]struct{}{}
	markAll := map[string]struct{}{}
	var samplePKs []string
	maxSens := "PUBLIC"
	totalRows := 0

	for idx, tgt := range targets {
		pMap := map[string]any{}
		for k, v := range req.Parameters {
			pMap[k] = v
		}
		if tgt.objType != "" && !strings.HasPrefix(tgt.objType, "@") {
			pMap[paramName] = map[string]any{"objectType": tgt.objType, "pk": tgt.pk}
		} else {
			pMap[paramName] = tgt.pk
		}
		ev, eerr := s.EvaluateLiveReportWithParams(ctx, c, reportID, pMap)
		if eerr != nil {
			return nil, eerr
		}
		maxSens = maxSensitivity(maxSens, ev.Sensitivity)
		for _, rcol := range ev.RedactedColumns {
			redAll[rcol] = struct{}{}
		}
		for _, mk := range ev.MarkingsSeen {
			markAll[mk] = struct{}{}
		}
		for _, spk := range ev.SamplePKs {
			if len(samplePKs) < audit.MaxSamplePKs {
				samplePKs = append(samplePKs, spk)
			}
		}
		totalRows += ev.TotalRows

		requires428 := pol.ExportRequire428OnSensitive &&
			(sensitivityRank(ev.Sensitivity) >= sensitivityRank("CONFIDENTIAL") || len(ev.MarkingsSeen) > 0)
		if requires428 && len([]rune(just)) < MinExportJustificationLen {
			return nil, apperr.New(http.StatusPreconditionRequired, "EXPORT_JUSTIFICATION_REQUIRED",
				"generating sensitive dossier (%s) requires X-Onto-Checkpoint-Justification (>= %d characters)",
				ev.Title, MinExportJustificationLen)
		}

		wmInput := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%d|%s",
			orgID, ev.Ontology, ev.ReportID, c.ID, jobID, tgt.pk, ev.TotalRows, now.Format(time.RFC3339Nano))
		wmSum := sha256.Sum256([]byte(wmInput))
		wmHex := hex.EncodeToString(wmSum[:])
		wmText := fmt.Sprintf("actor=%s | org=%s | dossier=%s | pk=%s | ts=%s | sha256=%s",
			c.ID, orgID, jobID, tgt.pk, now.Format(time.RFC3339), wmHex[:16])

		pdfBytes, perr := renderLiveReportPDF(ev, wmText, wmHex)
		if perr != nil {
			return nil, fmt.Errorf("render dossier pdf for %s: %w", tgt.pk, perr)
		}
		safeType := sanitizeFilename(tgt.objType)
		if safeType == "" {
			safeType = "object"
		}
		safePK := sanitizeFilename(tgt.pk)
		if safePK == "" {
			safePK = fmt.Sprintf("item_%d", idx+1)
		}
		entries = append(entries, renderedEntry{
			target:   tgt,
			eval:     ev,
			pdfBytes: pdfBytes,
			wmDigest: wmHex,
			filename: fmt.Sprintf("%03d_%s_%s.pdf", idx+1, safeType, safePK),
		})
	}

	safeTitle := sanitizeFilename(rec.Title)
	if safeTitle == "" {
		safeTitle = rec.ID
	}

	var outBytes []byte
	var contentType, filename, mode string
	var overallDigest string

	if !isBatch {
		mode = "SINGLE_PDF"
		contentType = "application/pdf"
		outBytes = entries[0].pdfBytes
		overallDigest = entries[0].wmDigest
		safePK := sanitizeFilename(entries[0].target.pk)
		filename = fmt.Sprintf("%s_%s_%s.pdf", safeTitle, safePK, now.Format("20060102_150405"))
	} else {
		mode = "BATCH_ZIP"
		contentType = "application/zip"
		filename = fmt.Sprintf("%s_dossiers_%s.zip", safeTitle, now.Format("20060102_150405"))
		var zipBuf bytes.Buffer
		zw := zip.NewWriter(&zipBuf)

		type manifestItem struct {
			File            string   `json:"file"`
			ObjectType      string   `json:"objectType"`
			ObjectPK        string   `json:"objectPk"`
			PDFSHA256       string   `json:"pdfSha256"`
			WatermarkDigest string   `json:"watermarkDigest"`
			RedactedColumns []string `json:"redactedColumns"`
			MarkingsSeen    []string `json:"markingsSeen"`
		}
		manifestItems := make([]manifestItem, 0, len(entries))
		for _, e := range entries {
			w, werr := zw.Create(e.filename)
			if werr != nil {
				return nil, werr
			}
			if _, werr := w.Write(e.pdfBytes); werr != nil {
				return nil, werr
			}
			psha := sha256.Sum256(e.pdfBytes)
			manifestItems = append(manifestItems, manifestItem{
				File:            e.filename,
				ObjectType:      e.target.objType,
				ObjectPK:        e.target.pk,
				PDFSHA256:       hex.EncodeToString(psha[:]),
				WatermarkDigest: e.wmDigest,
				RedactedColumns: e.eval.RedactedColumns,
				MarkingsSeen:    e.eval.MarkingsSeen,
			})
		}
		manifestRaw, _ := json.MarshalIndent(map[string]any{
			"dossierJobId": jobID,
			"reportId":     rec.ID,
			"ontology":     rec.Ontology,
			"actor":        c.ID,
			"orgId":        orgID,
			"generatedAt":  now.Format(time.RFC3339),
			"objectCount":  len(entries),
			"items":        manifestItems,
		}, "", "  ")
		mw, werr := zw.Create("manifest.json")
		if werr != nil {
			return nil, werr
		}
		if _, werr := mw.Write(manifestRaw); werr != nil {
			return nil, werr
		}
		if cerr := zw.Close(); cerr != nil {
			return nil, cerr
		}
		outBytes = zipBuf.Bytes()
		zsum := sha256.Sum256(outBytes)
		overallDigest = hex.EncodeToString(zsum[:])
	}

	redList := sortedKeys(redAll)
	if redList == nil {
		redList = []string{}
	}
	markList := sortedKeys(markAll)
	if markList == nil {
		markList = []string{}
	}
	sort.Strings(samplePKs)

	resolvedTargetType := targetType
	if resolvedTargetType == "" && len(entries) > 0 {
		resolvedTargetType = entries[0].target.objType
	}
	job := LiveReportDossierJob{
		ID:              jobID,
		OrgID:           orgID,
		Ontology:        rec.Ontology,
		ReportID:        rec.ID,
		Mode:            mode,
		TargetType:      resolvedTargetType,
		ObjectCount:     len(entries),
		RedactedColumns: redList,
		MarkingsSeen:    markList,
		WatermarkDigest: overallDigest,
		Justification:   just,
		Status:          "COMPLETED",
		RequestedBy:     c.ID,
		CreatedAt:       now,
	}
	if serr := s.dossierStore().CreateLiveReportDossierJob(ctx, job); serr != nil {
		return nil, serr
	}

	watermarkHeader := fmt.Sprintf("actor=%s | org=%s | dossier=%s | count=%d | sha256=%s",
		c.ID, orgID, jobID, len(entries), overallDigest[:16])

	return &ReportDossierOutcome{
		Job:             job,
		ExportID:        exportID,
		Watermark:       watermarkHeader,
		WatermarkDigest: overallDigest,
		Filename:        filename,
		ContentType:     contentType,
		Bytes:           outBytes,
		SamplePKs:       samplePKs,
		Sensitivity:     maxSens,
		TotalRows:       totalRows,
	}, nil
}

// ---------- HTTP Handlers ----------

func (h *Handler) generateLiveReportDossiers(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	reportID := chi.URLParam(r, "reportId")
	var req GenerateReportDossiersRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(req.Justification) == "" {
		req.Justification = audit.JustificationFromHeaders(r.Header)
	}
	outcome, err := h.Service.GenerateLiveReportDossiers(r.Context(), c, reportID, req)
	if err != nil {
		h.recordDeniedRead(r, c, "GENERATE_REPORT_DOSSIER", req.ObjectType, reportID, err)
		httpx.WriteError(w, r, err)
		return
	}
	// Fail-closed immutable read audit with channel='report_dossier' BEFORE emitting a single byte!
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Channel:        ReportDossierAuditChannel,
		Operation:      "GENERATE_REPORT_DOSSIER",
		ObjectType:     outcome.Job.TargetType,
		ObjectPK:       reportID,
		Sensitivity:    outcome.Sensitivity,
		Markings:       outcome.Job.MarkingsSeen,
		RedactedFields: outcome.Job.RedactedColumns,
		ReturnedCount:  outcome.Job.ObjectCount,
		SamplePKs:      outcome.SamplePKs,
		Outcome:        "ALLOWED",
		Metadata: map[string]any{
			"dossierJobId":    outcome.Job.ID,
			"mode":            outcome.Job.Mode,
			"exportId":        outcome.ExportID,
			"watermarkDigest": outcome.WatermarkDigest,
			"justification":   outcome.Job.Justification,
		},
	}) {
		return
	}
	w.Header().Set("Content-Type", outcome.ContentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", outcome.Filename))
	w.Header().Set(HeaderDossierJobID, outcome.Job.ID)
	w.Header().Set(HeaderExportID, outcome.ExportID)
	w.Header().Set(HeaderExportWatermark, outcome.Watermark)
	w.Header().Set(HeaderExportRowCount, fmt.Sprintf("%d", outcome.Job.ObjectCount))
	if len(outcome.Job.RedactedColumns) > 0 {
		w.Header().Set(HeaderExportRedacted, strings.Join(outcome.Job.RedactedColumns, ","))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(outcome.Bytes)
}

func (h *Handler) listLiveReportDossierJobs(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	reportID := chi.URLParam(r, "reportId")
	jobs, err := h.Service.ListLiveReportDossierJobs(r.Context(), c, reportID, 50)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": jobs})
}
