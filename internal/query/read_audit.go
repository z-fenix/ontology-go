package query

import (
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

func sensitivityRank(level string) int {
	switch strings.ToUpper(strings.TrimSpace(level)) {
	case "RESTRICTED":
		return 4
	case "CONFIDENTIAL":
		return 3
	case "INTERNAL":
		return 2
	case "PUBLIC":
		return 1
	default:
		return 0
	}
}

func maxSensitivity(a, b string) string {
	if sensitivityRank(b) > sensitivityRank(a) {
		return strings.ToUpper(strings.TrimSpace(b))
	}
	return strings.ToUpper(strings.TrimSpace(a))
}

// schemaSensitivityAndMarkings extracts the highest property sensitivity and schema-level markings
// configured on objectType inside the active compiled ontology.
func (s *Service) schemaSensitivityAndMarkings(r *http.Request, objectTypeName string) (string, []string) {
	if s == nil || s.Ontologies == nil || objectTypeName == "" {
		return "", nil
	}
	ont, err := s.ontology(r.Context(), nil)
	if err != nil || ont == nil {
		return "", nil
	}
	ot := ont.ObjectTypes[objectTypeName]
	if ot == nil {
		return "", nil
	}
	return objectTypeSensitivity(ot), append([]string(nil), ot.Markings...)
}

func (s *Service) isVirtualTableObjectType(r *http.Request, objectTypeName string) bool {
	if s == nil || s.Ontologies == nil || objectTypeName == "" {
		return false
	}
	ont, err := s.ontology(r.Context(), nil)
	if err != nil || ont == nil {
		return false
	}
	ot := ont.ObjectTypes[objectTypeName]
	return ot != nil && ot.IsVirtualTable()
}

func objectTypeSensitivity(ot *spec.ObjectType) string {
	if ot == nil {
		return ""
	}
	best := ""
	for _, p := range ot.Properties {
		if p.Sensitivity != "" {
			best = maxSensitivity(best, string(p.Sensitivity))
		}
	}
	return best
}

func collectSearchPageAudit(page *SearchResultPage) (count int, samplePKs []string, markings []string, redacted []string) {
	if page == nil {
		return 0, nil, nil, nil
	}
	count = len(page.Data)
	markSet := map[string]struct{}{}
	redSet := map[string]struct{}{}
	for i, hit := range page.Data {
		if i < audit.MaxSamplePKs && hit.PK != "" {
			samplePKs = append(samplePKs, hit.PK)
		}
		for _, m := range hit.Markings {
			if m != "" {
				markSet[m] = struct{}{}
			}
		}
		for _, f := range hit.Redacted {
			if f != "" {
				redSet[f] = struct{}{}
			}
		}
	}
	return count, samplePKs, sortedKeys(markSet), sortedKeys(redSet)
}

func collectPageAudit(page *Page) (count int, samplePKs []string, markings []string, redacted []string) {
	if page == nil {
		return 0, nil, nil, nil
	}
	count = len(page.Data)
	markSet := map[string]struct{}{}
	redSet := map[string]struct{}{}
	for i, obj := range page.Data {
		if i < audit.MaxSamplePKs && obj.PK != "" {
			samplePKs = append(samplePKs, obj.PK)
		}
		for _, m := range obj.Markings {
			if m != "" {
				markSet[m] = struct{}{}
			}
		}
		for _, f := range obj.Redacted {
			if f != "" {
				redSet[f] = struct{}{}
			}
		}
	}
	markings = sortedKeys(markSet)
	redacted = sortedKeys(redSet)
	return count, samplePKs, markings, redacted
}

func mergeStrings(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	set := map[string]struct{}{}
	for _, s := range a {
		if s != "" {
			set[s] = struct{}{}
		}
	}
	for _, s := range b {
		if s != "" {
			set[s] = struct{}{}
		}
	}
	return sortedKeys(set)
}

func sortedKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func requestClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(first)
		}
		return xff
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func isForbiddenErr(err error) bool {
	if ae := apperr.As(err); ae != nil && ae.HTTPStatus == http.StatusForbidden {
		return true
	}
	return false
}

// recordReadAudit persists evt into audit.read_log when Service.ReadAudit is configured.
// For sensitive reads (or when read_audit_mode == "all_sync"), persistence failures fail closed
// by writing HTTP 503 READ_AUDIT_UNAVAILABLE and returning false so the caller aborts sending data.
func (h *Handler) recordReadAudit(w http.ResponseWriter, r *http.Request, c Caller, evt audit.ReadAuditEvent) bool {
	if h == nil || h.Service == nil || h.Service.ReadAudit == nil {
		return true
	}
	if evt.OrgID == "" {
		evt.OrgID = c.OrgID
	}
	if evt.Ontology == "" {
		evt.Ontology = chi.URLParam(r, "ont")
	}
	if evt.Channel == "" {
		if evt.ObjectType != "" && h.Service.isVirtualTableObjectType(r, evt.ObjectType) {
			evt.Channel = "virtual_table"
		} else {
			evt.Channel = audit.ChannelFromRequest(r)
		}
	}
	if evt.Actor == "" {
		evt.Actor = c.ID
	}
	if len(evt.ActorRoles) == 0 {
		evt.ActorRoles = append([]string(nil), c.Roles...)
	}
	if evt.IPAddr == "" {
		evt.IPAddr = requestClientIP(r)
	}
	if evt.PurposeID == "" {
		evt.PurposeID = c.Purpose
	}
	if evt.EmergencySessionID == "" {
		evt.EmergencySessionID = c.EmergencySessionID
	}
	if evt.ObjectType != "" {
		schemaSens, schemaMarks := h.Service.schemaSensitivityAndMarkings(r, evt.ObjectType)
		evt.Sensitivity = maxSensitivity(evt.Sensitivity, schemaSens)
		evt.Markings = mergeStrings(evt.Markings, schemaMarks)
	}
	mode := audit.ModeFromEnv()
	if pg, ok := h.Service.ReadAudit.(*audit.PGReadAuditStore); ok {
		mode = pg.ReadAuditModeForOrg(r.Context(), evt.OrgID)
	}
	if _, err := h.Service.ReadAudit.RecordRead(r.Context(), evt); err != nil {
		if evt.Outcome == "ALLOWED" && audit.ShouldFailClosed(evt, mode) {
			slog.ErrorContext(r.Context(), "fail-closed read audit write failed",
				"op", evt.Operation, "objectType", evt.ObjectType, "actor", evt.Actor, "err", err)
			httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "READ_AUDIT_UNAVAILABLE", "read access audit ledger unavailable"))
			return false
		}
		slog.WarnContext(r.Context(), "best-effort read audit write failed",
			"op", evt.Operation, "objectType", evt.ObjectType, "actor", evt.Actor, "err", err)
	}
	return true
}

// recordDeniedRead records a 403 authorization/marking denial in audit.read_log without masking the original 403 error.
func (h *Handler) recordDeniedRead(r *http.Request, c Caller, operation, objType, objPK string, err error) {
	if h == nil || h.Service == nil || h.Service.ReadAudit == nil || !isForbiddenErr(err) {
		return
	}
	channel := audit.ChannelFromRequest(r)
	if objType != "" && h.Service.isVirtualTableObjectType(r, objType) {
		channel = "virtual_table"
	}
	evt := audit.ReadAuditEvent{
		OrgID:              c.OrgID,
		Ontology:           chi.URLParam(r, "ont"),
		Channel:            channel,
		Operation:          operation,
		Actor:              c.ID,
		ActorRoles:         append([]string(nil), c.Roles...),
		IPAddr:             requestClientIP(r),
		ObjectType:         objType,
		ObjectPK:           objPK,
		PurposeID:          c.Purpose,
		EmergencySessionID: c.EmergencySessionID,
		Outcome:            "DENIED",
		Metadata:           map[string]any{"error": err.Error()},
	}
	if objType != "" {
		schemaSens, schemaMarks := h.Service.schemaSensitivityAndMarkings(r, objType)
		evt.Sensitivity = schemaSens
		evt.Markings = schemaMarks
	}
	_, _ = h.Service.ReadAudit.RecordRead(r.Context(), evt)
}
