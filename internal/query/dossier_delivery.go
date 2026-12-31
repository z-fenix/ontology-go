package query

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxDossierRecipients caps the recipients of one delivery, each of whom gets a PDF of their own.
	MaxDossierRecipients = 100
	// dossierWorkers is how many recipients of one delivery are served at the same time.
	dossierWorkers = 4
	// dossierDeliveryTimeout ends a delivery with a key, which does not end when its caller stops waiting.
	dossierDeliveryTimeout = 10 * time.Minute
)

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
	Snapshots         []DeliveredDossier        `json:"snapshots"`
	SkippedRecipients []SkippedDossierRecipient `json:"skippedRecipients"`
	Repeated          bool                      `json:"repeated,omitempty"` // an earlier request had made them
}

// DeliveredDossier is the dossier of one recipient. It says nothing about the content, not even the file name: the
// recipient may see data that the automation, and those who read its history, may not.
type DeliveredDossier struct {
	SnapshotID  string    `json:"snapshotId"`
	RecipientID string    `json:"recipientId"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

func deliveredDossiers(snaps []LiveReportSnapshot) []DeliveredDossier {
	out := make([]DeliveredDossier, 0, len(snaps))
	for _, sn := range snaps {
		out = append(out, DeliveredDossier{SnapshotID: sn.ID, RecipientID: sn.RecipientID, ExpiresAt: sn.ExpiresAt})
	}
	return out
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
	name    string // as in the request
	ctx     context.Context
	caller  Caller
	profile RecipientAuthProfile
	report  *EvaluatedLiveReport // nil if the recipient may not read it
	skipped string               // why report is nil
	snap    LiveReportSnapshot

	watermark string // digest of the watermark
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
	req.Recipients = cleanStringSlice(req.Recipients)
	if n := len(req.Recipients); n == 0 || n > MaxDossierRecipients {
		return nil, apperr.BadRequest("INVALID_DOSSIER_REQUEST", "recipients must name 1 to %d users, got %d", MaxDossierRecipients, n)
	}
	req.ParameterName, req.ObjectType = dossierSubject(rec, req.ParameterName, req.ObjectType)
	if req.ObjectPK = strings.TrimSpace(req.ObjectPK); req.ObjectPK == "" {
		return nil, apperr.BadRequest("INVALID_DOSSIER_REQUEST", "objectPk is required")
	}
	if s.reportBlobs() == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "object storage (ONTO_S3_*) is required to store dossiers")
	}
	if req.DeliveryKey == "" {
		return s.makeDossiers(ctx, c, rec, newDossierJobID(), req)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{tenant.OrgFrom(ctx), rec.Ontology, rec.ID, c.ID, req.ObjectType, req.ObjectPK, req.DeliveryKey}, "\x00")))
	jobID := "dos_" + hex.EncodeToString(sum[:10])
	// A caller who stops waiting asks again with the same key. The work goes on without the caller, so that the next
	// request finds it done; a request that comes earlier waits for it.
	out, err, _ := s.dossierDeliveries.Do(jobID, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dossierDeliveryTimeout)
		defer cancel()
		if done, err := s.repeatedDelivery(ctx, rec, jobID); err != nil || done != nil {
			return done, err
		}
		return s.makeDossiers(ctx, c, rec, jobID, req)
	})
	if err != nil {
		return nil, err
	}
	return out.(*DossierDelivery), nil
}

// makeDossiers makes the dossiers of a checked request, whose recipients, parameter, object and type are set.
func (s *Service) makeDossiers(ctx context.Context, c Caller, rec *LiveReport, jobID string, req DossierDeliveryRequest) (*DossierDelivery, error) {
	orgID, blobs := tenant.OrgFrom(ctx), s.reportBlobs()
	policy, err := s.exportStore().GetExportPolicy(ctx, orgID)
	if err != nil {
		return nil, err
	}
	justification := strings.TrimSpace(req.Justification)
	now := time.Now().UTC()

	skipped := []SkippedDossierRecipient{}
	var candidates []*recipientDossier
	for _, name := range req.Recipients {
		profiles, err := s.activeRecipients(ctx, []string{name}, nil)
		if err != nil {
			return nil, err
		}
		d := &recipientDossier{name: name}
		if len(profiles) == 0 {
			d.skipped = "RECIPIENT_NOT_ACTIVE"
		} else {
			d.profile = profiles[0]
			if slices.ContainsFunc(candidates, func(o *recipientDossier) bool { return o.profile.UserID == d.profile.UserID }) {
				continue
			}
			d.ctx, d.caller = recipientContext(ctx, rec.Ontology, d.profile)
		}
		candidates = append(candidates, d)
	}
	params := dossierParameters(req.Parameters, req.ParameterName, req.ObjectType, req.ObjectPK)
	if err := eachDossier(ctx, candidates, func(d *recipientDossier) error {
		if d.skipped != "" {
			return nil
		}
		report, err := s.EvaluateLiveReportWithParams(d.ctx, d.caller, rec.ID, params)
		if err != nil {
			if ae := apperr.As(err); ae.HTTPStatus == http.StatusForbidden || ae.HTTPStatus == http.StatusNotFound {
				d.skipped = ae.Code
				return nil
			}
			return err
		}
		d.report = report
		return checkDossierJustification(policy, report, justification)
	}); err != nil {
		return nil, err
	}
	var dossiers []*recipientDossier
	for _, d := range candidates {
		if d.skipped != "" {
			skipped = append(skipped, SkippedDossierRecipient{RecipientID: d.name, ErrorCode: d.skipped})
		} else {
			dossiers = append(dossiers, d)
		}
	}
	if len(dossiers) == 0 {
		return nil, apperr.New(http.StatusUnprocessableEntity, "DOSSIER_NO_RECIPIENTS",
			"none of the recipients is an active user who may read the report and the object").
			WithDetails(map[string]any{"skippedRecipients": skipped})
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
		Mode: "PER_RECIPIENT", TargetType: strings.TrimPrefix(req.ObjectType, "@"), ObjectCount: 1,
		Justification: justification, Status: "COMPLETED", RequestedBy: c.ID, CreatedAt: now,
	}
	for _, d := range dossiers {
		d.snap = LiveReportSnapshot{
			ID: newReportSnapID(), OrgID: orgID, DossierJobID: jobID, ReportID: rec.ID, Ontology: rec.Ontology,
			RecipientID: d.profile.UserID, RenderedAt: now, ExpiresAt: now.Add(DefaultReportSnapshotTTLHours * time.Hour),
		}
	}
	if err := eachDossier(ctx, dossiers, func(d *recipientDossier) error {
		var err error
		_, d.watermark, err = storeRecipientPDF(ctx, blobs, d.report, &d.snap, fmt.Sprintf("dossier=%s | pk=%s", jobID, req.ObjectPK))
		return err
	}); err != nil {
		return nil, err
	}
	redacted, markings, digests := map[string]struct{}{}, map[string]struct{}{}, sha256.New()
	snaps := make([]LiveReportSnapshot, 0, len(dossiers))
	for _, d := range dossiers {
		digests.Write([]byte(d.watermark))
		for _, f := range d.report.RedactedColumns {
			redacted[f] = struct{}{}
		}
		for _, m := range d.report.MarkingsSeen {
			markings[m] = struct{}{}
		}
		if err := s.auditDossierDelivery(d, c, job.TargetType, justification); err != nil {
			return nil, err
		}
		snaps = append(snaps, d.snap)
	}
	job.RedactedColumns, job.MarkingsSeen = sortedKeys(redacted), sortedKeys(markings)
	job.WatermarkDigest = hex.EncodeToString(digests.Sum(nil))
	if stored, err = s.dossierStore().CreateDossierDelivery(ctx, job, snaps); err != nil {
		return nil, err
	}
	if !stored { // another replica got the same request, and was first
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
	return &DossierDelivery{DossierJobID: jobID, Snapshots: deliveredDossiers(snaps), SkippedRecipients: skipped}, nil
}

// eachDossier runs work for a few dossiers at a time. After an error it starts no more of them.
func eachDossier(ctx context.Context, dossiers []*recipientDossier, work func(*recipientDossier) error) error {
	g, failed := errgroup.WithContext(ctx)
	g.SetLimit(dossierWorkers)
	for _, d := range dossiers {
		g.Go(func() (err error) {
			// net/http recovers a panic of its own goroutine only; here it would end the process.
			defer func() {
				if p := recover(); p != nil {
					slog.ErrorContext(ctx, "report dossier: panic", "panic", p, "stack", string(debug.Stack()))
					err = errors.New("rendering a dossier panicked")
				}
			}()
			if err := failed.Err(); err != nil {
				return err
			}
			return work(d)
		})
	}
	return g.Wait()
}

// repeatedDelivery returns what an earlier request with the same job ID made, or nil if there was none. That request may
// have failed before every recipient was told, so they are told again; who was told already gets no second message.
func (s *Service) repeatedDelivery(ctx context.Context, rec *LiveReport, jobID string) (*DossierDelivery, error) {
	job, snaps, err := s.dossierStore().GetDossierDelivery(ctx, rec.Ontology, jobID)
	if err != nil || job == nil {
		return nil, err
	}
	snaps = slices.DeleteFunc(snaps, func(sn LiveReportSnapshot) bool { return !sn.ExpiresAt.After(time.Now()) })
	if len(snaps) == 0 {
		return nil, apperr.New(http.StatusGone, "DOSSIER_EXPIRED", "the dossiers of this delivery were made at %s and have expired",
			job.CreatedAt.UTC().Format(time.RFC3339))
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
	return &DossierDelivery{
		DossierJobID: jobID, Snapshots: deliveredDossiers(snaps), SkippedRecipients: []SkippedDossierRecipient{}, Repeated: true,
	}, nil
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
