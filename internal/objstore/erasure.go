package objstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ErasureOptions configures one physical object erasure operation.
type ErasureOptions struct {
	ReceiptID      string
	Actor          string
	SuppressResync bool
}

// ErasureResult reports physical rows deleted/scrubbed and S3 object keys to purge.
type ErasureResult struct {
	ObjectsDeleted          int64    `json:"objectsDeleted"`
	LinksDeleted            int64    `json:"linksDeleted"`
	SnapshotsDeleted        int64    `json:"snapshotsDeleted"`
	OverlaysDeleted         int64    `json:"overlaysDeleted"`
	EditsScrubbed           int64    `json:"editsScrubbed"`
	OutboxScrubbed          int64    `json:"outboxScrubbed"`
	AttachmentsDeleted      int64    `json:"attachmentsDeleted"`
	MediaDocsDeleted        int64    `json:"mediaDocsDeleted"`
	MediaRefsTombstoned     int64    `json:"mediaRefsTombstoned"`
	EmbeddingsDeleted       int64    `json:"embeddingsDeleted"`
	DomainMemoriesDeleted   int64    `json:"domainMemoriesDeleted"`
	EpisodicMemoriesDeleted int64    `json:"episodicMemoriesDeleted"`
	CommentsDeleted         int64    `json:"commentsDeleted"`
	MergeRecordsScrubbed    int64    `json:"mergeRecordsScrubbed"`
	AttachmentS3Keys        []string `json:"-"`
	TombstoneWritten        bool     `json:"tombstoneWritten"`
}

// ErasedTombstone is one row in edits.erased_object blocking Indexer re-import of an erased PK.
type ErasedTombstone struct {
	OrgID      string    `json:"orgId"`
	Ontology   string    `json:"ontology"`
	ObjectType string    `json:"objectType"`
	PK         string    `json:"pk"`
	ReceiptID  string    `json:"receiptId,omitempty"`
	ErasedBy   string    `json:"erasedBy,omitempty"`
	ErasedAt   time.Time `json:"erasedAt"`
}

// EraseObject physically hard-deletes an object across obj.*, link join tables, version history,
// scenario overlays, attachments, linked media documents/chunks, and pgvector embeddings,
// irreversibly scrubs field payloads in edits.object_edit, edits.outbox & edits.object_merge_ledger, and optionally inserts
// an anti-resync tombstone in edits.erased_object.
func (s *Store) EraseObject(
	ctx context.Context,
	pool *pgxpool.Pool,
	ont *spec.CompiledOntology,
	objectType, pk string,
	opts ErasureOptions,
) (*ErasureResult, error) {
	if pool == nil {
		return nil, errors.New("objstore erase requires a PostgreSQL pool")
	}
	if ont == nil {
		return nil, errors.New("compiled ontology is required")
	}
	ot := ont.ObjectTypes[objectType]
	if ot == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownType, objectType)
	}
	if !ot.HasMaterializedTable() {
		return nil, fmt.Errorf("%w: object type %q is not backed by a materialized table", ErrUnsupported, objectType)
	}
	pk = strings.TrimSpace(pk)
	if pk == "" {
		return nil, fmt.Errorf("%w: primary key is required", ErrInvalidEdit)
	}
	orgID := tenant.OrgFrom(ctx)
	res := &ErasureResult{}

	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		// 1. Hard-delete materialized object row in obj.*
		tag, err := tx.Exec(ctx,
			fmt.Sprintf(`DELETE FROM %s WHERE "_org_id" = $1 AND "_pk" = $2`, tableIdent(ot.TableName)),
			orgID, pk)
		if err != nil {
			return fmt.Errorf("delete object %s/%s: %w", objectType, pk, err)
		}
		res.ObjectsDeleted = tag.RowsAffected()

		// 2. Hard-delete referencing/referenced rows in many-to-many link join tables
		for _, lt := range ont.LinkTypes {
			if lt == nil || !isManyToMany(lt) {
				continue
			}
			tbl := tableIdent(LinkTableName(lt))
			if lt.From.ObjectType == objectType {
				ltTag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE "_org_id" = $1 AND "from_pk" = $2`, tbl), orgID, pk)
				if err != nil {
					return fmt.Errorf("delete outgoing links %s: %w", lt.APIName, err)
				}
				res.LinksDeleted += ltTag.RowsAffected()
			}
			if lt.To.ObjectType == objectType {
				ltTag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE "_org_id" = $1 AND "to_pk" = $2`, tbl), orgID, pk)
				if err != nil {
					return fmt.Errorf("delete incoming links %s: %w", lt.APIName, err)
				}
				res.LinksDeleted += ltTag.RowsAffected()
			}
		}

		// 3. Hard-delete time-travel version snapshots (objects and many-to-many link edges)
		tag, err = tx.Exec(ctx, `
DELETE FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND pk = $4`,
			orgID, ont.APIName, objectType, pk)
		if err != nil {
			return fmt.Errorf("delete object snapshots: %w", err)
		}
		res.SnapshotsDeleted = tag.RowsAffected()

		tag, err = tx.Exec(ctx, `
DELETE FROM obj_history.link_snapshot
WHERE org_id = $1 AND ontology = $2
  AND ((from_type = $3 AND from_pk = $4) OR (to_type = $3 AND to_pk = $4))`,
			orgID, ont.APIName, objectType, pk)
		if err != nil {
			return fmt.Errorf("delete link snapshots: %w", err)
		}
		res.SnapshotsDeleted += tag.RowsAffected()

		// 3b. Remove active merge redirection pointers referencing the physically erased PK
		if _, err := tx.Exec(ctx, `
DELETE FROM edits.object_merge_source
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND (source_pk = $4 OR target_pk = $4)`,
			orgID, ont.APIName, objectType, pk); err != nil {
			return fmt.Errorf("delete merge source pointers: %w", err)
		}
		if res.MergeRecordsScrubbed, err = scrubMergeLedger(ctx, tx, ont, objectType, pk); err != nil {
			return fmt.Errorf("scrub merge ledger: %w", err)
		}

		// 3c. Remove what is known of its write-back to external systems, whose error messages may quote the object
		if _, err := tx.Exec(ctx, `
DELETE FROM edits.object_writeback_status
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND pk = $4`,
			orgID, ont.APIName, objectType, pk); err != nil {
			return fmt.Errorf("delete writeback status: %w", err)
		}

		// 4. Hard-delete Copy-on-Write scenario overlays
		tag, err = tx.Exec(ctx, `
DELETE FROM edits.scenario_object_overlay
WHERE org_id = $1 AND object_type = $2 AND object_pk = $3`,
			orgID, objectType, pk)
		if err != nil {
			return fmt.Errorf("delete scenario object overlays: %w", err)
		}
		res.OverlaysDeleted += tag.RowsAffected()

		tag, err = tx.Exec(ctx, `
DELETE FROM edits.scenario_link_overlay
WHERE org_id = $1 AND (from_pk = $2 OR to_pk = $2)`,
			orgID, pk)
		if err != nil {
			return fmt.Errorf("delete scenario link overlays: %w", err)
		}
		res.OverlaysDeleted += tag.RowsAffected()

		// 5. Irreversibly scrub property payloads in edits.object_edit (preserving structural action trace)
		tag, err = tx.Exec(ctx, `
UPDATE edits.object_edit
SET changes = '{"_erased":true}'::jsonb, before = NULL
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = $4`,
			orgID, ont.APIName, objectType, pk)
		if err != nil {
			return fmt.Errorf("scrub edits.object_edit: %w", err)
		}
		res.EditsScrubbed = tag.RowsAffected()

		// 6. Irreversibly scrub payloads in edits.outbox
		tag, err = tx.Exec(ctx, `
UPDATE edits.outbox
SET payload = jsonb_build_object('_erased', true, 'ontology', ontology, 'objectType', aggregate, 'pk', aggregate_id)
WHERE org_id = $1 AND ontology = $2 AND aggregate = $3 AND aggregate_id = $4`,
			orgID, ont.APIName, objectType, pk)
		if err != nil {
			return fmt.Errorf("scrub edits.outbox: %w", err)
		}
		res.OutboxScrubbed = tag.RowsAffected()

		// 7. Delete bound attachment metadata rows and collect their S3 keys for blob removal
		rows, err := tx.Query(ctx, `
DELETE FROM edits.attachment
WHERE org_id = $1 AND ontology = $2 AND bound_object_type = $3 AND bound_object_pk = $4
RETURNING s3_key`,
			orgID, ont.APIName, objectType, pk)
		if err != nil {
			return fmt.Errorf("delete bound attachments: %w", err)
		}
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				rows.Close()
				return err
			}
			res.AttachmentsDeleted++
			if key != "" {
				res.AttachmentS3Keys = append(res.AttachmentS3Keys, key)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		// 8. Delete linked media documents (cascades to media.chunk & media.document_version)
		// and tombstone any mediaReference columns referencing those deleted documents across obj.*.
		docRows, err := tx.Query(ctx, `
DELETE FROM media.document
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = $4
RETURNING id`,
			orgID, ont.APIName, objectType, pk)
		if err != nil {
			return fmt.Errorf("delete linked media documents: %w", err)
		}
		var deletedDocIDs []string
		for docRows.Next() {
			var docID string
			if err := docRows.Scan(&docID); err != nil {
				docRows.Close()
				return err
			}
			deletedDocIDs = append(deletedDocIDs, docID)
		}
		if err := docRows.Err(); err != nil {
			docRows.Close()
			return err
		}
		docRows.Close()
		res.MediaDocsDeleted = int64(len(deletedDocIDs))

		if len(deletedDocIDs) > 0 {
			for _, refOT := range ont.ObjectTypes {
				if refOT == nil || !refOT.HasMaterializedTable() {
					continue
				}
				refTbl := tableIdent(refOT.TableName)
				for _, pn := range refOT.PropertyOrder {
					pr := refOT.Properties[pn]
					if pr == nil || pr.IsDerived() {
						continue
					}
					col := ident(ColumnName(pr))
					if pr.Type.Base == spec.TMediaReference {
						setExpr := "NULL"
						if pr.Required {
							setExpr = `'{"_erased":true}'::jsonb`
						}
						tTag, err := tx.Exec(ctx, fmt.Sprintf(
							`UPDATE %s SET %s = %s, "_version" = "_version" + 1 WHERE "_org_id" = $1 AND %s->>'documentId' = ANY($2)`,
							refTbl, col, setExpr, col), orgID, deletedDocIDs)
						if err != nil {
							return fmt.Errorf("tombstone mediaReference %s.%s: %w", refOT.APIName, pn, err)
						}
						res.MediaRefsTombstoned += tTag.RowsAffected()
					} else if pr.Type.Base == spec.TArray && pr.Type.Elem != nil && pr.Type.Elem.Base == spec.TMediaReference {
						tTag, err := tx.Exec(ctx, fmt.Sprintf(
							`UPDATE %s SET %s = COALESCE((
  SELECT jsonb_agg(CASE WHEN elem->>'documentId' = ANY($2) THEN '{"_erased":true}'::jsonb ELSE elem END)
  FROM jsonb_array_elements(%s) elem
), '[]'::jsonb), "_version" = "_version" + 1
WHERE "_org_id" = $1 AND EXISTS (SELECT 1 FROM jsonb_array_elements(%s) elem WHERE elem->>'documentId' = ANY($2))`,
							refTbl, col, col, col), orgID, deletedDocIDs)
						if err != nil {
							return fmt.Errorf("tombstone array<mediaReference> %s.%s: %w", refOT.APIName, pn, err)
						}
						res.MediaRefsTombstoned += tTag.RowsAffected()
					}
				}
			}
		}

		// 9. Delete built-in pgvector embeddings for this object
		tag, err = tx.Exec(ctx, `
DELETE FROM obj_vector.object_embedding
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND pk = $4`,
			orgID, ont.APIName, objectType, pk)
		if err != nil {
			return fmt.Errorf("delete object embeddings: %w", err)
		}
		res.EmbeddingsDeleted = tag.RowsAffected()

		// 9b. Physically erase linked agent.domain_memory rows in the SAME transaction
		tag, err = tx.Exec(ctx, `
DELETE FROM agent.domain_memory
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = $4`,
			orgID, ont.APIName, objectType, pk)
		if err != nil {
			return fmt.Errorf("delete linked domain memories: %w", err)
		}
		res.DomainMemoriesDeleted = tag.RowsAffected()

		// 9b2. Physically erase linked agent.episodic_memory rows in the SAME transaction
		tag, err = tx.Exec(ctx, `
DELETE FROM agent.episodic_memory
WHERE org_id = $1 AND ontology = $2 AND anchor_object_type = $3 AND anchor_object_pk = $4`,
			orgID, ont.APIName, objectType, pk)
		if err != nil {
			return fmt.Errorf("delete linked episodic memories: %w", err)
		}
		res.EpisodicMemoriesDeleted = tag.RowsAffected()

		// 9c. Physically erase all object collaboration comments in oms.object_comment in the SAME transaction
		tag, err = tx.Exec(ctx, `
DELETE FROM oms.object_comment
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = $4`,
			orgID, ont.APIName, objectType, pk)
		if err != nil {
			return fmt.Errorf("delete linked object comments: %w", err)
		}
		res.CommentsDeleted = tag.RowsAffected()

		// 10. Write anti-resync tombstone so Indexer/CDC/Pipelines do not re-import this PK
		if opts.SuppressResync {
			if _, err := tx.Exec(ctx, `
INSERT INTO edits.erased_object (org_id, ontology, object_type, pk, receipt_id, erased_by, erased_at)
VALUES ($1, $2, $3, $4, $5, $6, now())
ON CONFLICT (org_id, ontology, object_type, pk) DO UPDATE SET
  receipt_id = EXCLUDED.receipt_id,
  erased_by = EXCLUDED.erased_by,
  erased_at = now()`,
				orgID, ont.APIName, objectType, pk, opts.ReceiptID, opts.Actor); err != nil {
				return fmt.Errorf("insert erased_object tombstone: %w", err)
			}
			res.TombstoneWritten = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// ListErasedTombstones returns anti-resync tombstones for the active tenant and ontology.
func ListErasedTombstones(ctx context.Context, pool *pgxpool.Pool, ontology, objectType string, limit int) ([]ErasedTombstone, error) {
	if pool == nil {
		return []ErasedTombstone{}, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	orgID := tenant.OrgFrom(ctx)
	out := []ErasedTombstone{}
	err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT org_id, ontology, object_type, pk, receipt_id, erased_by, erased_at
FROM edits.erased_object
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
  AND ($3 = '' OR object_type = $3)
ORDER BY erased_at DESC
LIMIT $4`, orgID, ontology, objectType, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var tb ErasedTombstone
			if err := rows.Scan(&tb.OrgID, &tb.Ontology, &tb.ObjectType, &tb.PK, &tb.ReceiptID, &tb.ErasedBy, &tb.ErasedAt); err != nil {
				return err
			}
			out = append(out, tb)
		}
		return rows.Err()
	})
	return out, err
}

// ClearErasedTombstone explicitly removes a tombstone so future Indexer syncs may re-import pk.
func ClearErasedTombstone(ctx context.Context, pool *pgxpool.Pool, ontology, objectType, pk string) error {
	if pool == nil {
		return ErrNotFound
	}
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
DELETE FROM edits.erased_object
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND pk = $4`,
			orgID, ontology, objectType, pk)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// loadErasedPKs returns the subset of pks that hold an active anti-resync tombstone in edits.erased_object.
func loadErasedPKs(ctx context.Context, tx DB, ontology, objectType string, pks []string) (map[string]bool, error) {
	if len(pks) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
SELECT pk FROM edits.erased_object
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND pk = ANY($4)`,
		tenant.OrgFrom(ctx), ontology, objectType, pks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var pk string
		if err := rows.Scan(&pk); err != nil {
			return nil, err
		}
		out[pk] = true
	}
	return out, rows.Err()
}
