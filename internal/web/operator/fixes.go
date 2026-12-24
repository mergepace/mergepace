package operator

import (
	"bytes"
	"context"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	op "github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Unstick and Suggest it (docs/design/operator/README.md, "What an operator
// may do"; #830): each stuck thing on a workspace's page and on its case
// shows its safe fix, one of the saved fixes (store's operator_fixes, #826).
// Where the repository is on "Fix what's safe" the button names the action
// ("Hand out again") and a press asks Mergepace to run it on the
// repository's next dispatcher run (#827); elsewhere it reads "Suggest it",
// and a press sends it to the workspace's admins (#828). A press asks
// first, needs a reason and writes a line in the operator log. Only a
// person signed in on the page can press: never a key, the API or an agent.

// FixStore is the part of the database the fixes use beyond Store;
// store.DB has it. Without it, no fix shows.
type FixStore interface {
	OperatorFixes(ctx context.Context, owner string) ([]store.OperatorFix, error)
	AskOperatorFix(ctx context.Context, id int64, to op.FixState, by, why string, at time.Time) (bool, error)
}

const (
	// NoFix is what a stuck thing with no safe fix says.
	NoFix = "None, a person there decides"
	// fixSeen is the line beside the button.
	fixSeen = "The workspace sees what was done and the reason."
	// fixWhyMax is the most a reason may be, in bytes.
	fixWhyMax = 300
	// endedShown is how long an ended fix still shows on its stuck thing.
	endedShown = 24 * time.Hour
	// fixPoll is how often a fix that was asked reads its state again,
	// from the database only, until it ends.
	fixPoll = "every 10s"
)

// fixLabels are the safe actions as their buttons read. An action that
// isn't here is never offered (fail closed).
var fixLabels = map[recovery.Action]string{
	recovery.HandOutAgain:    "Hand out again",
	recovery.PauseConnection: "Pause the connection",
	recovery.UpdateBranch:    "Update the branch",
	recovery.RunAgain:        "Run the check again",
	recovery.EndClaim:        "End the claim",
	recovery.StartFixer:      "Start a fixer",
	recovery.RecheckMerge:    "Check the merge again",
}

// fixLabel is the action's button, or "" for one that can't be pressed.
func fixLabel(a recovery.Action) string { return fixLabels[a] }

// fixSet is one workspace's saved fixes, and which of its repositories
// let Mergepace fix what's safe, read once for a page.
type fixSet struct {
	fixes  []store.OperatorFix
	mayRun map[string]bool // repository (lower case) → on "Fix what's safe"
	unread bool
	now    time.Time
}

// readFixes reads owner's fixes and the mode of each repository that has a
// live one; nil without a store for them. A mode that can't be read counts
// as not "Fix what's safe": the button then only suggests (fail closed).
func (h *handler) readFixes(ctx context.Context, db Store, owner string, now time.Time) *fixSet {
	fs, ok := db.(FixStore)
	if !ok || owner == "" {
		return nil
	}
	set := &fixSet{mayRun: map[string]bool{}, now: now}
	fixes, err := fs.OperatorFixes(ctx, owner)
	if err != nil {
		h.Log.Warn("operator page: couldn't read a workspace's fixes", "err", err)
		set.unread = true
		return set
	}
	set.fixes = fixes
	for _, f := range fixes {
		repo := strings.ToLower(f.Repo)
		if _, done := set.mayRun[repo]; done || !f.State.Live() {
			continue
		}
		set.mayRun[repo] = h.mayRun(ctx, f.Repo, false)
	}
	return set
}

// mayRun reports whether repo is on "Fix what's safe", read fresh when
// fresh; false when it can't be read.
func (h *handler) mayRun(ctx context.Context, repo string, fresh bool) bool {
	if h.Mode == nil {
		return false
	}
	mode, err := h.Mode(ctx, repo, fresh)
	if err != nil {
		h.Log.Warn("operator page: couldn't read whether a repository lets Mergepace fix what's safe", "err", err)
		return false
	}
	return op.MayRun(mode)
}

// matches reports whether f is for the stuck thing ref in repo.
func matches(f store.OperatorFix, repo, ref string) bool {
	return strings.EqualFold(f.Repo, repo) && ref != "" && (f.For == ref || f.Target == ref)
}

// forPlace is the fix shown on the stuck thing ref in repo: a live one,
// else the last that ended within endedShown; false for none.
func (s *fixSet) forPlace(repo, ref string) (store.OperatorFix, bool) {
	var ended *store.OperatorFix
	for i, f := range s.fixes {
		if !matches(f, repo, ref) || fixLabel(f.Action) == "" {
			continue
		}
		if f.State.Live() {
			return f, true
		}
		if ended == nil && s.now.Sub(f.Ended) < endedShown {
			ended = &s.fixes[i]
		}
	}
	if ended != nil {
		return *ended, true
	}
	return store.OperatorFix{}, false
}

// unplaced are the live fixes no stuck thing in places is for: they still
// show, each as its own row.
func (s *fixSet) unplaced(places []stuckPlace) []store.OperatorFix {
	var out []store.OperatorFix
	for _, f := range s.fixes {
		if !f.State.Live() || fixLabel(f.Action) == "" {
			continue
		}
		placed := false
		for _, p := range places {
			if matches(f, p.repo, p.ref) {
				placed = true
				break
			}
		}
		if !placed {
			out = append(out, f)
		}
	}
	return out
}

// cell is the fix shown for the stuck thing ref in repo, as a table cell;
// back is the case it is drawn on, 0 for the workspace's page.
func (s *fixSet) cell(repo, ref, where string, back int64) template.HTML {
	if s.unread {
		return ui.CellText("Mergepace couldn't read its fixes just now. Reload in a minute.")
	}
	f, ok := s.forPlace(repo, ref)
	if !ok {
		return ui.CellText(NoFix)
	}
	return fixCellHTML(fixCellOf(f, where, s.mayRun[strings.ToLower(f.Repo)], back, s.now))
}

// modeLine is the section's line on what a press does here.
func (s *fixSet) modeLine() string {
	if s == nil || s.unread {
		return ""
	}
	run, suggest := 0, 0
	for _, f := range s.fixes {
		if !f.State.Live() {
			continue
		}
		if s.mayRun[strings.ToLower(f.Repo)] {
			run++
		} else {
			suggest++
		}
	}
	switch {
	case run > 0 && suggest == 0:
		return "This workspace lets Mergepace fix what's safe, so you can too."
	case run == 0 && suggest > 0:
		return "This workspace doesn't let Mergepace fix things itself, so a fix you suggest goes to its admins to apply."
	case run > 0:
		return "Some of its repositories let Mergepace fix what's safe, so you can there. Elsewhere a fix you suggest goes to its admins to apply."
	}
	return ""
}

// FixCell is one fix as the page draws it.
type FixCell struct {
	ID int64
	// Self is where the fix is pressed and read again.
	Self string
	// Back is the case it is drawn on, 0 for the workspace's page.
	Back int64
	// Press: it can be pressed, with Button on it; Do is "run" or
	// "suggest", and Ask the question asked first.
	Press      bool
	Button, Do string
	Ask, Seen  string
	// State is how it goes once pressed; Poll: it reads itself again
	// until it ends.
	State string
	Poll  bool
	// A message over it, after a press.
	Problem, Notice string
}

// fixCellOf draws f, in repository where, for a repository that is on
// "Fix what's safe" when mayRun.
func fixCellOf(f store.OperatorFix, where string, mayRun bool, back int64, now time.Time) FixCell {
	label := fixLabel(f.Action)
	c := FixCell{ID: f.ID, Self: fixLink(f.Owner, f.ID), Back: back, Seen: fixSeen}
	switch f.State {
	case op.FixOffered:
		c.Press = true
		if mayRun {
			c.Button, c.Do = label, "run"
			c.Ask = label + " in " + where + "? Mergepace does it the next time it looks at that repository, after checking it still applies."
		} else {
			c.Button, c.Do = "Suggest it", "suggest"
			c.Ask = "Suggest to its admins: " + lowerFirst(label) + " in " + where + "? They apply it with one press."
		}
	case op.FixAsked:
		c.State = "Asked by " + f.AskedBy + " " + when(f.AskedAt, now) + ": " + lowerFirst(label) + ". Mergepace does it the next time it looks at that repository."
		c.Poll = true
	case op.FixSuggested:
		c.State = "Suggested by " + f.SuggestedBy + " " + when(f.SuggestedAt, now) + ": " + lowerFirst(label) + ". Its admins apply it with one press."
	case op.FixDone:
		c.State = "Done: " + sentenceOf(f.Result)
	case op.FixRefused:
		c.State = "Refused: " + sentenceOf(f.Result)
	case op.FixGone:
		c.State = "Not needed: it moved on before Mergepace did it."
	default:
		c.State = NoFix // a state this page doesn't know is never pressed
	}
	return c
}

// lowerFirst is s with its first letter in lower case, inside a sentence.
func lowerFirst(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// sentenceOf is s as a sentence, or a line that says nothing was said.
func sentenceOf(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "Mergepace didn't say what happened."
	}
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return capital(s)
}

// fixLink is where fix id of owner is pressed and read again.
func fixLink(owner string, id int64) string {
	return workspaceLink(owner) + "/fix/" + strconv.FormatInt(id, 10)
}

// fixTemplate draws one fix: the press, asking first, or how it goes. A
// fix that was asked reads itself again (from the database only) until it
// ends, so the row updates without a reload.
var fixTemplate = template.Must(template.New("fix").Parse(`<div id="fix-{{.ID}}"{{if .Poll}} hx-get="{{.Self}}?back={{.Back}}" hx-trigger="` + fixPoll + `" hx-swap="outerHTML"{{end}}>` +
	`{{if .Problem}}<p class="error" role="alert">{{.Problem}}</p>{{end}}{{if .Notice}}<p role="status">{{.Notice}}</p>{{end}}` +
	`{{if .Press}}<details class="ask-first"><summary class="button"><span class="ask-go">{{.Button}}</span><span class="ask-back">Not now</span></summary>` +
	`<form method="post" action="{{.Self}}" hx-post="{{.Self}}" hx-target="#fix-{{.ID}}" hx-swap="outerHTML" hx-sync="this:drop">` +
	`<input type="hidden" name="do" value="{{.Do}}"><input type="hidden" name="back" value="{{.Back}}">` +
	`<p>{{.Ask}}</p><label for="fix-why-{{.ID}}">Why? (saved in the log, and shown to them)</label>` +
	`<input id="fix-why-{{.ID}}" type="text" name="why" required maxlength="` + strconv.Itoa(fixWhyMax) + `">` +
	`<p><button type="submit" class="primary">{{.Button}}</button></p></form></details>` +
	`<p class="hint">{{.Seen}}</p>` +
	`{{else}}<p role="status">{{.State}}</p>{{end}}</div>`))

// fixCellHTML is c drawn.
func fixCellHTML(c FixCell) template.HTML {
	var b bytes.Buffer
	if err := fixTemplate.Execute(&b, c); err != nil {
		return ui.CellText(NoFix)
	}
	return template.HTML(b.String())
}

// fixID is the fix in the address.
func fixID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

// byPerson is the login of the person signed in on the page who pressed,
// or "" when the press didn't come from one: a key, the API or an agent
// (a request that carries its own credentials), or nobody signed in.
func (h *handler) byPerson(r *http.Request) string {
	if r.Header.Get("Authorization") != "" {
		return ""
	}
	return strings.TrimSpace(h.Login(r))
}

// fixOf finds fix id of owner among its saved fixes.
func fixOf(ctx context.Context, fs FixStore, owner string, id int64) (store.OperatorFix, bool, error) {
	fixes, err := fs.OperatorFixes(ctx, owner)
	if err != nil {
		return store.OperatorFix{}, false, err
	}
	for _, f := range fixes {
		if f.ID == id {
			return f, true, nil
		}
	}
	return store.OperatorFix{}, false, nil
}

// fixPress is what a press is about: the fix, its store and where it is.
type fixPress struct {
	db    Store
	fs    FixStore
	owner string
	fix   store.OperatorFix
	back  int64
}

// pressTarget reads the fix in r's address; false once it has answered
// (not found).
func (h *handler) pressTarget(w http.ResponseWriter, r *http.Request, ctx context.Context) (fixPress, bool) {
	owner := workspaceName(r)
	id, ok := fixID(r)
	db := h.Store()
	if !ok || owner == "" || db == nil {
		http.NotFound(w, r)
		return fixPress{}, false
	}
	fs, ok := db.(FixStore)
	if !ok {
		http.NotFound(w, r)
		return fixPress{}, false
	}
	p := fixPress{db: db, fs: fs, owner: owner}
	if b, err := strconv.ParseInt(r.FormValue("back"), 10, 64); err == nil && b > 0 {
		p.back = b
	}
	f, found, err := fixOf(ctx, fs, owner, id)
	switch {
	case err != nil:
		h.Log.Warn("operator page: couldn't read a fix", "err", err)
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Mergepace couldn't read this fix just now. Nothing changed: reload in a minute.", http.StatusServiceUnavailable)
		return fixPress{}, false
	case !found:
		http.NotFound(w, r)
		return fixPress{}, false
	}
	p.fix = f
	return p, true
}

// where is the fix's repository as the page names it.
func (h *handler) where(ctx context.Context, p fixPress) string {
	return h.numbers(ctx, p.db, p.owner).name(p.fix.Repo)
}

// fixCell is GET /admin/workspace/{name}/fix/{id}: the fix alone, as it is
// now, for a row that reads itself again. Without script it goes to the
// page the fix is on.
func (h *handler) fixCell(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	p, ok := h.pressTarget(w, r, ctx)
	if !ok {
		return
	}
	if !h.IsHX(r) {
		http.Redirect(w, r, backLink(p), http.StatusSeeOther)
		return
	}
	h.writeFix(w, ctx, p, FixCell{})
}

// writeFix answers with p's fix as it is now, with msg's message over it.
func (h *handler) writeFix(w http.ResponseWriter, ctx context.Context, p fixPress, msg FixCell) {
	c := fixCellOf(p.fix, h.where(ctx, p), h.mayRun(ctx, p.fix.Repo, false), p.back, h.Now())
	c.Problem, c.Notice = msg.Problem, msg.Notice
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(fixCellHTML(c)))
}

// backLink is the page a fix was pressed on.
func backLink(p fixPress) string {
	if p.back > 0 {
		return "/admin/case/" + strconv.FormatInt(p.back, 10)
	}
	return workspaceLink(p.owner)
}

// pressFix is POST /admin/workspace/{name}/fix/{id}: a person signed in on
// the page asks for the fix to run or suggests it, with a reason; the
// operator log gets a line. The repository's mode is read fresh: a run is
// asked only while it is on "Fix what's safe". With script the answer is
// the fix alone, saying how it goes; without, the page it was pressed on.
func (h *handler) pressFix(w http.ResponseWriter, r *http.Request) {
	if h.notFound(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	by := h.byPerson(r)
	if by == "" {
		http.Error(w, "Only a person signed in on this page can press a fix: sign in, then press it there.", http.StatusForbidden)
		return
	}
	ctx, cancel := h.ctx(r)
	defer cancel()
	p, ok := h.pressTarget(w, r, ctx)
	if !ok {
		return
	}
	to, msg, status := h.press(ctx, p, by, r.PostFormValue("do"), strings.TrimSpace(r.PostFormValue("why")))
	if msg.Problem == "" && msg.Notice == "" {
		if f, found, err := fixOf(ctx, p.fs, p.owner, p.fix.ID); err == nil && found {
			p.fix = f
		}
		if to == op.FixAsked && h.Wake != nil {
			h.Wake(ctx, p.fix.Repo) // so it runs now, not at a later run
		}
	}
	if !h.IsHX(r) {
		if status != http.StatusOK {
			http.Error(w, firstOf(msg.Problem, msg.Notice), status)
			return
		}
		http.Redirect(w, r, backLink(p), http.StatusSeeOther)
		return
	}
	h.writeFix(w, ctx, p, msg) // htmx swaps in only a 2xx answer: the message is in the fix
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// press asks for p's fix, as do ("run" or "suggest") says, for why: what
// it moved to, or the message to show and the status a page without
// script gets.
func (h *handler) press(ctx context.Context, p fixPress, by, do, why string) (op.FixState, FixCell, int) {
	label := fixLabel(p.fix.Action)
	switch {
	case label == "" || !p.fix.State.Live():
		return "", FixCell{Notice: "This fix can't be pressed any more: it shows how it went."}, http.StatusConflict
	case why == "":
		return "", FixCell{Problem: "Say why: the reason is saved in the log, and the workspace sees it."}, http.StatusBadRequest
	case len(why) > fixWhyMax:
		return "", FixCell{Problem: "Say why in fewer words: at most " + strconv.Itoa(fixWhyMax) + " letters."}, http.StatusBadRequest
	}
	to := op.FixSuggested
	if do == "run" {
		if !h.mayRun(ctx, p.fix.Repo, true) {
			return "", FixCell{Problem: `This repository isn't on "Fix what's safe" now, so nothing ran. Press Suggest it to send it to its admins.`}, http.StatusConflict
		}
		to = op.FixAsked
	} else if do != "suggest" {
		return "", FixCell{Problem: "Press the fix's button again."}, http.StatusBadRequest
	}
	now := h.Now()
	asked, err := p.fs.AskOperatorFix(ctx, p.fix.ID, to, by, why, now)
	if err != nil {
		h.Log.Warn("operator page: asking for a fix", "err", err)
		return "", FixCell{Problem: "Mergepace couldn't save the press just now. Nothing changed: press it again in a minute."}, http.StatusServiceUnavailable
	}
	if !asked {
		return "", FixCell{Notice: "Someone pressed this already, or it ended: it shows how it goes."}, http.StatusConflict
	}
	where := h.where(ctx, p)
	what := "Asked Mergepace to " + lowerFirst(label) + " in " + where
	if to == op.FixSuggested {
		what = "Suggested to its admins: " + lowerFirst(label) + " in " + where
	}
	if _, err := p.db.LogOperatorAct(ctx, store.OperatorAct{At: now, By: by, Owner: p.owner, What: what, Why: why}); err != nil {
		h.Log.Warn("operator page: the fix was asked but its log line wasn't saved", "err", err)
	}
	return to, FixCell{}, http.StatusOK
}
