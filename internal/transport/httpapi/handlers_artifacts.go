package httpapi

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"scrolls/internal/domain"
)

const (
	// artifactCSP enforces strict browser sandboxing to prevent Stored XSS when viewing artifacts.
	artifactCSP = "default-src 'none'; img-src 'self'; sandbox"
)

func (rt *Router) handleGetArtifact(w http.ResponseWriter, r *http.Request) {
	artifactID := strings.TrimSpace(r.PathValue("artifact_id"))
	if artifactID == "" {
		rt.writeError(w, domain.NewValidationError("artifact_id", "empty", "artifact_id must not be empty"))
		return
	}

	meta, err := rt.svc.GetArtifactByID(r.Context(), artifactID)
	if err != nil {
		rt.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (rt *Router) handleGetArtifactContent(w http.ResponseWriter, r *http.Request) {
	artifactID := strings.TrimSpace(r.PathValue("artifact_id"))
	if artifactID == "" {
		rt.writeError(w, domain.NewValidationError("artifact_id", "empty", "artifact_id must not be empty"))
		return
	}

	meta, err := rt.svc.GetArtifactByID(r.Context(), artifactID)
	if err != nil {
		rt.writeError(w, err)
		return
	}

	blobAbsPath, err := rt.svc.ResolveArtifactBlobPath(meta.BlobPath)
	if err != nil {
		rt.writeError(w, err)
		return
	}

	f, err := os.Open(blobAbsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			rt.writeError(w, domain.NewNotFoundError(artifactID, fmt.Sprintf("artifact blob for %q not found on disk", artifactID)))
			return
		}
		rt.writeError(w, err)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		rt.writeError(w, err)
		return
	}
	if info.IsDir() {
		rt.writeError(w, domain.NewNotFoundError(artifactID, fmt.Sprintf("artifact blob for %q is a directory", artifactID)))
		return
	}

	forceDownload := isTruthyQuery(r.URL.Query().Get("download"))
	contentType, dispositionType := classifyArtifactResponse(meta.Filename, meta.MimeType, forceDownload)

	safeFilename := sanitizeDispositionFilename(meta.Filename)
	disposition := mime.FormatMediaType(dispositionType, map[string]string{
		"filename": safeFilename,
	})
	if disposition == "" {
		disposition = dispositionType
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Content-Security-Policy", artifactCSP)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-transform")
	if meta.SHA256 != "" {
		w.Header().Set("ETag", `"`+meta.SHA256+`"`)
	}

	http.ServeContent(w, r, safeFilename, info.ModTime(), f)
}

// classifyArtifactResponse determines the safe Content-Type and Content-Disposition
// ("inline" vs "attachment") for an artifact.
//
// Only explicitly allowlisted static image formats (image/png, image/jpeg, image/webp, image/gif)
// and text/plain are served inline (unless forceDownload is true or the file extension is
// potentially active such as .html, .htm, .svg, .xhtml, .xml). All other files are served
// strictly as attachment to eliminate Stored XSS risks.
func classifyArtifactResponse(filename, rawMime string, forceDownload bool) (contentType, disposition string) {
	mediaType := normalizeMediaType(rawMime)
	ext := strings.ToLower(filepath.Ext(filename))

	// Never serve active/scriptable extensions inline regardless of recorded MIME type.
	if isActiveOrDangerousExtension(ext) {
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}
		return mediaType, "attachment"
	}

	switch mediaType {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		if forceDownload {
			return mediaType, "attachment"
		}
		return mediaType, "inline"
	case "text/plain":
		if forceDownload {
			return "text/plain; charset=utf-8", "attachment"
		}
		return "text/plain; charset=utf-8", "inline"
	default:
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}
		return mediaType, "attachment"
	}
}

func normalizeMediaType(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(mediaType))
}

func isActiveOrDangerousExtension(ext string) bool {
	switch ext {
	case ".html", ".htm", ".xhtml", ".svg", ".svgz", ".xml", ".mhtml", ".swf", ".js", ".mjs", ".cjs":
		return true
	default:
		return false
	}
}

func sanitizeDispositionFilename(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' || r == '/' {
			return '_'
		}
		return r
	}, base)
	if base == "" || base == "." || base == ".." {
		return "artifact"
	}
	return base
}

func isTruthyQuery(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}
