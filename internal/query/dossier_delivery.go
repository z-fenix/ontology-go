package query

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

// MaxDossierRecipients caps the recipients of one delivery, each of whom gets a PDF of their own.
const MaxDossierRecipients = 100

// DossierDeliveryRequest asks for a dossier about one object for each recipient.
type DossierDeliveryRequest struct {
	ParameterName string         `json:"parameterName,omitempty"`
	ObjectPK      string         `json:"objectPk"`
	ObjectType    string         `json:"objectType,omitempty"`
	Parameters    map[string]any `json:"parameters,omitempty"`
	Justification string         `json:"justification,omitempty"`
	Recipients    []string       `json:"recipients"`
	// DeliveryKey, if set, names the occasion: a repeated request about the same object returns what the first one made.
	DeliveryKey string `json:"deliveryKey,omitempty"`
}

// DossierDelivery lists the dossiers that were stored, and the recipients who got none.
type DossierDelivery struct {
	DossierJobID      string                    `json:"dossierJobId"`
	Snapshots         []LiveReportSnapshot      `json:"snapshots"`
	SkippedRecipients []SkippedDossierRecipient `json:"skippedRecipients"`
	Repeated          bool                      `json:"repeated,omitempty"` // an earlier request had made them
}

// SkippedDossierRecipient is a recipient without a dossier: not an active user, or not permitted to read the report or
// the object.
type SkippedDossierRecipient struct {
	RecipientID string `json:"recipientId"`
	ErrorCode   string `json:"errorCode"`
}

// ---------- Stores ----------

func (m *MemObjectSetStore) CreateDossierDelivery(ctx context.Context, job LiveReportDossierJob, snaps []LiveReportSnapshot) (bool, error) {
	if known, _, err := m.GetDossierDelivery(ctx, job.Ontology, job.ID); err != nil || known != nil {
		return false, err
	}
	if err := m.CreateLiveReportDossierJob(ctx, job); err != nil {
		return false, err
	}
	for _, sn := range snaps {
		if err := m.CreateReportSnapshot(ctx, sn); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (m *MemObjectSetStore) GetDossierDelivery(ctx context.Context, ontology, jobID string) (*LiveReportDossierJob, []LiveReportSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00"
	for k, jobs := range m.dossierJobs {
		i := slices.IndexFunc(jobs, func(j LiveReportDossierJob) bool { return j.ID == jobID })
		if i < 0 || !strings.HasPrefix(k, prefix) {
			continue
		}
		var snaps []LiveReportSnapshot
		for sk, sn := range m.reportSnapshots {
			if strings.HasPrefix(sk, prefix) && sn.DossierJobID == jobID {
				snaps = append(snaps, sn)
			}
		}
		slices.SortFunc(snaps, func(a, b LiveReportSnapshot) int { return strings.Compare(a.RecipientID, b.RecipientID) })
		return &jobs[i], snaps, nil
	}
	return nil, nil, nil
}

func (p *PGObjectSetStore) CreateDossierDelivery(ctx context.Context, job LiveReportDossierJob, snaps []LiveReportSnapshot) (bool, error) {
	created := false
	err := p.withTx(ctx, false, func(db objstore.DB) error {
		var err error
		if created, err = insertDossierJob(ctx, db, job); err != nil || !created {
			return err
		}
		for _, sn := range snaps {
			if err := insertReportSnapshot(ctx, db, sn); err != nil {
				return err
			}
		}
		return nil
	})
	return created && err == nil, err
}

func (p *PGObjectSetStore) GetDossierDelivery(ctx context.Context, ontology, jobID string) (*LiveReportDossierJob, []LiveReportSnapshot, error) {
	var job *LiveReportDossierJob
	var snaps []LiveReportSnapshot
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		orgID := tenant.OrgFrom(ctx)
		j, err := scanDossierJob(db.QueryRow(ctx, `
SELECT `+dossierJobColumns+`
FROM query.live_report_dossier_job
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, jobID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		job = &j
		rows, err := db.Query(ctx, `
SELECT `+reportSnapshotColumns+`
FROM query.live_report_snapshot
WHERE org_id = $1 AND ontology = $2 AND dossier_job_id = $3
ORDER BY recipient_id`, orgID, ontology, jobID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			sn, err := scanReportSnapshot(rows)
			if err != nil {
				return err
			}
			snaps = append(snaps, sn)
		}
		return rows.Err()
	})
	return job, snaps, err
}

// ---------- Service ----------

// recipientDossier is the dossier of one recipient on its way into the store.
type recipientDossier struct {
	ctx     context.Context
	profile RecipientAuthProfile
	report  *EvaluatedLiveReport
	snap    LiveReportSnapshot
}

// DeliverReportDossiers renders the report about one object separately for each recipient, with the rights that the
// recipient has now, stores the PDFs until they expire and tells the recipients. Only automations deliver dossiers:
// what they send to whom is part of the published ontology.
func (s *Service) DeliverReportDossiers(ctx context.Context, c Caller, reportID string, req DossierDeliveryRequest) (*DossierDelivery, error) {
	if !strings.EqualFold(c.Kind, auth.KindService) || !strings.HasPrefix(c.ID, auth.AutomationIDPrefix) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "only automations deliver dossiers to other users")
	}
	ctx = callerCtx(ctx, c)
	rec, err := s.GetLiveReport(ctx, c, reportID)
	if err != nil {
		return nil, err
	}
	names := cleanStringSlice(req.Recipients)
	if len(names) == 0 || len(names) > MaxDossierRecipients {
		return nil, apperr.BadRequest("INVALID_DOSSIER_REQUEST", "recipients must name 1 to %d users, got %d", MaxDossierRecipients, len(names))
	}
	paramName, objectType := dossierSubject(rec, req.ParameterName, req.ObjectType)
	pk := strings.TrimSpace(req.ObjectPK)
	if pk == "" {
		return nil, apperr.BadRequest("INVALID_DOSSIER_REQUEST", "objectPk is required")
	}
	blobs := s.reportBlobs()
	if blobs == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "object storage (ONTO_S3_*) is required to store dossiers")
	}
	orgID := tenant.OrgFrom(ctx)
	jobID := newDossierJobID()
	if req.DeliveryKey != "" {
		sum := sha256.Sum256([]byte(strings.Join([]string{orgID, rec.Ontology, rec.ID, c.ID, objectType, pk, req.DeliveryKey}, "\x00")))
		jobID = "dos_" + hex.EncodeToString(sum[:10])
		if done, err := s.repeatedDelivery(ctx, rec, jobID); err != nil || done != nil {
			return done, err
		}
	}
	policy, err := s.exportStore().GetExportPolicy(ctx, orgID)
	if err != nil {
		return nil, err
	}
	justification := strings.TrimSpace(req.Justification)
	now := time.Now().UTC()

	out := &DossierDelivery{DossierJobID: jobID, Snapshots: []LiveReportSnapshot{}, SkippedRecipients: []SkippedDossierRecipient{}}
	var dossiers []*recipientDossier
	for _, name := range names {
		profiles, err := s.activeRecipients(ctx, []string{name}, nil)
		if err != nil {
			return nil, err
		}
		if len(profiles) == 0 {
			out.SkippedRecipients = append(out.SkippedRecipients, SkippedDossierRecipient{RecipientID: name, ErrorCode: "RECIPIENT_NOT_ACTIVE"})
			continue
		}
		d := &recipientDossier{profile: profiles[0]}
		if slices.ContainsFunc(dossiers, func(o *recipientDossier) bool { return o.profile.UserID == d.profile.UserID }) {
			continue
		}
		var recipient Caller
		d.ctx, recipient = recipientContext(ctx, rec.Ontology, d.profile)
		d.report, err = s.EvaluateLiveReportWithParams(d.ctx, recipient, rec.ID, dossierParameters(req.Parameters, paramName, objectType, pk))
		if ae := apperr.As(err); ae != nil && (ae.HTTPStatus == http.StatusForbidden || ae.HTTPStatus == http.StatusNotFound) {
			out.SkippedRecipients = append(out.SkippedRecipients, SkippedDossierRecipient{RecipientID: name, ErrorCode: ae.Code})
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := checkDossierJustification(policy, d.report, justification); err != nil {
			return nil, err
		}
		dossiers = append(dossiers, d)
	}
	if len(dossiers) == 0 {
		return nil, apperr.New(http.StatusUnprocessableEntity, "DOSSIER_NO_RECIPIENTS",
			"none of the recipients is an active user who may read the report and the object").
			WithDetails(map[string]any{"skippedRecipients": out.SkippedRecipients})
	}

	stored := false
	defer func() {
		for _, d := range dossiers {
			if !stored && d.snap.S3Key != "" {
				_ = blobs.DeleteObject(context.WithoutCancel(ctx), d.snap.S3Key)
			}
		}
	}()
	job := LiveReportDossierJob{
		ID: jobID, OrgID: orgID, Ontology: rec.Ontology, ReportID: rec.ID,
		Mode: "PER_RECIPIENT", TargetType: strings.TrimPrefix(objectType, "@"), ObjectCount: 1,
		Justification: justification, Status: "COMPLETED", RequestedBy: c.ID, CreatedAt: now,
	}
	redacted, markings, digests := map[string]struct{}{}, map[string]struct{}{}, sha256.New()
	for _, d := range dossiers {
		d.snap = LiveReportSnapshot{
			ID: newReportSnapID(), OrgID: orgID, DossierJobID: jobID, ReportID: rec.ID, Ontology: rec.Ontology,
			RecipientID: d.profile.UserID, RenderedAt: now, ExpiresAt: now.Add(DefaultReportSnapshotTTLHours * time.Hour),
		}
		_, digest, err := storeRecipientPDF(ctx, blobs, d.report, &d.snap, fmt.Sprintf("dossier=%s | pk=%s", jobID, pk))
		if err != nil {
			return nil, err
		}
		digests.Write([]byte(digest))
		for _, f := range d.report.RedactedColumns {
			redacted[f] = struct{}{}
		}
		for _, m := range d.report.MarkingsSeen {
			markings[m] = struct{}{}
		}
		if err := s.auditDossierDelivery(d, c, job.TargetType, justification); err != nil {
			return nil, err
		}
		out.Snapshots = append(out.Snapshots, d.snap)
	}
	job.RedactedColumns, job.MarkingsSeen = sortedKeys(redacted), sortedKeys(markings)
	job.WatermarkDigest = hex.EncodeToString(digests.Sum(nil))
	if stored, err = s.dossierStore().CreateDossierDelivery(ctx, job, out.Snapshots); err != nil {
		return nil, err
	}
	if !stored { // the same request came twice at the same time, and the other one was first
		done, err := s.repeatedDelivery(ctx, rec, jobID)
		if err == nil && done == nil {
			err = apperr.Conflict("DOSSIER_DELIVERY_CONFLICT", "dossier job %s is being stored by another request", jobID)
		}
		return done, err
	}
	for _, d := range dossiers {
		if err := s.announceDossier(ctx, d.snap, d.report.Title, d.profile.Email); err != nil {
			return nil, err
		}
	}
	return out.withoutKeys(), nil
}

// repeatedDelivery returns what an earlier request with the same job ID made, or nil if there was none. That request may
// have failed before every recipient was told, so they are told again; who was told already gets no second message.
func (s *Service) repeatedDelivery(ctx context.Context, rec *LiveReport, jobID string) (*DossierDelivery, error) {
	job, snaps, err := s.dossierStore().GetDossierDelivery(ctx, rec.Ontology, jobID)
	if err != nil || job == nil {
		return nil, err
	}
	for _, sn := range snaps {
		profiles, err := s.activeRecipients(ctx, []string{sn.RecipientID}, nil)
		if err != nil {
			return nil, err
		}
		if len(profiles) == 0 {
			continue
		}
		if err := s.announceDossier(ctx, sn, sn.Filename, profiles[0].Email); err != nil {
			return nil, err
		}
	}
	return (&DossierDelivery{
		DossierJobID: jobID, Snapshots: append([]LiveReportSnapshot{}, snaps...),
		SkippedRecipients: []SkippedDossierRecipient{}, Repeated: true,
	}).withoutKeys(), nil
}

// withoutKeys removes where the PDFs are in object storage.
func (d *DossierDelivery) withoutKeys() *DossierDelivery {
	for i := range d.Snapshots {
		d.Snapshots[i].S3Key = ""
	}
	return d
}

func (s *Service) auditDossierDelivery(d *recipientDossier, c Caller, objectType, justification string) error {
	if s.ReadAudit == nil {
		return nil
	}
	_, err := s.ReadAudit.RecordRead(d.ctx, audit.ReadAuditEvent{
		OrgID:          d.snap.OrgID,
		Ontology:       d.snap.Ontology,
		Channel:        ReportDossierAuditChannel,
		Operation:      "DELIVER_REPORT_DOSSIER",
		Actor:          d.profile.UserID,
		ActorRoles:     d.profile.Roles,
		ObjectType:     objectType,
		ObjectPK:       d.snap.ReportID,
		Sensitivity:    d.report.Sensitivity,
		Markings:       d.report.MarkingsSeen,
		RedactedFields: d.report.RedactedColumns,
		ReturnedCount:  1,
		SamplePKs:      d.report.SamplePKs,
		Outcome:        "ALLOWED",
		Metadata: map[string]any{
			"deliveredBy":   c.ID,
			"dossierJobId":  d.snap.DossierJobID,
			"snapshotId":    d.snap.ID,
			"sha256":        d.snap.SHA256,
			"watermark":     d.snap.WatermarkText,
			"justification": justification,
		},
	})
	if err != nil {
		return fmt.Errorf("record read audit for recipient %q: %w", d.profile.UserID, err)
	}
	return nil
}

func (s *Service) announceDossier(ctx context.Context, snap LiveReportSnapshot, title, email string) error {
	if s.Notify == nil {
		return nil
	}
	_, err := s.Notify.EmitReportSnapshotRecipient(ctx, notify.ReportSnapshotRecipientInput{
		Ontology:       snap.Ontology,
		ReportID:       snap.ReportID,
		ReportTitle:    title,
		SnapshotID:     snap.ID,
		RecipientID:    snap.RecipientID,
		RecipientEmail: email,
		DeepLink:       snapshotLink(snap),
		GeneratedAt:    snap.RenderedAt,
		DedupeKey:      "dossier:" + snap.ID,
	})
	if err != nil {
		return fmt.Errorf("tell %q about dossier %s: %w", snap.RecipientID, snap.ID, err)
	}
	return nil
}

func (h *Handler) deliverReportDossiers(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	reportID := chi.URLParam(r, "reportId")
	var req DossierDeliveryRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := h.Service.DeliverReportDossiers(r.Context(), c, reportID, req)
	if err != nil {
		h.recordDeniedRead(r, c, "DELIVER_REPORT_DOSSIER", req.ObjectType, reportID, err)
		httpx.WriteError(w, r, err)
		return
	}
	status := http.StatusCreated
	if out.Repeated {
		status = http.StatusOK
	}
	httpx.WriteJSON(w, status, out)
}
