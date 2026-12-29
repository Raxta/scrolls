package app

import (
	"context"
	"encoding/json"

	"scrolls/internal/markdown"
	"scrolls/internal/storage/sqlite"
)

func (p *DocBatchPage) reviewSections(before, after string) {
	p.NeedsDecision = p.Empty
	old, next := markdown.SectionBodies(before), markdown.SectionBodies(after)
	type section struct{ title, body string }
	unmatched := make(map[section][]int)
	unchanged := make([]bool, len(old))
	byTitle := make(map[string][]markdown.SectionBody)
	oldTitles, oldBodies, newBodies := map[string]int{}, map[string]int{}, map[string]int{}
	byBody := map[string]markdown.SectionBody{}
	for i, s := range old {
		oldTitles[s.Title]++
		oldBodies[s.Body]++
		k := section{s.Title, s.Body}
		unmatched[k] = append(unmatched[k], i)
	}
	// Repeated headings can move. Reserve exact matches before pairing
	// edited sections by title so the review points to the lost result.
	for _, s := range next {
		newBodies[s.Body]++
		byBody[s.Body] = s
		k := section{s.Title, s.Body}
		if indexes := unmatched[k]; len(indexes) != 0 {
			unchanged[indexes[0]] = true
			unmatched[k] = indexes[1:]
		} else {
			byTitle[s.Title] = append(byTitle[s.Title], s)
		}
	}
	for i, s := range old {
		if unchanged[i] {
			continue
		}
		change := DocSectionChange{Heading: s.Title, Line: s.Line}
		if matches := byTitle[s.Title]; len(matches) != 0 {
			byTitle[s.Title] = matches[1:]
			if s.Body == "" || matches[0].Body != "" {
				continue
			}
			change.Change = "emptied"
			p.NeedsDecision = true
		} else {
			change.Change = "removed"
			// Only a unique body under a genuinely new title proves a rename.
			candidate := byBody[s.Body]
			if s.Body != "" && oldBodies[s.Body] == 1 && newBodies[s.Body] == 1 && oldTitles[candidate.Title] == 0 {
				change.Change, change.RenamedTo = "renamed", candidate.Title
			} else if s.Body != "" || i+1 < len(old) && old[i+1].Level > s.Level {
				p.NeedsDecision = true
			}
		}
		p.Sections = append(p.Sections, change)
	}
}

func (s *AppService) reviewDocBatchLinks(ctx context.Context, plan *DocBatchPlan, pages map[string]*DocBatchPage, records []sqlite.EntityRecord) error {
	// Use the same disposable index as retirement. A stale working index must
	// neither hide a new incoming link nor turn an old issue into a blocker.
	db, err := s.retirementSnapshot(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	uids := make([]string, len(plan.Docs))
	for i, page := range plan.Docs {
		uids[i] = page.UID
	}
	before, err := db.DocBatchLinks(ctx, uids)
	if err != nil {
		return err
	}
	// Resolve once with all replacement bodies and headings installed.
	if err := db.UpsertEntitiesTx(ctx, records); err != nil {
		return err
	}
	after, err := db.DocBatchLinks(ctx, uids)
	if err != nil {
		return err
	}
	raw, err := json.Marshal([][]sqlite.DocBatchLink{before, after})
	if err != nil {
		return err
	}
	plan.LinksChecksum = markdown.ComputeRevision(raw)

	// Labels and line numbers can change. Match each destination occurrence
	// once so an extra copy of a broken link still blocks publication.
	type address struct {
		source, lookup, destination, fragment string
		hint                                  bool
	}
	key := func(l sqlite.DocBatchLink) address {
		// A path hint and an explicit link can share the same lookup key.
		return address{l.SourceUID, l.Lookup, l.Destination, l.Fragment, l.Reason == "unresolved_hint"}
	}
	previous := make(map[address][]int)
	for i, link := range before {
		previous[key(link)] = append(previous[key(link)], i)
	}
	matched := make([]bool, len(before))
	add := func(l sqlite.DocBatchLink, change string) {
		page := pages[l.SourceUID]
		if page == nil {
			page = pages[l.TargetUID]
		}
		page.Links = append(page.Links, DocLinkChange{DocBatchLink: l, Change: change})
	}
	for _, link := range after {
		var old sqlite.DocBatchLink
		k := key(link)
		if indexes := previous[k]; len(indexes) != 0 {
			old, matched[indexes[0]] = before[indexes[0]], true
			previous[k] = indexes[1:]
		}
		switch {
		case link.Reason != "" && old.Reason == link.Reason && old.Broken == link.Broken:
			add(link, "existing_issue")
		case link.Reason != "":
			add(link, "new_issue")
			if link.Broken {
				plan.Ready = false
			}
		case old.Reason != "":
			add(link, "resolved_issue")
		}
	}
	for i, link := range before {
		if !matched[i] {
			add(link, "removed")
		}
	}
	return nil
}
