package workbench

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

// Server exposes Excel (.xlsx) ingestion/writeback/report export, R07 in-task assistant
// (with optional OpenAI-compatible gateway gated by A10 ModelBinding & D01 L1-L4 policy),
// and live OpenFGA grant/revoke endpoints for the Enterprise Agent Workbench.
// All ontology state mutations flow strictly through governed action-service actions (zero direct DB writes).
type Server struct {
	QueryURL  string
	ActionURL string
	Ontology  string
	Auth      auth.Authenticator
	FGA       *authz.OpenFGA
	HTTP      *http.Client

	// AdminGroups lists groups of the platform organization permitted to manage live OpenFGA tuples (defaults to ["sys_admin"]).
	AdminGroups []string
	// NotifyInvalidation optionally publishes a cache invalidation event to authz.TuplesChannel ("fga_tuples").
	NotifyInvalidation func(ctx context.Context, payload string)

	// Optional approved OpenAI-compatible LLM endpoint (only called when ModelBinding is ACTIVE and D01 policy permits).
	LLMURL    string
	LLMAPIKey string
	LLMModel  string

	// Optional split-horizon S3 endpoints: when query-service signs presigned URLs for
	// S3PublicEndpoint (e.g. http://127.0.0.1:9000), server-side requests dial S3InternalEndpoint
	// (e.g. http://rustfs:9000) while preserving the signed Host header.
	S3InternalEndpoint string
	S3PublicEndpoint   string
}

func (s *Server) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (s *Server) ont() string {
	if s.Ontology != "" {
		return s.Ontology
	}
	return "enterprise_agent"
}

type principalKey struct{}

// withPrincipal attaches the caller and its organization, which the names of OpenFGA objects include.
func withPrincipal(ctx context.Context, p auth.Principal) context.Context {
	return tenant.WithOrg(context.WithValue(ctx, principalKey{}, p), p.OrgID)
}

func principalFrom(ctx context.Context) auth.Principal {
	p, _ := ctx.Value(principalKey{}).(auth.Principal)
	return p
}

// isAdmin reports whether p may write OpenFGA tuples. They can grant anything in any organization, and groups of other
// organizations may have the same names as those of the platform's administrators.
func (s *Server) isAdmin(p auth.Principal) bool {
	if !p.OfPlatformOrg() {
		return false
	}
	groups := s.AdminGroups
	if len(groups) == 0 {
		groups = []string{"sys_admin"}
	}
	for _, want := range groups {
		for _, g := range p.Groups {
			if g == want {
				return true
			}
		}
	}
	return false
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Auth != nil {
			p, err := s.Auth.Authenticate(r)
			if err == nil && !p.MayUseOntology(s.ont()) {
				err = auth.OntologyNotAllowed(s.ont())
			}
			if err != nil {
				if ae := apperr.As(err); ae.HTTPStatus == http.StatusForbidden { // signed in, but the token does not cover this
					writeErr(w, ae.HTTPStatus, ae.Code, ae.Message)
					return
				}
				writeErr(w, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required")
				return
			}
			r = r.WithContext(withPrincipal(r.Context(), p))
		} else {
			// Fallback when Auth is not injected in unit tests: parse headers without fabricating a default user.
			p := auth.Principal{
				ID:     strings.TrimSpace(r.Header.Get("X-Actor")),
				Groups: auth.SplitList(r.Header.Get("X-Actor-Groups")),
			}
			if p.ID == "" && r.Header.Get("Authorization") == "" {
				writeErr(w, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required")
				return
			}
			r = r.WithContext(withPrincipal(r.Context(), p))
		}
		next(w, r)
	}
}

// Routes mounts all companion workbench endpoints.
func (s *Server) Routes() http.Handler {
	r := chi.NewRouter()
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	r.Route("/api/workbench", func(r chi.Router) {
		r.Get("/samples/{name}", s.observeOp("sample_download", s.downloadSample))
		r.Get("/attachments/{attachmentId}/content", s.observeOp("attachment_download", s.requireAuth(s.downloadAttachmentContent)))
		r.Post("/recon/parse", s.observeOp("recon_parse", s.requireAuth(s.parseReconExcel)))
		r.Post("/recon/compute", s.observeOp("recon_compute", s.requireAuth(s.computeAndSaveRecon)))
		r.Post("/recon/export", s.observeOp("recon_export", s.requireAuth(s.exportReconReport)))
		r.Post("/questionnaire/parse", s.observeOp("questionnaire_parse", s.requireAuth(s.parseQuestionnaireExcel)))
		r.Post("/questionnaire/export", s.observeOp("questionnaire_export", s.requireAuth(s.exportQuestionnaire)))
		r.Post("/assistant/ask", s.observeOp("assistant_ask", s.requireAuth(s.askAssistant)))
		r.Post("/admin/permissions", s.observeOp("admin_permissions", s.requireAuth(s.managePermission)))
		r.Get("/admin/permissions/check", s.observeOp("admin_permissions_check", s.requireAuth(s.checkPermissions)))
		r.Post("/admin/seed-source-attachment", s.observeOp("seed_source_attachment", s.requireAuth(s.seedSourceAttachment)))
	})
	return r
}

type opStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *opStatusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (s *Server) observeOp(op string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &opStatusWriter{ResponseWriter: w, status: http.StatusOK}
		next(sw, r)
		var err error
		if sw.status >= 500 {
			err = fmt.Errorf("status %d", sw.status)
		}
		metrics.ObserveWorkbenchOperation(op, err, time.Since(start))
	}
}

func forwardIdentity(dst *http.Request, src *http.Request) {
	dst.Header.Set("X-Onto-Channel", "workbench")
	for _, h := range []string{"Authorization", "X-Actor", "X-Org-Id", "X-Actor-Kind", "X-On-Behalf-Of", "X-Actor-Groups", "X-Actor-Roles", "X-Actor-Clearance", "X-Actor-Markings", "X-Onto-Scenario", "Idempotency-Key"} {
		if v := src.Header.Get(h); v != "" {
			dst.Header.Set(h, v)
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"errorCode": code, "message": msg})
}

func (s *Server) doJSON(ctx context.Context, srcReq *http.Request, method, fullURL string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, rdr)
	if err != nil {
		return 0, nil, err
	}
	forwardIdentity(req, srcReq)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, raw, err
}

func (s *Server) newS3PresignedRequest(ctx context.Context, method, rawURL string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	pubRaw := strings.TrimSpace(s.S3PublicEndpoint)
	intRaw := strings.TrimSpace(s.S3InternalEndpoint)
	if pubRaw == "" || intRaw == "" {
		return req, nil
	}
	pubURL, perr := url.Parse(pubRaw)
	intURL, ierr := url.Parse(intRaw)
	if perr != nil || ierr != nil || pubURL.Host == "" || intURL.Host == "" {
		return req, nil
	}
	if strings.EqualFold(req.URL.Scheme, pubURL.Scheme) && strings.EqualFold(req.URL.Host, pubURL.Host) {
		req.Host = req.URL.Host
		req.URL.Scheme = intURL.Scheme
		req.URL.Host = intURL.Host
	}
	return req, nil
}

// maxWorkbookBytes bounds a workbook that is uploaded, or read back for an export.
const maxWorkbookBytes = 32 << 20

// uploadAttachmentToS3 stages an attachment through query-service and PUTs the binary payload to S3.
func (s *Server) uploadAttachmentToS3(ctx context.Context, srcReq *http.Request, fileName, contentType string, data []byte) (string, error) {
	sum := sha256.Sum256(data)
	u := fmt.Sprintf("%s/api/v1/ontologies/%s/attachments/upload", s.QueryURL, s.ont())
	code, raw, err := s.doJSON(ctx, srcReq, http.MethodPost, u, map[string]any{
		"filename":    fileName,
		"contentType": contentType,
		"sizeBytes":   len(data),
		"sha256":      hex.EncodeToString(sum[:]),
	})
	if err != nil {
		return "", err
	}
	if code == http.StatusNotImplemented {
		return "", nil // S3 not configured
	}
	if code < 200 || code >= 300 {
		return "", fmt.Errorf("stage upload HTTP %d: %s", code, string(raw))
	}
	var st struct {
		AttachmentID string            `json:"attachmentId"`
		UploadURL    string            `json:"uploadUrl"`
		Headers      map[string]string `json:"headers"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return "", err
	}
	putReq, err := s.newS3PresignedRequest(ctx, http.MethodPut, st.UploadURL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	for k, v := range st.Headers {
		putReq.Header.Set(k, v)
	}
	if putReq.Header.Get("Content-Type") == "" {
		putReq.Header.Set("Content-Type", contentType)
	}
	putResp, err := s.client().Do(putReq)
	if err != nil {
		return "", fmt.Errorf("s3 put failed: %w", err)
	}
	defer putResp.Body.Close()
	if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(putResp.Body, 2048))
		return "", fmt.Errorf("s3 put HTTP %d: %s", putResp.StatusCode, string(body))
	}
	return st.AttachmentID, nil
}

// ---------- 1. Real Sample .xlsx Downloads ----------

func (s *Server) downloadSample(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	var (
		data []byte
		err  error
		fn   string
	)
	switch name {
	case "inbound.xlsx":
		data, err = BuildSampleInboundWorkbook()
		fn = "sample_inbound_2026_11.xlsx"
	case "consumption.xlsx":
		data, err = BuildSampleConsumptionWorkbook()
		fn = "sample_consumption_2026_11.xlsx"
	case "questionnaire.xlsx":
		data, err = BuildSampleQuestionnaireWorkbook()
		fn = "sample_bilingual_questionnaire.xlsx"
	default:
		writeErr(w, http.StatusNotFound, "SAMPLE_NOT_FOUND", "unknown sample workbook")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SAMPLE_BUILD_FAILED", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fn))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// downloadAttachmentContent proxies an authorized MinIO S3 attachment download same-origin
// after delegating live OpenFGA + clearance + BOUND validation to query-service.
func (s *Server) downloadAttachmentContent(w http.ResponseWriter, r *http.Request) {
	attID := strings.TrimSpace(chi.URLParam(r, "attachmentId"))
	if attID == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_ATTACHMENT_ID", "attachmentId is required")
		return
	}
	dl, err := s.openAttachment(r.Context(), r, attID)
	if err != nil {
		writeAttachmentErr(w, err)
		return
	}
	defer dl.Body.Close()
	ct := strings.TrimSpace(dl.ContentType)
	if ct == "" {
		ct = strings.TrimSpace(dl.Header.Get("Content-Type"))
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	fn := strings.TrimSpace(dl.Filename)
	if fn == "" {
		fn = attID
	}
	safeASCII := strings.NewReplacer(`"`, "_", "\r", "_", "\n", "_", `\`, "_").Replace(fn)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, safeASCII, url.PathEscape(fn)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	if cl := dl.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, dl.Body)
}

// openedAttachment is a stored attachment whose content is being read.
type openedAttachment struct {
	Filename    string
	ContentType string
	Header      http.Header
	Body        io.ReadCloser
}

// attachmentErr says why an attachment could not be opened. raw is the answer of
// query-service, when it refused.
type attachmentErr struct {
	status    int
	code, msg string
	raw       []byte
}

func (e *attachmentErr) Error() string {
	if e.raw != nil {
		return fmt.Sprintf("attachment download HTTP %d: %s", e.status, e.raw)
	}
	return e.msg
}

func writeAttachmentErr(w http.ResponseWriter, err error) {
	var ae *attachmentErr
	if !errors.As(err, &ae) {
		writeErr(w, http.StatusBadGateway, "S3_DOWNLOAD_FAILED", err.Error())
		return
	}
	if ae.raw != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(ae.status)
		_, _ = w.Write(ae.raw)
		return
	}
	writeErr(w, ae.status, ae.code, ae.msg)
}

// openAttachment opens a stored attachment with the rights of the caller of srcReq.
// The caller closes Body.
func (s *Server) openAttachment(ctx context.Context, srcReq *http.Request, attID string) (*openedAttachment, error) {
	u := fmt.Sprintf("%s/api/v1/ontologies/%s/attachments/%s/download", s.QueryURL, s.ont(), url.PathEscape(attID))
	code, raw, err := s.doJSON(ctx, srcReq, http.MethodGet, u, nil)
	if err != nil {
		return nil, &attachmentErr{status: http.StatusBadGateway, code: "QUERY_ERROR", msg: err.Error()}
	}
	if code < 200 || code >= 300 {
		return nil, &attachmentErr{status: code, raw: append([]byte{}, raw...)}
	}
	failed := func(format string, args ...any) error {
		return &attachmentErr{status: http.StatusBadGateway, code: "S3_DOWNLOAD_FAILED", msg: fmt.Sprintf(format, args...)}
	}
	var dl struct {
		Filename    string `json:"filename"`
		ContentType string `json:"contentType"`
		DownloadURL string `json:"downloadUrl"`
	}
	if err := json.Unmarshal(raw, &dl); err != nil || strings.TrimSpace(dl.DownloadURL) == "" {
		return nil, failed("attachment download metadata missing presigned downloadUrl")
	}
	s3Req, err := s.newS3PresignedRequest(ctx, http.MethodGet, dl.DownloadURL, nil)
	if err != nil {
		return nil, failed("%v", err)
	}
	s3Resp, err := s.client().Do(s3Req)
	if err != nil {
		return nil, failed("MinIO S3 文件拉取失败：%v", err)
	}
	if s3Resp.StatusCode < 200 || s3Resp.StatusCode >= 300 {
		defer s3Resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(s3Resp.Body, 2048))
		return nil, failed("MinIO S3 返回 HTTP %d: %s", s3Resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return &openedAttachment{Filename: dl.Filename, ContentType: dl.ContentType, Header: s3Resp.Header, Body: s3Resp.Body}, nil
}

// ---------- 2. Real Excel Financial Reconciliation Parse / Compute / Export ----------

func (s *Server) parseReconExcel(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_MULTIPART", err.Error())
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "FILE_REQUIRED", "file field is required")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 32<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "READ_FAILED", err.Error())
		return
	}
	side := ReconSide(strings.ToUpper(strings.TrimSpace(r.FormValue("side"))))
	if side != SideConsumption {
		side = SideInbound
	}
	var override *ColumnMapping
	if hr, err := strconv.Atoi(r.FormValue("headerRow")); err == nil && hr > 0 {
		override = &ColumnMapping{
			HeaderRow:   hr,
			Period:      r.FormValue("periodCol"),
			Workshop:    r.FormValue("workshopCol"),
			ProductCode: r.FormValue("productCodeCol"),
			BatchNo:     r.FormValue("batchNoCol"),
			Quantity:    r.FormValue("quantityCol"),
			Unit:        r.FormValue("unitCol"),
		}
	} else if r.FormValue("batchNoCol") != "" || r.FormValue("quantityCol") != "" {
		override = &ColumnMapping{
			Period:      r.FormValue("periodCol"),
			Workshop:    r.FormValue("workshopCol"),
			ProductCode: r.FormValue("productCodeCol"),
			BatchNo:     r.FormValue("batchNoCol"),
			Quantity:    r.FormValue("quantityCol"),
			Unit:        r.FormValue("unitCol"),
		}
	}

	reports, err := ParseReconciliationWorkbook(data, hdr.Filename, side, override)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "EXCEL_PARSE_FAILED", err.Error())
		return
	}
	attID, _ := s.uploadAttachmentToS3(r.Context(), r, hdr.Filename, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", data)
	writeJSON(w, http.StatusOK, map[string]any{
		"fileName":     hdr.Filename,
		"side":         side,
		"attachmentId": attID,
		"sheets":       reports,
	})
}

func (s *Server) computeAndSaveRecon(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID           string            `json:"taskId"`
		UseSample        bool              `json:"useSample"`
		InboundLines     []ReconSourceLine `json:"inboundLines"`
		ConsumptionLines []ReconSourceLine `json:"consumptionLines"`
		Scopes           []WorkshopScope   `json:"scopes"`
		Rule             ReconRuleConfig   `json:"rule"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if req.UseSample {
		inB, err := BuildSampleInboundWorkbook()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "SAMPLE_FAILED", err.Error())
			return
		}
		outB, err := BuildSampleConsumptionWorkbook()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "SAMPLE_FAILED", err.Error())
			return
		}
		inReps, _ := ParseReconciliationWorkbook(inB, "sample_inbound_2026_11.xlsx", SideInbound, nil)
		outReps, _ := ParseReconciliationWorkbook(outB, "sample_consumption_2026_11.xlsx", SideConsumption, nil)
		if len(inReps) > 0 {
			req.InboundLines = inReps[0].Lines
		}
		if len(outReps) > 0 {
			req.ConsumptionLines = outReps[0].Lines
		}
		if len(req.Scopes) == 0 {
			req.Scopes = []WorkshopScope{
				{Workshop: "一车间", HasInboundFile: true, HasConsumptionFile: true},
				{Workshop: "二车间", HasInboundFile: true, HasConsumptionFile: true},
				{Workshop: "三车间", HasInboundFile: true, HasConsumptionFile: false, Note: "三车间耗用文件未交"},
			}
		}
	}
	if req.Rule.RuleVersion <= 0 {
		req.Rule.RuleVersion = 1
	}

	items, summary := ComputeReconciliation(req.InboundLines, req.ConsumptionLines, req.Scopes, req.Rule)

	// Persist computed items strictly via governed action-service Action (upsertReconciliationItems).
	if req.TaskID != "" && s.ActionURL != "" {
		if code, raw, err := s.persistReconItems(r.Context(), r, req.TaskID, items); err != nil {
			writeErr(w, http.StatusBadGateway, "PERSIST_FAILED", err.Error())
			return
		} else if code < 200 || code >= 300 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = w.Write(raw)
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"taskId":  req.TaskID,
		"summary": summary,
		"items":   items,
	})
}

func (s *Server) persistReconItems(ctx context.Context, srcReq *http.Request, taskID string, items []ReconciliationResultItem) (int, []byte, error) {
	payload := make([]map[string]any, 0, len(items))
	var fgaTuples []authz.Tuple
	for i, it := range items {
		pk := fmt.Sprintf("REC-%s-%02d", shortSafeID(taskID), i+1)
		payload = append(payload, map[string]any{
			"itemId":               pk,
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
			"inboundLineCount":     len(it.InboundLines),
			"consumptionLineCount": len(it.ConsumptionLines),
			"sourceTrace": map[string]any{
				"inboundDetail":     formatTraceLines(it.InboundLines),
				"consumptionDetail": formatTraceLines(it.ConsumptionLines),
				"calcFormula":       it.ReasonDetail,
				"rawNote":           fmt.Sprintf("rule v%d", it.RuleVersion),
			},
		})
		fgaTuples = append(fgaTuples, authz.Tuple{
			User:     authz.ObjectName(ctx, "wb_task", taskID),
			Relation: "task",
			Object:   authz.ObjectName(ctx, "recon_item", pk),
		})
	}
	itemsJSON, _ := json.Marshal(payload)
	code, raw, err := s.doJSON(ctx, srcReq, http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/actions/upsertReconciliationItems/apply", s.ActionURL, s.ont()),
		map[string]any{
			"parameters": map[string]any{
				"task":        taskID,
				"itemsJson":   string(itemsJSON),
				"stepSummary": fmt.Sprintf("确定性核对完成：共 %d 个核对对象，待审核确认", len(items)),
			},
		})
	if err == nil && code >= 200 && code < 300 && s.FGA != nil && len(fgaTuples) > 0 {
		_ = s.FGA.WriteTuples(ctx, fgaTuples, nil)
		s.notifyTupleChange(ctx, "wb_task:"+taskID)
	}
	return code, raw, err
}

func (s *Server) exportReconReport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID            string `json:"taskId"`
		DeliveryKind      string `json:"deliveryKind"` // DRAFT | OFFICIAL
		AllowGapException bool   `json:"allowGapException"`
		ExceptionNote     string `json:"exceptionNote"`
		DownloadDirect    bool   `json:"downloadDirect"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if req.DeliveryKind == "" {
		req.DeliveryKind = "DRAFT"
	}

	// Re-check caller authorization on WorkbenchTask & load items via query-service.
	code, taskRaw, err := s.doJSON(r.Context(), r, http.MethodGet,
		fmt.Sprintf("%s/api/v1/ontologies/%s/objects/WorkbenchTask/%s", s.QueryURL, s.ont(), url.PathEscape(req.TaskID)), nil)
	if err != nil || code != http.StatusOK {
		writeErr(w, http.StatusForbidden, "PERMISSION_DENIED", "无权访问或导出该任务结果（已执行实时权限校验）")
		return
	}
	var taskObj struct {
		Properties map[string]any `json:"properties"`
	}
	_ = json.Unmarshal(taskRaw, &taskObj)

	code, itemsRaw, err := s.doJSON(r.Context(), r, http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/objects/ReconciliationItem/search", s.QueryURL, s.ont()),
		map[string]any{"where": map[string]any{"eq": map[string]any{"field": "taskId", "value": req.TaskID}}, "pageSize": 500})
	if err != nil || code != http.StatusOK {
		writeErr(w, http.StatusForbidden, "PERMISSION_DENIED", "无法读取核对明细")
		return
	}
	var itemsPage struct {
		Data []struct {
			PK         string         `json:"pk"`
			Properties map[string]any `json:"properties"`
		} `json:"data"`
	}
	_ = json.Unmarshal(itemsRaw, &itemsPage)

	var items []ReconciliationResultItem
	var summary ReconSummary
	for _, row := range itemsPage.Data {
		p := row.Properties
		it := ReconciliationResultItem{
			ItemKey:         row.PK,
			Period:          asString(p["period"]),
			Workshop:        asString(p["workshop"]),
			ProductCode:     asString(p["productCode"]),
			BatchNo:         asString(p["batchNo"]),
			InboundQty:      asFloatPtr(p["inboundQty"]),
			InboundUnit:     asString(p["inboundUnit"]),
			ConsumptionQty:  asFloatPtr(p["consumptionQty"]),
			ConsumptionUnit: asString(p["consumptionUnit"]),
			DiffQty:         asFloatPtr(p["diffQty"]),
			Conclusion:      asString(p["conclusion"]),
			ReasonDetail:    asString(p["reasonDetail"]),
			ReviewStatus:    asString(p["reviewStatus"]),
			ReviewerID:      asString(p["reviewerId"]),
			DispositionNote: asString(p["dispositionNote"]),
			RuleVersion:     int(asFloat(p["ruleVersion"])),
		}
		summary.TotalObjects++
		switch it.Conclusion {
		case "MATCHED":
			summary.MatchedCount++
		case "UNABLE_TO_RECONCILE":
			summary.UnableCount++
		default:
			summary.ExceptionCount++
		}
		items = append(items, it)
	}
	summary.HasUnresolvedGaps = summary.UnableCount > 0 || summary.ExceptionCount > 0

	isDraft := req.DeliveryKind != "OFFICIAL"
	actor := principalFrom(r.Context()).ID
	xlsxBytes, banner, err := ExportReconciliationReport(
		req.TaskID,
		asString(taskObj.Properties["title"]),
		asString(taskObj.Properties["period"]),
		int(asFloat(taskObj.Properties["ruleVersion"])),
		isDraft,
		actor,
		[]WorkshopScope{{Workshop: asString(asMap(taskObj.Properties["scopeSummary"])["workshops"]), HasInboundFile: true, HasConsumptionFile: asString(asMap(taskObj.Properties["scopeSummary"])["missingFiles"]) == ""}},
		items,
		summary,
	)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "EXPORT_FAILED", err.Error())
		return
	}

	fn := fmt.Sprintf("%s_%s_report.xlsx", req.TaskID, strings.ToLower(req.DeliveryKind))
	attID, err := s.uploadAttachmentToS3(r.Context(), r, fn, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", xlsxBytes)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "S3_UPLOAD_FAILED", fmt.Sprintf("附件上传至 MinIO S3 失败，未创建交付记录：%v", err))
		return
	}

	// Invoke governed finalizeTaskDelivery Action (enforces R05/T10/F08 gates & records virtual [Log]).
	actCode, actRaw, err := s.doJSON(r.Context(), r, http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/actions/finalizeTaskDelivery/apply", s.ActionURL, s.ont()),
		map[string]any{
			"parameters": map[string]any{
				"task":              req.TaskID,
				"deliveryKind":      req.DeliveryKind,
				"fileAttachmentId":  attID,
				"fileName":          fn,
				"reportBanner":      banner,
				"allowGapException": req.AllowGapException,
				"exceptionNote":     req.ExceptionNote,
			},
		})
	if err != nil {
		writeErr(w, http.StatusBadGateway, "ACTION_ERROR", err.Error())
		return
	}
	if actCode < 200 || actCode >= 300 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(actCode)
		_, _ = w.Write(actRaw)
		return
	}

	// Sync OpenFGA task_delivery tuple so download immediately enforces live task permissions.
	s.syncCreatedDeliveryTuple(r.Context(), actRaw, req.TaskID)

	if req.DownloadDirect {
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fn))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(xlsxBytes)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"fileName":     fn,
		"attachmentId": attID,
		"reportBanner": banner,
		"sizeBytes":    len(xlsxBytes),
		"actionResult": json.RawMessage(actRaw),
	})
}

// ---------- 3. Real Bilingual Questionnaire Parse / Match / Lossless Export ----------

func (s *Server) parseQuestionnaireExcel(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_MULTIPART", err.Error())
		return
	}
	var data []byte
	var fileName string
	if r.FormValue("useSample") == "true" {
		var err error
		data, err = BuildSampleQuestionnaireWorkbook()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "SAMPLE_FAILED", err.Error())
			return
		}
		fileName = "sample_bilingual_questionnaire.xlsx"
	} else {
		file, hdr, err := r.FormFile("file")
		if err != nil {
			writeErr(w, http.StatusBadRequest, "FILE_REQUIRED", "file field is required")
			return
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, maxWorkbookBytes+1))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "READ_FAILED", err.Error())
			return
		}
		if len(data) > maxWorkbookBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE", fmt.Sprintf("workbook exceeds %d bytes", maxWorkbookBytes))
			return
		}
		fileName = hdr.Filename
	}

	entityCode := strings.TrimSpace(r.FormValue("entityCode"))
	if entityCode == "" {
		entityCode = "MEIJIA_MED"
	}
	targetLang := strings.TrimSpace(r.FormValue("targetLang"))
	if targetLang == "" {
		targetLang = "en"
	}

	parsed, err := ParseQuestionnaireWorkbook(data)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "QUESTIONNAIRE_PARSE_FAILED", err.Error())
		return
	}

	// Fetch ONLY caller-authorized KnowledgeEntry rows via query-service (W02).
	_, kbRaw, err := s.doJSON(r.Context(), r, http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/objects/KnowledgeEntry/search", s.QueryURL, s.ont()),
		map[string]any{"pageSize": 200})
	if err != nil {
		writeErr(w, http.StatusBadGateway, "KB_QUERY_FAILED", err.Error())
		return
	}
	var kbPage struct {
		Data []struct {
			PK         string         `json:"pk"`
			Properties map[string]any `json:"properties"`
		} `json:"data"`
	}
	_ = json.Unmarshal(kbRaw, &kbPage)
	var candidates []KnowledgeCandidate
	for _, row := range kbPage.Data {
		p := row.Properties
		candidates = append(candidates, KnowledgeCandidate{
			EntryID:          row.PK,
			KBID:             asString(p["kbId"]),
			StandardQuestion: asString(p["standardQuestion"]),
			Aliases:          asString(p["aliases"]),
			EntityCode:       asString(p["entityCode"]),
			ProductScope:     asString(p["productScope"]),
			ApprovedZh:       asString(p["approvedZh"]),
			ApprovedEn:       asString(p["approvedEn"]),
			SourceSummary:    asString(p["sourceSummary"]),
			OwnerDept:        asString(p["ownerDept"]),
			AllowExternal:    asBool(p["allowExternal"]),
			EffectiveFrom:    asString(p["effectiveFrom"]),
			EffectiveTo:      asString(p["effectiveTo"]),
			Status:           asString(p["status"]),
			VersionNumber:    int(asFloat(p["versionNumber"])),
		})
	}

	now := time.Now().UTC()
	type matchedRow struct {
		Parsed   ParsedQuestionItem `json:"parsed"`
		Decision MatchDecision      `json:"decision"`
	}
	results := make([]matchedRow, 0, len(parsed))
	for _, pq := range parsed {
		dec := MatchQuestionWithKnowledge(pq, entityCode, targetLang, candidates, now)
		results = append(results, matchedRow{Parsed: pq, Decision: dec})
	}

	taskID := strings.TrimSpace(r.FormValue("taskId"))
	attID, err := s.uploadAttachmentToS3(r.Context(), r, fileName, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", data)
	if err != nil && taskID != "" {
		// The answers are written back into this file, so a task must not lose it.
		writeErr(w, http.StatusBadGateway, "S3_UPLOAD_FAILED", fmt.Sprintf("问卷原件上传失败，题目未写入任务：%v", err))
		return
	}

	if taskID != "" && s.ActionURL != "" {
		payload := make([]map[string]any, 0, len(results))
		var fgaTuples []authz.Tuple
		for i, mr := range results {
			pk := fmt.Sprintf("QIT-%s-%02d", shortSafeID(taskID), i+1)
			curAns := mr.Decision.PrefillAnswer
			if mr.Decision.MatchStatus == "CELL_BLOCKED" {
				curAns = mr.Parsed.ExistingCellValue
			}
			payload = append(payload, map[string]any{
				"itemId":              pk,
				"sheetName":           mr.Parsed.SheetName,
				"questionNo":          mr.Parsed.QuestionNo,
				"questionCell":        mr.Parsed.QuestionCell,
				"answerCell":          mr.Parsed.AnswerCell,
				"questionText":        mr.Parsed.QuestionText,
				"targetLang":          targetLang,
				"entityCode":          entityCode,
				"existingCellValue":   mr.Parsed.ExistingCellValue,
				"hasFormula":          mr.Parsed.HasFormula,
				"isProtected":         mr.Parsed.IsProtected,
				"isMerged":            mr.Parsed.IsMerged,
				"prefillAnswer":       mr.Decision.PrefillAnswer,
				"currentAnswer":       curAns,
				"matchedEntryId":      mr.Decision.MatchedEntryID,
				"matchedEntryVersion": mr.Decision.MatchedEntryVersion,
				"sourceCitation":      mr.Decision.SourceCitation,
				"matchStatus":         mr.Decision.MatchStatus,
				"matchReason":         mr.Decision.Reason,
				"writebackMode":       mr.Parsed.WritebackMode,
			})
			fgaTuples = append(fgaTuples, authz.Tuple{
				User:     authz.ObjectName(r.Context(), "wb_task", taskID),
				Relation: "task",
				Object:   authz.ObjectName(r.Context(), "question_item", pk),
			})
		}
		itemsJSON, _ := json.Marshal(payload)
		actCode, actRaw, err := s.doJSON(r.Context(), r, http.MethodPost,
			fmt.Sprintf("%s/api/v1/ontologies/%s/actions/upsertQuestionItems/apply", s.ActionURL, s.ont()),
			map[string]any{
				"parameters": map[string]any{
					"task":               taskID,
					"itemsJson":          string(itemsJSON),
					"sourceAttachmentId": attID,
					"stepSummary":        fmt.Sprintf("双语问卷解析与匹配完成：共 %d 题，待人工审核确认", len(results)),
				},
			})
		if err != nil {
			writeErr(w, http.StatusBadGateway, "PERSIST_FAILED", err.Error())
			return
		}
		if actCode < 200 || actCode >= 300 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(actCode)
			_, _ = w.Write(actRaw)
			return
		}
		if s.FGA != nil && len(fgaTuples) > 0 {
			_ = s.FGA.WriteTuples(r.Context(), fgaTuples, nil)
			s.notifyTupleChange(r.Context(), "wb_task:"+taskID)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"fileName":     fileName,
		"attachmentId": attID,
		"entityCode":   entityCode,
		"targetLang":   targetLang,
		"items":        results,
	})
}

func (s *Server) exportQuestionnaire(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID            string `json:"taskId"`
		DeliveryKind      string `json:"deliveryKind"` // DRAFT | OFFICIAL
		AllowGapException bool   `json:"allowGapException"`
		ExceptionNote     string `json:"exceptionNote"`
		DownloadDirect    bool   `json:"downloadDirect"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if req.DeliveryKind == "" {
		req.DeliveryKind = "DRAFT"
	}

	code, taskRaw, err := s.doJSON(r.Context(), r, http.MethodGet,
		fmt.Sprintf("%s/api/v1/ontologies/%s/objects/WorkbenchTask/%s", s.QueryURL, s.ont(), url.PathEscape(req.TaskID)), nil)
	if err != nil || code != http.StatusOK {
		writeErr(w, http.StatusForbidden, "PERMISSION_DENIED", "无权导出该客户问卷任务")
		return
	}
	var task struct {
		Properties map[string]any `json:"properties"`
	}
	_ = json.Unmarshal(taskRaw, &task)
	sourceID := asString(task.Properties["sourceAttachmentId"])
	if sourceID == "" {
		writeErr(w, http.StatusConflict, "SOURCE_ATTACHMENT_MISSING", "该任务没有可读取的问卷原件，无法把答案写回客户的工作簿；请重新上传并解析问卷")
		return
	}
	code, qRaw, err := s.doJSON(r.Context(), r, http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/objects/QuestionItem/search", s.QueryURL, s.ont()),
		map[string]any{"where": map[string]any{"eq": map[string]any{"field": "taskId", "value": req.TaskID}}, "pageSize": 500})
	if err != nil || code != http.StatusOK {
		writeErr(w, http.StatusForbidden, "PERMISSION_DENIED", "无法读取问卷明细")
		return
	}
	var qPage struct {
		Data []struct {
			PK         string         `json:"pk"`
			Properties map[string]any `json:"properties"`
		} `json:"data"`
	}
	_ = json.Unmarshal(qRaw, &qPage)

	var wbItems []QuestionnaireWritebackItem
	for _, row := range qPage.Data {
		p := row.Properties
		wbItems = append(wbItems, QuestionnaireWritebackItem{
			SheetName:        asString(p["sheetName"]),
			QuestionNo:       asString(p["questionNo"]),
			QuestionCell:     asString(p["questionCell"]),
			AnswerCell:       asString(p["answerCell"]),
			QuestionText:     asString(p["questionText"]),
			PrefillAnswer:    asString(p["prefillAnswer"]),
			FinalAnswer:      asString(p["currentAnswer"]),
			ReviewStatus:     asString(p["reviewStatus"]),
			WritebackMode:    asString(p["writebackMode"]),
			HasFormula:       asBool(p["hasFormula"]),
			IsProtected:      asBool(p["isProtected"]),
			IsMerged:         asBool(p["isMerged"]),
			SourceCitation:   asString(p["sourceCitation"]),
			KnowledgeVersion: int(asFloat(p["matchedEntryVersion"])),
			ReviewerID:       asString(p["reviewerId"]),
		})
	}

	source, err := s.openAttachment(r.Context(), r, sourceID)
	if err != nil {
		writeAttachmentErr(w, err)
		return
	}
	origBytes, err := io.ReadAll(io.LimitReader(source.Body, maxWorkbookBytes+1))
	source.Body.Close()
	if err != nil || len(origBytes) == 0 || len(origBytes) > maxWorkbookBytes {
		writeErr(w, http.StatusBadGateway, "S3_DOWNLOAD_FAILED", fmt.Sprintf("问卷原件读取失败（%d 字节）：%v", len(origBytes), err))
		return
	}
	isDraft := req.DeliveryKind != "OFFICIAL"
	outBytes, directN, fallbackN, err := ExportQuestionnaireDelivery(origBytes, req.TaskID, isDraft, principalFrom(r.Context()).ID, wbItems)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "EXPORT_FAILED", err.Error())
		return
	}

	fn := fmt.Sprintf("%s_%s_questionnaire.xlsx", req.TaskID, strings.ToLower(req.DeliveryKind))
	attID, err := s.uploadAttachmentToS3(r.Context(), r, fn, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", outBytes)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "S3_UPLOAD_FAILED", fmt.Sprintf("附件上传至 MinIO S3 失败，未创建交付记录：%v", err))
		return
	}

	actCode, actRaw, err := s.doJSON(r.Context(), r, http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/actions/finalizeTaskDelivery/apply", s.ActionURL, s.ont()),
		map[string]any{
			"parameters": map[string]any{
				"task":              req.TaskID,
				"deliveryKind":      req.DeliveryKind,
				"fileAttachmentId":  attID,
				"fileName":          fn,
				"allowGapException": req.AllowGapException,
				"exceptionNote":     req.ExceptionNote,
				"fallbackUsed":      fallbackN > 0,
			},
		})
	if err != nil {
		writeErr(w, http.StatusBadGateway, "ACTION_ERROR", err.Error())
		return
	}
	if actCode < 200 || actCode >= 300 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(actCode)
		_, _ = w.Write(actRaw)
		return
	}
	s.syncCreatedDeliveryTuple(r.Context(), actRaw, req.TaskID)

	if req.DownloadDirect {
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fn))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(outBytes)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"fileName":      fn,
		"attachmentId":  attID,
		"directWritten": directN,
		"fallbackCount": fallbackN,
		"actionResult":  json.RawMessage(actRaw),
	})
}

// ---------- 4. R07 In-Task Assistant + Optional External OpenAI-Compatible Proxy (T08/T18) ----------

func (s *Server) askAssistant(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID string `json:"taskId"`
		ItemID string `json:"itemId"`
		Prompt string `json:"prompt"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}

	// 1. Execute deterministic governed FunctionType explainTaskContext under caller's exact permissions.
	fnCode, fnRaw, err := s.doJSON(r.Context(), r, http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/functions/explainTaskContext/execute", s.QueryURL, s.ont()),
		map[string]any{"parameters": map[string]any{"task": req.TaskID, "itemId": req.ItemID, "prompt": req.Prompt}})
	if err != nil {
		writeErr(w, http.StatusBadGateway, "QUERY_ERROR", err.Error())
		return
	}
	if fnCode != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(fnCode)
		_, _ = w.Write(fnRaw)
		return
	}
	var fnResp struct {
		Output map[string]any `json:"output"`
	}
	_ = json.Unmarshal(fnRaw, &fnResp)

	// 2. Also package authorized deterministic context via POST /objects/context (strictly permission-filtered & redacted).
	_, ctxRaw, _ := s.doJSON(r.Context(), r, http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/objects/context", s.QueryURL, s.ont()),
		map[string]any{
			"seeds":              []map[string]string{{"type": "WorkbenchTask", "pk": req.TaskID}},
			"maxHops":            1,
			"maxTokens":          2048,
			"includeLogs":        true,
			"includeAttachments": false,
		})
	var ctxPkg map[string]any
	_ = json.Unmarshal(ctxRaw, &ctxPkg)

	// 3. Optional external OpenAI-compatible proxy ONLY if explicitly configured, policy allows external, and model is ACTIVE (T08/T18).
	out := fnResp.Output
	if out == nil {
		out = map[string]any{}
	}
	extAllowed, _ := out["externalAllowed"].(bool)
	degraded, _ := out["degradedNotice"].(string)
	llmAnswer := ""
	if s.LLMURL != "" && s.LLMAPIKey != "" && extAllowed && degraded == "" {
		if ans, lerr := s.callApprovedLLM(r.Context(), req.Prompt, asString(ctxPkg["markdown"])); lerr == nil && ans != "" {
			llmAnswer = ans
		} else if lerr != nil {
			out["degradedNotice"] = "模型网关调用超时/不可用，已自动降级为确定性规则与授权证据解释（不切换未批准外部服务）。"
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"assistant":      out,
		"llmEnhancement": llmAnswer,
		"contextTokens":  ctxPkg["usedTokens"],
		"contextNodes":   len(asSlice(ctxPkg["nodes"])),
	})
}

func (s *Server) callApprovedLLM(ctx context.Context, prompt, contextMD string) (string, error) {
	model := s.LLMModel
	if model == "" {
		model = "gpt-4o-mini"
	}
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": "你是企业智能体工作台任务内助手（R07）。仅基于提供的已授权任务上下文解释差异、定位来源或起草说明；不得编造数字，不得替代审核人确认。"},
			{"role": "user", "content": fmt.Sprintf("用户问题：%s\n\n已授权上下文：\n%s", prompt, contextMD)},
		},
		"temperature": 0.1,
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.LLMURL, "/")+"/v1/chat/completions", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.LLMAPIKey)
	resp, err := s.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("llm status %d", resp.StatusCode)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) == 0 {
		return "", nil
	}
	return parsed.Choices[0].Message.Content, nil
}

// ---------- 5. A03 / P03 / T17 Live OpenFGA Permission Grant/Revoke & P02 MinIO Source Seed ----------

func (s *Server) notifyTupleChange(ctx context.Context, payload string) {
	if s.NotifyInvalidation != nil {
		s.NotifyInvalidation(ctx, payload)
	}
}

// objectName names, for the organization of ctx, the object an administrator wrote as "wb_task:TASK-1". Names of types
// that no object type of the workbench is bound to (kb_space, base) have no organization and stay as written.
func objectName(ctx context.Context, name string) string {
	typ, pk, _ := strings.Cut(name, ":")
	switch typ {
	case "wb_task", "recon_item", "question_item", "collab_req", "kb_entry", "task_delivery", "wb_notice":
		return authz.ObjectName(ctx, typ, pk)
	}
	return name
}

func (s *Server) managePermission(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	if !s.isAdmin(p) {
		writeErr(w, http.StatusForbidden, "ADMIN_ONLY", "P01 权限隔离：仅平台组织（default）的系统管理员角色组（sys_admin）可执行组织角色授权与撤权操作")
		return
	}
	if s.FGA == nil {
		writeErr(w, http.StatusNotImplemented, "FGA_NOT_CONFIGURED", "OpenFGA is not configured")
		return
	}
	var req struct {
		Op       string `json:"op"` // grant | revoke
		UserID   string `json:"userId"`
		Relation string `json:"relation"`
		Object   string `json:"object"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	tup := authz.Tuple{User: authz.UserName(r.Context(), req.UserID), Relation: req.Relation, Object: objectName(r.Context(), req.Object)}
	var err error
	if req.Op == "revoke" {
		err = s.FGA.WriteTuples(r.Context(), nil, []authz.Tuple{tup})
	} else {
		err = s.FGA.WriteTuples(r.Context(), []authz.Tuple{tup}, nil)
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "FGA_WRITE_FAILED", err.Error())
		return
	}
	// Publish invalidation on authz.TuplesChannel ("fga_tuples") so query-service & action-service drop cached VisibleSets immediately.
	s.notifyTupleChange(r.Context(), tup.User)
	writeJSON(w, http.StatusOK, map[string]any{"status": "OK", "op": req.Op, "tuple": tup})
}

func (s *Server) checkPermissions(w http.ResponseWriter, r *http.Request) {
	if s.FGA == nil {
		writeJSON(w, http.StatusOK, map[string]any{"fgaEnabled": false, "checks": []any{}})
		return
	}
	userID := r.URL.Query().Get("userId")
	if userID == "" {
		userID = principalFrom(r.Context()).ID
	}
	targets := []struct {
		Label    string
		Relation string
		Object   string
	}{
		{"财务核对任务 TASK-FIN-202611 (viewer)", "viewer", "wb_task:TASK-FIN-202611"},
		{"财务核对任务 TASK-FIN-202611 (can_review)", "can_review", "wb_task:TASK-FIN-202611"},
		{"客户问卷任务 TASK-QST-202612 (viewer)", "viewer", "wb_task:TASK-QST-202612"},
		{"单题协作 QIT-002 (viewer)", "viewer", "question_item:QIT-002"},
		{"未分派题目 QIT-001 (viewer)", "viewer", "question_item:QIT-001"},
		{"知识条目 KE-001 核准答案 (viewer)", "viewer", "kb_entry:KE-001"},
		{"知识条目 KE-001 生产原件底稿 (can_view_source)", "can_view_source", "kb_entry:KE-001"},
	}
	type checkRes struct {
		Label    string `json:"label"`
		Relation string `json:"relation"`
		Object   string `json:"object"`
		Allowed  bool   `json:"allowed"`
	}
	out := make([]checkRes, 0, len(targets))
	for _, tg := range targets {
		ok, _ := s.FGA.Check(r.Context(), authz.UserName(r.Context(), userID), tg.Relation, objectName(r.Context(), tg.Object))
		out = append(out, checkRes{Label: tg.Label, Relation: tg.Relation, Object: tg.Object, Allowed: ok})
	}
	writeJSON(w, http.StatusOK, map[string]any{"fgaEnabled": true, "userId": userID, "checks": out})
}

// seedSourceAttachment uploads a real MinIO S3 source evidence file and binds it to KE-001.sourceAttachmentId
// via the governed bindKnowledgeSourceAttachment Action (P02/T17; atomic attachment binding, zero direct SQL).
func (s *Server) seedSourceAttachment(w http.ResponseWriter, r *http.Request) {
	content := []byte("MEIJIA MEDTECH FY2026 PRODUCTION CAPACITY AUDIT EVIDENCE\nSite: Suzhou GMP Facility\nApproved Annual Capacity: 120,000,000 units\nClassification: RESTRICTED (Original Production Source — P02 Source-Separated from Public Answer)\nSigned: Production Ops & QA Compliance\n")
	attID, err := s.uploadAttachmentToS3(r.Context(), r, "FY2026_Production_Capacity_Original_Evidence.txt", "text/plain; charset=utf-8", content)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "S3_UPLOAD_FAILED", err.Error())
		return
	}
	if attID == "" {
		writeErr(w, http.StatusNotImplemented, "S3_NOT_CONFIGURED", "MinIO S3 attachment manager is not enabled on query-service")
		return
	}
	actCode, actRaw, err := s.doJSON(r.Context(), r, http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/actions/bindKnowledgeSourceAttachment/apply", s.ActionURL, s.ont()),
		map[string]any{
			"parameters": map[string]any{
				"entry":        "KE-001",
				"attachmentId": attID,
			},
		})
	if err != nil {
		writeErr(w, http.StatusBadGateway, "ACTION_ERROR", err.Error())
		return
	}
	if actCode < 200 || actCode >= 300 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(actCode)
		_, _ = w.Write(actRaw)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"attachmentId": attID,
		"boundTo":      "KnowledgeEntry/KE-001.sourceAttachmentId",
		"actionResult": json.RawMessage(actRaw),
	})
}

func (s *Server) syncCreatedDeliveryTuple(ctx context.Context, actRaw []byte, taskID string) {
	if s.FGA == nil {
		return
	}
	var res struct {
		Edits struct {
			Created []struct {
				Type string `json:"type"`
				PK   string `json:"pk"`
			} `json:"created"`
		} `json:"edits"`
	}
	if json.Unmarshal(actRaw, &res) == nil {
		var tuples []authz.Tuple
		for _, c := range res.Edits.Created {
			if c.Type == "TaskDelivery" {
				tuples = append(tuples, authz.Tuple{
					User:     authz.ObjectName(ctx, "wb_task", taskID),
					Relation: "task",
					Object:   authz.ObjectName(ctx, "task_delivery", c.PK),
				})
			}
		}
		if len(tuples) > 0 {
			_ = s.FGA.WriteTuples(ctx, tuples, nil)
			s.notifyTupleChange(ctx, "wb_task:"+taskID)
		}
	}
}

func formatTraceLines(lines []ReconSourceLine) string {
	if len(lines) == 0 {
		return "无对应行"
	}
	parts := make([]string, 0, len(lines))
	for _, l := range lines {
		parts = append(parts, fmt.Sprintf("%s/%s 第%d行: %s %s", l.FileName, l.SheetName, l.RowNumber, l.RawQty, l.Unit))
	}
	return strings.Join(parts, " + ")
}

func shortSafeID(s string) string {
	s = strings.ReplaceAll(s, "TASK-", "")
	if len(s) > 10 {
		return s[len(s)-10:]
	}
	return s
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func asFloat(v any) float64 {
	switch x := v.(type) {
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

func asFloatPtr(v any) *float64 {
	if v == nil {
		return nil
	}
	f := asFloat(v)
	return &f
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}
