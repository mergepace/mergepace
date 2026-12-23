package web

// The token report in Needs you (docs/design/recovery/README.md, "Other
// uses of the helper"; #159): one item for the waiting suggestions, about
// the first, with Apply and Skip for admins and what the helper saw
// behind it. Apply makes the change through the same checks as on the
// Rules tab ("Looser:" asked first); nothing is applied by Mergepace
// itself. The rest wait behind it, and all show on the Report
// (usage_suggest.html). It reads the saved suggestions only.

import (
	"context"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/usage"
)

// tokenNeed is the item: the waiting suggestions, oldest first.
type tokenNeed struct {
	List []helperuse.Suggestion
	// By is who worked them out, in plain words ("the hosted model").
	By string
	// Admin: the viewer may press Apply and Skip.
	Admin bool
	// Silent are the connections whose token reports stopped (#483).
	Silent []usage.Silent
}

// Items is how many Needs-you items n makes.
func (n tokenNeed) Items() int {
	items := len(n.Silent)
	if len(n.List) > 0 {
		items++
	}
	return items
}

// tokenNeedFor is repo's item; nil when no suggestion waits. The helper's
// name is the one in force now.
func (s *Server) tokenNeedFor(ctx context.Context, r *http.Request, repo string) *tokenNeed {
	list := s.tokenWaiting(ctx, repo)
	silent := s.tokenSilent(ctx, repo)
	if len(list) == 0 && len(silent) == 0 {
		return nil
	}
	n := &tokenNeed{List: list, Silent: silent}
	if len(list) > 0 {
		n.By = s.tokenBy(ctx, repo)
	}
	if ok, err := s.editAccess(ctx, r, repo, false); err == nil && ok {
		n.Admin = true
	}
	return n
}

// tokenBy is who the report's suggestions are credited to: the helper set
// for repo now ("the helper" when that can't be read).
func (s *Server) tokenBy(ctx context.Context, repo string) string {
	if s.Router == nil {
		return "the helper"
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return "the helper"
	}
	helper, conn := s.asking().Default(cfg).RecoveryHelper()
	return s.recoveryHelperName(ctx, repo, helper, conn)
}

// tokenSuggestText is what a role-text suggestion would set, as the
// escaped text in a fold ("" for a setting).
func tokenSuggestText(sg helperuse.Suggestion) template.HTML {
	if sg.Change.Kind != helperuse.KindRoleText {
		return ""
	}
	text := sg.Change.Text
	if strings.TrimSpace(text) == "" {
		text = "(no text: the role's own rule would be removed)"
	}
	return template.HTML(`<pre class="outside">` + template.HTMLEscapeString(text) + `</pre>`)
}

// tokenRow is the item as a shared row.
func (d liveData) tokenRow(n tokenNeed) uiRow {
	sg := n.List[0]
	id := strconv.FormatInt(sg.ID, 10)
	r := uiRow{ID: "token-report", Title: "Token report: " + tokenTitle(sg), Line: "Suggested by " + n.By + ". Apply it or skip it.",
		Pill: &uiPill{Text: "Suggestion", Tone: toneWarn}}
	r.Details = tokenNumbers(sg)
	if more := len(n.List) - 1; more > 0 {
		r.Details = append(r.Details, plural(more, "more suggestion", "more suggestions")+" after this one: see the Report.")
	}
	if x := tokenSuggestText(sg); x != "" {
		r.Fold = &uiFold{Summary: "The text", Extra: x}
	}
	if !n.Admin {
		r.Line = "An admin can apply this."
		r.Action = needLink("Open Report", repoPath(d.Repo)+"/report#usage-suggestions")
		return r
	}
	r.Action = d.needPost("Apply", "/usage-suggestions/"+id+"/apply")
	r.Also = []*uiAction{d.needPost("Skip", "/usage-suggestions/"+id+"/skip")}
	return r
}

// tokenSilent is repo's connections whose token reports stopped, from the
// saved starts and reports of the last 7 days (the same read as Setup's
// usage row, kept a minute). Nothing when they can't be read.
func (s *Server) tokenSilent(ctx context.Context, repo string) []usage.Silent {
	rd, ok := s.Usage.(teamUsageReader)
	if !ok || s.Launch.Store == nil {
		return nil
	}
	now := s.Now()
	seen, starts, err := s.usageSeenCached(ctx, rd, repo, now)
	if err != nil {
		return nil
	}
	return usage.SilentConnections(finishedRuns(starts, seen, now))
}

// finishedRuns are the starts a launcher accepted whose run called in and
// is old enough that its report would be here by now (usage.RunLimit),
// with whether each reported.
func finishedRuns(starts []launcher.Start, seen map[string]usageSeen, now time.Time) []usage.FinishedRun {
	var out []usage.FinishedRun
	for _, st := range starts {
		if st.Result != launcher.ResultSent || st.CalledIn.IsZero() || st.LauncherID == "" || now.Sub(st.At) < usage.RunLimit {
			continue
		}
		out = append(out, usage.FinishedRun{Connection: st.LauncherID, At: st.At, Reported: seen[strings.ToLower(st.ID)].any})
	}
	return out
}

// silentRows are the "Token reports stopped" items, one per connection.
func (d liveData) silentRows(n tokenNeed) []uiRow {
	var out []uiRow
	for _, sc := range n.Silent {
		out = append(out, uiRow{ID: "token-silent-" + sc.Connection, Title: "Token reports stopped",
			Line:   "Connection " + sc.Connection + " has sent no report for its last " + strconv.Itoa(sc.Runs) + " runs, since " + sc.Since.UTC().Format("2 Jan") + ". The next report closes this.",
			Pill:   &uiPill{Text: "Check", Tone: toneWarn},
			Action: needLink("Open setup", repoPath(d.Repo)+"/setup#setup-"+setupcheck.KeyUsageReport)})
	}
	return out
}
