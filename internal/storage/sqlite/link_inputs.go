package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

type linkInput struct {
	kind                   markdown.LinkKind
	relation               domain.LinkType
	section, raw, fragment string
	worklog, line, col     int
	lookup, key            string
}

func (rec *EntityRecord) prepareLinks(frontmatter string, sourcePath *string) error {
	rec.occurrences = make([]linkInput, 0)
	if frontmatter != "" {
		// YAML nodes preserve the position of each item, including repeated IDs
		// and flow-style lists. The typed codec has already checked the fields.
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(frontmatter), &doc); err != nil {
			return fmt.Errorf("locate frontmatter links: %w", err)
		}
		fields := doc.Content[0].Content
		for i := 0; i+1 < len(fields); i += 2 {
			name, value := fields[i].Value, fields[i+1]
			var typ domain.EntityType
			var relation domain.LinkType
			switch name {
			case "depends_on":
				typ, relation = rec.Type, domain.LinkTypeDependsOn
			case "epic_id":
				typ, relation = domain.EntityTypeEpic, domain.LinkTypeBelongsToEpic
			case "related_docs":
				typ, relation = domain.EntityTypeDoc, domain.LinkTypeRelatedDoc
			case "related_adrs":
				typ, relation = domain.EntityTypeADR, domain.LinkTypeRelatedADR
			case "supersedes":
				typ, relation = domain.EntityTypeADR, domain.LinkTypeSupersedes
			default:
				continue
			}
			if value.Tag == "!!null" {
				continue
			}
			if value.Alias != nil {
				value = value.Alias
			}
			items := []*yaml.Node{value}
			if value.Kind == yaml.SequenceNode {
				items = value.Content
			}
			seen := make(map[string]bool)
			for _, item := range items {
				raw := item.Value
				if item.Alias != nil {
					raw = item.Alias.Value
				}
				key := resolveLinkTarget(rec.ProjectID, typ, raw)
				lookup := "uid"
				uid, err := domain.ParseEntityUID(key)
				if err != nil || uid.Type != typ || typ == domain.EntityTypeEpic && uid.Project != rec.ProjectID {
					lookup = "invalid_path"
				} else if relation == domain.LinkTypeDependsOn && seen[key] {
					lookup = "duplicate_dependency"
				} else {
					seen[key] = true
					rec.Links = append(rec.Links, domain.EntityLink{SourceUID: rec.UID, TargetUID: key, LinkType: relation})
				}
				rec.occurrences = append(rec.occurrences, linkInput{
					kind: markdown.LinkKind(name), relation: relation, section: "frontmatter", raw: raw,
					worklog: -1, line: item.Line + 1, col: item.Column, lookup: lookup, key: key,
				})
			}
		}
	} else {
		// Low-level callers can supply explicit graph edges without a Markdown file.
		for _, edge := range rec.Links {
			if !edge.LinkType.IsValid() {
				return domain.NewValidationError("links", "invalid_link_type", fmt.Sprintf("invalid link_type %q for %q", edge.LinkType, rec.UID))
			}
			key := strings.TrimSpace(edge.TargetUID)
			if key == "" {
				return domain.NewValidationError("links", "empty_target_uid", fmt.Sprintf("link target_uid for %q must not be empty", rec.UID))
			}
			rec.occurrences = append(rec.occurrences, linkInput{
				kind: "uid", relation: edge.LinkType, section: "frontmatter", raw: key, worklog: -1, lookup: "uid", key: key,
			})
		}
	}
	var base string
	if sourcePath != nil {
		base = *sourcePath
	}
	rec.headings = markdown.ExtractHeadings(rec.BodyMD)
	for _, l := range markdown.ExtractLinks(rec.BodyMD, base) {
		rec.occurrences = append(rec.occurrences, mentionInput(rec.UID, rec.ProjectID, l))
	}
	return nil
}

func mentionInput(source, project string, l markdown.LinkOccurrence) linkInput {
	in := linkInput{
		kind: l.Kind, relation: domain.LinkTypeMentions, section: l.Section, raw: l.Raw,
		worklog: l.WorklogIndex, line: l.Line, col: l.Column, fragment: l.Fragment,
	}
	switch {
	case l.Reason != "":
		in.lookup, in.key = l.Reason, l.Target
	case l.External:
		in.lookup, in.key = "external", l.Target
	case strings.HasPrefix(l.Target, "#"):
		in.lookup, in.key = "self", source
	case l.ViewID != "":
		in.lookup, in.key = "view", "scrolls://projects/"+l.Project+"/views/"+l.ViewID
	case l.Project != "":
		in.lookup, in.key = "uid", resolveLinkTarget(l.Project, l.Type, l.LocalID)
	case l.Type == domain.EntityTypeArtifact:
		in.lookup, in.key = "artifact_id", resolveLinkTarget(project, l.Type, l.LocalID)
	case l.Type != "":
		in.lookup, in.key = "short_id", resolveLinkTarget(project, l.Type, l.LocalID)
	default:
		in.lookup, in.key = "path", l.NormalizedPath
	}
	return in
}

// replaceSourcesInTx only parses changed Markdown. The original lookup keys
// remain available when another project changes a target or redirect.
func replaceSourcesInTx(ctx context.Context, tx *sql.Tx, records []EntityRecord, fresh bool) error {
	type headingRow struct {
		uid string
		h   markdown.Heading
	}
	type inputRow struct {
		uid     string
		ordinal int
		in      linkInput
	}
	var headings []headingRow
	var inputs []inputRow
	for _, rec := range records {
		if rec.occurrences == nil {
			var fm struct {
				SourcePath *string `json:"source_path"`
			}
			if rec.FrontmatterJSON != "" {
				if err := json.Unmarshal([]byte(rec.FrontmatterJSON), &fm); err != nil {
					return err
				}
			}
			if err := rec.prepareLinks("", fm.SourcePath); err != nil {
				return err
			}
		}
		if !fresh {
			for _, q := range []string{
				`DELETE FROM entity_headings WHERE entity_uid=?`,
				`DELETE FROM link_occurrences WHERE source_uid=?`,
				`DELETE FROM entity_links WHERE source_uid=?`,
			} {
				if _, err := tx.ExecContext(ctx, q, rec.UID); err != nil {
					return err
				}
			}
		}
		for _, h := range rec.headings {
			headings = append(headings, headingRow{rec.UID, h})
		}
		for i, in := range rec.occurrences {
			inputs = append(inputs, inputRow{rec.UID, i, in})
		}
	}
	if err := execBatchedInsert(ctx, tx, `INSERT INTO entity_headings(entity_uid,slug,title,line) VALUES `, `(?,?,?,?)`, 200, len(headings), func(args []any, i int) []any {
		row := headings[i]
		return append(args, row.uid, row.h.Slug, row.h.Title, row.h.Line)
	}); err != nil {
		return fmt.Errorf("insert headings: %w", err)
	}
	return execBatchedInsert(ctx, tx, `INSERT INTO link_occurrences
		(source_uid,ordinal,section,worklog_idx,line,col,raw_text,link_kind,link_type,lookup_kind,lookup_key,fragment) VALUES `,
		`(?,?,?,?,?,?,?,?,?,?,?,?)`, 75, len(inputs), func(args []any, i int) []any {
			row := inputs[i]
			in := row.in
			return append(args, row.uid, row.ordinal, in.section, in.worklog, in.line, in.col, in.raw, in.kind, in.relation, in.lookup, in.key, in.fragment)
		})
}
