package web

import (
	"net/http"
)

// Pull requests with conflicts and open security alerts are Needs you items
// (owner, 2026-12-22): All repositories always counted them, Today didn't
// list them. Each is one thing, however many pull requests or alerts it
// names. Both come from the Setup checker's latest rows, so nothing here
// reads the code host, and a person who may not see the alerts there gets
// no item and no count (alertsShown).

// repoFindings are repo's two items for the person on r; the zero value has
// neither.
type repoFindings struct {
	// Conflicts and Alerts are the words of the count ("3", "30+"), "" for
	// no item.
	Conflicts, Alerts string
	// Fixing: Mergepace starts builders for conflicts here (conflictsOn).
	Fixing bool
	// Host and Web name the code host and its address of the repository.
	Host, Web string
}

// repoFindingsFor reads repo's items for the person on r.
func (s *Server) repoFindingsFor(r *http.Request, repo string) repoFindings {
	f := repoFindings{Host: s.hostTitle(), Web: s.webBase() + "/" + repo}
	if s.Setup == nil {
		return f
	}
	rows, _, ok := s.Setup.Latest(repo)
	if orgConflictsCount(rows, ok) > 0 {
		f.Conflicts, f.Fixing = orgConflictsCell(rows, ok), s.conflictsOn(repo)
	}
	if orgAlertsCount(rows, ok) > 0 && s.alertsShown(r, repo) {
		f.Alerts = orgAlertsCell(rows, ok)
	}
	return f
}

// count is how many Needs you items f has.
func (f repoFindings) count() int {
	n := 0
	if f.Conflicts != "" {
		n++
	}
	if f.Alerts != "" {
		n++
	}
	return n
}

// rows are the items, the alerts first.
func (f repoFindings) rows() []uiRow {
	words := func(count, one, more string) string {
		if count == "1" {
			return "1 " + one
		}
		return count + " " + more
	}
	var out []uiRow
	if f.Alerts != "" {
		out = append(out, uiRow{Title: words(f.Alerts, "security alert is open", "security alerts are open"),
			Line: "Fix or dismiss on " + f.Host + ".",
			Pill: &uiPill{Text: "Security", Tone: toneWarn}, Action: needLink("Open on "+f.Host+" ↗", f.Web+"/security")})
	}
	if f.Conflicts != "" {
		line := "Merge the default branch into it to fix the conflict."
		if f.Conflicts != "1" {
			line = "Merge the default branch into each to fix the conflicts."
		}
		if f.Fixing {
			line = "Mergepace starts an agent for the ones agents opened. The rest need you."
		}
		out = append(out, uiRow{Title: words(f.Conflicts, "pull request has a merge conflict", "pull requests have merge conflicts"), Line: line,
			Pill: &uiPill{Text: "Conflict", Tone: toneWarn}, Action: needLink("Open on "+f.Host+" ↗", f.Web+"/pulls")})
	}
	return out
}

// findingsCount is how many things r's conflicts and alerts are: one each,
// as on Today, whatever their number.
func findingsCount(r orgRow) int {
	return min(r.conflictN, 1) + min(r.alertN, 1)
}
