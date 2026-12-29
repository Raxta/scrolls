package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
)

type artifactScan struct {
	valid       []domain.ArtifactMeta
	issues      []artifactIssue
	definitions []headingKey
}

type artifactIssue struct {
	project, id, rel, reason string
}

func (s *artifactScan) reject(meta domain.ArtifactMeta, reason string) {
	s.issues = append(s.issues, artifactIssue{meta.ProjectID, meta.ArtifactID, meta.RelSource, reason})
}

// Only a manifest can supply the blob path. Link text is never a disk path.
func (idx *Indexer) checkBlob(meta domain.ArtifactMeta, scan *artifactScan) string {
	if !artifacts.ValidBlobLocation(meta) {
		return "invalid_path"
	}
	resolved, err := idx.vault.ResolveBlobPath(meta.BlobPath)
	if err != nil {
		if code, _ := domain.ErrorCodeOf(err); code == domain.ErrCodeNotFound {
			return "missing_blob"
		}
		return "invalid_path"
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "missing_blob"
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "missing_blob"
	}
	defer f.Close()
	h := sha256.New()
	var data bytes.Buffer
	var dest io.Writer = h
	if isJSONArtifact(meta) && info.Size() <= idx.vault.MaxArtifactBytes() {
		dest = io.MultiWriter(h, &data)
	}
	if n, err := io.Copy(dest, io.LimitReader(f, info.Size()+1)); err != nil || n != info.Size() {
		return "missing_blob"
	}
	if !strings.EqualFold(meta.SHA256, hex.EncodeToString(h.Sum(nil))) {
		return "hash_mismatch"
	}
	if data.Len() > 0 {
		scan.addDefinitions(meta.UID().String(), data.Bytes())
	}
	return ""
}

func isJSONArtifact(meta domain.ArtifactMeta) bool {
	return strings.EqualFold(path.Ext(meta.Filename), ".json") || meta.MimeType == "application/schema+json"
}

func (s *artifactScan) addDefinitions(uid string, data []byte) {
	// JSON pointers are case-sensitive, including the schema keyword itself.
	var schema map[string]json.RawMessage
	if json.Unmarshal(data, &schema) != nil {
		return
	}
	for _, keyword := range []string{"$defs", "definitions"} {
		var definitions map[string]json.RawMessage
		if raw := schema[keyword]; raw == nil || json.Unmarshal(raw, &definitions) != nil {
			continue
		}
		for name := range definitions {
			// RFC 6901 encodes a literal tilde before encoding a slash.
			token := strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
			s.definitions = append(s.definitions, headingKey{uid, "/" + keyword + "/" + token})
		}
	}
}

func (s *artifactScan) writeDefinitions(ctx context.Context, tx *sql.Tx) error {
	return execBatchedInsert(ctx, tx, `INSERT OR IGNORE INTO artifact_definitions(artifact_uid,pointer) VALUES `, "(?,?)", 400, len(s.definitions), func(args []any, i int) []any {
		return append(args, s.definitions[i].uid, s.definitions[i].slug)
	})
}

// IndexCollected keeps newly attached schemas and any Worklog changes in the
// same transaction. The manifest scan uses the same verified blob parser.
func (idx *Indexer) IndexCollected(ctx context.Context, record *EntityRecord, collected []domain.ArtifactMeta) error {
	var scan artifactScan
	for _, meta := range collected {
		if isJSONArtifact(meta) {
			if reason := idx.checkBlob(meta, &scan); reason != "" {
				return domain.NewValidationError("artifact", reason, "cannot index JSON artifact")
			}
		}
	}
	return idx.db.WithTx(ctx, func(tx *sql.Tx) error {
		if record != nil {
			if err := putEntitiesInTx(ctx, tx, []EntityRecord{*record}); err != nil {
				return err
			}
		}
		if err := scan.writeDefinitions(ctx, tx); err != nil {
			return err
		}
		return UpsertArtifactsInTx(ctx, tx, collected)
	})
}

func replaceArtifactsInTx(ctx context.Context, tx *sql.Tx, scan *artifactScan) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM artifact_definitions; DELETE FROM ticket_artifacts; DELETE FROM artifact_issues;`); err != nil {
		return err
	}
	if err := scan.writeDefinitions(ctx, tx); err != nil {
		return err
	}
	if err := putArtifactsInTx(ctx, tx, scan.valid); err != nil {
		return err
	}
	for _, issue := range scan.issues {
		if _, err := tx.ExecContext(ctx, `INSERT INTO artifact_issues(project_id,artifact_id,rel_source,reason) VALUES(?,?,?,?)
			ON CONFLICT(project_id,artifact_id,rel_source) DO UPDATE SET reason=excluded.reason`,
			issue.project, issue.id, issue.rel, issue.reason); err != nil {
			return err
		}
	}
	return nil
}
