package fsrepo

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

const (
	DirIndex          = "_index"
	DirAudit          = "_audit"
	DirArtifacts      = "_artifacts"
	DirProposals      = "_proposals"
	DirProjects       = "projects"
	FileGitIgnore     = ".gitignore"
	FileGitAttributes = ".gitattributes"
)

var (
	requiredGitIgnoreLines = []string{
		"_index/",
		"_artifacts/",
		DirProposals + "/",
	}
	requiredGitAttributesLines = []string{
		"*.md text eol=lf",
		"*.jsonl text eol=lf",
		"aliases.yaml text eol=lf",
		"projects/*/_versions/** -text",
	}
)

// Repository manages canonical Markdown files, directory initialization, path traversal
// protection, and SEQ counters under a Scrolls --data-dir.
type Repository struct {
	rootAbs string

	rootMu   sync.RWMutex
	rootReal string

	counters *SeqCounters
}

// New creates a Repository bound to dataDir without modifying disk.
// Call Init() to create system directories, Git config files, and initialize SEQ counters.
func New(dataDir string) (*Repository, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, domain.NewValidationError("data_dir", "empty", "data_dir must not be empty")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve absolute data_dir %q: %w", dataDir, err)
	}
	abs = filepath.Clean(abs)

	repo := &Repository{
		rootAbs:  abs,
		counters: NewSeqCounters(),
	}
	if realRoot, err := filepath.EvalSymlinks(abs); err == nil {
		repo.rootReal = filepath.Clean(realRoot)
	}
	return repo, nil
}

// DataDir returns the absolute path of the configured --data-dir.
func (r *Repository) DataDir() string {
	return r.rootAbs
}

// IndexDir returns the absolute path to <data-dir>/_index.
func (r *Repository) IndexDir() string {
	return filepath.Join(r.rootAbs, DirIndex)
}

// AuditDir returns the absolute path to <data-dir>/_audit.
func (r *Repository) AuditDir() string {
	return filepath.Join(r.rootAbs, DirAudit)
}

// ArtifactsDir returns the absolute path to <data-dir>/_artifacts.
func (r *Repository) ArtifactsDir() string {
	return filepath.Join(r.rootAbs, DirArtifacts)
}

// ProjectsDir returns the absolute path to <data-dir>/projects.
func (r *Repository) ProjectsDir() string {
	return filepath.Join(r.rootAbs, DirProjects)
}

// Init initializes the --data-dir layout (_index/, _audit/, _artifacts/, projects/),
// ensures .gitignore and .gitattributes contain the required rules (with LF line endings),
// and scans existing projects to initialize SEQ counters.
func (r *Repository) Init() error {
	dirs := []string{
		r.rootAbs,
		r.IndexDir(),
		r.AuditDir(),
		r.ArtifactsDir(),
		r.ProjectsDir(),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, defaultDirPerm); err != nil {
			return fmt.Errorf("create directory %q: %w", dir, err)
		}
	}

	realRoot, err := filepath.EvalSymlinks(r.rootAbs)
	if err != nil {
		return fmt.Errorf("resolve canonical data_dir %q: %w", r.rootAbs, err)
	}
	r.rootMu.Lock()
	r.rootReal = filepath.Clean(realRoot)
	r.rootMu.Unlock()

	if err := r.ensureConfigFile(FileGitIgnore, requiredGitIgnoreLines); err != nil {
		return err
	}
	if err := r.ensureConfigFile(FileGitAttributes, requiredGitAttributesLines); err != nil {
		return err
	}

	return r.InitCounters()
}

// InitCounters restores ticket, epic and ADR counters from project directories.
func (r *Repository) InitCounters() error {
	return r.counters.ScanAll(r.ProjectsDir())
}

// ScanProjectCounters refreshes the counters for a single project from disk.
func (r *Repository) ScanProjectCounters(projectID string) error {
	if err := domain.ValidateProjectSlug(projectID); err != nil {
		return err
	}
	return r.counters.ScanProject(r.ProjectsDir(), projectID)
}

// NextTicketID allocates the next ticket ID for projectID (e.g. "SCROLLS-001").
func (r *Repository) NextTicketID(projectID, prefix string) (string, error) {
	return r.counters.NextTicketID(projectID, prefix)
}

// NextEpicSeq allocates the next epic sequence number for projectID.
func (r *Repository) NextEpicSeq(projectID string) int {
	return r.counters.NextEpicSeq(projectID)
}

// NextEpicID allocates the next epic ID for projectID (e.g. "EPIC-001").
func (r *Repository) NextEpicID(projectID string) (string, error) {
	return r.counters.NextEpicID(projectID)
}

// NextADRID allocates the next ADR ID for projectID (e.g. "ADR-001").
func (r *Repository) NextADRID(projectID string) (string, error) {
	return r.counters.NextADRID(projectID)
}

// CurrentTicketSeq returns the current max ticket sequence number for projectID.
func (r *Repository) CurrentTicketSeq(projectID string) int {
	return r.counters.CurrentTicketSeq(projectID)
}

// CurrentEpicSeq returns the current max epic sequence number for projectID.
func (r *Repository) CurrentEpicSeq(projectID string) int {
	return r.counters.CurrentEpicSeq(projectID)
}

// CurrentADRSeq returns the current max ADR sequence number for projectID.
func (r *Repository) CurrentADRSeq(projectID string) int {
	return r.counters.CurrentADRSeq(projectID)
}

// ResolvePath validates relPath against path traversal, absolute paths, and symlink escapes,
// returning the safe absolute filesystem path inside --data-dir.
func (r *Repository) ResolvePath(relPath string) (string, error) {
	if relPath == "" {
		return "", domain.NewValidationError("path", "empty", "path must not be empty")
	}
	if strings.ContainsRune(relPath, '\x00') {
		return "", domain.NewValidationError("path", "null_byte", "path must not contain NUL bytes")
	}
	// filepath.VolumeName does not recognize Windows drive letters on Unix.
	hasDrive := len(relPath) >= 2 && relPath[1] == ':' &&
		(('A' <= relPath[0] && relPath[0] <= 'Z') || ('a' <= relPath[0] && relPath[0] <= 'z'))
	if hasDrive || filepath.IsAbs(relPath) || filepath.VolumeName(relPath) != "" ||
		strings.HasPrefix(relPath, "/") || strings.HasPrefix(relPath, `\`) {
		return "", domain.NewValidationError("path", "absolute_path_not_allowed", fmt.Sprintf("absolute path %q is not allowed", relPath))
	}

	// Reject any ".." segment before cleaning so inputs like "a/../b" are also blocked.
	rawSegments := strings.FieldsFunc(relPath, func(ch rune) bool {
		return ch == '/' || ch == '\\'
	})
	for _, seg := range rawSegments {
		if seg == ".." {
			return "", domain.NewValidationError("path", "path_traversal", fmt.Sprintf("path %q must not contain '..' segments", relPath))
		}
	}

	normalized := strings.ReplaceAll(relPath, `\`, "/")
	cleaned := path.Clean(normalized)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", domain.NewValidationError("path", "path_traversal", fmt.Sprintf("path %q escapes data directory", relPath))
	}

	candidate := filepath.Join(r.rootAbs, filepath.FromSlash(cleaned))
	if !isWithinDir(r.rootAbs, candidate) {
		return "", domain.NewValidationError("path", "path_traversal", fmt.Sprintf("path %q escapes data directory", relPath))
	}

	if err := r.verifyNoSymlinkEscape(candidate); err != nil {
		return "", err
	}

	return candidate, nil
}

// RelativePath converts an absolute path inside --data-dir into a slash-normalized relative path,
// rejecting paths outside --data-dir with VALIDATION_ERROR.
func (r *Repository) RelativePath(absPath string) (string, error) {
	cleanAbs, err := filepath.Abs(absPath)
	if err != nil {
		return "", domain.NewValidationError("path", "invalid_path", fmt.Sprintf("invalid path %q: %v", absPath, err))
	}
	cleanAbs = filepath.Clean(cleanAbs)
	if !isWithinDir(r.rootAbs, cleanAbs) {
		return "", domain.NewValidationError("path", "path_traversal", fmt.Sprintf("path %q is outside data directory", absPath))
	}
	if err := r.verifyNoSymlinkEscape(cleanAbs); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(r.rootAbs, cleanAbs)
	if err != nil {
		return "", domain.NewValidationError("path", "path_traversal", fmt.Sprintf("path %q is outside data directory", absPath))
	}
	return filepath.ToSlash(rel), nil
}

// EntityRelPath returns the canonical slash-separated relative path inside --data-dir
// for a validated EntityUID.
func EntityRelPath(uid domain.EntityUID) (string, error) {
	if _, err := domain.NewEntityUID(uid.Project, uid.Type, uid.LocalID); err != nil {
		return "", err
	}
	switch uid.Type {
	case domain.EntityTypeProject:
		return path.Join(DirProjects, uid.Project, "project.md"), nil
	case domain.EntityTypeTicket:
		return path.Join(DirProjects, uid.Project, "tickets", uid.LocalID+".md"), nil
	case domain.EntityTypeEpic:
		return path.Join(DirProjects, uid.Project, "epics", uid.LocalID+".md"), nil
	case domain.EntityTypeADR:
		return path.Join(DirProjects, uid.Project, "adr", uid.LocalID+".md"), nil
	case domain.EntityTypeDoc:
		return path.Join(DirProjects, uid.Project, uid.LocalID+".md"), nil
	default:
		return "", domain.NewValidationError("type", "invalid_entity_type", fmt.Sprintf("unsupported entity type %q", uid.Type))
	}
}

// EntityAbsPath validates uid and resolves its safe absolute path inside --data-dir.
func (r *Repository) EntityAbsPath(uid domain.EntityUID) (string, error) {
	rel, err := EntityRelPath(uid)
	if err != nil {
		return "", err
	}
	return r.ResolvePath(rel)
}

// EnsureProjectDirs creates the directory structure for a project (tickets/, epics/, adr/, docs/).
func (r *Repository) EnsureProjectDirs(projectID string) error {
	if err := domain.ValidateProjectSlug(projectID); err != nil {
		return err
	}
	subdirs := []string{
		path.Join(DirProjects, projectID),
		path.Join(DirProjects, projectID, "tickets"),
		path.Join(DirProjects, projectID, "epics"),
		path.Join(DirProjects, projectID, "adr"),
		path.Join(DirProjects, projectID, "docs"),
	}
	for _, rel := range subdirs {
		abs, err := r.ResolvePath(rel)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(abs, defaultDirPerm); err != nil {
			return fmt.Errorf("create project directory %q: %w", rel, err)
		}
	}
	return nil
}

// ReadFile reads a file by relative path inside --data-dir.
// Returns VALIDATION_ERROR on unsafe paths and NOT_FOUND if the file does not exist.
func (r *Repository) ReadFile(relPath string) ([]byte, error) {
	absPath, err := r.ResolvePath(relPath)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, domain.NewNotFoundError(relPath, fmt.Sprintf("file %q not found", relPath))
		}
		return nil, fmt.Errorf("read file %q: %w", relPath, err)
	}
	return data, nil
}

// WriteFileAtomic atomically writes data to relPath inside --data-dir.
func (r *Repository) WriteFileAtomic(relPath string, data []byte) error {
	absPath, err := r.ResolvePath(relPath)
	if err != nil {
		return err
	}
	return AtomicWriteFile(absPath, data, defaultFilePerm)
}

// Exists reports whether relPath exists inside --data-dir.
func (r *Repository) Exists(relPath string) (bool, error) {
	absPath, err := r.ResolvePath(relPath)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(absPath)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("stat file %q: %w", relPath, err)
}

// ReadProject reads and parses projects/<projectID>/project.md.
func (r *Repository) ReadProject(projectID string) (*domain.Project, []byte, error) {
	uid, err := domain.NewEntityUID(projectID, domain.EntityTypeProject, projectID)
	if err != nil {
		return nil, nil, err
	}
	rel, err := EntityRelPath(uid)
	if err != nil {
		return nil, nil, err
	}
	data, err := r.ReadFile(rel)
	if err != nil {
		return nil, nil, err
	}
	proj, err := markdown.ParseProject(data)
	if err != nil {
		return nil, nil, err
	}
	return proj, data, nil
}

// WriteProject formats and atomically writes projects/<projectID>/project.md.
// Returns the new SHA-256 revision and slash-normalized relative path.
func (r *Repository) WriteProject(p *domain.Project) (string, string, error) {
	if p == nil {
		return "", "", domain.NewValidationError("project", "nil", "project must not be nil")
	}
	data, err := markdown.FormatProject(p)
	if err != nil {
		return "", "", err
	}
	if err := r.EnsureProjectDirs(p.ID); err != nil {
		return "", "", err
	}
	rel, err := EntityRelPath(p.UID())
	if err != nil {
		return "", "", err
	}
	if err := r.WriteFileAtomic(rel, data); err != nil {
		return "", "", err
	}
	rev := markdown.ComputeRevision(data)
	p.Revision = rev
	return rev, rel, nil
}

// ReadTicket reads and parses projects/<projectID>/tickets/<ticketID>.md.
func (r *Repository) ReadTicket(projectID, ticketID string) (*domain.Ticket, []byte, error) {
	uid, err := domain.NewEntityUID(projectID, domain.EntityTypeTicket, ticketID)
	if err != nil {
		return nil, nil, err
	}
	rel, err := EntityRelPath(uid)
	if err != nil {
		return nil, nil, err
	}
	data, err := r.ReadFile(rel)
	if err != nil {
		return nil, nil, err
	}
	ticket, err := markdown.ParseTicket(data)
	if err != nil {
		return nil, nil, err
	}
	if ticket.UID() != uid {
		return nil, nil, domain.NewValidationError("id", "id_path_mismatch", fmt.Sprintf("ticket %q does not match path %q", ticket.UID(), rel))
	}
	return ticket, data, nil
}

// WriteTicket formats and atomically writes projects/<projectID>/tickets/<ticketID>.md.
// Returns the new SHA-256 revision and slash-normalized relative path.
func (r *Repository) WriteTicket(t *domain.Ticket) (string, string, error) {
	if t == nil {
		return "", "", domain.NewValidationError("ticket", "nil", "ticket must not be nil")
	}
	data, err := markdown.FormatTicket(t)
	if err != nil {
		return "", "", err
	}
	rel, err := EntityRelPath(t.UID())
	if err != nil {
		return "", "", err
	}
	if err := r.WriteFileAtomic(rel, data); err != nil {
		return "", "", err
	}
	r.counters.ObserveTicketID(t.Project, t.ID)
	rev := markdown.ComputeRevision(data)
	t.Revision = rev
	return rev, rel, nil
}

// ReadEpic returns the parsed epic and the original file bytes.
func (r *Repository) ReadEpic(projectID, epicID string) (*domain.Epic, []byte, error) {
	uid := domain.EntityUID{Project: projectID, Type: domain.EntityTypeEpic, LocalID: epicID}
	rel, err := EntityRelPath(uid)
	if err != nil {
		return nil, nil, err
	}
	data, err := r.ReadFile(rel)
	if err != nil {
		return nil, nil, err
	}
	epic, err := markdown.ParseEpic(data)
	if err != nil {
		return nil, nil, err
	}
	if epic.UID() != uid {
		return nil, nil, domain.NewValidationError("id", "id_path_mismatch", fmt.Sprintf("epic %q does not match path %q", epic.UID(), rel))
	}
	return epic, data, nil
}

// WriteEpic atomically writes the epic and returns its revision and relative path.
func (r *Repository) WriteEpic(e *domain.Epic) (string, string, error) {
	data, err := markdown.FormatEpic(e)
	if err != nil {
		return "", "", err
	}
	rel, err := EntityRelPath(e.UID())
	if err != nil {
		return "", "", err
	}
	if err := r.WriteFileAtomic(rel, data); err != nil {
		return "", "", err
	}
	r.counters.ObserveEpicID(e.Project, e.ID)
	e.Revision = markdown.ComputeRevision(data)
	return e.Revision, rel, nil
}

// ReadADR reads and parses projects/<projectID>/adr/<adrID>.md.
func (r *Repository) ReadADR(projectID, adrID string) (*domain.ADR, []byte, error) {
	uid, err := domain.NewEntityUID(projectID, domain.EntityTypeADR, adrID)
	if err != nil {
		return nil, nil, err
	}
	rel, err := EntityRelPath(uid)
	if err != nil {
		return nil, nil, err
	}
	data, err := r.ReadFile(rel)
	if err != nil {
		return nil, nil, err
	}
	adr, err := markdown.ParseADR(data)
	if err != nil {
		return nil, nil, err
	}
	return adr, data, nil
}

// WriteADR formats and atomically writes projects/<projectID>/adr/<adrID>.md.
// Returns the new SHA-256 revision and slash-normalized relative path.
func (r *Repository) WriteADR(a *domain.ADR) (string, string, error) {
	if a == nil {
		return "", "", domain.NewValidationError("adr", "nil", "ADR must not be nil")
	}
	data, err := markdown.FormatADR(a)
	if err != nil {
		return "", "", err
	}
	rel, err := EntityRelPath(a.UID())
	if err != nil {
		return "", "", err
	}
	if err := r.WriteFileAtomic(rel, data); err != nil {
		return "", "", err
	}
	r.counters.ObserveADRID(a.Project, a.ID)
	rev := markdown.ComputeRevision(data)
	a.Revision = rev
	return rev, rel, nil
}

// ReadDoc reads and parses projects/<projectID>/<docID>.md.
func (r *Repository) ReadDoc(projectID, docID string) (*domain.Doc, []byte, error) {
	uid, err := domain.NewEntityUID(projectID, domain.EntityTypeDoc, docID)
	if err != nil {
		return nil, nil, err
	}
	rel, err := EntityRelPath(uid)
	if err != nil {
		return nil, nil, err
	}
	data, err := r.ReadFile(rel)
	if err != nil {
		return nil, nil, err
	}
	doc, err := markdown.ParseDoc(data)
	if err != nil {
		return nil, nil, err
	}
	return doc, data, nil
}

// WriteDoc formats and atomically writes projects/<projectID>/<docID>.md.
// Returns the new SHA-256 revision and slash-normalized relative path.
func (r *Repository) WriteDoc(d *domain.Doc) (string, string, error) {
	if d == nil {
		return "", "", domain.NewValidationError("doc", "nil", "doc must not be nil")
	}
	data, err := markdown.FormatDoc(d)
	if err != nil {
		return "", "", err
	}
	rel, err := EntityRelPath(d.UID())
	if err != nil {
		return "", "", err
	}
	if err := r.WriteFileAtomic(rel, data); err != nil {
		return "", "", err
	}
	rev := markdown.ComputeRevision(data)
	d.Revision = rev
	return rev, rel, nil
}

func (r *Repository) ensureConfigFile(relPath string, requiredLines []string) error {
	absPath, err := r.ResolvePath(relPath)
	if err != nil {
		return err
	}

	existingBytes, err := os.ReadFile(absPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %q: %w", relPath, err)
	}

	var existingLines []string
	present := make(map[string]bool)
	if len(existingBytes) > 0 {
		normalized := markdown.NormalizeLF(string(existingBytes))
		normalized = strings.TrimRight(normalized, "\n")
		if normalized != "" {
			existingLines = strings.Split(normalized, "\n")
			for _, line := range existingLines {
				present[strings.TrimSpace(line)] = true
			}
		}
	}

	changed := errors.Is(err, os.ErrNotExist)
	for _, req := range requiredLines {
		if !present[req] {
			existingLines = append(existingLines, req)
			present[req] = true
			changed = true
		}
	}

	if !changed {
		return nil
	}

	content := strings.Join(existingLines, "\n") + "\n"
	return AtomicWriteFile(absPath, []byte(content), defaultFilePerm)
}

func (r *Repository) canonicalRoot() (string, error) {
	r.rootMu.RLock()
	cached := r.rootReal
	r.rootMu.RUnlock()
	if cached != "" {
		return cached, nil
	}

	realRoot, err := filepath.EvalSymlinks(r.rootAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return r.rootAbs, nil
		}
		return "", err
	}
	realRoot = filepath.Clean(realRoot)
	r.rootMu.Lock()
	r.rootReal = realRoot
	r.rootMu.Unlock()
	return realRoot, nil
}

func (r *Repository) verifyNoSymlinkEscape(candidate string) error {
	rootReal, err := r.canonicalRoot()
	if err != nil {
		return domain.NewValidationError("path", "invalid_root", fmt.Sprintf("cannot resolve data directory: %v", err))
	}

	rel, err := filepath.Rel(r.rootAbs, candidate)
	if err != nil {
		return domain.NewValidationError("path", "path_traversal", fmt.Sprintf("path %q escapes data directory", candidate))
	}
	if rel == "." {
		return nil
	}

	parts := strings.Split(rel, string(filepath.Separator))
	// An internal link could redirect snapshots or proposals to another
	// project without leaving the data directory.
	history := len(parts) >= 3 && strings.EqualFold(parts[0], DirProjects) && strings.EqualFold(parts[2], DirDocVersions)
	proposals := strings.EqualFold(parts[0], DirProposals)
	cur := r.rootAbs
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Remaining components do not exist yet; all existing parents were verified safe.
				return nil
			}
			return domain.NewValidationError("path", "stat_failed", fmt.Sprintf("cannot inspect path component %q: %v", part, err))
		}
		// Windows junctions can have ModeIrregular instead of ModeSymlink.
		if history && !fi.IsDir() && !fi.Mode().IsRegular() {
			return domain.NewValidationError("path", "invalid_history_path", "history paths must contain only ordinary files and directories")
		}
		if proposals && !fi.IsDir() && !fi.Mode().IsRegular() {
			return domain.NewValidationError("path", "invalid_proposal_path", "proposal paths must contain only ordinary files and directories")
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return domain.NewValidationError("path", "symlink_escape", fmt.Sprintf("unresolvable or dangling symlink %q is not allowed", part))
			}
			if !isWithinDir(rootReal, filepath.Clean(resolved)) {
				return domain.NewValidationError("path", "symlink_escape", fmt.Sprintf("symlink %q points outside data directory", part))
			}
		}
	}

	// Final check on the fully resolved existing path.
	if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
		if !isWithinDir(rootReal, filepath.Clean(resolved)) {
			return domain.NewValidationError("path", "symlink_escape", fmt.Sprintf("resolved path %q escapes data directory", candidate))
		}
	}
	return nil
}

func isWithinDir(base, target string) bool {
	rel, err := filepath.Rel(base, target)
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
