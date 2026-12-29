package sqlite

import (
	"context"
	"encoding/json"

	"scrolls/internal/domain"
)

type DocBatchLink struct {
	SourceUID   string `json:"source_uid"`
	Line        int    `json:"line"`
	Column      int    `json:"col"`
	Raw         string `json:"raw"`
	Lookup      string `json:"lookup"`
	Destination string `json:"destination"`
	Fragment    string `json:"fragment,omitempty"`
	TargetUID   string `json:"target_uid,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Severity    string `json:"severity,omitempty"`
	Broken      bool   `json:"broken"`
}

// Body changes can affect outbound mentions and any inbound fragment, even
// from an archived project. Keep repeated occurrences in source order.
func (d *DB) DocBatchLinks(ctx context.Context, uids []string) ([]DocBatchLink, error) {
	keys, err := json.Marshal(uids)
	if err != nil {
		return nil, err
	}
	rows, err := d.sqlDB.QueryContext(ctx, `WITH batch AS (SELECT value FROM json_each(?))
		SELECT source_uid,line,col,raw_text,lookup_kind,lookup_key,fragment,target_uid,reason,severity,broken
		FROM link_occurrences
		WHERE link_type=? AND (resolved_by<>'' OR reason<>'')
		  AND (source_uid IN batch OR (fragment<>'' AND target_uid IN batch))
		ORDER BY source_uid,ordinal`, string(keys), domain.LinkTypeMentions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []DocBatchLink
	for rows.Next() {
		var l DocBatchLink
		if err := rows.Scan(&l.SourceUID, &l.Line, &l.Column, &l.Raw, &l.Lookup, &l.Destination, &l.Fragment,
			&l.TargetUID, &l.Reason, &l.Severity, &l.Broken); err != nil {
			return nil, err
		}
		links = append(links, l)
	}
	return links, rows.Err()
}
