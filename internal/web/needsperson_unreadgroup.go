package web

import (
	"fmt"
	"slices"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
)

// unreadGroupMax is the most pages a grouped item lists under it.
const unreadGroupMax = 10

// unreadRows are the Needs you rows of unread documents (#1857): the
// repository's own documents read through one connected app that can't be
// read are one row for that app (two or more of them); every other one, a
// page alone or a document read with no app, keeps its own row. A group sits
// where its first page was. Never empty for a non-empty list.
func unreadRows(unread []unreadRef, repo string) []uiRow {
	byApp := map[string][]unreadRef{}
	for _, u := range unread {
		if u.Own && appTitle(u.Source) != "" {
			byApp[u.Source] = append(byApp[u.Source], u)
		}
	}
	var out []uiRow
	done := map[string]bool{}
	for _, u := range unread {
		pages := byApp[u.Source]
		if !u.Own || len(pages) < 2 || appTitle(u.Source) == "" {
			out = append(out, unreadRow(u, repo))
			continue
		}
		if !done[u.Source] {
			done[u.Source] = true
			out = append(out, unreadGroupRow(u.Source, pages, repo))
		}
	}
	return out
}

// appTitle is the name of the connected app source is read through, "" for
// a source that reads with no connection.
func appTitle(source string) string {
	src, ok := sources.Default.Lookup(source)
	if !ok {
		return ""
	}
	if _, through := sources.ThroughOf(src); !through {
		return ""
	}
	return src.Spec().Title
}

// unreadGroupRow is the one row for pages of one app that can't be read.
func unreadGroupRow(source string, pages []unreadRef, repo string) uiRow {
	app := appTitle(source)
	row := uiRow{Title: fmt.Sprintf("Fix %s: %d pages can't be read", app, len(pages)), Pill: &uiPill{Text: "Document", Tone: toneWarn},
		Action: needLink("Open the documents", knowledgeAt(repo, "docs2"))}
	same := true
	for _, p := range pages {
		if p.Must {
			row.Pill = &uiPill{Text: "Must read", Tone: toneWarn}
		}
		same = same && p.Why == pages[0].Why
	}
	if same {
		row.Line = pages[0].Why
	} else {
		row.Line = "They fail for different reasons."
	}
	for i, p := range pages {
		if i == unreadGroupMax {
			row.Details = append(row.Details, fmt.Sprintf("And %d more.", len(pages)-i))
			break
		}
		line := "“" + p.Title + "”"
		if !same {
			line += ": " + p.Why
		}
		row.Details = append(row.Details, line)
	}
	if slices.ContainsFunc(pages, func(p unreadRef) bool { return p.NoText }) {
		row.Details = append(row.Details, "Agents don't get a page Mergepace has no text of. Nothing waits for it meanwhile: pull requests merge without it.")
	}
	return row
}
