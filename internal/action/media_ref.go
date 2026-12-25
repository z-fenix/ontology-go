package action

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// MediaReferenceValidator validates and canonicalizes `mediaReference` property values written by actions.
type MediaReferenceValidator interface {
	ValidateMediaReferenceEdits(ctx context.Context, ont *spec.CompiledOntology, actor Actor, edits []objstore.Edit) error
}

// PGMediaReferenceValidator validates `mediaReference` writes against PostgreSQL Media Sets
// (existence, MediaConstraint, Compass space role, and CBAC Markings).
type PGMediaReferenceValidator struct {
	Pool    *pgxpool.Pool
	Compass *compassguard.Guard
}

func (v *PGMediaReferenceValidator) ValidateMediaReferenceEdits(
	ctx context.Context,
	ont *spec.CompiledOntology,
	actor Actor,
	edits []objstore.Edit,
) error {
	if v == nil || v.Pool == nil || ont == nil {
		return nil
	}
	for i := range edits {
		ed := &edits[i]
		if ed.Op != objstore.OpCreate && ed.Op != objstore.OpModify {
			continue
		}
		ot := ont.ObjectTypes[ed.Ref.Type]
		if ot == nil {
			continue
		}
		for propName, raw := range ed.Changes {
			if raw == nil {
				continue
			}
			prop := ot.Properties[propName]
			if prop == nil {
				continue
			}
			switch {
			case prop.Type.Base == spec.TMediaReference:
				canon, err := v.validateOne(ctx, ont, actor, prop, raw)
				if err != nil {
					return err
				}
				ed.Changes[propName] = canon
			case prop.Type.Base == spec.TArray && prop.Type.Elem != nil && prop.Type.Elem.Base == spec.TMediaReference:
				items, ok := raw.([]any)
				if !ok {
					return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED",
						"property %s.%s expects an array of mediaReference objects", ot.APIName, propName)
				}
				out := make([]any, 0, len(items))
				for _, item := range items {
					canon, err := v.validateOne(ctx, ont, actor, prop, item)
					if err != nil {
						return err
					}
					out = append(out, canon)
				}
				ed.Changes[propName] = out
			}
		}
	}
	return nil
}

func (v *PGMediaReferenceValidator) validateOne(
	ctx context.Context,
	ont *spec.CompiledOntology,
	actor Actor,
	prop *spec.Property,
	raw any,
) (map[string]any, error) {
	ref, canon, err := objstore.ParseMediaReference(raw)
	if err != nil {
		return nil, apperr.New(http.StatusUnprocessableEntity, "INVALID_MEDIA_REFERENCE",
			"property %q: %v", prop.APIName, err)
	}
	if ref.Erased {
		return canon, nil
	}

	orgID := tenant.OrgFrom(ctx)
	var (
		msID       string
		msAPIName  string
		msMarks    []string
		docID      string
		docVer     int
		docMime    string
		docFile    string
		docSHA256  string
		docMarks   []string
		verMissing bool
	)
	err = tenant.WithReadTx(ctx, v.Pool, func(tx pgx.Tx) error {
		qErr := tx.QueryRow(ctx, `
SELECT ms.id, ms.api_name, ms.markings,
       d.id, d.version_num, d.content_type, d.filename, d.sha256, d.markings
FROM media.document d
JOIN media.media_set ms ON ms.id = d.media_set_id AND ms.org_id = d.org_id
WHERE d.org_id = $1 AND d.ontology = $2 AND d.id = $3
  AND (ms.id = $4 OR ms.api_name = $4)`,
			orgID, ont.APIName, ref.DocumentID, ref.MediaSet).Scan(
			&msID, &msAPIName, &msMarks,
			&docID, &docVer, &docMime, &docFile, &docSHA256, &docMarks,
		)
		if errors.Is(qErr, pgx.ErrNoRows) {
			return apperr.BadRequest("MEDIA_DOCUMENT_NOT_FOUND",
				"mediaReference document %q in mediaSet %q was not found", ref.DocumentID, ref.MediaSet)
		}
		if qErr != nil {
			return qErr
		}
		if ref.VersionNum > 0 && ref.VersionNum != docVer {
			var exists bool
			if err := tx.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM media.document_version
  WHERE org_id = $1 AND ontology = $2 AND document_id = $3 AND version_num = $4
)`, orgID, ont.APIName, docID, ref.VersionNum).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				verMissing = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if verMissing {
		return nil, apperr.BadRequest("MEDIA_DOCUMENT_NOT_FOUND",
			"mediaReference document %q version %d was not found", ref.DocumentID, ref.VersionNum)
	}

	// Enforce target MediaSet & Document read authorization (CBAC Markings + Compass role).
	effectiveMarks := authz.UnionMarkings(msMarks, docMarks)
	if len(effectiveMarks) > 0 && !authz.SatisfiesMarkings(actor.Markings, effectiveMarks) {
		return nil, apperr.New(http.StatusForbidden, "MEDIA_REFERENCE_ACCESS_DENIED",
			"caller lacks required markings to reference media document %q in mediaSet %q", docID, msAPIName)
	}
	if v.Compass != nil && !strings.EqualFold(string(actor.Kind), "SERVICE") {
		subj := compassguard.Subject{
			ID:       actor.ID,
			Groups:   actor.Groups,
			Markings: actor.Markings,
		}
		dec, cerr := v.Compass.Evaluate(ctx, subj, compassguard.KindMediaSet, ont.APIName, msID, msAPIName)
		if cerr != nil {
			return nil, cerr
		}
		if !dec.Allowed {
			return nil, apperr.New(http.StatusForbidden, "MEDIA_REFERENCE_ACCESS_DENIED",
				"caller is not permitted by Compass policy to reference mediaSet %q", msAPIName)
		}
	}

	// Enforce MediaConstraint against resolved MediaSet apiName/id and real document MIME type.
	if mc := prop.MediaConstraint; mc != nil {
		if len(mc.AllowedMediaSets) > 0 {
			allowed := false
			for _, ms := range mc.AllowedMediaSets {
				if ms == msAPIName || ms == msID {
					allowed = true
					break
				}
			}
			if !allowed {
				return nil, apperr.New(http.StatusUnprocessableEntity, "MEDIA_CONSTRAINT_VIOLATION",
					"property %q only allows Media Sets %v; got %q", prop.APIName, mc.AllowedMediaSets, msAPIName)
			}
		}
		if len(mc.AcceptMimeTypes) > 0 {
			if !objstore.MatchMimeType(docMime, mc.AcceptMimeTypes) {
				return nil, apperr.New(http.StatusUnprocessableEntity, "MEDIA_CONSTRAINT_VIOLATION",
					"property %q only accepts MIME types %v; document %q has %q", prop.APIName, mc.AcceptMimeTypes, docID, docMime)
			}
		}
	}

	// Enrich canonical stored envelope with authoritative metadata from media.document.
	canon["mediaSet"] = msAPIName
	canon["documentId"] = docID
	if ref.VersionNum > 0 {
		canon["versionNum"] = ref.VersionNum
	} else if docVer > 0 {
		canon["versionNum"] = docVer
	}
	if docMime != "" {
		canon["mimeType"] = docMime
	}
	if docFile != "" {
		canon["filename"] = docFile
	}
	if docSHA256 != "" {
		canon["sha256"] = docSHA256
	}
	return canon, nil
}
