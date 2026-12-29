package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

// ArtifactFields is the public projection of the manifest. It excludes blob_path.
type ArtifactFields struct {
	ArtifactID string              `json:"artifact_id"`
	OwnerUID   string              `json:"owner_uid"`
	Filename   string              `json:"filename"`
	RelSource  string              `json:"rel_source"`
	Kind       domain.ArtifactKind `json:"kind"`
	MimeType   string              `json:"mime_type"`
	SizeBytes  int64               `json:"size_bytes"`
	SHA256     string              `json:"sha256"`
	Caption    string              `json:"caption"`
	ContentURL string              `json:"content_url"`
}

func (d *DB) ArtifactEntity(ctx context.Context, uid domain.EntityUID) (*EntityDetail, error) {
	var a ArtifactFields
	var created string
	err := d.sqlDB.QueryRowContext(ctx, `SELECT artifact_id,ticket_uid,filename,rel_source,kind,mime_type,size_bytes,sha256,caption,created_at
 FROM ticket_artifacts WHERE project_id=? AND artifact_id=?`, uid.Project, uid.LocalID).Scan(&a.ArtifactID, &a.OwnerUID, &a.Filename, &a.RelSource, &a.Kind, &a.MimeType, &a.SizeBytes, &a.SHA256, &a.Caption, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NewNotFoundError(uid.String(), "artifact not found")
	}
	if err != nil {
		return nil, err
	}
	a.RelSource = strings.ReplaceAll(a.RelSource, `\`, "/")
	if !fs.ValidPath(a.RelSource) || strings.Contains(a.RelSource, ":") || strings.ContainsAny(a.Filename, `/\:`) {
		return nil, domain.NewValidationError("artifact", "invalid_path", "invalid artifact metadata")
	}
	a.ContentURL = "/api/v1/artifacts/" + a.ArtifactID + "/content"
	incoming, err := d.listIncomingLinks(ctx, uid.String())
	if err != nil {
		return nil, err
	}
	return &EntityDetail{UID: uid.String(), ProjectID: uid.Project, LocalID: uid.LocalID, Type: uid.Type, CanonicalURI: canonicalURI(uid),
		Title: a.Filename, Revision: a.SHA256, CreatedAt: parseTime(created), UpdatedAt: parseTime(created), ArtifactFields: &a, IncomingLinks: incoming,
		OutgoingLinks: []ResolvedLink{}, Tags: []string{}, Artifacts: []domain.ArtifactMeta{}}, nil
}

type ViewDetail struct {
	URI      string   `json:"canonical_uri"`
	ViewID   string   `json:"view_id"`
	Kind     string   `json:"kind"`
	Revision string   `json:"revision"`
	UIDs     []string `json:"uids"`
}

func (d *DB) GetView(ctx context.Context, project, id string) (*ViewDetail, error) {
	v := fsrepo.View{ViewID: id}
	out := &ViewDetail{URI: v.URI(project), ViewID: id, UIDs: []string{}}
	err := d.WithTx(ctx, func(tx *sql.Tx) error {
		var definition string
		err := tx.QueryRowContext(ctx, `SELECT definition_json,revision FROM project_views WHERE uri=?`, out.URI).Scan(&definition, &out.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			// Before saved filters, an alias for a file stem denoted its file group.
			return readFileGroup(ctx, tx, project, out)
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(definition), &v); err != nil {
			return err
		}
		out.Kind = v.Kind
		if v.Filter == nil || v.Filter.SourceUID != "" || v.Filter.OwnerUID != "" {
			r, err := loadLinkResolver(ctx, tx, "", nil)
			if err != nil {
				return err
			}
			if r.targetReason(out.URI) != "" {
				return domain.NewNotFoundError(out.URI, "view member or source is unavailable")
			}
		}
		if v.Filter == nil {
			out.UIDs = v.UIDs
			return nil
		}
		f := v.Filter
		rows, err := tx.QueryContext(ctx, `WITH members(uid,type,status,rel_source,owner_uid) AS (
    SELECT uid,type,status,'','' FROM entities WHERE project_id=?1
    UNION ALL
    SELECT project_id||':artifact:'||artifact_id,'artifact','',rel_source,ticket_uid
    FROM ticket_artifacts WHERE project_id=?1
  )
  SELECT uid FROM members m WHERE (?2='' OR m.type=?2) AND (?3='' OR m.status=?3)
   AND (?4='' OR EXISTS (SELECT 1 FROM entity_tags WHERE entity_uid=m.uid AND tag=?4))
   AND (?5='' OR instr(m.rel_source,?5)=1) AND (?6='' OR m.owner_uid=?6)
   AND (?7='' OR m.owner_uid=?7 OR EXISTS (SELECT 1 FROM entity_links WHERE target_uid=m.uid AND source_uid=?7))
  ORDER BY uid`, project, f.Type, f.Status, f.Tag, f.RelSourcePrefix, f.OwnerUID, f.SourceUID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var uid string
			if err := rows.Scan(&uid); err != nil {
				return err
			}
			out.UIDs = append(out.UIDs, uid)
		}
		return rows.Err()
	})
	return out, err
}

func readFileGroup(ctx context.Context, tx *sql.Tx, project string, out *ViewDetail) error {
	rows, err := tx.QueryContext(ctx, `SELECT a.normalized_path,a.revision,t.rel_source,t.artifact_id
 FROM project_aliases a JOIN ticket_artifacts t ON t.project_id=a.project_id
 WHERE a.project_id=? AND a.view_uri=? AND a.reason='' ORDER BY t.artifact_id`, project, out.URI)
	if err != nil {
		return err
	}
	defer rows.Close()
	out.Kind = "gallery"
	for rows.Next() {
		var stem, rel, id string
		if err := rows.Scan(&stem, &out.Revision, &rel, &id); err != nil {
			return err
		}
		rel = normalizeRelPath(rel)
		if strings.TrimSuffix(rel, path.Ext(rel)) == stem && (len(out.UIDs) == 0 || out.UIDs[len(out.UIDs)-1] != project+":artifact:"+id) {
			out.UIDs = append(out.UIDs, project+":artifact:"+id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(out.UIDs) == 0 {
		return domain.NewNotFoundError(out.URI, "view not found")
	}
	return nil
}
