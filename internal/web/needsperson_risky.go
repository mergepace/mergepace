package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/store"
)

// New risky-file patterns in Needs you (#5656): a repository whose rules
// keep a copy of the default risky-files list saved before it grew isn't
// covered by the patterns added since (riskyNew, the count Customize's "N
// new risky patterns since you saved" shows too). One row says how many,
// with Add them (Customize's action: the copy follows the list as it grows,
// which only adds patterns, so no "Looser:") and Not these (the patterns
// are kept as hidden, NeedsHidden, and the row comes back only for
// patterns added later). Everyone sees the row; only admins get the
// buttons, checked again on each post.

// riskyNewAddPath and riskyNewHidePath are, under a repository's path,
// where the row's Add them and Not these post.
const (
	riskyNewAddPath  = "/risky-files/add"
	riskyNewHidePath = "/risky-files/not-these"
)

// riskyNewKind is the kind the patterns answered "Not these" are hidden
// under (store.HideNeedsYou).
const riskyNewKind = "risky_new"

// riskyNewFormMax bounds the form Add them or Not these posts: the
// patterns shown, each at most store.NeedsYouHiddenKeyMax bytes.
const riskyNewFormMax = 64 << 10

const (
	riskyNewRefused     = "Only an admin of this repository can change its risky files. Ask one of them."
	riskyNewGone        = "Those risky-file patterns aren't waiting any more. The list below is as it is now."
	riskyNewSaveProblem = "Couldn't save that just now, so nothing changed. Try again in a minute."
	riskyNewLooser      = "Nothing was saved: your rules changed meanwhile, and adding the patterns now would loosen a rule. Add them under Merging › Folders with their own rule instead."
)

// NeedsHiddenStore keeps the Needs you items a person hid (*store.DB).
type NeedsHiddenStore interface {
	HideNeedsYou(ctx context.Context, repo, kind string, keys []string, by string, at time.Time) error
	NeedsYouHidden(ctx context.Context, repo, kind string) ([]string, error)
}

var _ NeedsHiddenStore = (*store.DB)(nil)

// riskyNewNeed is the Needs you row about new risky-file patterns: those
// the repository's rules don't cover and nobody hid, in the default list's
// order. Admin: the viewer may press Add them (and Not these, when Hide).
// Above: the repository has no rules of its own, so Add them would save
// those it follows as its own; the row says so first (#5860).
type riskyNewNeed struct {
	Patterns []string
	Admin    bool
	Hide     bool
	Above    *rulesAbove
}

// riskyNewShown are the patterns of repo's rules in force that riskyNew
// finds missing, without those hidden. When the hidden ones can't be read
// none count as hidden, so the row shows rather than hides.
func (s *Server) riskyNewShown(ctx context.Context, repo string) []string {
	if s.Settings == nil {
		return nil
	}
	cfg, err := s.repoConfigSaved(ctx, repo)
	if err != nil {
		return nil
	}
	missing := riskyNew(cfg.Merge)
	if len(missing) == 0 || s.NeedsHidden == nil {
		return missing
	}
	hidden, err := s.NeedsHidden.NeedsYouHidden(ctx, repo, riskyNewKind)
	if err != nil {
		s.Log.Warn("new risky files: reading the patterns hidden", "repo", repo, "err", err)
		return missing
	}
	return slices.DeleteFunc(missing, func(p string) bool { return slices.Contains(hidden, p) })
}

// riskyNewNeedFor is repo's row for the viewer on r; nil when no pattern
// waits, or when a level above (or this server) locks the rules: nobody
// can add them here then, and that level's own rules decide.
func (s *Server) riskyNewNeedFor(ctx context.Context, r *http.Request, repo string) *riskyNewNeed {
	shown := s.riskyNewShown(ctx, repo)
	if len(shown) == 0 {
		return nil
	}
	h := s.mergeHoldOf(ctx, repo)
	if h.lock != nil {
		return nil
	}
	n := &riskyNewNeed{Patterns: shown}
	if !agentCall(r) {
		if ok, err := s.editAccess(ctx, r, repo, false); err == nil && ok {
			n.Admin, n.Hide = true, s.NeedsHidden != nil
			// As Customize reads it (mergeFormFor's Custom): rules that
			// can't be read count as not its own, so the row says so.
			if st, own, err := s.editChecked(ctx, repo); err != nil || !own || st.Merge == nil {
				n.Above = rulesAboveOf(repo, h)
			}
		}
	}
	return n
}

// riskyNewRow is the row.
func (d liveData) riskyNewRow(n *riskyNewNeed) uiRow {
	r := uiRow{Title: plural(len(n.Patterns), "risky-file pattern isn't", "risky-file patterns aren't") + " covered yet",
		Line: "Mergepace knows more risky files than your rules list.", Pill: &uiPill{Text: "Merging", Tone: toneWarn},
		Details: []string{"New patterns: " + strings.Join(n.Patterns, ", "),
			"Your risky-files rule keeps the list as it was when it was saved, so these files go through your other rules. Add them and the rule follows the list as it grows: only stricter. Not these keeps your list as it is, and you're asked again only about patterns added later."}}
	if !n.Admin {
		r.Line = "An admin can add them."
		r.Action = needLink("Open Merging", mergingAt(d.Repo, "risky"))
		return r
	}
	r.Action = d.needPost("Add them", riskyNewAddPath)
	if n.Hide {
		pairs := make([]string, 0, 2*len(n.Patterns))
		for _, p := range n.Patterns {
			pairs = append(pairs, "pattern", p)
		}
		r.Also = []*uiAction{d.needPost("Not these", riskyNewHidePath, pairs...)}
	}
	if a := n.Above; a != nil {
		// Said before the press: the rules become this repository's own.
		r.Line = a.Text()
		r.Action = d.needPost("Add them here", riskyNewAddPath, "own", "1")
		if a.Link != "" {
			r.Also = append(r.Also, needLink("Open "+a.Place, a.Link))
		}
	}
	return r
}

// riskyNewAsk checks a post of Add them or Not these: the form, no agent,
// an admin of repo (checked fresh). It answers and reports false when the
// post is refused.
func (s *Server) riskyNewAsk(w http.ResponseWriter, r *http.Request) (string, bool) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return "", false
	}
	if s.Settings == nil {
		http.NotFound(w, r)
		return "", false
	}
	r.Body = http.MaxBytesReader(w, r.Body, riskyNewFormMax)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return "", false
	}
	if agentCall(r) {
		s.liveFail(w, r, repo, msgAgentsCantChangeSettings, http.StatusForbidden)
		return "", false
	}
	may, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, problem, http.StatusServiceUnavailable)
		return "", false
	case !may:
		s.liveFail(w, r, repo, riskyNewRefused, http.StatusForbidden)
		return "", false
	}
	return repo, true
}

// riskyNewAdd is POST /r/{owner}/{name}/risky-files/add: Add them. Every
// rule whose risky-files list is an old copy follows the list as it grows
// (followRiskyCopies), saved through Customize's checks (saveRulesEdit):
// the levels above, and never looser (there is no "Looser:" here, so a
// save that would loosen is refused). Rules the repository follows from a
// level above become its own only when the row said so (own=1, #5860).
func (s *Server) riskyNewAdd(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.riskyNewAsk(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	by := s.user(r)
	h := s.mergeHoldOf(ctx, repo)
	res, err := s.saveRulesEdit(ctx, s.heldByOf(r), repo, h, by, "", true, r.PostFormValue("own") == "1", "", nil, followRiskyCopies)
	switch {
	case err != nil:
		code, msg, held := heldRefused(err, http.StatusServiceUnavailable)
		if !held {
			s.Log.Warn("new risky files: adding them", "repo", repo, "err", err)
			msg = riskyNewSaveProblem
		}
		s.liveFail(w, r, repo, msg, code)
		return
	case res.unread != nil:
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, "Nothing was saved: "+res.unread.Error(), http.StatusServiceUnavailable)
		return
	case res.refusal != nil:
		s.liveFail(w, r, repo, res.refusal.detail, res.refusal.code)
		return
	case res.follows:
		s.liveFail(w, r, repo, followsRefused(repo, h, "Add them here"), http.StatusConflict)
		return
	case len(res.looser) > 0:
		s.liveFail(w, r, repo, riskyNewLooser, http.StatusConflict)
		return
	case res.unchanged:
		s.liveFail(w, r, repo, riskyNewGone, http.StatusConflict)
		return
	}
	s.rulesSaved(repo, by, res.saved, "needs you")
	if s.liveApply(w, r, repo, riskyNewCards) {
		return
	}
	http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
}

// riskyNewHide is POST /r/{owner}/{name}/risky-files/not-these: Not these.
// The patterns posted that are still missing now are kept as hidden, with
// who and when; anything else posted is ignored.
func (s *Server) riskyNewHide(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.riskyNewAsk(w, r)
	if !ok {
		return
	}
	if s.NeedsHidden == nil {
		s.liveFail(w, r, repo, "This server keeps no database, so nothing can be hidden here. Whoever runs it sets DATABASE_URL.", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	shown := s.riskyNewShown(ctx, repo)
	hide := slices.DeleteFunc(slices.Clone(r.PostForm["pattern"]), func(p string) bool { return !slices.Contains(shown, p) })
	slices.Sort(hide)
	hide = slices.Compact(hide)
	if len(hide) == 0 {
		s.liveFail(w, r, repo, riskyNewGone, http.StatusConflict)
		return
	}
	login, _ := s.userID(r)
	by := pagePauseBy(login)
	if err := s.NeedsHidden.HideNeedsYou(ctx, repo, riskyNewKind, hide, by, s.now()); err != nil {
		s.Log.Warn("new risky files: hiding them", "repo", repo, "err", err)
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, riskyNewSaveProblem, http.StatusServiceUnavailable)
		return
	}
	s.Log.Info("new risky files not added", "repo", repo, "patterns", len(hide), "by", by)
	if s.liveApply(w, r, repo, riskyNewCards) {
		return
	}
	http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
}

// riskyNewCards is the change Add them or Not these makes to the kept
// cards: none. The row is built again for each viewer from the saved rules
// and the hidden patterns, so the answer already shows it gone.
func riskyNewCards(*liveData) {}

// The Needs you item after a finished rotation of a server secret (#4547;
// trust design §9, "Rotation finished: remove the old value"): only for
// whoever runs the server, and only the setting's name, never its value.
const (
	rotationTitle  = "Rotation finished: remove the old value"
	rotationAction = "See how"
	rotationLink   = "https://github.com/mergepace/mergepace/blob/main/docs/hosting.md#changing-the-token-key"
)

// rotationLine is the item's one line, naming the setting to remove.
func rotationLine(setting string) string {
	return "Remove " + setting + " from the server's settings and restart it. Nothing uses the old key any more."
}

// rotationRow is the item as a row.
func rotationRow(setting string) uiRow {
	return uiRow{Title: rotationTitle, Line: rotationLine(setting), Pill: &uiPill{Text: "Server", Tone: toneWarn},
		Action: needLink(rotationAction, rotationLink)}
}

// rotationNeedFor names the setting the viewer of r should remove after a
// finished rotation: "" when none is finished, or the viewer doesn't run
// the server (serverAdmin; when in doubt, no).
func (s *Server) rotationNeedFor(r *http.Request) string {
	if s.RotationLeft == nil {
		return ""
	}
	name := s.RotationLeft()
	if name == "" || !s.serverAdmin(r) {
		return ""
	}
	return name
}
