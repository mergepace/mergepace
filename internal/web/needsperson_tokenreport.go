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

	"github.com/mergepace/mergepace/internal/helperuse"
)

// tokenNeed is the item: the waiting suggestions, oldest first.
type tokenNeed struct {
	List []helperuse.Suggestion
	// By is who worked them out, in plain words ("the hosted model").
	By string
	// Admin: the viewer may press Apply and Skip.
	Admin bool
}

// tokenNeedFor is repo's item; nil when no suggestion waits. The helper's
// name is the one in force now.
func (s *Server) tokenNeedFor(ctx context.Context, r *http.Request, repo string) *tokenNeed {
	list := s.tokenWaiting(ctx, repo)
	if len(list) == 0 {
		return nil
	}
	n := &tokenNeed{List: list, By: s.tokenBy(ctx, repo)}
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
