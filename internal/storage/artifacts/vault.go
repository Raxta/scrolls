package artifacts

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"scrolls/internal/config"
	"scrolls/internal/domain"
)

const (
	// DirArtifacts is the top-level artifacts directory inside --data-dir.
	DirArtifacts = "_artifacts"
	// DirBlobs is the subdirectory holding binary/text blobs for a ticket.
	DirBlobs = "blobs"
	// FileManifest is the append-only JSONL metadata log for a ticket's artifacts.
	FileManifest = "manifest.jsonl"

	defaultDirPerm    os.FileMode = 0o755
	defaultFilePerm   os.FileMode = 0o644
	maxRenameAttempts             = 3
	maxSafeNameLen                = 100
	maxManifestLine               = 1024 * 1024
)

// CollectMode controls whether source files in workspace_root are moved or copied.
type CollectMode string

const (
	ModeMove CollectMode = "move"
	ModeCopy CollectMode = "copy"
)

// IsValid reports whether m is a supported CollectMode.
func (m CollectMode) IsValid() bool {
	return m == ModeMove || m == ModeCopy
}

// CollectItem describes a single file inside workspace_root to ingest into the vault.
type CollectItem struct {
	Path    string
	Caption string
	Kind    domain.ArtifactKind
}

// CollectRequest specifies a batch of files to collect for an entity (ticket, ADR, or doc).
// Callers may set EntityUID directly, or set ProjectID + TicketID for ticket compatibility.
// When DryRun is true, preflight validation and content hashing/MIME detection run without
// creating directories, writing blobs, appending manifest.jsonl, or removing moved source files.
type CollectRequest struct {
	EntityUID     domain.EntityUID
	ProjectID     string
	TicketID      string
	WorkspaceRoot string
	Mode          CollectMode
	Actor         string
	RunID         string
	Items         []CollectItem
	DryRun        bool
}

// VaultOption customizes Vault construction (primarily for testing).
type VaultOption func(*Vault)

// WithGitChecker overrides the GitChecker implementation used by Vault.
func WithGitChecker(checker GitChecker) VaultOption {
	return func(v *Vault) {
		if checker != nil {
			v.gitChecker = checker
		}
	}
}

// WithNowFunc overrides the clock used for artifact IDs and CreatedAt timestamps.
func WithNowFunc(fn func() time.Time) VaultOption {
	return func(v *Vault) {
		if fn != nil {
			v.nowFunc = fn
		}
	}
}

// Vault manages the isolated <data-dir>/_artifacts/<project>/<ticket_id>/ storage,
// preflight path/symlink/Git checks, cross-volume streaming ingestion, and manifest.jsonl.
type Vault struct {
	dataDirAbs       string
	maxArtifactBytes int64
	gitChecker       GitChecker
	nowFunc          func() time.Time

	manifestMu sync.Mutex
}

// NewVault creates a Vault rooted at dataDir with the given maxArtifactBytes limit.
// If maxArtifactBytes <= 0, the default (50 MB) is used.
func NewVault(dataDir string, maxArtifactBytes int64, opts ...VaultOption) (*Vault, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, domain.NewValidationError("data_dir", "empty", "data_dir must not be empty")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve absolute data_dir %q: %w", dataDir, err)
	}
	if maxArtifactBytes <= 0 {
		maxArtifactBytes = int64(config.DefaultMaxArtifactMB) * 1024 * 1024
	}

	v := &Vault{
		dataDirAbs:       filepath.Clean(abs),
		maxArtifactBytes: maxArtifactBytes,
		gitChecker:       NewExecGitChecker(),
		nowFunc:          func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(v)
		}
	}
	return v, nil
}

// DataDir returns the absolute path of the configured --data-dir.
func (v *Vault) DataDir() string {
	return v.dataDirAbs
}

// ArtifactsDir returns the absolute path to <data-dir>/_artifacts.
func (v *Vault) ArtifactsDir() string {
	return filepath.Join(v.dataDirAbs, DirArtifacts)
}

// MaxArtifactBytes returns the configured per-file size limit in bytes.
func (v *Vault) MaxArtifactBytes() int64 {
	return v.maxArtifactBytes
}

// TicketDir returns the absolute path to <data-dir>/_artifacts/<project>/<ticket_id>.
func (v *Vault) TicketDir(projectID, ticketID string) (string, error) {
	if err := domain.ValidateProjectSlug(projectID); err != nil {
		return "", err
	}
	if err := domain.ValidateTicketID(ticketID); err != nil {
		return "", err
	}
	return filepath.Join(v.ArtifactsDir(), projectID, ticketID), nil
}

// ManifestPath returns the absolute path to <data-dir>/_artifacts/<project>/<ticket_id>/manifest.jsonl.
func (v *Vault) ManifestPath(projectID, ticketID string) (string, error) {
	dir, err := v.TicketDir(projectID, ticketID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, FileManifest), nil
}

// EntityRelDir returns the slash-separated relative directory under --data-dir used to store
// blobs and manifest.jsonl for uid. Project collections use a reserved directory.
// Tickets preserve the historical "_artifacts/<project>/<TICKET-ID>" layout; ADRs use
// "_artifacts/<project>/adr/<ADR-ID>"; docs use "_artifacts/<project>/<doc_id>.att" so nested
// doc slugs never collide with a parent doc's "blobs" directory.
func EntityRelDir(uid domain.EntityUID) (string, error) {
	validated, err := domain.NewEntityUID(uid.Project, uid.Type, uid.LocalID)
	if err != nil {
		return "", err
	}
	switch validated.Type {
	case domain.EntityTypeProject:
		return path.Join(DirArtifacts, validated.Project, "_project"), nil
	case domain.EntityTypeTicket:
		return path.Join(DirArtifacts, validated.Project, validated.LocalID), nil
	case domain.EntityTypeADR:
		return path.Join(DirArtifacts, validated.Project, "adr", validated.LocalID), nil
	case domain.EntityTypeEpic:
		return path.Join(DirArtifacts, validated.Project, "epics", validated.LocalID), nil
	case domain.EntityTypeDoc:
		return path.Join(DirArtifacts, validated.Project, validated.LocalID+".att"), nil
	default:
		return "", domain.NewValidationError("entity_type", "unsupported_artifact_target", fmt.Sprintf("artifacts cannot be stored for entity type %q", validated.Type))
	}
}

// EntityManifestRelPath returns the slash-separated relative path to manifest.jsonl for uid.
func EntityManifestRelPath(uid domain.EntityUID) (string, error) {
	relDir, err := EntityRelDir(uid)
	if err != nil {
		return "", err
	}
	return path.Join(relDir, FileManifest), nil
}

// EntityDir returns the absolute path to the artifact directory for uid.
func (v *Vault) EntityDir(uid domain.EntityUID) (string, error) {
	relDir, err := EntityRelDir(uid)
	if err != nil {
		return "", err
	}
	return filepath.Join(v.dataDirAbs, filepath.FromSlash(relDir)), nil
}

// EntityManifestPath returns the absolute path to manifest.jsonl for uid.
func (v *Vault) EntityManifestPath(uid domain.EntityUID) (string, error) {
	dir, err := v.EntityDir(uid)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, FileManifest), nil
}

type preparedItem struct {
	item          CollectItem
	candidatePath string
	resolvedPath  string
	relSource     string
	filename      string
}

// Collect validates all requested items (preflight + Git check for move mode) and then
// ingests them into the target entity's artifact directory under <data-dir>/_artifacts/
// with SHA-256, MIME/kind detection, manifest.jsonl append, and optional source removal.
//
// If any item fails preflight or Git checks (or when req.DryRun is true), no files are copied,
// written, or removed.
func (v *Vault) Collect(ctx context.Context, req CollectRequest) ([]domain.ArtifactMeta, error) {
	targetUID := req.EntityUID
	if targetUID.IsZero() {
		if err := domain.ValidateProjectSlug(req.ProjectID); err != nil {
			return nil, err
		}
		if err := domain.ValidateTicketID(req.TicketID); err != nil {
			return nil, err
		}
		var err error
		targetUID, err = domain.NewEntityUID(req.ProjectID, domain.EntityTypeTicket, req.TicketID)
		if err != nil {
			return nil, err
		}
	} else {
		var err error
		targetUID, err = domain.NewEntityUID(targetUID.Project, targetUID.Type, targetUID.LocalID)
		if err != nil {
			return nil, err
		}
	}

	entityRelDir, err := EntityRelDir(targetUID)
	if err != nil {
		return nil, err
	}

	mode := req.Mode
	if mode == "" {
		mode = ModeMove
	}
	if !mode.IsValid() {
		return nil, domain.NewValidationError("mode", "invalid_mode", fmt.Sprintf("invalid collect mode %q: expected \"move\" or \"copy\"", mode))
	}
	if len(req.Items) == 0 {
		return nil, domain.NewValidationError("items", "empty", "at least one artifact item is required")
	}

	// Phase 1: Preflight validation for all items before any filesystem mutation.
	ws, err := v.resolveWorkspace(req.WorkspaceRoot)
	if err != nil {
		return nil, err
	}
	prepared, err := v.preflight(ctx, ws, mode, req.Items)
	if err != nil {
		return nil, err
	}

	req.EntityUID = targetUID
	req.Mode = mode
	results := make([]domain.ArtifactMeta, 0, len(prepared))
	for _, p := range prepared {
		meta, err := v.ingest(req, entityRelDir, p, "", "")
		if err != nil {
			return results, err
		}
		results = append(results, meta)
	}
	return results, nil
}

// ingest checks the streamed bytes against the batch plan before publishing a
// manifest entry. A nonempty ID on error means the entry is already durable.
func (v *Vault) ingest(req CollectRequest, relDir string, p preparedItem, expectedSHA, moveSource string) (domain.ArtifactMeta, error) {
	var meta domain.ArtifactMeta
	now := v.nowFunc().UTC()
	id, err := generateArtifactID(now)
	if err != nil {
		return meta, fmt.Errorf("generate artifact ID: %w", err)
	}
	blob := path.Join(relDir, DirBlobs, id+"_"+sanitizeFilename(p.filename))
	dest := filepath.Join(v.dataDirAbs, filepath.FromSlash(blob))
	var sniff []byte
	if req.DryRun {
		meta.SizeBytes, meta.SHA256, sniff, err = v.inspectSourceFile(p.resolvedPath)
	} else {
		dir := filepath.Dir(dest)
		if err := os.MkdirAll(dir, defaultDirPerm); err != nil {
			return meta, fmt.Errorf("create blobs directory: %w", err)
		}
		meta.SizeBytes, meta.SHA256, sniff, err = v.streamCopyToBlob(p.resolvedPath, dir, dest)
	}
	if err != nil {
		return meta, err
	}
	if expectedSHA != "" && !strings.EqualFold(meta.SHA256, expectedSHA) {
		if !req.DryRun {
			_ = os.Remove(dest)
		}
		return meta, domain.NewPreconditionFailedError("hash_mismatch", nil, "file changed during collection")
	}

	meta.ArtifactID = id
	meta.EntityUID = req.EntityUID.String()
	meta.TicketUID = meta.EntityUID
	meta.ProjectID = req.EntityUID.Project
	meta.TicketID = req.EntityUID.LocalID
	meta.Filename = p.filename
	meta.RelSource = p.relSource
	meta.MimeType = detectMimeType(p.filename, sniff)
	meta.Kind = p.item.Kind
	if meta.Kind == "" {
		meta.Kind = detectKind(p.filename, meta.MimeType)
	}
	meta.BlobPath = blob
	meta.Caption = p.item.Caption
	meta.Actor = req.Actor
	meta.RunID = req.RunID
	meta.CreatedAt = now
	if req.DryRun {
		return meta, nil
	}

	manifestPath := filepath.Join(v.dataDirAbs, filepath.FromSlash(relDir), FileManifest)
	if safeToRemove, err := v.appendManifest(manifestPath, manifestEntry{meta, moveSource}); err != nil {
		if safeToRemove {
			_ = os.Remove(dest)
		}
		return domain.ArtifactMeta{}, fmt.Errorf("append manifest %q: %w", manifestPath, err)
	}
	if req.Mode == ModeMove {
		if err := os.Remove(p.candidatePath); err != nil {
			return meta, fmt.Errorf("remove moved source %q: %w", p.candidatePath, err)
		}
	}
	return meta, nil
}

// ReadEntityManifest reads all ArtifactMeta records from an entity's manifest.jsonl.
// Returns an empty slice and nil error if manifest.jsonl does not exist yet.
func (v *Vault) ReadEntityManifest(uid domain.EntityUID) ([]domain.ArtifactMeta, error) {
	manifestPath, err := v.EntityManifestPath(uid)
	if err != nil {
		return nil, err
	}
	return ReadManifestFile(manifestPath)
}

// ReadTicketManifest reads all ArtifactMeta records from a ticket's manifest.jsonl.
// Returns an empty slice and nil error if manifest.jsonl does not exist yet.
func (v *Vault) ReadTicketManifest(projectID, ticketID string) ([]domain.ArtifactMeta, error) {
	manifestPath, err := v.ManifestPath(projectID, ticketID)
	if err != nil {
		return nil, err
	}
	return ReadManifestFile(manifestPath)
}

// ReadManifestFile reads all JSONL ArtifactMeta entries from manifestPath.
// Returns an empty slice and nil error if the file does not exist.
func ReadManifestFile(manifestPath string) ([]domain.ArtifactMeta, error) {
	entries, err := readManifestEntries(manifestPath)
	if err != nil {
		return nil, err
	}
	items := make([]domain.ArtifactMeta, len(entries))
	for i, entry := range entries {
		items[i] = entry.ArtifactMeta
	}
	return items, nil
}

type manifestEntry struct {
	domain.ArtifactMeta
	// A retry can identify a moved source even when it was a symlink.
	MoveSource string `json:"move_source,omitempty"`
}

func readManifestEntries(manifestPath string) ([]manifestEntry, error) {
	f, err := os.Open(manifestPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("open manifest %q: %w", manifestPath, err)
	}
	defer f.Close()

	var items []manifestEntry
	scanner := bufio.NewScanner(f)
	// Allow generous line length for long captions or paths.
	scanner.Buffer(make([]byte, 0, 64*1024), maxManifestLine)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var meta manifestEntry
		if err := json.Unmarshal([]byte(line), &meta); err != nil {
			return nil, fmt.Errorf("parse manifest %q line %d: %w", manifestPath, lineNo, err)
		}
		if meta.EntityUID == "" && meta.TicketUID != "" {
			meta.EntityUID = meta.TicketUID
		} else if meta.TicketUID == "" && meta.EntityUID != "" {
			meta.TicketUID = meta.EntityUID
		}
		items = append(items, meta)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan manifest %q: %w", manifestPath, err)
	}
	return items, nil
}

// ResolveBlobPath resolves a stored relative BlobPath (e.g. "_artifacts/<project>/<ticket>/blobs/<file>")
// to an absolute path inside <data-dir>/_artifacts, rejecting path traversal and symlink escapes.
func (v *Vault) ResolveBlobPath(blobPath string) (string, error) {
	if strings.TrimSpace(blobPath) == "" {
		return "", domain.NewValidationError("blob_path", "empty", "blob_path must not be empty")
	}
	if strings.Contains(blobPath, "\\") || filepath.IsAbs(blobPath) {
		return "", domain.NewValidationError("blob_path", "invalid_path", fmt.Sprintf("invalid blob_path %q", blobPath))
	}

	cleaned := path.Clean(blobPath)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || !strings.HasPrefix(cleaned, DirArtifacts+"/") {
		return "", domain.NewValidationError("blob_path", "path_traversal", fmt.Sprintf("blob_path %q must reside under %s/", blobPath, DirArtifacts))
	}

	artifactsRootAbs := v.ArtifactsDir()
	artifactsRootReal := artifactsRootAbs
	if realDir, err := filepath.EvalSymlinks(artifactsRootAbs); err == nil {
		artifactsRootReal = filepath.Clean(realDir)
	}

	candidate := filepath.Clean(filepath.Join(v.dataDirAbs, filepath.FromSlash(cleaned)))
	if !isWithinDir(artifactsRootAbs, candidate) {
		return "", domain.NewValidationError("blob_path", "path_traversal", fmt.Sprintf("blob_path %q escapes artifacts directory", blobPath))
	}

	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", domain.NewNotFoundError(blobPath, fmt.Sprintf("artifact blob not found: %s", blobPath))
		}
		return "", domain.NewValidationError("blob_path", "resolve_failed", fmt.Sprintf("cannot resolve blob %q: %v", blobPath, err))
	}
	resolved = filepath.Clean(resolved)
	if !isWithinDir(artifactsRootReal, resolved) {
		return "", domain.NewValidationError("blob_path", "symlink_escape", fmt.Sprintf("blob_path %q escapes artifacts directory via symlink", blobPath))
	}
	return resolved, nil
}

type workspacePaths struct {
	absolute string
	resolved string
	dataDir  string
}

func (v *Vault) resolveWorkspace(workspaceRoot string) (*workspacePaths, error) {
	if strings.TrimSpace(workspaceRoot) == "" {
		return nil, domain.NewValidationError("workspace_root", "empty", "workspace_root must not be empty")
	}
	wsAbs, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return nil, domain.NewValidationError("workspace_root", "invalid_path", fmt.Sprintf("cannot resolve workspace_root %q: %v", workspaceRoot, err))
	}
	wsAbs = filepath.Clean(wsAbs)

	wsReal, err := filepath.EvalSymlinks(wsAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, domain.NewNotFoundError(workspaceRoot, fmt.Sprintf("workspace_root not found: %s", workspaceRoot))
		}
		return nil, domain.NewValidationError("workspace_root", "invalid_path", fmt.Sprintf("cannot resolve workspace_root %q: %v", workspaceRoot, err))
	}
	wsReal = filepath.Clean(wsReal)
	if hasGitSegment(wsReal) {
		return nil, domain.NewValidationError("workspace_root", "git_dir_forbidden", "workspace_root must be outside .git")
	}

	wsInfo, err := os.Stat(wsReal)
	if err != nil || !wsInfo.IsDir() {
		return nil, domain.NewValidationError("workspace_root", "not_a_directory", fmt.Sprintf("workspace_root %q must be an existing directory", workspaceRoot))
	}

	dataDirReal := v.dataDirAbs
	if resolvedDataDir, err := filepath.EvalSymlinks(v.dataDirAbs); err == nil {
		dataDirReal = filepath.Clean(resolvedDataDir)
	}
	return &workspacePaths{absolute: wsAbs, resolved: wsReal, dataDir: dataDirReal}, nil
}

func (v *Vault) preflight(ctx context.Context, ws *workspacePaths, mode CollectMode, items []CollectItem) ([]preparedItem, error) {
	wsAbs, wsReal, dataDirReal := ws.absolute, ws.resolved, ws.dataDir
	seen := make(map[string]struct{}, len(items))
	prepared := make([]preparedItem, 0, len(items))

	for _, item := range items {
		rawPath := strings.TrimSpace(item.Path)
		if rawPath == "" {
			return nil, domain.NewValidationError("path", "empty", "artifact path must not be empty")
		}
		if item.Kind != "" && !item.Kind.IsValid() {
			return nil, domain.NewValidationError("kind", "invalid_kind", fmt.Sprintf("invalid artifact kind %q", item.Kind))
		}

		var candidate string
		if filepath.IsAbs(rawPath) {
			candidate = filepath.Clean(rawPath)
		} else {
			candidate = filepath.Clean(filepath.Join(wsReal, rawPath))
		}

		// A symlink outside the workspace can point inside it. Move removes
		// the link itself, so both paths must be within the workspace.
		relCand, err := relWithinDir(wsReal, candidate)
		if err != nil {
			relCand, err = relWithinDir(wsAbs, candidate)
			if err != nil {
				return nil, domain.NewValidationError("path", "outside_workspace", "path is outside workspace_root")
			}
		}
		if hasGitSegment(relCand) {
			return nil, domain.NewValidationError("path", "git_dir_forbidden", fmt.Sprintf("path %q inside .git directory is forbidden", rawPath))
		}
		linfo, err := os.Lstat(candidate)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, domain.NewNotFoundError(rawPath, fmt.Sprintf("artifact source not found: %s", rawPath))
			}
			return nil, domain.NewValidationError("path", "stat_failed", fmt.Sprintf("cannot inspect %q: %v", rawPath, err))
		}

		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			if linfo.Mode()&os.ModeSymlink != 0 {
				return nil, domain.NewValidationError("path", "symlink_escape", fmt.Sprintf("cannot resolve symlink %q: %v", rawPath, err))
			}
			return nil, domain.NewValidationError("path", "resolve_failed", fmt.Sprintf("cannot resolve path %q: %v", rawPath, err))
		}
		resolved = filepath.Clean(resolved)

		// Must be strictly inside workspace_root after symlink resolution.
		if !isWithinDir(wsReal, resolved) {
			return nil, domain.NewValidationError("path", "outside_workspace", fmt.Sprintf("path %q resolves outside workspace_root", rawPath))
		}

		// Must not be inside --data-dir.
		if isWithinDir(dataDirReal, resolved) || isWithinDir(v.dataDirAbs, resolved) {
			return nil, domain.NewValidationError("path", "data_dir_forbidden", fmt.Sprintf("path %q inside data-dir is forbidden", rawPath))
		}

		relSourceOS, err := relWithinDir(wsReal, resolved)
		if err != nil {
			return nil, domain.NewValidationError("path", "outside_workspace", fmt.Sprintf("path %q resolves outside workspace_root", rawPath))
		}

		// Must not be inside .git/.
		if hasGitSegment(relSourceOS) {
			return nil, domain.NewValidationError("path", "git_dir_forbidden", fmt.Sprintf("path %q inside .git directory is forbidden", rawPath))
		}

		fi, err := os.Stat(resolved)
		if err != nil {
			return nil, domain.NewValidationError("path", "stat_failed", fmt.Sprintf("cannot stat %q: %v", rawPath, err))
		}
		if fi.IsDir() {
			return nil, domain.NewValidationError("path", "is_directory", fmt.Sprintf("path %q is a directory; only regular files are allowed", rawPath))
		}
		if !fi.Mode().IsRegular() {
			return nil, domain.NewValidationError("path", "not_regular_file", fmt.Sprintf("path %q is not a regular file", rawPath))
		}
		if fi.Size() > v.maxArtifactBytes {
			tooLarge := domain.NewValidationError("path", "file_too_large", fmt.Sprintf("file %q size %d exceeds max_artifact_bytes (%d)", rawPath, fi.Size(), v.maxArtifactBytes))
			tooLarge.Details["size_bytes"] = fi.Size()
			return nil, tooLarge
		}

		dedupKey := normalizeComparePath(resolved)
		if _, exists := seen[dedupKey]; exists {
			return nil, domain.NewValidationError("path", "duplicate_source", fmt.Sprintf("duplicate artifact source path %q", rawPath))
		}
		seen[dedupKey] = struct{}{}

		relSourceSlash := filepath.ToSlash(relSourceOS)

		// Git protection: tracked files cannot be moved (deleted from workspace).
		if mode == ModeMove {
			if linfo.Mode()&os.ModeSymlink != 0 {
				// The directory containing the link may itself be a symlink.
				parent, err := filepath.EvalSymlinks(filepath.Dir(candidate))
				if err != nil || !isWithinDir(wsReal, parent) || hasGitSegment(parent) || isWithinDir(dataDirReal, parent) {
					return nil, domain.NewValidationError("path", "symlink_escape", "cannot remove a link outside the allowed workspace")
				}
			}
			tracked, err := v.gitChecker.IsTracked(ctx, wsReal, relSourceSlash)
			if err != nil {
				return nil, fmt.Errorf("check git tracking for %q: %w", relSourceSlash, err)
			}
			if tracked {
				return nil, domain.NewPreconditionFailedError(
					"tracked_git_file_cannot_be_moved",
					map[string]any{
						"path":           relSourceSlash,
						"size_bytes":     fi.Size(),
						"blocking_items": []string{relSourceSlash},
					},
					fmt.Sprintf("tracked git file %q cannot be moved; use mode \"copy\" instead", relSourceSlash),
				)
			}

			// If the caller passed a symlink inside workspace_root, also verify the symlink itself isn't tracked.
			if linfo.Mode()&os.ModeSymlink != 0 {
				relCandSlash := filepath.ToSlash(relCand)
				if relCandSlash != relSourceSlash {
					trackedLink, err := v.gitChecker.IsTracked(ctx, wsReal, relCandSlash)
					if err != nil {
						return nil, fmt.Errorf("check git tracking for symlink %q: %w", relCandSlash, err)
					}
					if trackedLink {
						return nil, domain.NewPreconditionFailedError(
							"tracked_git_file_cannot_be_moved",
							map[string]any{
								"path":           relCandSlash,
								"size_bytes":     fi.Size(),
								"blocking_items": []string{relCandSlash},
							},
							fmt.Sprintf("tracked git file %q cannot be moved; use mode \"copy\" instead", relCandSlash),
						)
					}
				}
			}
		}

		prepared = append(prepared, preparedItem{
			item:          item,
			candidatePath: candidate,
			resolvedPath:  resolved,
			relSource:     relSourceSlash,
			filename:      filepath.Base(resolved),
		})
	}

	return prepared, nil
}

func (v *Vault) inspectSourceFile(srcPath string) (int64, string, []byte, error) {
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return 0, "", nil, fmt.Errorf("open source %q: %w", srcPath, err)
	}
	defer srcFile.Close()

	hasher := sha256.New()
	sniffer := &prefixBuffer{limit: 512}
	limited := io.LimitReader(srcFile, v.maxArtifactBytes+1)

	written, err := io.Copy(io.MultiWriter(hasher, sniffer), limited)
	if err != nil {
		return 0, "", nil, fmt.Errorf("hash source %q: %w", srcPath, err)
	}
	if written > v.maxArtifactBytes {
		return 0, "", nil, domain.NewValidationError("path", "file_too_large", fmt.Sprintf("file %q exceeds max_artifact_bytes (%d)", srcPath, v.maxArtifactBytes))
	}
	return written, hex.EncodeToString(hasher.Sum(nil)), sniffer.buf, nil
}

func (v *Vault) streamCopyToBlob(srcPath, blobsDir, finalBlobPath string) (int64, string, []byte, error) {
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return 0, "", nil, fmt.Errorf("open source %q: %w", srcPath, err)
	}

	tmpFile, err := os.CreateTemp(blobsDir, ".tmp-*")
	if err != nil {
		_ = srcFile.Close()
		return 0, "", nil, fmt.Errorf("create temp blob in %q: %w", blobsDir, err)
	}
	tmpPath := tmpFile.Name()

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	sniffer := &prefixBuffer{limit: 512}
	limited := io.LimitReader(srcFile, v.maxArtifactBytes+1)

	written, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher, sniffer), limited)
	closeSrcErr := srcFile.Close()
	if copyErr != nil {
		_ = tmpFile.Close()
		return 0, "", nil, fmt.Errorf("stream copy %q: %w", srcPath, copyErr)
	}
	if closeSrcErr != nil {
		_ = tmpFile.Close()
		return 0, "", nil, fmt.Errorf("close source %q: %w", srcPath, closeSrcErr)
	}

	if written > v.maxArtifactBytes {
		_ = tmpFile.Close()
		return 0, "", nil, domain.NewValidationError("path", "file_too_large", fmt.Sprintf("file %q exceeds max_artifact_bytes (%d)", srcPath, v.maxArtifactBytes))
	}

	if err := tmpFile.Chmod(defaultFilePerm); err != nil {
		_ = tmpFile.Close()
		return 0, "", nil, fmt.Errorf("chmod temp blob %q: %w", tmpPath, err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return 0, "", nil, fmt.Errorf("sync temp blob %q: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		return 0, "", nil, fmt.Errorf("close temp blob %q: %w", tmpPath, err)
	}

	if err := renameWithRetry(tmpPath, finalBlobPath); err != nil {
		return 0, "", nil, fmt.Errorf("rename blob %q -> %q: %w", tmpPath, finalBlobPath, err)
	}

	cleanup = false
	return written, hex.EncodeToString(hasher.Sum(nil)), sniffer.buf, nil
}

// On failure, the caller may discard the blob only if no manifest record
// can reference it. A failed sync or close can follow a successful write.
func (v *Vault) appendManifest(manifestPath string, meta manifestEntry) (safeToRemove bool, err error) {
	line, err := json.Marshal(meta)
	if err != nil {
		return true, fmt.Errorf("marshal artifact metadata: %w", err)
	}
	line = append(line, '\n')
	if len(line) > maxManifestLine {
		return true, domain.NewValidationError("items", "metadata_too_large", "artifact metadata exceeds the manifest line limit")
	}

	v.manifestMu.Lock()
	defer v.manifestMu.Unlock()

	f, err := os.OpenFile(manifestPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, defaultFilePerm)
	if err != nil {
		return true, fmt.Errorf("open manifest %q: %w", manifestPath, err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return true, err
	}
	if end > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], end-1); err != nil {
			return true, err
		}
		if last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	if _, err = f.Write(line); err == nil {
		err = f.Sync()
	}
	if err != nil {
		rollback := f.Truncate(end)
		return rollback == nil, errors.Join(err, rollback)
	}
	return false, nil
}

type prefixBuffer struct {
	limit int
	buf   []byte
}

func (p *prefixBuffer) Write(b []byte) (int, error) {
	if remaining := p.limit - len(p.buf); remaining > 0 {
		n := len(b)
		if n > remaining {
			n = remaining
		}
		p.buf = append(p.buf, b[:n]...)
	}
	return len(b), nil
}

func generateArtifactID(now time.Time) (string, error) {
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("art_%s_%s", now.UTC().Format("20060102T150405Z"), hex.EncodeToString(rnd[:])), nil
}

func sanitizeFilename(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == ".." {
		return "artifact"
	}

	var b strings.Builder
	b.Grow(len(base))
	for _, r := range base {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}

	safe := strings.Trim(b.String(), ". ")
	if safe == "" {
		return "artifact"
	}

	if len(safe) > maxSafeNameLen {
		ext := filepath.Ext(safe)
		if len(ext) > 20 || len(ext) >= len(safe) {
			safe = safe[:maxSafeNameLen]
		} else {
			stemLen := maxSafeNameLen - len(ext)
			safe = strings.TrimRight(safe[:stemLen], ". ") + ext
		}
		if safe == "" {
			return "artifact"
		}
	}
	return safe
}

func detectMimeType(filename string, sniff []byte) string {
	ext := strings.ToLower(filepath.Ext(filename))

	// Prefer explicit extension mapping for formats where http.DetectContentType
	// returns generic text/plain or application/octet-stream.
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".svg":
		return "image/svg+xml"
	case ".html", ".htm":
		return "text/html"
	case ".json", ".jsonl":
		return "application/json"
	case ".md", ".markdown":
		return "text/markdown"
	case ".csv":
		return "text/csv"
	case ".xml":
		return "application/xml"
	case ".pdf":
		return "application/pdf"
	case ".zip":
		return "application/zip"
	case ".gz", ".tgz":
		return "application/gzip"
	case ".tar":
		return "application/x-tar"
	case ".log", ".txt", ".py", ".sh", ".bash", ".ps1", ".go", ".js", ".ts", ".sql", ".yaml", ".yml":
		return "text/plain"
	}

	if len(sniff) > 0 {
		detected := http.DetectContentType(sniff)
		if mediaType, _, err := mime.ParseMediaType(detected); err == nil && mediaType != "" {
			if mediaType != "application/octet-stream" {
				return mediaType
			}
		}
	}

	if ext != "" {
		if byExt := mime.TypeByExtension(ext); byExt != "" {
			if mediaType, _, err := mime.ParseMediaType(byExt); err == nil && mediaType != "" {
				return mediaType
			}
		}
	}

	if len(sniff) > 0 {
		if mediaType, _, err := mime.ParseMediaType(http.DetectContentType(sniff)); err == nil && mediaType != "" {
			return mediaType
		}
	}
	return "application/octet-stream"
}

func detectKind(filename, mimeType string) domain.ArtifactKind {
	ext := strings.ToLower(filepath.Ext(filename))
	lowerName := strings.ToLower(filename)

	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp":
		return domain.ArtifactKindScreenshot
	case ".py", ".sh", ".bash", ".zsh", ".ps1", ".bat", ".cmd", ".js", ".mjs", ".cjs", ".ts", ".rb", ".pl", ".go", ".sql":
		return domain.ArtifactKindScript
	case ".log", ".out", ".err", ".trace":
		return domain.ArtifactKindLog
	case ".md", ".markdown", ".html", ".htm", ".json", ".jsonl", ".xml", ".csv", ".tsv", ".pdf":
		return domain.ArtifactKindReport
	case ".zip", ".tar", ".gz", ".tgz", ".bz2", ".xz", ".7z", ".rar", ".zst":
		return domain.ArtifactKindArchive
	case ".txt":
		if strings.Contains(lowerName, "log") {
			return domain.ArtifactKindLog
		}
		return domain.ArtifactKindReport
	}

	switch {
	case strings.HasPrefix(mimeType, "image/") && mimeType != "image/svg+xml":
		return domain.ArtifactKindScreenshot
	case mimeType == "application/zip" || mimeType == "application/gzip" || mimeType == "application/x-tar":
		return domain.ArtifactKindArchive
	case mimeType == "text/html" || mimeType == "application/json" || mimeType == "application/pdf":
		return domain.ArtifactKindReport
	default:
		return domain.ArtifactKindOther
	}
}

func hasGitSegment(relPath string) bool {
	if relPath == "" || relPath == "." {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(relPath), "/") {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}

func normalizeComparePath(p string) string {
	cleaned := filepath.Clean(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

func isWithinDir(base, target string) bool {
	baseNorm := normalizeComparePath(base)
	targetNorm := normalizeComparePath(target)
	rel, err := filepath.Rel(baseNorm, targetNorm)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func relWithinDir(base, target string) (string, error) {
	if !isWithinDir(base, target) {
		return "", fmt.Errorf("path %q is outside %q", target, base)
	}
	rel, err := filepath.Rel(base, target)
	if err == nil {
		return rel, nil
	}
	// On Windows, drive letter casing may differ between base and target.
	return filepath.Rel(normalizeComparePath(base), normalizeComparePath(target))
}

func renameWithRetry(src, dst string) error {
	backoffs := []time.Duration{
		15 * time.Millisecond,
		35 * time.Millisecond,
	}
	var lastErr error
	for attempt := 0; attempt < maxRenameAttempts; attempt++ {
		if err := os.Rename(src, dst); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if attempt < maxRenameAttempts-1 {
			time.Sleep(backoffs[attempt])
		}
	}
	return lastErr
}
