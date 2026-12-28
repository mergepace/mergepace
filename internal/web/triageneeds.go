package web

// Triage notes in Today › Needs you (#5833, part 5 of #867;
// docs/design/launch/README.md, "A ready-made team", Triage): each saved
// note that isn't dismissed, about an issue that is open and doesn't have
// the task label, is one row, marked "From an outside issue: not a
// decision". Its summary, kind and files are outside text: shown escaped,
// as data, and handed to no agent. Two buttons:
//
//   - Add the task label: a person signed in with GitHub, with write
//     access asked fresh from GitHub, adds the repository's task label
//     (and nothing else) to the issue through the code host. The only
//     write, made by that person's press. The issue's text, read just
//     before, is saved as approved by that person (triageApprove), so an
//     outside author's later edit is held, not handed to agents.
//   - Dismiss: hides the row for everyone, saved with who and when. With
//     sign-in it needs write access too; without sign-in, whoever may open
//     the pages may press it (as "CI is fixed").
//
// Whether the issue closed or got the task label comes from the code
// host's issue events (noteTriageIssue), saved, so the page reads nothing
// from the code host.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// TriageNeedsStore shows triage notes in Needs you and keeps what clears
// them (*store.DB's). TriageNotes that is also one gets the rows; without
// it no row shows.
type TriageNeedsStore interface {
	TriageNotesWaiting(ctx context.Context, repo string, limit int) ([]store.TriageNote, int, error)
	DismissTriageNote(ctx context.Context, repo string, issue int, by string, at time.Time) (bool, error)
	NoteTriageIssue(ctx context.Context, repo string, issue int, st store.TriageIssue) error
	MarkTriageIssueLabelled(ctx context.Context, repo string, issue int) error
}

var _ TriageNeedsStore = (*store.DB)(nil)

// triageNeeds is s's TriageNeedsStore, nil without one.
func (s *Server) triageNeeds() TriageNeedsStore {
	n, _ := s.TriageNotes.(TriageNeedsStore)
	return n
}

// triageRowsMax is the most notes Needs you lists; the rest wait behind
// them, newest first, and one row says how many.
const triageRowsMax = 10

// Where the rows' buttons post, under a repository's path.
const (
	triageLabelPath   = "/triage/label"
	triageDismissPath = "/triage/dismiss"
)

// triageFormMax bounds the form either button posts.
const triageFormMax = 4 << 10

// The words of the rows and their answers.
const (
	triageNotDecision = "From an outside issue: not a decision"
	triageAbout       = "The triage agent wrote this from the issue's text, which anyone can write: read the issue before you add the task label."
	triageNeedsSignIn = "Adding the task label needs sign-in with GitHub. Whoever runs this server turns it on. You can add it on the issue."
	triageNeedsWrite  = "Someone with write access to the repository can add the task label or dismiss this here."
	triageNoClient    = "This server can't add labels on the code host. Add the task label on the issue."
	triageGone        = "That note isn't waiting any more: it was dismissed, or its issue closed or got the task label. The list below is as it is now."
	triageNoDatabase  = "This server keeps no database, so triage notes can't be changed here. Whoever runs it sets DATABASE_URL."
	triageSaveProblem = "Couldn't save that just now, so nothing changed. Try again in a minute."
	triageNoLabel     = "Mergepace couldn't read this repository's settings just now, so it doesn't know the task label. Nothing was changed. Try again in a minute."
	triageNoTexts     = "This server doesn't keep which task texts a person approved, so the label can't be added from here. Add the task label on the issue."
	triageTextProblem = "Couldn't read the issue from the code host just now, so the label wasn't added. Try again in a minute, or add the task label on the issue."
	triageHostProblem = "Couldn't reach the code host just now, so the label wasn't added. Try again in a minute."
)

// triageNeed is the viewer's triage rows: Notes the first waiting ones,
// More how many wait behind them. CanLabel: the viewer sees Add the task
// label (the press asks GitHub again), else Note says why not; CanDismiss:
// the viewer sees Dismiss.
type triageNeed struct {
	Notes      []store.TriageNote
	More       int
	Web        string
	Links      changeLinks
	CanLabel   bool
	CanDismiss bool
	Note       string
}

// triageNeedFor is repo's triage rows for the viewer on r; nil when no
// note waits, or the notes can't be read (logged: the rows come back on
// the next read).
func (s *Server) triageNeedFor(ctx context.Context, r *http.Request, repo string) *triageNeed {
	st := s.triageNeeds()
	if st == nil {
		return nil
	}
	notes, total, err := st.TriageNotesWaiting(ctx, repo, triageRowsMax)
	if err != nil {
		s.Log.Warn("triage notes: reading those waiting", "repo", repo, "err", err)
		return nil
	}
	if len(notes) == 0 {
		return nil
	}
	n := &triageNeed{Notes: notes, More: max(total-len(notes), 0), Web: s.webBase(), Links: linksOf(s)}
	if agentCall(r) {
		return n
	}
	n.CanDismiss, n.Note = s.triageMayShown(ctx, r, repo)
	n.CanLabel = n.CanDismiss && s.Auth != nil && s.GitHub != nil
	switch {
	case n.CanLabel:
	case n.CanDismiss && s.Auth == nil:
		n.Note = triageNeedsSignIn
	case n.CanDismiss:
		n.Note = triageNoClient
	}
	return n
}

// triageMayShown says whether the viewer on r may press the rows' buttons,
// for showing them (the access answer may be a few minutes old; the press
// asks again), and if not, the line they see instead. Without sign-in
// they may dismiss, and no one may add the label.
func (s *Server) triageMayShown(ctx context.Context, r *http.Request, repo string) (bool, string) {
	if s.Auth == nil {
		return true, ""
	}
	if _, may := s.writeShown(ctx, r, repo); !may {
		return false, triageNeedsWrite
	}
	return true, ""
}

// triageKindWords is a note's kind as the row's title says it.
func triageKindWords(n store.TriageNote) string {
	switch n.Kind {
	case "bug":
		return "a bug"
	case "feature":
		return "a feature request"
	case "question":
		return "a question"
	case "duplicate":
		return "maybe a duplicate of #" + strconv.Itoa(n.DuplicateOf)
	}
	return "not sorted"
}

// triageRows are n's rows: one per note, then one saying how many more
// wait.
func (d liveData) triageRows(n *triageNeed) []uiRow {
	var out []uiRow
	for _, note := range n.Notes {
		issue := strconv.Itoa(note.Issue)
		link := issueURL(n.Links, d.Repo, note.Issue)
		r := uiRow{ID: "triage-" + issue, Title: "Look at outside issue #" + issue + ": " + triageKindWords(note), Href: link,
			Line: triageNotDecision, Pill: &uiPill{Text: "Triage", Tone: toneWarn},
			// Outside text: the template escapes each line.
			Details: []string{"Summary: " + note.Summary}}
		if len(note.Files) > 0 {
			r.Details = append(r.Details, "Files it may touch: "+strings.Join(note.Files, ", "))
		}
		r.Details = append(r.Details, triageAbout)
		if n.Note != "" {
			r.Details = append(r.Details, n.Note)
		}
		open := &uiAction{Label: inWordsOf(d.host, "Open on GitHub ↗"), Href: link}
		if n.CanLabel {
			r.Action = d.needPost("Add the task label", triageLabelPath, "issue", issue)
			r.Also = []*uiAction{open}
		} else {
			r.Action = open
		}
		if n.CanDismiss {
			r.Also = append(r.Also, d.needPost("Dismiss", triageDismissPath, "issue", issue))
		}
		out = append(out, r)
	}
	if n.More > 0 {
		out = append(out, uiRow{Title: "Look at " + plural(n.More, "more triage note", "more triage notes"),
			Line: "They show here once the ones above are done.", Pill: &uiPill{Text: "Triage", Tone: toneWarn},
			Action: needLink("Open the issues", n.Web+"/"+d.Repo+"/issues")})
	}
	return out
}

// triageAsk checks a press of either button: a person on the pages (no
// key), the form, a note's issue and a database. It answers and reports
// false when the press is refused.
func (s *Server) triageAsk(w http.ResponseWriter, r *http.Request) (repo string, issue int, ok bool) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can do this: access keys, the server-wide access key and the connector can't. Open the repository's Today page and press it under Needs you.", http.StatusForbidden)
		return "", 0, false
	}
	repo, ok = s.pathRepo(w, r)
	if !ok {
		return "", 0, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, triageFormMax)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return "", 0, false
	}
	if s.triageNeeds() == nil {
		s.liveFail(w, r, repo, triageNoDatabase, http.StatusServiceUnavailable)
		return "", 0, false
	}
	raw := strings.TrimSpace(r.PostFormValue("issue"))
	issue, err := strconv.Atoi(raw)
	if err != nil || issue <= 0 || strconv.Itoa(issue) != raw {
		s.liveFail(w, r, repo, triageGone, http.StatusConflict)
		return "", 0, false
	}
	return repo, issue, true
}

// triageWaits says whether the note of repo's issue still waits for a
// person, read now. ok is false when it can't be read (answered on w).
func (s *Server) triageWaits(ctx context.Context, w http.ResponseWriter, r *http.Request, repo string, issue int) (waits, ok bool) {
	notes, _, err := s.triageNeeds().TriageNotesWaiting(ctx, repo, store.TriageNotesMax)
	if err != nil {
		s.Log.Warn("triage notes: reading those waiting", "repo", repo, "err", err)
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, triageSaveProblem, http.StatusServiceUnavailable)
		return false, false
	}
	return slices.ContainsFunc(notes, func(n store.TriageNote) bool { return n.Issue == issue }), true
}

// triageLabel is POST /r/{owner}/{name}/triage/label: Add the task label.
// Only a person signed in with GitHub, with write access asked fresh from
// GitHub, and only for a note that waits now. It adds the repository's
// task label, read from its settings, and no other, then saves that the
// issue has it, so the row leaves at once. Anything it can't check
// refuses (fail closed).
func (s *Server) triageLabel(w http.ResponseWriter, r *http.Request) {
	repo, issue, ok := s.triageAsk(w, r)
	if !ok {
		return
	}
	who, ok := s.personWith(w, r, repo, personAct{doing: "Adding the task label", do: "add the task label"})
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if waits, ok := s.triageWaits(ctx, w, r, repo, issue); !ok {
		return
	} else if !waits {
		s.liveFail(w, r, repo, triageGone, http.StatusConflict)
		return
	}
	if s.GitHub == nil {
		s.liveFail(w, r, repo, triageNoClient, http.StatusServiceUnavailable)
		return
	}
	label := ""
	if s.Router != nil {
		if cfg, err := s.Router.ConfigOf(repo); err == nil {
			label = strings.TrimSpace(cfg.Tasks.Label)
		}
	}
	if label == "" {
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, triageNoLabel, http.StatusServiceUnavailable)
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	if !s.triageApprove(ctx, w, r, repo, issue, who.Login) {
		return
	}
	if err := s.GitHub.AddIssueLabel(ctx, owner, name, issue, label); err != nil {
		var ge *github.Error
		if errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound) {
			s.liveFail(w, r, repo, "Mergepace may not change labels here (it needs Issues: write). Open #"+strconv.Itoa(issue)+" on the code host and add the label "+label+" yourself.", http.StatusForbidden)
			return
		}
		s.Log.Warn("triage notes: adding the task label", "repo", repo, "issue", issue, "err", err)
		s.liveFail(w, r, repo, triageHostProblem, http.StatusBadGateway)
		return
	}
	if err := s.triageNeeds().MarkTriageIssueLabelled(ctx, repo, issue); err != nil {
		// The label is on the issue: its event clears the row too.
		s.Log.Warn("triage notes: saving that the task label was added", "repo", repo, "issue", issue, "err", err)
	}
	s.Log.Info("triage notes: task label added", "repo", repo, "issue", issue, "by", who.Login)
	if s.liveApply(w, r, repo, triageCards) {
		return
	}
	http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
}

// triageApprove saves the issue's text, read now, as approved by the
// person pressing Add the task label (login), before the label is added.
// The label comes from the GitHub App, so its labeled event approves
// nothing (noteTaskText); without this the router would approve whatever
// text it first reads, and an outside author's edit made after the triage
// note was written would become the task. With the text approved here,
// an edit landing after this read no longer matches, and the router holds
// the task as edited after it was labelled. The router also trusts the
// App's label on an outside author's issue only through this approval: by
// a person with write access, of the text the issue has now (#6060). Saved
// before the label, so a
// failed save adds nothing. When the text can't be read or saved, or the
// router keeps no task texts, the press is refused and nothing is written
// (fail closed); it answers on w and reports false.
func (s *Server) triageApprove(ctx context.Context, w http.ResponseWriter, r *http.Request, repo string, issue int, login string) bool {
	if s.Router == nil || s.Router.TaskTexts == nil {
		s.liveFail(w, r, repo, triageNoTexts, http.StatusServiceUnavailable)
		return false
	}
	owner, name, _ := strings.Cut(repo, "/")
	text, updated, err := s.GitHub.IssueText(ctx, owner, name, issue)
	if err != nil {
		s.Log.Warn("triage notes: reading the issue's text before adding the task label", "repo", repo, "issue", issue, "err", err)
		s.liveFail(w, r, repo, triageTextProblem, http.StatusBadGateway)
		return false
	}
	// updated, the git host's time of the text read, lets the router tell
	// a later edit from this text; zero (not sent) only makes it stricter.
	if err := s.Router.TaskTexts.ApproveTaskText(ctx, repo, "#"+strconv.Itoa(issue), route.TextKey(text), login, s.Now(), updated); err != nil {
		s.Log.Warn("triage notes: saving the issue's text as approved", "repo", repo, "issue", issue, "err", err)
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, triageSaveProblem, http.StatusServiceUnavailable)
		return false
	}
	return true
}

// triageDismiss is POST /r/{owner}/{name}/triage/dismiss: Dismiss. With
// sign-in only a person with write access (asked fresh from GitHub) may;
// without it, whoever may open the pages. The note is dismissed for
// everyone, with who and when.
func (s *Server) triageDismiss(w http.ResponseWriter, r *http.Request) {
	repo, issue, ok := s.triageAsk(w, r)
	if !ok {
		return
	}
	by := ""
	if s.Auth != nil {
		who, ok := s.personWith(w, r, repo, personAct{doing: "Dismissing a triage note", do: "dismiss a triage note"})
		if !ok {
			return
		}
		by = who.Login
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	done, err := s.triageNeeds().DismissTriageNote(ctx, repo, issue, by, s.Now())
	if err != nil {
		s.Log.Warn("triage notes: dismissing one", "repo", repo, "issue", issue, "err", err)
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, triageSaveProblem, http.StatusServiceUnavailable)
		return
	}
	if !done {
		s.liveFail(w, r, repo, triageGone, http.StatusConflict)
		return
	}
	s.Log.Info("triage notes: dismissed", "repo", repo, "issue", issue, "by", by)
	if s.liveApply(w, r, repo, triageCards) {
		return
	}
	http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
}

// triageCards is the change either button makes to the kept cards: none.
// The rows are read again for each viewer from the saved notes, so the
// answer already shows the row gone.
func triageCards(*liveData) {}

// noteTriageIssue saves what an issues delivery says about an issue an
// outside author opened (the only issues a triage note can be about):
// whether it is closed (or deleted or moved away) and whether it has the
// task label, so a note's row leaves with no read at page load. It is
// saved whether or not a note came yet (for an author with write access,
// only when a note exists). A delivery without the issue's
// time saves nothing (it can't be ordered); settings that can't be read
// keep the saved label state.
func (s *Server) noteTriageIssue(ctx context.Context, event, repo string, p *webhookPayload) error {
	st := s.triageNeeds()
	if st == nil || event != "issues" || repo == "" || p.Issue == nil || p.Issue.PullRequest != nil || p.Issue.Number <= 0 {
		return nil
	}
	at := issueTime(p.Issue.UpdatedAt, time.Time{})
	if at.IsZero() {
		return nil
	}
	// An author who has write access now has no new state saved, except
	// for an issue whose note came while they were outside: its row must
	// still leave when the issue closes or gets the label.
	is := store.TriageIssue{At: at, OnlyIfNoted: !outsideAuthor(p.Issue.AuthorAssociation),
		Closed: p.Issue.State == "closed" || p.Action == "deleted" || p.Action == "transferred"}
	if s.Router != nil {
		if cfg, err := s.Router.ConfigOf(repo); err == nil && cfg.Tasks.Label != "" {
			is.LabelKnown = true
			is.Labelled = slices.ContainsFunc(p.Issue.Labels, func(l webhookLabel) bool { return strings.EqualFold(l.Name, cfg.Tasks.Label) })
		}
	}
	return st.NoteTriageIssue(ctx, repo, p.Issue.Number, is)
}
