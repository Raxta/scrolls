package fsrepo

import (
	"encoding/json"
	"path"
	"strings"
	"unicode/utf8"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

const (
	DocBatchStaged    = "staged"
	DocBatchCanceled  = "canceled"
	DocBatchPublished = "published"
)

type DocProposalInfo struct {
	UID               string `json:"uid"`
	ExpectedRevision  string `json:"expected_revision"`
	BodySHA256        string `json:"body_sha256"`
	ProposalRevision  string `json:"proposal_revision"`
	ExpectedVersionID string `json:"expected_version_id,omitempty"`
	DocRestoreSource
}

type DocProposal struct {
	DocProposalInfo
	Body             string `json:"body"`
	PreviousRevision string `json:"previous_revision,omitempty"`
}

// Include the predecessor so a correction from A to B and back to A cannot
// revive an old plan. Keep the same body normalization as ReplaceDocBody.
func NewDocProposal(uid, base, body, previous string) DocProposal {
	body = strings.Trim(markdown.NormalizeLF(body), "\n")
	hash := markdown.ComputeRevision([]byte(body))
	revision := markdown.ComputeRevision([]byte(strings.Join([]string{uid, base, hash, previous}, "\x00")))
	return DocProposal{
		DocProposalInfo: DocProposalInfo{UID: uid, ExpectedRevision: base, BodySHA256: hash, ProposalRevision: revision},
		Body:            body, PreviousRevision: previous,
	}
}

func NewDocRestoreProposal(uid, base, body, expectedVersionID string, source DocRestoreSource) DocProposal {
	p := NewDocProposal(uid, base, body, "")
	p.ExpectedVersionID, p.DocRestoreSource = expectedVersionID, source
	p.ProposalRevision = markdown.ComputeRevision([]byte(strings.Join([]string{
		p.ProposalRevision, expectedVersionID, source.SourceVersionID, source.SourceOperationID,
	}, "\x00")))
	return p
}

// One atomic file commits the entire chunk. Cancellation replaces it with
// the ID and last staged revision so even a delayed retry cannot reopen it.
type DocBatch struct {
	Project          string        `json:"project"`
	BatchID          string        `json:"batch_id"`
	Status           string        `json:"status"`
	Revision         string        `json:"revision,omitempty"`
	CanceledRevision string        `json:"canceled_revision,omitempty"`
	Docs             []DocProposal `json:"docs"`
	OperationID      string        `json:"-"`
}

// Publication is committed by the audit receipt, never by a second write to
// the proposal file. Read it even when the SQLite mirror is unavailable.
func (r *Repository) DocPublicationReceipt(project, batchID, operationID string) (*domain.AuditEvent, error) {
	uid, err := domain.NewEntityUID(project, domain.EntityTypeProject, project)
	if err != nil {
		return nil, err
	}
	var found *domain.AuditEvent
	_, err = r.hasAuditEvent(func(ev domain.AuditEvent) bool {
		if ev.Action != string(domain.ActionPublishDocBatch) || ev.EntityUID != uid.String() {
			return false
		}
		if batchID != "" && ev.Details["batch_id"] == batchID || operationID != "" && ev.Details["operation_id"] == operationID {
			found = &ev
			return true
		}
		return false
	})
	return found, err
}

func docBatchPath(project, id string) (string, error) {
	if err := domain.ValidateProjectSlug(project); err != nil {
		return "", err
	}
	if id == "" || len(id) > 128 || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return "", domain.NewValidationError("batch_id", "invalid_batch_id", "use 1 to 128 UTF-8 bytes without surrounding whitespace")
	}
	// The caller's key is opaque. Never interpret it as a path.
	return path.Join(DirProposals, project, markdown.ComputeRevision([]byte(id))+".json"), nil
}

func (b DocBatch) checksum() (string, error) {
	b.Revision = ""
	data, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	return markdown.ComputeRevision(data), nil
}

func (r *Repository) ReadDocBatch(project, id string) (*DocBatch, error) {
	rel, err := docBatchPath(project, id)
	if err != nil {
		return nil, err
	}
	receipt, err := r.DocPublicationReceipt(project, id, "")
	if err != nil {
		return nil, err
	}
	data, err := r.ReadFile(rel)
	if err != nil {
		if receipt != nil {
			return nil, domain.NewPreconditionFailedError("batch_published", map[string]any{"operation_id": receipt.Details["operation_id"]}, "use a new batch_id")
		}
		return nil, err
	}
	invalid := domain.NewValidationError("batch_id", "invalid_doc_batch", "check the saved document batch before continuing")
	var batch DocBatch
	if err := json.Unmarshal(data, &batch); err != nil || batch.Project != project || batch.BatchID != id {
		return nil, invalid
	}
	sum, err := batch.checksum()
	if err != nil || sum != batch.Revision {
		return nil, invalid
	}
	switch batch.Status {
	case DocBatchCanceled:
		if len(batch.Docs) != 0 || batch.CanceledRevision == "" {
			return nil, invalid
		}
	case DocBatchStaged:
		if len(batch.Docs) == 0 || batch.CanceledRevision != "" {
			return nil, invalid
		}
	default:
		return nil, invalid
	}
	last := ""
	for _, doc := range batch.Docs {
		uid, err := domain.ParseEntityUID(doc.UID)
		if err != nil || uid.Project != project || uid.Type != domain.EntityTypeDoc || doc.UID <= last {
			return nil, invalid
		}
		if doc.SourceVersionID != "" {
			if doc.ExpectedVersionID == "" || doc.SourceOperationID != batch.Docs[0].SourceOperationID ||
				doc.SourceOperationID == "" && len(batch.Docs) != 1 ||
				doc != NewDocRestoreProposal(doc.UID, doc.ExpectedRevision, doc.Body, doc.ExpectedVersionID, doc.DocRestoreSource) {
				return nil, invalid
			}
		} else if batch.Docs[0].SourceVersionID != "" || doc != NewDocProposal(doc.UID, doc.ExpectedRevision, doc.Body, doc.PreviousRevision) {
			return nil, invalid
		}
		last = doc.UID
	}
	if receipt != nil {
		batch.OperationID, _ = receipt.Details["operation_id"].(string)
		if batch.Status != DocBatchStaged || batch.OperationID == "" || batch.Revision != receipt.Details["batch_revision"] {
			return nil, invalid
		}
		batch.Status = DocBatchPublished
	}
	return &batch, nil
}

// SaveDocBatch requires the project lock from the initial read through this write.
func (r *Repository) SaveDocBatch(batch *DocBatch, dryRun bool) error {
	rel, err := docBatchPath(batch.Project, batch.BatchID)
	if err != nil {
		return err
	}
	sum, err := batch.checksum()
	if err != nil {
		return err
	}
	if sum == batch.Revision {
		return nil
	}
	if dryRun {
		batch.Revision = sum
		return nil
	}
	next := *batch
	next.Revision = sum
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	abs, err := r.ResolvePath(rel)
	if err != nil {
		return err
	}
	if err := AtomicWriteFile(abs, data, 0o600); err != nil {
		return err
	}
	batch.Revision = sum
	return nil
}
