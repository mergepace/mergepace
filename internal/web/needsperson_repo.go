package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/mergepace/mergepace/internal/settings"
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
	// Fixing: Mergepace starts builders for conflicts here now
	// (fixesConflicts).
	Fixing bool
	// Found says a security reviewer's findings wait on the Security page, for
	// the admins who may open it (securityWaits).
	Found int
	// Repo, Host and Web name the code host and its address of the repository.
	Repo, Host, Web string
}

// repoFindingsFor reads repo's items for the person on r.
func (s *Server) repoFindingsFor(r *http.Request, repo string) repoFindings {
	f := repoFindings{Repo: repo, Found: securityWaits(r.Context(), s, r, repo), Host: s.hostTitle(), Web: s.webBase() + "/" + repo}
	if s.Setup == nil {
		return f
	}
	rows, _, ok := s.Setup.Latest(repo)
	if orgConflictsCount(rows, ok) > 0 {
		f.Conflicts, f.Fixing = orgConflictsCell(rows, ok), fixesConflicts(r.Context(), s, repo)
	}
	if orgAlertsCount(rows, ok) > 0 && s.alertsShown(r, repo) {
		f.Alerts = orgAlertsCell(rows, ok)
	}
	return f
}

// fixesConflicts says whether Mergepace starts a builder for a conflict in
// repo now: conflict fixes are on, no pause and no Watch only holds starts,
// and a launcher or a waiting worker can start one, as the agent plan last
// saw it. What isn't known yet says no, so no page promises an agent.
func fixesConflicts(ctx context.Context, s *Server, repo string) bool {
	mode, known := s.modeShown(ctx, repo)
	st, _ := s.settingsShown(ctx, repo)
	if !known || mode == settings.ModeWatch || st.StartsPaused || st.PausedAt(s.Now()) != nil {
		return false
	}
	p, _, ok := s.plans.Lasting(repo, s.Now())
	return ok && p.Builders.Launchers > 0 && s.conflictsOn(repo)
}

// count is how many Needs you items f has.
func (f repoFindings) count() int {
	n := min(f.Found, 1)
	if f.Conflicts != "" {
		n++
	}
	if f.Alerts != "" {
		n++
	}
	return n
}

// rows are the items, security first. pulls are the pull requests in
// conflict that the page's cards know (overview.conflicts): a single one is
// named and linked as other pull requests are, more are listed.
func (f repoFindings) rows(pulls []overviewPull) []uiRow {
	words := func(count, one, more string) string {
		if count == "1" {
			return "1 " + one
		}
		return count + " " + more
	}
	var out []uiRow
	if f.Found > 0 {
		// How many and nothing else: what was found is on the page that asks
		// again who may read it.
		title := "Read what a security reviewer found"
		if f.Found > 1 {
			title = "Read the " + strconv.Itoa(f.Found) + " things a security reviewer found"
		}
		out = append(out, uiRow{Title: title, Line: "Only this repository's admins see it. Read it, then fix it or dismiss it.", Href: securityPath(f.Repo), First: true,
			Pill: &uiPill{Text: "Security", Tone: toneBad}, Action: needLink("Read it", securityPath(f.Repo))})
	}
	if f.Alerts != "" {
		out = append(out, uiRow{Title: "Fix or dismiss " + words(f.Alerts, "open security alert", "open security alerts"),
			Line: "Fix or dismiss on " + f.Host + ".", First: true,
			Pill: &uiPill{Text: "Security", Tone: toneWarn}, Action: needLink("Open on "+f.Host+" ↗", f.Web+"/security")})
	}
	if f.Conflicts != "" {
		count := f.Conflicts
		if n, err := strconv.Atoi(count); err == nil && n < len(pulls) {
			count = strconv.Itoa(len(pulls)) // the cards are newer than Setup's count
		}
		r := uiRow{Title: "Fix the merge conflict on " + words(count, "pull request", "pull requests"), Holds: max(len(pulls), 1), Line: "Merge the default branch into it to fix the conflict.",
			Pill: &uiPill{Text: "Conflict", Tone: toneWarn}, Action: needLink("Open on "+f.Host+" ↗", f.Web+"/pulls")}
		if count != "1" {
			r.Line = "Merge the default branch into each to fix the conflicts."
		}
		if f.Fixing {
			r.Line = "Mergepace starts an agent for the ones agents opened. The rest need you."
		}
		if count == "1" && len(pulls) == 1 {
			p := pulls[0]
			r.Title, r.Since, r.Change = "Fix the merge conflict on "+withTitle("#"+strconv.Itoa(p.Number), p.Title), p.Opened, p.Number
			r.Href, r.Action.Href = whyPRPath(f.Repo, p.Number), p.Link
			r.Line = p.State + ". Merge " + p.Base + " into its branch to fix it."
			if f.Fixing && p.ByAgent {
				r.Line = p.State + ". Mergepace starts an agent to fix it."
			}
			pulls = nil
		}
		for _, p := range pulls {
			r.Details = append(r.Details, fmt.Sprintf("#%d “%s”", p.Number, p.Title))
		}
		if len(pulls) > 0 && count != strconv.Itoa(len(pulls)) {
			r.Details = append(r.Details, "The others are on "+f.Host+".")
		}
		out = append(out, r)
	}
	return out
}

// findingsCount is how many things r's conflicts and alerts are: one each,
// as on Today, whatever their number.
func findingsCount(r orgRow) int {
	return min(r.conflictN, 1) + min(r.alertN, 1)
}
