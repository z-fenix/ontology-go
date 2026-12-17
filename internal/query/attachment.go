package query

import (
	"context"
	"net/http"
	"slices"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
)

// InitiateAttachmentUpload creates a 24h STAGING attachment record and returns a presigned S3 PUT URL.
func (s *Service) InitiateAttachmentUpload(ctx context.Context, c Caller, version *int64, req attachment.UploadRequest) (*attachment.UploadResponse, int64, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, 0, err
	}
	if s.Attachments == nil {
		return nil, 0, apperr.New(http.StatusNotImplemented, "ATTACHMENTS_NOT_CONFIGURED", "attachments are not configured on this service")
	}
	if missing := authz.MissingMarkings(c.Markings, req.Markings); len(missing) > 0 {
		return nil, 0, apperr.New(http.StatusForbidden, "MARKING_NOT_HELD",
			"cannot tag attachment with markings %v not held by caller", missing)
	}
	res, err := s.Attachments.InitiateUpload(ctx, ont.APIName, c.ID, req)
	if err != nil {
		return nil, 0, err
	}
	return res, ont.Version, nil
}

// GetAttachment returns attachment metadata when authorized (uploader during STAGING, or parent object viewer + property clearance + markings once BOUND).
func (s *Service) GetAttachment(ctx context.Context, c Caller, version *int64, id string) (*attachment.Record, int64, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, 0, err
	}
	if s.Attachments == nil || s.Attachments.Store == nil {
		return nil, 0, apperr.New(http.StatusNotImplemented, "ATTACHMENTS_NOT_CONFIGURED", "attachments are not configured on this service")
	}
	rec, err := s.Attachments.Store.Get(ctx, ont.APIName, id)
	if err != nil {
		return nil, 0, err
	}
	if rec == nil || rec.Status == attachment.StatusDeleted {
		return nil, 0, apperr.New(http.StatusNotFound, "ATTACHMENT_NOT_FOUND", "attachment %q not found", id)
	}
	if rec.Status == attachment.StatusStaging {
		if rec.UploaderID != c.ID {
			return nil, 0, apperr.New(http.StatusNotFound, "ATTACHMENT_NOT_FOUND", "attachment %q not found", id)
		}
		return rec, ont.Version, nil
	}
	if err := s.authorizeBoundAttachment(ctx, c, version, rec); err != nil {
		return nil, 0, err
	}
	return rec, ont.Version, nil
}

// DownloadAttachment checks parent object OpenFGA viewer permission, CBAC markings, and property clearance/visibleToRelation,
// then returns a short-lived presigned GET URL. Unbound STAGING uploads cannot be downloaded.
func (s *Service) DownloadAttachment(ctx context.Context, c Caller, version *int64, id string) (*attachment.DownloadResponse, int64, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, 0, err
	}
	if s.Attachments == nil || s.Attachments.Store == nil {
		return nil, 0, apperr.New(http.StatusNotImplemented, "ATTACHMENTS_NOT_CONFIGURED", "attachments are not configured on this service")
	}
	rec, err := s.Attachments.Store.Get(ctx, ont.APIName, id)
	if err != nil {
		return nil, 0, err
	}
	if rec == nil || rec.Status == attachment.StatusDeleted {
		return nil, 0, apperr.New(http.StatusNotFound, "ATTACHMENT_NOT_FOUND", "attachment %q not found", id)
	}
	if rec.Status == attachment.StatusStaging {
		if rec.UploaderID != c.ID {
			return nil, 0, apperr.New(http.StatusNotFound, "ATTACHMENT_NOT_FOUND", "attachment %q not found", id)
		}
		return nil, 0, apperr.New(http.StatusConflict, "ATTACHMENT_NOT_BOUND",
			"attachment %q is still in STAGING; commit an action binding it to an object property before downloading", id)
	}
	if err := s.authorizeBoundAttachment(ctx, c, version, rec); err != nil {
		return nil, 0, err
	}
	dl, err := s.Attachments.PresignDownload(rec)
	if err != nil {
		return nil, 0, err
	}
	return dl, ont.Version, nil
}

func (s *Service) authorizeBoundAttachment(ctx context.Context, c Caller, version *int64, rec *attachment.Record) error {
	if !authz.SatisfiesMarkings(c.Markings, rec.Markings) {
		return apperr.New(http.StatusForbidden, "MARKING_REQUIRED",
			"attachment %q requires CBAC markings not held by caller", rec.AttachmentID)
	}
	obj, _, err := s.Get(ctx, c, version, rec.BoundObjectType, rec.BoundObjectPK)
	if err != nil {
		var ae *apperr.Error
		if errorsAs(err, &ae) && ae.HTTPStatus == http.StatusNotFound {
			return apperr.New(http.StatusNotFound, "ATTACHMENT_NOT_FOUND", "attachment %q not found", rec.AttachmentID)
		}
		return err
	}
	if !authz.SatisfiesMarkings(c.Markings, obj.Markings) {
		return apperr.New(http.StatusNotFound, "ATTACHMENT_NOT_FOUND", "attachment %q not found", rec.AttachmentID)
	}
	if slices.Contains(obj.Redacted, rec.BoundProperty) {
		return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
			"property %s.%s is above your clearance or requires missing markings", rec.BoundObjectType, rec.BoundProperty)
	}
	cur, _ := obj.Properties[rec.BoundProperty].(string)
	if cur != rec.AttachmentID {
		return apperr.New(http.StatusNotFound, "ATTACHMENT_NOT_FOUND", "attachment %q is no longer active on %s/%s",
			rec.AttachmentID, rec.BoundObjectType, rec.BoundObjectPK)
	}
	return nil
}

func errorsAs(err error, target **apperr.Error) bool {
	if ae := apperr.As(err); ae != nil {
		*target = ae
		return true
	}
	return false
}
