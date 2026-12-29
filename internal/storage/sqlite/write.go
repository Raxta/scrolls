package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

// EntityRecord represents a normalized entity ready to be upserted into SQLite
// along with its tags, outgoing links, and FTS5 content.
type EntityRecord struct {
	UID              string
	ProjectID        string
	Type             domain.EntityType
	LocalID          string
	Title            string
	Status           string
	Priority         string
	Assignee         string
	RequiresEvidence bool
	ExternalSource   string
	ExternalID       string
	FilePath         string
	Revision         string
	MtimeNs          int64
	FrontmatterJSON  string
	BodyMD           string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	Tags             []string
	Links            []domain.EntityLink
	headings         []markdown.Heading
	occurrences      []linkInput
}

// ValidationErrorRecord represents a disk validation/parsing error tracked in validation_errors.
type ValidationErrorRecord struct {
	FilePath   string    `json:"file_path"`
	ErrorCode  string    `json:"error_code"`
	Message    string    `json:"message"`
	DetectedAt time.Time `json:"detected_at"`
}

// UpsertEntitiesTx atomically upserts one or more entities along with their tags,
// outgoing links, and FTS5 index entries in a single SQLite transaction.
func (d *DB) UpsertEntitiesTx(ctx context.Context, records []EntityRecord) error {
	if len(records) == 0 {
		return nil
	}
	return d.WithTx(ctx, func(tx *sql.Tx) error {
		return UpsertEntitiesInTx(ctx, tx, records)
	})
}

// UpsertEntitiesInTx upserts one or more entities, their tags, outgoing links,
// and FTS5 index entries within an existing transaction.
func UpsertEntitiesInTx(ctx context.Context, tx *sql.Tx, records []EntityRecord) error {
	if err := putEntitiesInTx(ctx, tx, records); err != nil {
		return err
	}
	return resolveLinksInTx(ctx, tx)
}

func putEntitiesInTx(ctx context.Context, tx *sql.Tx, records []EntityRecord) error {
	if len(records) == 0 {
		return nil
	}

	const upsertEntitySQL = `
INSERT INTO entities (
	uid, project_id, type, local_id, title, status,
	priority, assignee, requires_evidence, external_source, external_id, file_path,
	revision, mtime_ns, frontmatter_json, body_md,
	created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(uid) DO UPDATE SET
	project_id = excluded.project_id,
	type = excluded.type,
	local_id = excluded.local_id,
	title = excluded.title,
	status = excluded.status,
	priority = excluded.priority,
	assignee = excluded.assignee,
	requires_evidence = excluded.requires_evidence,
	external_source = excluded.external_source,
	external_id = excluded.external_id,
	file_path = excluded.file_path,
	revision = excluded.revision,
	mtime_ns = excluded.mtime_ns,
	frontmatter_json = excluded.frontmatter_json,
	body_md = excluded.body_md,
	created_at = excluded.created_at,
	updated_at = excluded.updated_at;
`

	entityStmt, err := tx.PrepareContext(ctx, upsertEntitySQL)
	if err != nil {
		return fmt.Errorf("prepare entity upsert: %w", err)
	}
	defer entityStmt.Close()

	delTagsStmt, err := tx.PrepareContext(ctx, `DELETE FROM entity_tags WHERE entity_uid = ?;`)
	if err != nil {
		return fmt.Errorf("prepare delete entity tags: %w", err)
	}
	defer delTagsStmt.Close()

	insTagStmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO entity_tags (entity_uid, tag) VALUES (?, ?);`)
	if err != nil {
		return fmt.Errorf("prepare insert entity tag: %w", err)
	}
	defer insTagStmt.Close()

	delFTSStmt, err := tx.PrepareContext(ctx, `DELETE FROM entities_fts WHERE uid = ?;`)
	if err != nil {
		return fmt.Errorf("prepare delete fts row: %w", err)
	}
	defer delFTSStmt.Close()

	insFTSStmt, err := tx.PrepareContext(ctx, `INSERT INTO entities_fts (uid, project_id, type, title, body_md) VALUES (?, ?, ?, ?, ?);`)
	if err != nil {
		return fmt.Errorf("prepare insert fts row: %w", err)
	}
	defer insFTSStmt.Close()

	for i, rec := range records {
		if err := validateEntityRecord(rec); err != nil {
			return fmt.Errorf("entity record[%d]: %w", i, err)
		}

		frontmatterJSON := rec.FrontmatterJSON
		if strings.TrimSpace(frontmatterJSON) == "" {
			frontmatterJSON = "{}"
		}

		reqEv := 0
		if rec.RequiresEvidence {
			reqEv = 1
		}

		if _, err := entityStmt.ExecContext(
			ctx,
			rec.UID,
			rec.ProjectID,
			string(rec.Type),
			rec.LocalID,
			rec.Title,
			rec.Status,
			nullableString(rec.Priority),
			nullableString(rec.Assignee),
			reqEv,
			nullableString(rec.ExternalSource),
			nullableString(rec.ExternalID),
			rec.FilePath,
			rec.Revision,
			rec.MtimeNs,
			frontmatterJSON,
			rec.BodyMD,
			formatTime(rec.CreatedAt),
			formatTime(rec.UpdatedAt),
		); err != nil {
			return fmt.Errorf("upsert entity %q: %w", rec.UID, err)
		}

		if _, err := delTagsStmt.ExecContext(ctx, rec.UID); err != nil {
			return fmt.Errorf("clear tags for %q: %w", rec.UID, err)
		}
		for _, tag := range rec.Tags {
			tag = strings.TrimSpace(tag)
			if tag == "" {
				continue
			}
			if _, err := insTagStmt.ExecContext(ctx, rec.UID, tag); err != nil {
				return fmt.Errorf("insert tag %q for %q: %w", tag, rec.UID, err)
			}
		}

		if _, err := delFTSStmt.ExecContext(ctx, rec.UID); err != nil {
			return fmt.Errorf("delete fts entry for %q: %w", rec.UID, err)
		}
		if _, err := insFTSStmt.ExecContext(ctx, rec.UID, rec.ProjectID, string(rec.Type), rec.Title, rec.BodyMD); err != nil {
			return fmt.Errorf("insert fts entry for %q: %w", rec.UID, err)
		}
	}

	return replaceSourcesInTx(ctx, tx, records, false)
}

// DeleteEntityTx removes an entity, its FTS5 entry, and (via FK cascade) its tags and outgoing links.
func (d *DB) DeleteEntityTx(ctx context.Context, uid string) error {
	if strings.TrimSpace(uid) == "" {
		return domain.NewValidationError("uid", "empty", "entity uid must not be empty")
	}
	return d.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM entities_fts WHERE uid = ?;`, uid); err != nil {
			return fmt.Errorf("delete fts entry %q: %w", uid, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM entities WHERE uid = ?;`, uid); err != nil {
			return fmt.Errorf("delete entity %q: %w", uid, err)
		}
		return resolveLinksInTx(ctx, tx)
	})
}

// DeleteEntitiesByFilePathsTx deletes entities matching any of the given file paths along with their FTS5 entries.
func (d *DB) DeleteEntitiesByFilePathsTx(ctx context.Context, filePaths []string) error {
	if len(filePaths) == 0 {
		return nil
	}
	return d.WithTx(ctx, func(tx *sql.Tx) error {
		if err := deleteEntitiesByFilePathsInTx(ctx, tx, filePaths); err != nil {
			return err
		}
		return resolveLinksInTx(ctx, tx)
	})
}

// UpsertArtifactsTx atomically inserts or updates ticket artifact metadata records.
func (d *DB) UpsertArtifactsTx(ctx context.Context, artifacts []domain.ArtifactMeta) error {
	if len(artifacts) == 0 {
		return nil
	}
	return d.WithTx(ctx, func(tx *sql.Tx) error {
		return UpsertArtifactsInTx(ctx, tx, artifacts)
	})
}

// UpsertArtifactsInTx inserts or updates ticket artifact metadata records within an existing transaction.
func UpsertArtifactsInTx(ctx context.Context, tx *sql.Tx, artifacts []domain.ArtifactMeta) error {
	// A rejected manifest entry still reserves its ID. Only a fresh manifest
	// scan can tell a restored object from a conflicting upload.
	for _, a := range artifacts {
		var reserved bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifact_issues WHERE project_id=? AND artifact_id=?)`,
			a.ProjectID, a.ArtifactID).Scan(&reserved); err != nil {
			return err
		}
		if reserved {
			return domain.NewValidationError("artifact_id", "artifact_id_conflict", fmt.Sprintf("rescan manifest for %q", a.UID().String()))
		}
	}
	if err := putArtifactsInTx(ctx, tx, artifacts); err != nil {
		return err
	}
	return resolveLinksInTx(ctx, tx)
}

func putArtifactsInTx(ctx context.Context, tx *sql.Tx, artifacts []domain.ArtifactMeta) error {
	if len(artifacts) == 0 {
		return nil
	}

	const upsertArtifactSQL = `
INSERT INTO ticket_artifacts (
	artifact_id, ticket_uid, project_id, ticket_id,
	filename, rel_source, kind, mime_type,
	size_bytes, sha256, blob_path, caption,
	actor, run_id, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(project_id,artifact_id) DO UPDATE SET
	caption = excluded.caption,
	kind = excluded.kind,
	mime_type = excluded.mime_type
WHERE ticket_artifacts.ticket_uid = excluded.ticket_uid
  AND ticket_artifacts.blob_path = excluded.blob_path
  AND ticket_artifacts.sha256 = excluded.sha256
  AND ticket_artifacts.rel_source = excluded.rel_source;
`

	stmt, err := tx.PrepareContext(ctx, upsertArtifactSQL)
	if err != nil {
		return fmt.Errorf("prepare artifact upsert: %w", err)
	}
	defer stmt.Close()

	for i, a := range artifacts {
		if strings.TrimSpace(a.ArtifactID) == "" {
			return domain.NewValidationError("artifact_id", "empty", fmt.Sprintf("artifact[%d].artifact_id must not be empty", i))
		}
		entityUID := strings.TrimSpace(a.CanonicalEntityUID())
		if entityUID == "" {
			return domain.NewValidationError("ticket_uid", "empty", fmt.Sprintf("artifact[%d].ticket_uid must not be empty", i))
		}
		res, err := stmt.ExecContext(
			ctx,
			a.ArtifactID,
			entityUID,
			a.ProjectID,
			a.TicketID,
			a.Filename,
			a.RelSource,
			string(a.Kind),
			a.MimeType,
			a.SizeBytes,
			a.SHA256,
			a.BlobPath,
			a.Caption,
			a.Actor,
			a.RunID,
			formatTime(a.CreatedAt),
		)
		if err != nil {
			return fmt.Errorf("upsert artifact %q: %w", a.ArtifactID, err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return domain.NewValidationError("artifact_id", "artifact_id_conflict", fmt.Sprintf("conflicting artifact ID %q", a.UID().String()))
		}
	}

	return nil
}

// UpsertEntityWithArtifactsTx atomically updates a single entity (e.g. a ticket with an appended worklog)
// and inserts its associated artifact metadata in one transaction.
func (d *DB) UpsertEntityWithArtifactsTx(ctx context.Context, record EntityRecord, artifacts []domain.ArtifactMeta) error {
	return d.WithTx(ctx, func(tx *sql.Tx) error {
		if err := putEntitiesInTx(ctx, tx, []EntityRecord{record}); err != nil {
			return err
		}
		return UpsertArtifactsInTx(ctx, tx, artifacts)
	})
}

// UpsertValidationError records or updates a validation/parse error for a file path.
func (d *DB) UpsertValidationError(ctx context.Context, rec ValidationErrorRecord) error {
	if strings.TrimSpace(rec.FilePath) == "" {
		return domain.NewValidationError("file_path", "empty", "validation error file_path must not be empty")
	}
	const q = `
INSERT INTO validation_errors (file_path, error_code, message, detected_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(file_path) DO UPDATE SET
	error_code = excluded.error_code,
	message = excluded.message,
	detected_at = excluded.detected_at;
`
	if _, err := d.sqlDB.ExecContext(ctx, q, rec.FilePath, rec.ErrorCode, rec.Message, formatTime(rec.DetectedAt)); err != nil {
		return fmt.Errorf("upsert validation error %q: %w", rec.FilePath, err)
	}
	return nil
}

// DeleteValidationError clears a recorded validation error for filePath.
func (d *DB) DeleteValidationError(ctx context.Context, filePath string) error {
	if _, err := d.sqlDB.ExecContext(ctx, `DELETE FROM validation_errors WHERE file_path = ?;`, filePath); err != nil {
		return fmt.Errorf("delete validation error %q: %w", filePath, err)
	}
	return nil
}

// ReplaceValidationErrorsTx replaces all rows in validation_errors in one transaction.
func (d *DB) ReplaceValidationErrorsTx(ctx context.Context, recs []ValidationErrorRecord) error {
	return d.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM validation_errors;`); err != nil {
			return fmt.Errorf("clear validation errors: %w", err)
		}
		if len(recs) == 0 {
			return nil
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO validation_errors (file_path, error_code, message, detected_at) VALUES (?, ?, ?, ?);`)
		if err != nil {
			return fmt.Errorf("prepare validation error insert: %w", err)
		}
		defer stmt.Close()
		for _, rec := range recs {
			if _, err := stmt.ExecContext(ctx, rec.FilePath, rec.ErrorCode, rec.Message, formatTime(rec.DetectedAt)); err != nil {
				return fmt.Errorf("insert validation error %q: %w", rec.FilePath, err)
			}
		}
		return nil
	})
}

// InsertAuditEvent inserts a single audit event into audit_events and returns its ID.
// When ev.ID > 0, INSERT OR IGNORE is used to make JSONL replay idempotent.
func (d *DB) InsertAuditEvent(ctx context.Context, ev domain.AuditEvent) (int64, error) {
	detailsJSON, err := marshalDetails(ev.Details)
	if err != nil {
		return 0, err
	}
	if ev.ID > 0 {
		const q = `
INSERT OR IGNORE INTO audit_events (
	id, timestamp, actor, role, run_id, action, entity_uid, prev_rev, new_rev, details_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
`
		if _, err := d.sqlDB.ExecContext(
			ctx, q,
			ev.ID,
			formatTime(ev.Timestamp),
			ev.Actor,
			string(ev.Role),
			ev.RunID,
			ev.Action,
			ev.EntityUID,
			nullableString(ev.PrevRev),
			nullableString(ev.NewRev),
			detailsJSON,
		); err != nil {
			return 0, fmt.Errorf("insert audit event %d: %w", ev.ID, err)
		}
		return ev.ID, nil
	}

	const q = `
INSERT INTO audit_events (
	timestamp, actor, role, run_id, action, entity_uid, prev_rev, new_rev, details_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);
`
	res, err := d.sqlDB.ExecContext(
		ctx, q,
		formatTime(ev.Timestamp),
		ev.Actor,
		string(ev.Role),
		ev.RunID,
		ev.Action,
		ev.EntityUID,
		nullableString(ev.PrevRev),
		nullableString(ev.NewRev),
		detailsJSON,
	)
	if err != nil {
		return 0, fmt.Errorf("insert audit event: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read audit event last insert id: %w", err)
	}
	return id, nil
}

// InsertAuditEventsTx inserts a batch of audit events in a single transaction.
// Events with ID > 0 use INSERT OR IGNORE for idempotent replay from events.jsonl.
func (d *DB) InsertAuditEventsTx(ctx context.Context, events []domain.AuditEvent) error {
	if len(events) == 0 {
		return nil
	}
	return d.WithTx(ctx, func(tx *sql.Tx) error {
		const withIDSQL = `
INSERT OR IGNORE INTO audit_events (
	id, timestamp, actor, role, run_id, action, entity_uid, prev_rev, new_rev, details_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
`
		const autoIDSQL = `
INSERT INTO audit_events (
	timestamp, actor, role, run_id, action, entity_uid, prev_rev, new_rev, details_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);
`
		withIDStmt, err := tx.PrepareContext(ctx, withIDSQL)
		if err != nil {
			return fmt.Errorf("prepare audit insert (with id): %w", err)
		}
		defer withIDStmt.Close()

		autoIDStmt, err := tx.PrepareContext(ctx, autoIDSQL)
		if err != nil {
			return fmt.Errorf("prepare audit insert (auto id): %w", err)
		}
		defer autoIDStmt.Close()

		for _, ev := range events {
			detailsJSON, err := marshalDetails(ev.Details)
			if err != nil {
				return err
			}
			if ev.ID > 0 {
				if _, err := withIDStmt.ExecContext(
					ctx,
					ev.ID,
					formatTime(ev.Timestamp),
					ev.Actor,
					string(ev.Role),
					ev.RunID,
					ev.Action,
					ev.EntityUID,
					nullableString(ev.PrevRev),
					nullableString(ev.NewRev),
					detailsJSON,
				); err != nil {
					return fmt.Errorf("insert audit event %d: %w", ev.ID, err)
				}
			} else {
				if _, err := autoIDStmt.ExecContext(
					ctx,
					formatTime(ev.Timestamp),
					ev.Actor,
					string(ev.Role),
					ev.RunID,
					ev.Action,
					ev.EntityUID,
					nullableString(ev.PrevRev),
					nullableString(ev.NewRev),
					detailsJSON,
				); err != nil {
					return fmt.Errorf("insert audit event: %w", err)
				}
			}
		}
		return nil
	})
}

// MaxAuditEventID returns the maximum id currently stored in audit_events (or 0 if empty).
func (d *DB) MaxAuditEventID(ctx context.Context) (int64, error) {
	var maxID sql.NullInt64
	if err := d.sqlDB.QueryRowContext(ctx, `SELECT MAX(id) FROM audit_events;`).Scan(&maxID); err != nil {
		return 0, fmt.Errorf("query max audit event id: %w", err)
	}
	if !maxID.Valid {
		return 0, nil
	}
	return maxID.Int64, nil
}

// ClearIndexDataTx wipes entity, FTS, artifact, and validation_error tables in a single transaction
// for full reindexing while preserving audit_events (which are replayed incrementally).
func (d *DB) ClearIndexDataTx(ctx context.Context) error {
	return d.WithTx(ctx, func(tx *sql.Tx) error {
		stmts := []string{
			`DELETE FROM project_aliases;`,
			`DELETE FROM artifact_issues;`,
			`DELETE FROM entities_fts;`,
			`DELETE FROM entity_tags;`,
			`DELETE FROM entity_links;`,
			`DELETE FROM entities;`,
			`DELETE FROM ticket_artifacts;`,
			`DELETE FROM artifact_definitions;`,
			`DELETE FROM validation_errors;`,
		}
		for _, stmt := range stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("clear index (%s): %w", stmt, err)
			}
		}
		return nil
	})
}

func validateEntityRecord(rec EntityRecord) error {
	if strings.TrimSpace(rec.UID) == "" {
		return domain.NewValidationError("uid", "empty", "entity uid must not be empty")
	}
	if strings.TrimSpace(rec.ProjectID) == "" {
		return domain.NewValidationError("project_id", "empty", "entity project_id must not be empty")
	}
	if !rec.Type.IsValid() {
		return domain.NewValidationError("type", "invalid_entity_type", fmt.Sprintf("invalid entity type %q", rec.Type))
	}
	if strings.TrimSpace(rec.LocalID) == "" {
		return domain.NewValidationError("local_id", "empty", "entity local_id must not be empty")
	}
	if strings.TrimSpace(rec.FilePath) == "" {
		return domain.NewValidationError("file_path", "empty", "entity file_path must not be empty")
	}
	return nil
}

func nullableString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func marshalDetails(details map[string]any) (string, error) {
	if len(details) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(details)
	if err != nil {
		return "", fmt.Errorf("marshal audit details: %w", err)
	}
	return string(b), nil
}
