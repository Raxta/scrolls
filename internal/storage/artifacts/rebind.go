package artifacts

import (
	"bytes"
	"encoding/json"
	"path"
	"slices"

	"scrolls/internal/domain"
)

// Binding identifies a specific version of a stored file, independent of its workspace.
type Binding struct {
	ArtifactID    string `json:"artifact_id"`
	PreviousOwner string `json:"previous_owner_uid"`
	NewOwner      string `json:"new_owner_uid"`
	SHA256        string `json:"sha256"`
}

type ManifestChange struct {
	Owner  string `json:"owner_uid"`
	Before []byte `json:"before"`
	After  []byte `json:"after"`
}

func ValidBlobLocation(meta domain.ArtifactMeta) bool {
	owner := meta.BlobOwnerUID
	if owner == "" {
		owner = meta.CanonicalEntityUID()
	}
	uid, err := domain.ParseEntityUID(owner)
	if err != nil || uid.Project != meta.ProjectID {
		return false
	}
	dir, err := EntityRelDir(uid)
	return err == nil && path.Clean(meta.BlobPath) == meta.BlobPath && path.Dir(meta.BlobPath) == path.Join(dir, DirBlobs)
}

func (v *Vault) VerifyStored(meta domain.ArtifactMeta) error {
	if !ValidBlobLocation(meta) || domain.ValidateArtifactID(meta.ArtifactID) != nil {
		return domain.NewValidationError("manifest", "invalid_path", "invalid artifact ID or blob location")
	}
	return v.reuse([]domain.ArtifactMeta{meta}, meta.SHA256).Err
}

// PrepareRebind stages each manifest once. Preserve unselected JSONL records
// verbatim, and keep move_source so a later batch retry can reuse the file.
func (v *Vault) PrepareRebind(project string, bindings []Binding, read func(string) ([]byte, error)) ([]ManifestChange, error) {
	changes := make(map[string]*ManifestChange)
	moves := make(map[string]Binding)
	var owners []string
	for _, b := range bindings {
		if _, ok := moves[b.ArtifactID]; ok || b.PreviousOwner == b.NewOwner {
			return nil, domain.NewValidationError("artifact_id", "invalid_binding", "duplicate artifact or unchanged owner")
		}
		moves[b.ArtifactID] = b
		for _, key := range []string{b.PreviousOwner, b.NewOwner} {
			if changes[key] != nil {
				continue
			}
			uid, err := domain.ParseEntityUID(key)
			if err != nil || uid.Project != project {
				return nil, domain.NewValidationError("owner", "wrong_project", "expected an owner in the selected project")
			}
			rel, err := EntityManifestRelPath(uid)
			if err != nil {
				return nil, err
			}
			data, err := read(rel)
			if code, _ := domain.ErrorCodeOf(err); err != nil && code != domain.ErrCodeNotFound {
				return nil, err
			}
			changes[key] = &ManifestChange{Owner: key, Before: data}
			owners = append(owners, key)
		}
	}
	slices.Sort(owners)
	found := make(map[string]bool)
	var result []ManifestChange
	for _, owner := range owners {
		c := changes[owner]
		for line := range bytes.SplitSeq(c.Before, []byte{'\n'}) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var entry manifestEntry
			if err := json.Unmarshal(line, &entry); err != nil {
				return nil, err
			}
			if entry.CanonicalEntityUID() != owner || entry.ProjectID != project || domain.ValidateArtifactID(entry.ArtifactID) != nil || !ValidBlobLocation(entry.ArtifactMeta) {
				return nil, domain.NewValidationError("manifest", "invalid_manifest_entry", "invalid manifest owner or blob location")
			}
			b, selected := moves[entry.ArtifactID]
			if !selected {
				c.After = append(append(c.After, line...), '\n')
				continue
			}
			if found[b.ArtifactID] || owner != b.PreviousOwner || b.SHA256 != entry.SHA256 {
				return nil, domain.NewConflictError(b.ArtifactID, entry.SHA256, "artifact or owner changed")
			}
			if err := v.VerifyStored(entry.ArtifactMeta); err != nil {
				return nil, err
			}
			found[b.ArtifactID] = true
			if entry.BlobOwnerUID == "" {
				entry.BlobOwnerUID = owner
			}
			dest, _ := domain.ParseEntityUID(b.NewOwner)
			entry.EntityUID, entry.TicketUID, entry.TicketID = b.NewOwner, b.NewOwner, dest.LocalID
			data, err := json.Marshal(entry)
			if err != nil {
				return nil, err
			}
			if len(data)+1 > maxManifestLine {
				return nil, domain.NewValidationError("manifest", "line_too_long", "new manifest entry is too long")
			}
			dst := changes[b.NewOwner]
			dst.After = append(append(dst.After, data...), '\n')
		}
	}
	if len(found) != len(moves) {
		return nil, domain.NewConflictError(project, "", "artifact is no longer attached to the expected owner")
	}
	for _, owner := range owners {
		result = append(result, *changes[owner])
	}
	return result, nil
}
