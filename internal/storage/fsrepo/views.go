package fsrepo

import (
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

// View stores either the ordered membership or the conditions used at read time.
type View struct {
	ViewID string      `yaml:"view_id" json:"view_id"`
	Kind   string      `yaml:"kind" json:"kind"`
	Filter *ViewFilter `yaml:"filter,omitempty" json:"filter,omitempty"`
	UIDs   []string    `yaml:"uids,omitempty" json:"uids,omitempty"`
}

type ViewFilter struct {
	Type            domain.EntityType `yaml:"type,omitempty" json:"type,omitempty"`
	Status          string            `yaml:"status,omitempty" json:"status,omitempty"`
	Tag             string            `yaml:"tag,omitempty" json:"tag,omitempty"`
	RelSourcePrefix string            `yaml:"rel_source_prefix,omitempty" json:"rel_source_prefix,omitempty"`
	OwnerUID        string            `yaml:"owner_uid,omitempty" json:"owner_uid,omitempty"`
	SourceUID       string            `yaml:"source_uid,omitempty" json:"source_uid,omitempty"`
}

func (v View) URI(project string) string {
	return "scrolls://projects/" + project + "/views/" + v.ViewID
}

func validateViews(views []View) error {
	ids := make(map[string]bool)
	for _, v := range views {
		addr, err := markdown.ParseScrollsURI(v.URI("p"))
		if err != nil || addr.ViewID != v.ViewID || ids[v.ViewID] || strings.TrimSpace(v.Kind) == "" {
			return domain.NewValidationError("views", "invalid_view", "expected a unique view_id and a collection kind")
		}
		ids[v.ViewID] = true
		if (v.Filter == nil) == (len(v.UIDs) == 0) {
			return domain.NewValidationError("views", "invalid_membership", "specify either a filter or an ordered list of UIDs")
		}
		seen := make(map[string]bool)
		for _, uid := range v.UIDs {
			if _, err := domain.ParseEntityUID(uid); err != nil {
				return err
			}
			if seen[uid] {
				return domain.NewValidationError("uids", "duplicate_uid", "view contains a duplicate UID")
			}
			seen[uid] = true
		}
		if f := v.Filter; f != nil {
			if f.Type != "" && !f.Type.IsValid() {
				return domain.NewValidationError("filter", "invalid_type", "unknown view member type")
			}
			for _, uid := range []string{f.OwnerUID, f.SourceUID} {
				if uid != "" {
					if _, err := domain.ParseEntityUID(uid); err != nil {
						return err
					}
				}
			}
			if (f.RelSourcePrefix != "" || f.OwnerUID != "") && f.Type != "" && f.Type != domain.EntityTypeArtifact {
				return domain.NewValidationError("filter", "invalid_type", "rel_source_prefix and owner_uid select artifacts")
			}
		}
	}
	return nil
}
