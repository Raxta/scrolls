package artifacts

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"scrolls/internal/domain"
)

type VersionPolicy string

const (
	KeepBoth VersionPolicy = "keep_both"
	Skip     VersionPolicy = "skip"
	Fail     VersionPolicy = "fail"
)

func (p VersionPolicy) IsValid() bool {
	return p == "" || p == KeepBoth || p == Skip || p == Fail
}

type BatchItem struct {
	Path          string              `json:"path" jsonschema:"File relative to workspace_root"`
	Caption       string              `json:"caption,omitempty"`
	Kind          domain.ArtifactKind `json:"kind,omitempty"`
	SHA256        string              `json:"sha256,omitempty" jsonschema:"Expected SHA-256 in hexadecimal"`
	VersionPolicy VersionPolicy       `json:"version_policy,omitempty" jsonschema:"Override the batch policy with keep_both, skip or fail"`
	ExcludeReason string              `json:"exclude_reason,omitempty" jsonschema:"Give a reason to exclude this source from collection"`
	Required      bool                `json:"required,omitempty" jsonschema:"A skipped required file leaves the transfer incomplete"`
}

type BatchRequest struct {
	EntityUID     domain.EntityUID
	WorkspaceRoot string
	Actor         string
	RunID         string
	Mode          CollectMode
	VersionPolicy VersionPolicy
	Items         []BatchItem
	DryRun        bool
}

type BatchOutcome struct {
	Meta   domain.ArtifactMeta
	Result string
	Reason string
	Err    error
}

// Added includes a durable copy whose source could not be removed.
func (o BatchOutcome) Added() bool {
	return o.Result == "copied" || o.Result == "moved"
}

// CollectBatch processes one owner under the caller's entity lock. The manifest
// is the durable record of completed work, including writes not yet in SQLite.
func (v *Vault) CollectBatch(ctx context.Context, req BatchRequest) ([]BatchOutcome, error) {
	if req.Mode == "" {
		req.Mode = ModeCopy
	}
	if !req.Mode.IsValid() {
		return nil, domain.NewValidationError("mode", "invalid_mode", "expected copy or move")
	}
	dir, err := EntityRelDir(req.EntityUID)
	if err != nil {
		return nil, err
	}
	ws, err := v.resolveWorkspace(req.WorkspaceRoot)
	if err != nil {
		return nil, domain.NewPreconditionFailedError("workspace_root_unavailable", nil, "cannot access the configured workspace")
	}
	entries, err := readManifestEntries(filepath.Join(v.dataDirAbs, filepath.FromSlash(dir), FileManifest))
	if err != nil {
		return nil, err
	}

	versions := make(map[string][]domain.ArtifactMeta)
	moved := make(map[string][]domain.ArtifactMeta)
	remember := func(a domain.ArtifactMeta, source string) {
		versions[a.RelSource] = append(versions[a.RelSource], a)
		if source != "" && a.RunID == req.RunID {
			moved[source] = append(moved[source], a)
		}
	}
	for _, entry := range entries {
		if entry.EntityUID != req.EntityUID.String() || entry.ProjectID != req.EntityUID.Project ||
			domain.ValidateArtifactID(entry.ArtifactID) != nil || !ValidBlobLocation(entry.ArtifactMeta) {
			return nil, domain.NewValidationError("manifest", "invalid_manifest_entry", "invalid artifact or owner")
		}
		remember(entry.ArtifactMeta, entry.MoveSource)
	}

	out := make([]BatchOutcome, len(req.Items))
	for i, item := range req.Items {
		if err := ctx.Err(); err != nil {
			out[i].Err = err
			continue
		}
		item.Path = filepath.FromSlash(strings.ReplaceAll(strings.TrimSpace(item.Path), "\\", "/"))
		if !filepath.IsLocal(item.Path) {
			out[i].Err = domain.NewValidationError("path", "outside_workspace", "expected a relative workspace path")
			continue
		}
		if hasGitSegment(item.Path) {
			out[i].Err = domain.NewValidationError("path", "git_dir_forbidden", "paths in .git are forbidden")
			continue
		}
		if reason := strings.TrimSpace(item.ExcludeReason); reason != "" {
			out[i] = BatchOutcome{Result: "skipped_excluded", Reason: reason}
			continue
		}
		if item.VersionPolicy == "" {
			item.VersionPolicy = req.VersionPolicy
		}
		if !item.VersionPolicy.IsValid() {
			out[i].Err = domain.NewValidationError("version_policy", "invalid_version_policy", "expected keep_both, skip or fail")
			continue
		}

		var moveSource string
		if req.Mode == ModeMove {
			moveSource = filepath.ToSlash(filepath.Clean(item.Path))
		}
		prepared, err := v.preflight(ctx, ws, req.Mode, []CollectItem{{Path: item.Path, Caption: item.Caption, Kind: item.Kind}})
		if err != nil {
			if code, _ := domain.ErrorCodeOf(err); code == domain.ErrCodeNotFound && len(moved[moveSource]) > 0 {
				out[i] = v.reuse(moved[moveSource], item.SHA256)
			} else {
				out[i].Err = err
			}
			continue
		}
		p := prepared[0]
		out[i] = v.collectVersion(ctx, req, dir, p, item, versions[p.relSource], moveSource)
		if out[i].Added() || out[i].Result == "planned" {
			remember(out[i].Meta, moveSource)
		}
	}
	return out, nil
}

func (v *Vault) collectVersion(ctx context.Context, req BatchRequest, dir string, p preparedItem, item BatchItem, versions []domain.ArtifactMeta, moveSource string) BatchOutcome {
	out := BatchOutcome{Meta: domain.ArtifactMeta{RelSource: p.relSource}}
	// A new file without a supplied digest only needs one streaming pass.
	// Existing versions must be matched before creating a temporary blob.
	if req.DryRun || len(versions) > 0 || item.SHA256 != "" {
		size, hash, _, err := v.inspectSourceFile(p.resolvedPath)
		if err != nil {
			return BatchOutcome{Err: err}
		}
		out.Meta.SizeBytes, out.Meta.SHA256 = size, hash
		if item.SHA256 != "" && !strings.EqualFold(item.SHA256, hash) {
			out.Err = domain.NewPreconditionFailedError("hash_mismatch", nil, "source SHA-256 differs from the expected value")
			return out
		}
	}
	if len(versions) > 0 {
		for _, a := range versions {
			if strings.EqualFold(a.SHA256, out.Meta.SHA256) {
				return v.reuse(versions, out.Meta.SHA256)
			}
		}
		switch item.VersionPolicy {
		case KeepBoth:
		case Skip:
			out.Result, out.Reason = "skipped_version", "version_conflict"
			return out
		default:
			reason := "version_policy_required"
			if item.VersionPolicy == Fail {
				reason = "version_conflict"
			}
			out.Err = domain.NewError(domain.ErrCodeConflict, "different content already exists for this source", map[string]any{"reason": reason})
			return out
		}
	}
	if req.DryRun {
		out.Result = "planned"
		return out
	}
	if err := ctx.Err(); err != nil {
		return BatchOutcome{Err: err}
	}
	meta, err := v.ingest(CollectRequest{
		EntityUID: req.EntityUID, Mode: req.Mode, Actor: req.Actor, RunID: req.RunID,
	}, dir, p, out.Meta.SHA256, moveSource)
	if meta.ArtifactID != "" {
		out.Meta = meta
		out.Result = "copied"
		if req.Mode == ModeMove && err == nil {
			out.Result = "moved"
		}
	}
	out.Err = err
	return out
}

// An absent moved source may have several versions in the same run. Only
// the hash can disambiguate them. Never use manifest order to choose an ID.
func (v *Vault) reuse(versions []domain.ArtifactMeta, hash string) BatchOutcome {
	var match *domain.ArtifactMeta
	for i := range versions {
		if hash != "" && !strings.EqualFold(versions[i].SHA256, hash) {
			continue
		}
		if match != nil {
			return BatchOutcome{Err: domain.NewError(domain.ErrCodeConflict, "multiple matching artifacts", map[string]any{"reason": "ambiguous_target"})}
		}
		match = &versions[i]
	}
	if match == nil {
		return BatchOutcome{Err: domain.NewPreconditionFailedError("hash_mismatch", nil, "no moved artifact matches the expected SHA-256")}
	}
	out := BatchOutcome{Meta: *match, Result: "deduplicated"}
	if match.ArtifactID == "" {
		// A repeated item in the same preview has no persisted ID yet.
		out.Result = "would_deduplicate"
		return out
	}
	blob, err := v.ResolveBlobPath(match.BlobPath)
	if err != nil {
		out.Err = domain.NewPreconditionFailedError("missing_blob", nil, "existing blob is unavailable")
		return out
	}
	info, err := os.Stat(blob)
	if err != nil || !info.Mode().IsRegular() {
		out.Err = domain.NewPreconditionFailedError("missing_blob", nil, "existing blob is unavailable")
		return out
	}
	size, actual, _, err := v.inspectSourceFile(blob)
	if err != nil {
		out.Err = err
	} else if size != match.SizeBytes || !strings.EqualFold(actual, match.SHA256) {
		out.Err = domain.NewPreconditionFailedError("hash_mismatch", nil, "existing blob differs from the manifest")
	}
	return out
}
