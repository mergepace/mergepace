package web

import (
	"cmp"
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/todayline"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/needslist"
	"github.com/mergepace/mergepace/internal/web/wspages"
)

// repoAskNeed is the Needs-you item for a required file that waits for an
// answer only a person can give (license, security, owners): never made
// without it. Fields are the same picks as on Set up, answered here: the
// form posts to the same handler (Action) and comes back to Today. Each
// row's Link opens the step on Set up, only as a fallback.
type repoAskNeed struct {
	Rows   []reachedRow
	Fields []setupField
	Action string
	// Form is the item's form (the questions and the picks, drawn by Set
	// up's own picks template), which the row's one button submits.
	Form template.HTML
}

// repoAskFormID is the id of the form in the repository-files item.
const repoAskFormID = "repo-ask"

// repoAskForm draws the item's form: each question, then Set up's picks.
func (s *Server) repoAskForm(n *repoAskNeed) template.HTML {
	picks, err := s.partial("repo", "setupfields", n.Fields)
	if err != nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<form id="` + repoAskFormID + `" method="post" action="` + template.HTMLEscapeString(n.Action) + `" class="repo-ask" hx-boost="true"><input type="hidden" name="back" value="today">`)
	for _, r := range n.Rows {
		b.WriteString("<strong>" + template.HTMLEscapeString(r.Text) + "</strong><br>")
	}
	b.WriteString(string(picks) + "</form>")
	return template.HTML(b.String())
}

// repoAskNeedFor is the item for repo, for a viewer who may change its
// setup; nil when no required license or security is waiting for an answer.
func (s *Server) repoAskNeedFor(ctx context.Context, r *http.Request, repo string) *repoAskNeed {
	if s.Setup == nil {
		return nil
	}
	asks := s.requiredAsks(ctx, repo)
	if len(asks) == 0 {
		return nil
	}
	if ok, err := s.editAccess(ctx, r, repo, false); err != nil || !ok {
		return nil
	}
	n := &repoAskNeed{}
	for _, q := range asks {
		n.Rows = append(n.Rows, reachedRow{Text: q.Ask + " " + repoFileLabelOf(q.Kind) + " is required here.", Link: setupAt(repo)})
		n.Fields = append(n.Fields, s.repoFilesField(ctx, repo, q))
	}
	n.Action = repoPath(repo) + "/setup/" + setupRepoFilesTask
	n.Form = s.repoAskForm(n)
	return n
}

// optionalStep says a Setup row that is to do is one of the optional steps
// (usage reports, a second reviewer account): worth doing, but nothing waits
// for it, so it isn't one of the things that need a person (#3746). Today
// shows it as a quiet suggestion.
func optionalStep(r setupcheck.Row) bool {
	return r.Key == setupcheck.KeyUsageReport || r.Key == setupcheck.KeyReviewers
}

// needLine is the first thing that needs a person, as the answer banner
// names it: what it is and where its fix is.
type needLine struct {
	Text, Action, Href string
}

// FirstNeed is the first item of Needs you, in the order the list shows
// them, so the banner can name it ("Set up the usage report · Fix it");
// nil when none can be named. More is how many others the banner counts.
func (d liveData) FirstNeed() *needLine {
	repo := repoPath(d.Repo)
	switch {
	case len(d.Seen.Waiting) > 0:
		return &needLine{Text: "An agent isn't accepted yet", Action: "Open Agents", Href: repo + "/agents?open=" + agentspage.Known}
	case d.Recovery != nil && d.Recovery.NoCheck && len(d.Recovery.Apart) > 0:
		// Its buttons post, so the banner goes to the item; the
		// operator's reason stays in the item.
		return &needLine{Text: "Mergepace's team suggests a fix", Action: "See it", Href: "#waiting"}
	case d.Recovery != nil && !d.Recovery.NoCheck && !d.Recovery.onIt(d.Stuck):
		// Its button may post, so the banner goes to the item. Fixed words:
		// the helper's cause stays in the item, quoted and labelled.
		return &needLine{Text: "Work is stuck", Action: "See why", Href: "#waiting"}
	case len(d.Stuck) > 0:
		for _, it := range d.Stuck {
			if it.Kind == stuck.MainRed || it.OnIt || it.NoRush() {
				continue
			}
			href := it.URL
			if href == "" {
				href = repo
			}
			return &needLine{Text: strings.TrimSpace(it.Why), Action: "Fix it", Href: href}
		}
	}
	switch {
	case len(d.Over.ForYou) > 0:
		p := d.Over.ForYou[0]
		return &needLine{Text: fmt.Sprintf("#%d “%s” %s", p.Number, p.Title, p.Needs), Action: "Open it", Href: p.Link}
	case len(d.Held) > 0:
		if len(d.Held) == 1 {
			return &needLine{Text: strings.TrimSpace(d.Held[0].Ref + " isn't handed out yet"), Action: "See it", Href: "#waiting"}
		}
		return &needLine{Text: d.HeldTitle(), Action: "See it", Href: "#waiting"}
	case d.TurnOn != nil:
		// Its button posts, so the banner goes to the item.
		return &needLine{Text: "Watching only: agents get no tasks", Action: "See it", Href: "#waiting"}
	case d.RunsAs != nil:
		// The item's button posts (#3786), so the banner goes to it.
		return &needLine{Text: d.RunsAs.Text, Action: "See it", Href: "#waiting"}
	case d.APILimit != nil:
		return &needLine{Text: d.APILimit.Text, Action: "See GitHub calls", Href: d.APILimit.Href}
	case d.Rotation != "":
		return &needLine{Text: rotationTitle, Action: rotationAction, Href: rotationLink}
	case len(d.Refused) > 0:
		// The list shows it before the proposals (NeedRows): the banner
		// names the connection and links to its sign-in form.
		return &needLine{Text: d.Refused[0].Text(), Action: d.Refused[0].Action(), Href: d.Refused[0].Link}
	case len(d.Unread) > 0:
		r := unreadRow(d.Unread[0], d.Repo)
		return &needLine{Text: r.Title, Action: r.Action.Label, Href: r.Action.Href}
	case d.Proposals != nil && len(d.Proposals.Rows) > 0:
		// Apply and Skip post, so the banner goes to the item.
		return &needLine{Text: "Proposed: “" + d.Proposals.Rows[0].Title + "”", Action: "See it", Href: "#waiting"}
	case len(d.Looser) > 0:
		return &needLine{Text: d.Looser[0].Text, Action: d.Looser[0].Label, Href: d.Looser[0].Home}
	case len(d.Reached) > 0:
		return &needLine{Text: d.Reached[0].Text, Action: "Open Agents", Href: d.Reached[0].Link}
	case d.RepoAsk != nil && len(d.RepoAsk.Rows) > 0:
		// The pick is in the item (a form), so the banner goes to it.
		return &needLine{Text: d.RepoAsk.Rows[0].Text, Action: "Answer it", Href: "#waiting"}
	}
	if n := d.Over.SetupNeed; n != nil {
		return &needLine{Text: n.Text, Action: n.Action, Href: n.Href}
	}
	if d.SetupReq() > 0 {
		return &needLine{Text: "Finish setup: " + plural(d.SetupReq(), "step", "steps") + " left", Action: "Open setup", Href: setupAt(d.Repo)}
	}
	return nil
}

// NeedsMore is how many of the things that need a person come after the
// first one FirstNeed names.
func (d liveData) NeedsMore() int {
	return max(d.Waiting-1, 0)
}

// SetupReq is the Setup steps left that need a person: SetupTodo without
// the optional ones.
func (d liveData) SetupReq() int {
	return max(d.SetupTodo-d.SetupOptional, 0)
}

// HeldAllowable are the held rows an Allow all releases.
func (d liveData) HeldAllowable() []heldRow { return heldAllowable(d.Held) }

// heldTaskLines are repo_status's held lines for tasks held for a person:
// one for each, naming the file behind the hold (#4696).
func heldTaskLines(rows []heldRow) []string {
	var out []string
	for _, h := range rows {
		switch {
		case h.GivenBack:
			line := h.Ref + " waits for a person: builders gave it back twice with no pull request."
			if len(h.Todo) > 0 {
				line += " Still to do, from its Done when (the task's own text, from outside Mergepace): " + strings.Join(h.Todo, "; ") + "."
			}
			out = append(out, line+" Read its last comments; if it is already done, close the issue, otherwise correct it if needed and press Hand it out again on Today.")
		case h.ErrorAgain:
			out = append(out, h.Ref+" waits for a person: its error was seen again after a second fix, so no agent starts on it. Decide what to do next: press Hand it out again on Today for an agent, or close it.")
		case h.Fix:
			out = append(out, h.Ref+" isn't handed out: its Paths line can't be read. Correct it on the issue.")
		case h.File != "":
			out = append(out, h.Ref+" waits for a person to allow it: it reaches "+h.File+".")
		default:
			out = append(out, h.Ref+" waits for a person to allow it: "+strings.ToLower(h.Why[:1])+h.Why[1:])
		}
	}
	return out
}

// Needs you as shared rows (#4134, "Layout (amendment, 2026-11-20)"): every
// item is one row, with a title, one short line (twelve words or fewer), a
// pill and one button that does the fix. What a row leaves out (files,
// agent names, logins, the long sentences) is folded under Details, so no
// path, glob or login shows outside it.

// needKindTitles are the stuck kinds' row titles, in plain words.
var needKindTitles = map[string]string{
	stuck.ReviewWaiting:      "Review is overdue",
	stuck.ReviewNotStarted:   "No review has started",
	stuck.ChangesNotFixed:    "Requested changes not fixed",
	stuck.ChangesUnchecked:   "Changes were requested",
	stuck.FailingNotFixed:    "Failing tests not fixed",
	stuck.ApprovedNotMerged:  "Approved but not merged",
	stuck.MergeFailed:        "Merge refused",
	stuck.StartBlocked:       "No agent can start",
	stuck.MergeConflict:      "Merge conflict",
	stuck.ClaimQuiet:         "An agent has gone quiet",
	stuck.NoAgent:            "No agent is working",
	stuck.WaitingDone:        "Blocking work is done",
	stuck.MainRed:            "Tests on main fail",
	stuck.NoMerges:           "Nothing has merged lately",
	stuck.Held:               "Task held",
	stuck.CINotStarted:       "CI doesn't start",
	stuck.CIBlocked:          "Tests wait for a machine",
	stuck.CIStopped:          "CI stopped",
	stuck.FlakyTest:          "A test fails at random",
	stuck.ReviewNotCounted:   "A review didn't count",
	stuck.NoChanges:          "An agent made no changes",
	stuck.NeedsAnswer:        "A question waits for you",
	stuck.QuestionSettled:    "A question is answered",
	stuck.PathsUnread:        "Task files can't be read",
	stuck.WaitingNotTask:     "Depends on a non-task",
	stuck.SendBackRounds:     "Sent back too many times",
	stuck.TaskDoneElsewhere:  "A task is done elsewhere",
	stuck.IssueDoneElsewhere: "An issue is done elsewhere",
	stuck.AbandonedDraft:     "Draft pull request abandoned",
	stuck.PullBlocksTasks:    "A pull request blocks tasks",
	stuck.ChecksMissing:      "Checks are missing",
	stuck.PausedWork:         "Paused", // pausedRow says how many changes wait
}

// squashSpace is s on one line: every run of white space becomes one space.
func squashSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// stuckPill is the pill's word: what kind of thing the item is about.
func stuckPill(l stuckLine) string {
	switch l.Kind {
	case stuck.NeedsAnswer, stuck.QuestionSettled:
		return "Question"
	case stuck.MainRed, stuck.FlakyTest, stuck.FailingNotFixed, stuck.CIStopped, stuck.CINotStarted, stuck.CIBlocked, stuck.ChecksMissing:
		return "Test"
	case stuck.Held, stuck.TaskDoneElsewhere, stuck.IssueDoneElsewhere, stuck.PathsUnread, stuck.WaitingDone, stuck.WaitingNotTask:
		return "Task"
	}
	if l.SetAside != "" {
		return "Task"
	}
	if strings.HasPrefix(strings.TrimSpace(l.Ref), "PR #") {
		return "Pull request"
	}
	return "Stuck"
}

// needPost is a Needs-you button that posts to the repository's path and
// answers in the live part.
func (d liveData) needPost(label, path string, pairs ...string) *uiAction {
	a := uiPostAction(label, repoPath(d.Repo)+path, pairs...)
	a.Target, a.Swap = "#live", "innerHTML"
	return a
}

// needLink is a Needs-you button that opens a page.
func needLink(label, href string) *uiAction { return &uiAction{Label: label, Href: href} }

// needWhy is the quiet "Why" button of a row about a pull request or a
// task: it opens that item's why page (whyPRPath, whyTaskPath).
func needWhy(href string) *uiAction { return &uiAction{Label: "Why", Href: href} }

// needSince is "Waiting since <time>", the line of an item that began at t.
func needSince(t time.Time) template.HTML {
	if t.IsZero() {
		return ""
	}
	return "Waiting since " + when(t)
}

// stuckRow is the i-th "Stuck now" item as a row, with a "Why" link when
// it is about a pull request or a task.
func (d liveData) stuckRow(i int, l stuckLine) uiRow {
	r := d.stuckRowBase(i, l)
	repo := d.Repo
	if strongWaits(l) {
		// A strong task no connection of its size can take (#21): it
		// never runs lighter, so the one fix is a strong connection.
		n := 0
		for _, o := range d.Stuck {
			if strongWaits(o) {
				n++
			}
		}
		r.Title = plural(n, "strong task waits", "strong tasks wait")
		r.Details = []string{l.Why, "Strong tasks never run on a lighter model. Add a connection that runs a strong model: Mergepace reads its size from its first run."}
		r.Action = needLink("Add a strong connection", repoPath(repo)+"/agents?open=addagent&role=builder&tier=strong")
		r.Also = nil
	}
	if kind, pr, ok := kindWaits(l); ok {
		// A needed kind's review that no agent can do (#1234): connect
		// one, or a person approves (that counts for the kind).
		r.Title = kind + " review of #" + strconv.Itoa(pr) + " waits"
		r.Details = []string{l.Why, "Or approve it yourself on the code host: a person's approval counts for the " + kind + " review."}
		r.Action = needLink("Add a strong reviewer", repoPath(repo)+"/agents?open=addagent&role=reviewer&tier=strong")
		r.Also = []*uiAction{needLink("Open it", whyPRPath(repo, pr))}
		return r
	}
	switch ref := strings.TrimSpace(l.Ref); {
	case l.SetAside != "":
		r.Href = whyTaskPath(repo, l.SetAside)
		r.Also = append(r.Also, needWhy(r.Href))
	case l.Kind == stuck.NeedsAnswer && strings.HasPrefix(ref, "#"):
		r.Href = whyTaskPath(repo, ref)
	case strings.HasPrefix(ref, "PR #"):
		if n, err := strconv.Atoi(strings.TrimPrefix(ref, "PR #")); err == nil && n > 0 {
			r.Href = whyPRPath(repo, n)
			r.Also = append(r.Also, needWhy(r.Href))
		}
	}
	if l.Note != "" && l.Kind != stuck.NeedsAnswer {
		// What a press on this row just did (pressNotes).
		r.Note = &uiNotice{Tone: toneOK, Text: l.Note}
	}
	if l.Kind == stuck.NeedsAnswer {
		if q := askedWords(l); q != "" {
			// What it asks, above the answers; the details needn't quote it.
			line := template.HTML(template.HTMLEscapeString(q))
			if r.Title == squashSpace(q) {
				line = "" // the title already is the whole question
			} else {
				r.Whole = q
			}
			if line != "" && r.LineHTML != "" {
				line += "<br>" + r.LineHTML
			} else if line == "" {
				line = r.LineHTML
			}
			r.LineHTML, r.Details = line, r.Details[1:]
		}
		// A question's options as buttons, for a person who may answer
		// (#5269); after a press, what it did instead. Decisions are one
		// link away for everyone.
		switch {
		case l.Note != "":
			r.Note = &uiNotice{Tone: toneOK, Text: l.Note}
		case d.CanAnswer && len(l.Options) > 0:
			r.Answers = d.answerButtons(l)
		}
		r.Also = append(r.Also, needLink("See all decisions", decisionsAt(repo)))
	}
	return r
}

// errorAgainNext is what a person does with a task whose error came back
// after a second fix.
const errorAgainNext = "Decide what to do next: look at the error yourself, hand it out again for an agent, or close it."

// kindWaits reports whether l is the dispatcher's hold for a needed kind
// of reviewer that no agent can do (dispatch.KindNoStrongWhy: no strong
// reviewer connection works), and for which kind and pull request: its
// words are made again from those to be sure.
func kindWaits(l stuckLine) (kind string, pr int, ok bool) {
	if l.Kind != stuck.StartBlocked {
		return "", 0, false
	}
	at := strings.Index(l.Why, " review of #")
	if at < 0 {
		return "", 0, false
	}
	from := strings.LastIndex(l.Why[:at], "The ")
	if from < 0 {
		return "", 0, false
	}
	kind = l.Why[from+len("The ") : at]
	num, _, _ := strings.Cut(l.Why[at+len(" review of #"):], " ")
	pr, err := strconv.Atoi(num)
	if err != nil || pr <= 0 || kind == "" || !strings.Contains(l.Why, dispatch.KindNoStrongWhy(kind, pr)) {
		return "", 0, false
	}
	return kind, pr, true
}

// strongWaits reports whether l says strong work waits because no
// connection of that size or stronger works (the dispatcher's tier-only
// no_launcher hold, as stuck lists it), not because of a limit.
func strongWaits(l stuckLine) bool {
	return l.Kind == stuck.StartBlocked && strings.Contains(l.Why, ": the work needs a strong agent and no ")
}

func (d liveData) stuckRowBase(i int, l stuckLine) uiRow {
	repo := repoPath(d.Repo)
	r := uiRow{Href: l.URL, Pill: &uiPill{Text: stuckPill(l), Tone: toneWarn}, LineHTML: needSince(l.Since)}
	if l.Kind == stuck.FlakyTest && !l.Since.IsZero() {
		r.LineHTML = "Last failed " + when(l.Since)
	}
	switch {
	case l.GivenBack:
		r.Title = l.SetAside
		if l.Title != "" {
			r.Title += " “" + l.Title + "”"
		}
		r.LineHTML = "Given back twice with no pull request"
		r.Details = []string{l.Reason, "Read its last comments: if it is already done, close it; if not, correct it if needed and hand it out again."}
		for _, t := range l.Todo {
			r.Details = append(r.Details, "Still to do: "+t)
		}
	case l.ErrorAgain:
		r.Title = l.SetAside
		if l.Title != "" {
			r.Title += " “" + l.Title + "”"
		}
		r.LineHTML = "Its error came back after a second fix"
		r.Details = []string{l.Reason, errorAgainNext}
	case l.SetAside != "":
		r.Title = l.SetAside
		r.LineHTML = "Needs a person or a split: " + template.HTML(plural(l.Rounds, "review round", "review rounds"))
		r.Details = []string{l.PageFix()}
	default:
		r.Title = needKindTitles[l.Kind]
		switch {
		case r.Title == "":
			r.Title = "Needs a look"
		case l.Kind == stuck.StartBlocked && len(l.Refs) > 0:
			r.Title = "No reviewer can start" // it stands for pull requests that wait for one
		}
		if strings.HasPrefix(l.Ref, "#") || strings.HasPrefix(l.Ref, "PR #") {
			r.Title += " " + strings.TrimPrefix(l.Ref, "PR ")
		} else if l.Kind == stuck.Held {
			r.Title = "New work is held" // no task named: the repository's new work
		} else if l.Kind == stuck.FlakyTest && len(l.Refs) > 0 {
			// Named by its first test: several groups can be in one job.
			r.Title = strings.TrimSuffix(cutRunes(l.Refs[0], 80), ".") + " and " + plural(len(l.Refs)-1, "more test", "more tests") + " failed together"
		} else if ref := strings.TrimSpace(l.Ref); l.Kind == stuck.FlakyTest && ref != "" {
			// Which test, as its issue's title says it: several of these
			// rows would otherwise read the same.
			r.Title = r.Title + ": " + cutRunes(ref, 80)
		}
		if q := questionTitle(askedWords(l)); l.Kind == stuck.NeedsAnswer && q != "" {
			r.Title = q // the question itself, as text
		}
		fix := l.Fix
		if l.URL != "" || l.RulesPage() != "" || l.AgentsPage() != "" || l.Copy != "" {
			fix = l.PageFix()
		}
		r.Details = []string{l.Why, fix}
		if l.Kind == stuck.ApprovedNotMerged && len(l.Refs) > 1 || l.Kind == stuck.StartBlocked && len(l.Refs) > 0 {
			// Several pull requests behind one holder, or behind a reviewer
			// that can't start: one row, the list folded under it (#5808). A
			// single one behind a holder stays as it is.
			r.Fold = groupedRefsFold(l)
		}
	}
	if l.SetAside != "" || l.GivenBack {
		if d.CanHandOut {
			r.Action = d.needPost("Hand it out again", "/tasks/hand-out-again", "task", l.SetAside)
			if l.URL != "" {
				r.Also = []*uiAction{{Label: "Open it", Href: l.URL}}
			}
		} else {
			r.Action = needLink("Open it", l.URL)
			r.Details = append(r.Details, "Someone with write access, signed in with GitHub, can hand it out again here.")
		}
		if l.GivenBack && l.URL != "" && d.CanHandOut {
			r.Also = []*uiAction{{Label: "Close on GitHub ↗", Href: l.URL}}
		}
		if l.ErrorAgain && d.CanHandOut {
			r.Also = append(r.Also, needLink("Close it", repoPath(d.Repo)+"/tasks?remove="+url.QueryEscape(l.SetAside)))
		}
		return r
	}
	switch {
	case l.Kind == stuck.PausedWork:
		d.pausedRow(&r, l)
	case l.Kind == stuck.CINotStarted:
		r.Action = d.needPost("CI is fixed", "/ci-fixed")
	case l.Kind == stuck.QuestionSettled:
		r.Action = d.needPost("Remove "+l.RemoveLabel, "/remove-question-label", "ref", l.Ref)
	case l.Copy != "":
		// Needs you has the texts of several repositories.
		id := "copy-stuck-" + strconv.Itoa(i) + "-" + needslist.ID(d.Repo)
		r.Fold = &uiFold{Summary: "Task to copy", Extra: template.HTML(`<textarea readonly rows="3" id="` + id + `" aria-label="Task to copy">` + template.HTMLEscapeString(l.Copy) + `</textarea>`)}
		r.Action = &uiAction{Label: "Copy", Copy: id}
	case l.Fix == stuck.NoReviewerFix:
		r.Action = needLink("Add an agent", repo+"/agents?open=addagent")
		r.Also = []*uiAction{needLink("Open Merging", repo+"/merging")}
	case l.Fix == stuck.NoReviewerRulesFix:
		r.Action = needLink("Add an agent", repo+"/agents?open=addagent")
		r.Also = []*uiAction{needLink("Open Knowledge", repo+"/knowledge")}
	case l.AgentsPage() != "" || l.RulesPage() != "":
		// The pages the fix names: the first is the button, the other the
		// quiet one.
		var pages []*uiAction
		if p := l.AgentsPage(); p != "" {
			pages = append(pages, needLink("Open Agents", p))
		}
		if p := l.RulesPage(); p != "" {
			pages = append(pages, needLink("Open Merging", p))
		}
		r.Action, r.Also = pages[0], pages[1:]
	case l.URL != "":
		r.Action = needLink("Open it", l.URL)
	default:
		r.Action = needLink("Open Agents", repo+"/agents")
	}
	d.startBuilderRow(&r, l)
	d.runAgainRow(&r, l)
	return r
}

// pausedRow makes r the one row for everything the repository's pause holds
// (#1574): how many changes wait, and Resume for an admin. For everyone else
// it says who can.
func (d liveData) pausedRow(r *uiRow, l stuckLine) {
	// The panel that resumes asks first, with what comes back.
	title, open, label, who := wspages.Paused, uiAction{Href: todayPath(d.Repo) + "?open=pause", Get: repoPath(d.Repo) + "/panel/pause"}, "Resume", "resume it"
	if l.Fix == stuck.ResumeStartsFix {
		title, open, label, who = wspages.StartsPaused, uiAction{Href: agentsAt(d.Repo, "z_nostart"), Get: repoPath(d.Repo) + "/panel/z_nostart"}, "Resume starts", "resume starts"
	}
	r.Title = title + ": new work waits"
	if n := len(l.Refs); n > 0 {
		r.Title = title + ": " + plural(n, "change waits", "changes wait")
		r.Fold = groupedRefsFold(l)
	}
	r.Pill, r.Href = &uiPill{Text: "Paused", Tone: toneWarn}, open.Href
	r.Details = []string{l.Why}
	if !d.CanResume {
		r.Line, r.LineHTML = "Only an admin of this repository can "+who+". Ask one of them.", ""
		return
	}
	open.Label, open.Target, open.Swap = label, "#panel", "outerHTML"
	r.Action = &open
}

// pullNeedRow is a pull request that waits for a person as a row, in the words
// of the repository's own code host.
func (d liveData) pullNeedRow(p overviewPull) uiRow {
	r := d.pullRow(p)
	if d.host == nil {
		r.Line = "#" + strconv.Itoa(p.Number) + " · " + r.Line
		return r
	}
	r.Line = d.host.Nouns.ChangeRef(p.Number) + " · " + inWordsOf(d.host, r.Line)
	for i, text := range r.Details {
		r.Details[i] = inWordsOf(d.host, text)
	}
	for _, a := range append([]*uiAction{r.Action}, r.Also...) {
		if a != nil {
			a.Label = inWordsOf(d.host, a.Label)
		}
	}
	return r
}

// pullRow is pullNeedRow in the main host's words.
func (d liveData) pullRow(p overviewPull) uiRow {
	r := uiRow{Title: todayline.PullTitle(p.Title, p.Number), Href: whyPRPath(d.Repo, p.Number), Pill: &uiPill{Text: "Needs you", Tone: toneWarn}, Details: []string{p.Facts}, Fold: approverFold(p.Summary)}
	open := &uiAction{Label: "Open on GitHub ↗", Href: p.Link}
	switch {
	case p.YouMerge:
		r.Line, r.Details = "Ready to merge. People merge here.", []string{"Tests pass and the merge rules allow it."}
		r.Action = &uiAction{Label: "Merge on GitHub ↗", Href: p.Link}
	case p.AllowTask != "":
		r.Line = "It changes agent rules or CI: allow it or close it."
		r.Details = append(r.Details, "Allow "+p.AllowTask+" for the files it changes, and the merge rules decide it as usual. If it shouldn't change them, close it on GitHub.")
		if p.PlannerUnread {
			r.Line = "Its task's planner record couldn't be read: allow it or close it."
			r.Details[len(r.Details)-1] = "Mergepace couldn't read the planner's record of " + p.AllowTask + ", so it can't tell who wrote the task. Allow " + p.AllowTask + " and the merge rules decide it as usual. If it shouldn't merge, close it on GitHub."
		}
		if d.CanAllow {
			r.Action = d.needPost("Allow", "/tasks/allow", "task", p.AllowTask, "pr", strconv.Itoa(p.Number))
			r.Also = []*uiAction{open}
		} else {
			r.Action = open
			r.Details = append(r.Details, d.AllowNote)
		}
	case p.NoTask && !p.Short:
		r.Line = "Approve it on GitHub, or close it there."
		r.Action = &uiAction{Label: "Approve on GitHub ↗", Href: p.Link}
	case p.Short:
		r.Line = "No one else can approve it."
		can := fmt.Sprintf("only %d other people can", p.Can)
		switch p.Can {
		case 0:
			can = "no one else can"
		case 1:
			can = "only 1 other person can"
		}
		why := "Your agents open pull requests under your GitHub account, so GitHub doesn't let you approve this one"
		if d.host != nil { // the rule there is Mergepace's own, not the host's
			why = "Your agents open pull requests under your GitHub account, so your approval doesn't count on this one"
		}
		r.Details = append(r.Details, why+", and "+can+". Add a reviewer with its own account, or change the rule.")
		r.Action = needLink("Add a reviewer account", mergingAt(d.Repo, "z_trusted"))
		r.Also = []*uiAction{needLink("Change the rule", mergingPath(d.Repo))}
	default:
		r.Line = p.Needs
		then := " approve, the agent merges it on its next run, or you can merge it on GitHub."
		if p.PeopleMerge {
			then = " approve, you can merge it on GitHub."
		}
		r.Details = append(r.Details, "After "+d.People(p.People)+then)
		r.Action = &uiAction{Label: "Approve on GitHub ↗", Href: p.Link}
	}
	return r
}

// markOnIt is lines with OnIt set on those Mergepace is dealing with at now.
// A task set aside always waits for a person. It is a copy: the cached lines
// are shared.
func markOnIt(lines []stuckLine, now time.Time) []stuckLine {
	out := slices.Clone(lines)
	for i, l := range out {
		out[i].OnIt = l.SetAside == "" && l.ByItself(now)
	}
	return out
}

// onItRow is r marked as Mergepace's to deal with, when it is.
func onItRow(r uiRow, onIt bool) uiRow {
	if onIt {
		r.OnIt, r.Pill = true, &uiPill{Text: "On it"}
	}
	return r
}

// NeedRows is Needs you as shared rows, in the order the list has always
// had: agents to accept, what is stuck, pull requests for people, held
// tasks, then the repository's own questions and setup. The first button is
// the filled one: one per list.
func (d liveData) NeedRows() []uiRow {
	repo := repoPath(d.Repo)
	var out []uiRow
	// quiet are the rows whose button stays outlined (a split that goes
	// ahead on its own after 24 hours).
	var quiet []bool
	add := func(r uiRow, q ...bool) {
		r.Include = seenInclude
		out = append(out, r)
		quiet = append(quiet, len(q) > 0 && q[0])
	}
	if d.PullsUnread {
		add(uiRow{Title: "Couldn't read pull requests", Line: "Some may wait for you. Try again in a moment.",
			Pill:   &uiPill{Text: "Check", Tone: toneWarn},
			Action: &uiAction{Label: "Try again", Href: repo, Get: repo + "/live", Target: "#live", Swap: "innerHTML"}})
	}
	for _, a := range d.Seen.Waiting {
		r := uiRow{Title: "Agent not accepted yet", LineHTML: "It gets no work until an admin accepts it", Pill: &uiPill{Text: "New agent", Tone: toneWarn},
			Details: []string{a.Line}, Action: needLink("Open Agents", repo+"/agents?open="+agentspage.Known)}
		if d.Seen.Admin {
			r.Action = d.needPost("Accept", "/agents/accept", "agent", a.Name)
		}
		add(r)
	}
	if n := d.Seen.WaitingMore; n > 0 {
		add(uiRow{Title: plural(n, "more agent", "more agents") + " not accepted yet", Line: "They get no work until an admin accepts them.",
			Pill: &uiPill{Text: "New agent", Tone: toneWarn}, Action: needLink("See agents", d.Seen.OpenLink())})
	}
	if n := d.Recovery; n != nil {
		if !n.NoCheck {
			add(onItRow(d.recoveryRow(*n), n.onIt(d.Stuck)))
		}
		for _, f := range n.Apart {
			add(d.teamFixRow(f, n.TeamAdmin))
		}
	}
	if n := d.TokenReport; n != nil {
		if len(n.List) > 0 {
			add(d.tokenRow(*n))
		}
		for _, r := range d.silentRows(*n) {
			add(r)
		}
	}
	strongRow := false // one row stands for every strong task that waits
	for i, l := range d.Stuck {
		if strongWaits(l) {
			if strongRow {
				continue
			}
			strongRow = true
		}
		r := onItRow(d.stuckRow(i, l), l.OnIt)
		r.NoRush = l.NoRush()
		if l.OnIt && l.Kind == stuck.Held && !strings.Contains(l.Ref, "#") {
			r.Title = "New work waits" // for something, not for a person
		}
		add(r)
	}
	for _, it := range d.FlakyClose {
		add(d.flakyCloseRow(it))
	}
	for _, it := range d.DoneClose {
		add(d.doneCloseRow(it))
	}
	for _, p := range d.Over.ForYou {
		row := d.pullNeedRow(p)
		row.Details = append(row.Details, checklistNeedLines(p)...)
		row.Also = append(row.Also, needWhy(whyPRPath(d.Repo, p.Number)))
		add(row)
	}
	if len(d.Held) > 0 {
		r := uiRow{Title: d.HeldTitle(), Line: "An agent can take each one once it is allowed.", Pill: &uiPill{Text: "Held", Tone: toneWarn}}
		for _, h := range d.Held {
			line := h.Ref
			if h.Title != "" {
				line += " “" + h.Title + "”"
			}
			r.Details = append(r.Details, line+": "+h.Why)
		}
		if !d.CanAllow && d.AllowNote != "" {
			r.Details = append(r.Details, d.AllowNote)
		}
		switch allow := d.HeldAllowable(); {
		case d.CanAllow && len(allow) > 0:
			pairs := make([]string, 0, 2*len(allow))
			for _, h := range allow {
				pairs = append(pairs, "task", h.Ref)
			}
			label := "Allow"
			if len(allow) > 1 {
				label = "Allow all"
			}
			r.Action = d.needPost(label, "/tasks/allow", pairs...)
		default:
			r.Action = needLink("Open it", d.Held[0].Link)
		}
		// A task whose Paths line can't be read is corrected on its issue.
		for _, h := range d.Held {
			if h.Fix && h.Link != "" {
				fix := needLink("Correct it on GitHub ↗", h.Link)
				if r.Action.Post == "" && r.Action.Href == h.Link {
					r.Action = fix
				} else {
					r.Also = append(r.Also, fix)
				}
				break
			}
		}
		add(r)
	}
	if n := d.Triage; n != nil {
		for _, r := range d.triageRows(n) {
			add(r)
		}
	}
	for _, r := range d.Findings.rows(d.Over.conflicts()) {
		add(r)
	}
	if n := d.TurnOn; n != nil {
		r := uiRow{Title: "Watching only", Line: "Agents get no tasks until you turn it on.", Pill: &uiPill{Text: "Off", Tone: toneWarn}, Action: d.needPost("Turn on", "/mode", "mode", n.Mode)}
		if n.Mode == "" {
			r.Line, r.Action = "Agents get no tasks until an admin turns it on.", needLink("Open Merging", repo+"/merging?open=who")
		}
		add(r)
	}
	if n := d.RunsAs; n != nil {
		add(uiRow{Title: "Reviewer approvals now count", Line: "A reviewer now runs as an account.", Pill: &uiPill{Text: "Looser", Tone: toneWarn},
			Details: []string{n.Text}, Action: &uiAction{Label: "See the change", Post: n.Action}})
	}
	if n := d.APILimit; n != nil {
		add(apiLimitRow(n))
	}
	if d.Rotation != "" {
		add(rotationRow(d.Rotation))
	}
	if t := d.TestFiles; t != nil {
		for _, pat := range t.Patterns {
			r := uiRow{Title: "New test files found", Line: "Accept them to count them as tests.", Pill: &uiPill{Text: "Looser", Tone: toneWarn},
				Details: []string{pat, "Until then, these files don't count as tests on pull requests (“Code without tests”)."}}
			if t.Admin {
				r.Action = d.needPost("Accept", "/test-files/accept", "test", pat)
				r.Loosens = []string{"Accept counts the files " + pat + " as tests, so a pull request with only these passes “Code without tests”."}
				r.Also = []*uiAction{d.needPost("Ignore", "/test-files/ignore", "test", pat)}
			} else {
				r.Line = "An admin can accept them."
				r.Action = needLink("Open Merging", repo+"/merging")
			}
			add(r)
		}
	}
	if n := d.RiskyNew; n != nil {
		add(d.riskyNewRow(n))
	}
	for _, n := range d.Joined {
		add(d.joinedRow(n))
	}
	for _, rv := range d.Skills {
		add(d.skillNeedRow(rv))
	}
	for _, n := range d.Refused {
		add(n.row())
	}
	for _, u := range d.Unread {
		add(unreadRow(u, d.Repo))
	}
	for _, w := range d.Waive {
		id := fmt.Sprintf("let-merge-%d-%s", w.PR, w.Principle)
		use := d.needPost("Let it merge", "/principles/let-merge", "pr", strconv.Itoa(w.PR), "head", w.Head, "principle", w.Principle, "looser", "yes")
		add(uiRow{ID: id, Title: w.Text, Href: w.Link, Line: "Open it, then fix it or close it.", Pill: &uiPill{Text: "Blocked", Tone: toneWarn},
			Details: []string{"A newer commit that passes can merge."},
			Fold:    &uiFold{Summary: "Let it merge", Looser: uiLooserAsk(id+"-ask", use, nil, w.Looser()).In(looser.Of(looser.OneMerge))},
			Also:    []*uiAction{needWhy(whyPRPath(d.Repo, w.PR))},
			Action:  &uiAction{Label: "Look at it ↗", Href: w.Link}})
	}
	if pr := d.Proposals; pr != nil {
		for _, p := range pr.Rows {
			add(d.proposalNeedRow(p), p.Split != nil && p.Split.Agreed)
		}
	}
	if len(d.Looser) > 0 {
		for _, u := range noteUIRows(d.Looser) {
			u.Pill = &uiPill{Text: "Looser", Tone: toneWarn}
			if len(u.Also) > 0 {
				u.Also[0].Plain, u.Also[0].Target = true, ""
				u.Also[0].Fields = append(u.Also[0].Fields, uiField{Name: "back", Value: repo})
			}
			add(u)
		}
	}
	for _, rc := range d.Reached {
		add(uiRow{Title: "A usage budget is full", Line: "Agents wait until it starts over.", Pill: &uiPill{Text: "Limit", Tone: toneWarn},
			Details: []string{rc.Text}, Action: needLink("Open Agents", rc.Link)})
	}
	if a := d.RepoAsk; a != nil && len(a.Rows) > 0 {
		add(uiRow{ID: "repo-ask-row", Title: "Required files need your answer", Line: "Pick below and Mergepace adds them.", Pill: &uiPill{Text: "Setup", Tone: toneWarn},
			Extra: a.Form, Action: uiFormAction("Add them", repoAskFormID, "", ""), Also: []*uiAction{needLink("Open Setup", a.Rows[0].Link)}})
	}
	if d.FilesOffer != nil {
		add(*d.FilesOffer, true)
	}
	switch n := d.Over.SetupNeed; {
	case n != nil:
		act := needLink(n.Action, n.Href)
		if n.Agents && d.startFix != nil {
			act = d.startFix
		}
		add(uiRow{Title: n.Text, Line: "Until then, some work may wait.", Pill: &uiPill{Text: "Setup", Tone: toneWarn}, Action: act})
	case d.SetupReq() > 0:
		add(uiRow{Title: "Finish setup", Line: plural(d.SetupReq(), "step", "steps") + " left.", Pill: &uiPill{Text: "Setup", Tone: toneWarn}, Action: needLink("Open setup", setupAt(d.Repo))})
	}
	for i := range out {
		if len(out[i].Answers) > 0 {
			break // its recommended answer is filled, or none is
		}
		if a := out[i].Action; a != nil && !quiet[i] {
			a.Primary = true
			break
		}
	}
	return out
}

// proposalNeedRow is an improvement proposal, or a split of a task set
// aside, as a row.
func (d liveData) proposalNeedRow(p proposalRow) uiRow {
	pr := d.Proposals
	id := strconv.FormatInt(p.ID, 10)
	r := uiRow{ID: "proposal-" + id, Pill: &uiPill{Text: "Proposal", Tone: toneWarn}}
	if sp := p.Split; sp != nil {
		r.Title, r.Href = sp.Task+" was set aside after "+plural(sp.Rounds, "review round", "review rounds"), sp.TaskURL
		r.Line = fmt.Sprintf("Split it into %d smaller tasks?", len(sp.Titles))
		for _, t := range sp.Titles {
			r.Details = append(r.Details, "“"+t+"”")
		}
		if sp.Agreed {
			r.Details = append(r.Details, "Agreed on its own after 24 hours. The planner files it next; Apply split does it now.")
		} else {
			r.Details = append(r.Details, fmt.Sprintf("Apply split opens them as tasks, closes pull request #%d and closes %s. With no answer in 24 hours, the planner splits it.", sp.PR, sp.Task))
		}
		if p.Why != "" {
			r.Details = append(r.Details, "Why, as the planner wrote it: "+p.Why)
		}
		if !pr.Admin {
			r.Details = append(r.Details, "An admin can apply or close this.")
		}
		if !pr.HandOut {
			r.Details = append(r.Details, "Someone with write access, signed in with GitHub, can hand it out again.")
		}
		switch {
		case pr.Admin:
			r.Action = d.needPost("Apply split", "/proposals/"+id+"/apply")
			if pr.HandOut {
				r.Also = append(r.Also, d.needPost("Hand it out again", "/tasks/hand-out-again", "task", sp.Task))
			}
			r.Also = append(r.Also, d.needPost("Close", "/proposals/"+id+"/skip"))
		case pr.HandOut:
			r.Action = d.needPost("Hand it out again", "/tasks/hand-out-again", "task", sp.Task)
		default:
			r.Action = needLink("Open it", sp.TaskURL)
		}
		return r
	}
	r.Title = "Proposed: “" + p.Title + "”"
	r.Line = "Apply it or skip it."
	if p.Apply == "Turn on" {
		r.Line = "Turn it on or skip it."
	}
	if p.Looser {
		r.Pill = &uiPill{Text: "Looser", Tone: toneWarn}
	}
	r.Details = []string{p.What}
	if p.Why != "" {
		r.Details = append(r.Details, "Why, as the improver wrote it: "+p.Why)
	}
	if p.Text != "" {
		label := p.TextLabel
		if label == "" {
			label = "The text"
		}
		r.Fold = &uiFold{Summary: label, Extra: template.HTML(`<pre class="outside">` + template.HTMLEscapeString(p.Text) + `</pre>`)}
	}
	if pr.Admin {
		r.Action = d.needPost(cmp.Or(p.Apply, "Apply"), "/proposals/"+id+"/apply")
		r.Also = []*uiAction{d.needPost("Skip", "/proposals/"+id+"/skip")}
	} else {
		r.Line = "An admin can apply this."
		r.Action = needLink("Open Merging", mergingPath(d.Repo))
	}
	return r
}

// groupedRefsFold is the folded list of a grouped item's pull requests, each
// a link when its address is known.
func groupedRefsFold(l stuckLine) *uiFold {
	var b strings.Builder
	b.WriteString("<ul>")
	for i, ref := range l.Refs {
		b.WriteString("<li>")
		if i < len(l.RefURLs) && l.RefURLs[i] != "" {
			fmt.Fprintf(&b, `<a href="%s">%s</a>`, template.HTMLEscapeString(l.RefURLs[i]), template.HTMLEscapeString(ref))
		} else {
			b.WriteString(template.HTMLEscapeString(ref))
		}
		b.WriteString("</li>")
	}
	b.WriteString("</ul>")
	return &uiFold{Summary: plural(len(l.Refs), "pull request", "pull requests") + " waiting", Extra: template.HTML(b.String())}
}

// checklistNeedLines are the pull request checklist's lines for a pull
// request that waits for a person (#6112), added to its Needs you row under
// a heading: what it seems to miss, in plain words with the next step, each
// line once. The agent that opened it is the one to act, and nothing is
// held: it is a reminder. Nil when nothing is missing, so the lines leave
// once the pull request is fixed or says why.
func checklistNeedLines(p overviewPull) []string {
	if len(p.Checklist) == 0 {
		return nil
	}
	return append([]string{"The pull request checklist (a reminder for the agent that opened it; it doesn't hold the merge):"}, p.Checklist...)
}

// refusedNeed is the Needs you item of one workspace document connection
// whose source refuses Mergepace's sign-in (#1260; docs/design/docsources,
// "When a source says no"), or that stopped as the person who signed in
// for it left the workspace (#1366): one for the connection, never one for
// each document. Link opens the connection's form on Settings › Workspace ›
// Documents.
type refusedNeed struct {
	docconnect.Refused
	Link string
}

// row is the item as a Needs you row.
func (n refusedNeed) row() uiRow {
	return uiRow{Title: n.Text(), Line: n.Line(), Pill: &uiPill{Text: "Sign-in", Tone: toneWarn},
		Details: []string{n.Detail(whenText)},
		Action:  needLink(n.Action(), n.Link)}
}

// refusedNeedsFor are repo's workspace's refused document connections, for
// a viewer who may change repo's rules (as Rules links them to the
// workspace's Documents, which says whether they may change it there);
// none for anyone else, or when the repository's owner isn't known. Read from what
// is kept: the page never waits on another service.
func refusedNeedsFor(ctx context.Context, s *Server, r *http.Request, repo string) []refusedNeed {
	st := s.connectionStore()
	if st == nil || !s.levelsOn(ctx) {
		return nil
	}
	ctx = keptIDsOnly(ctx)
	sr, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || sr.Host == "" || sr.OwnerID == "" {
		return nil
	}
	refused := docconnect.RefusedFor(ctx, st, store.OrgKey(sr.Host, sr.OwnerID))
	if len(refused) == 0 {
		return nil
	}
	if ok, err := s.editAccess(ctx, r, repo, false); err != nil || !ok {
		return nil
	}
	// The page of the code account the connection was made at, whether or
	// not it is linked to a workspace yet.
	ws, _ := workspaceKeptIn(ctx, s, repo)
	out := make([]refusedNeed, 0, len(refused))
	for _, f := range refused {
		out = append(out, refusedNeed{Refused: f, Link: docsSettingsLink(ws.Link) + "&connect=" + url.QueryEscape(f.Name)})
	}
	return out
}

// unreadNeedsFor are the documents of repo that can't be read, for a viewer
// who may change its rules; none for anyone else: the must-read ones, as the
// latest merge check found them (keepMustRead; docs/design/mustread, "A
// document that is down never stops a team"), and every one of the
// repository's own whose last read failed, each once. Nothing waits for them
// meanwhile. Read from what is saved: the page never waits on another service.
func unreadNeedsFor(ctx context.Context, s *Server, r *http.Request, repo string) []unreadRef {
	own := ownUnread(ctx, s, repo)
	unread := slices.DeleteFunc(mustReadUnread(s, repo), func(u unreadRef) bool {
		return u.From.Level == agentrules.LevelRepository && slices.ContainsFunc(own, func(o unreadRef) bool { return o.Title == u.Title })
	})
	unread = append(unread, own...)
	if len(unread) == 0 {
		return nil
	}
	if ok, err := s.editAccess(ctx, r, repo, false); err != nil || !ok {
		return nil
	}
	return unread
}

// ownUnread are repo's own documents whose last read failed.
func ownUnread(ctx context.Context, s *Server, repo string) (out []unreadRef) {
	db := s.referenceStore()
	if db == nil || s.Settings == nil {
		return nil
	}
	refs := settingsNow(ctx, s, repo).AgentReferences
	if len(refs) == 0 {
		return nil
	}
	saved, err := db.References(ctx, store.RefLevelRepository, repo)
	if err != nil {
		return nil // the next look has them
	}
	for i, row := range refRows(refs, saved, 0) {
		if row.Problem != "" {
			out = append(out, unreadRef{Title: refs[i].Title, From: agentrules.Repository(repo, nil).From, Own: true, NoText: row.NotRead, Must: refs[i].MustRead,
				Why: refs[i].Why(row.Problem), Open: knowledgeAt(repo, knowledge.DocKey(refs[i]))})
		}
	}
	return out
}

// unreadRow is one document that can't be read, as a Needs you row that opens
// it on Knowledge.
func unreadRow(u unreadRef, repo string) uiRow {
	row := uiRow{Title: "“" + u.Title + "” can't be read", Line: "Agents must read it, but Mergepace has no text of it.", Pill: &uiPill{Text: "Must read", Tone: toneWarn}}
	const free = "Nothing waits for it meanwhile: pull requests merge without it. Once its source can be read again, agents get it."
	if u.Own {
		row.Line, row.Details, row.Action = u.Why, []string{"Agents keep the version Mergepace read last."}, needLink("Open it", u.Open)
		if u.NoText {
			row.Details = []string{"Agents don't get it. " + free}
		}
		if !u.Must {
			row.Pill = &uiPill{Text: "Document", Tone: toneWarn}
		}
		return row
	}
	where := "this repository"
	switch u.From.Level {
	case agentrules.LevelServer:
		where = "the server"
	case agentrules.LevelOrganization:
		where = "the workspace"
	case agentrules.LevelProject:
		where = strings.TrimSpace("the group " + u.From.Name)
	}
	row.Details, row.Action = []string{"Set by " + where + ".", free}, needLink("Open its documents", knowledgeAt(repo, "docs2"))
	return row
}

// Already done: close? (#64). A task a reviewer agreed is already done,
// where Mergepace may not close it (an issue with handoff.open_pull_request
// off, or an end that failed), is a Needs you item with one button, Close
// it. The page reads saved rows only, never the code host. The press is a
// write a person asked for: write access, asked fresh, and the saved claim
// read again, so an old page can't close a task no reviewer confirmed.

const (
	// doneClosePath is the button's route, under the repository's.
	doneClosePath = "/already-done/close"
	// doneCloseMax is the most such items Today lists.
	doneCloseMax = 5
)

// doneCloseItem is one task a reviewer agreed is already done: the agents'
// words, outside text shown as theirs.
type doneCloseItem struct {
	Task, Why, Verdict string
	// BackAt is when the task goes back to the queue if nobody closes it.
	BackAt time.Time
}

// doneCloseNeedFor is repo's items for a viewer who may press Close it; nil
// when none.
func doneCloseNeedFor(ctx context.Context, s *Server, r *http.Request, repo string) []doneCloseItem {
	if s.Router == nil || s.Router.AlreadyDone == nil {
		return nil
	}
	if _, may := s.writeShown(ctx, r, repo); !may {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, pageWait(doneReadWait))
	defer cancel()
	claims, err := s.Router.DoneToClose(c, repo, doneCloseMax)
	if err != nil {
		return nil
	}
	out := make([]doneCloseItem, 0, len(claims))
	for _, cl := range claims {
		out = append(out, doneCloseItem{Task: cl.Task, Why: cl.Why, Verdict: cl.Verdict, BackAt: cl.GoesBackAt()})
	}
	return out
}

// doneCloseRow is the Needs-you row of one item.
func (d liveData) doneCloseRow(it doneCloseItem) uiRow {
	return uiRow{
		Title: it.Task + " is already done",
		Line:  "A reviewer agent agreed. Close it?",
		Pill:  &uiPill{Text: "Needs you", Tone: toneWarn},
		Details: []string{"The builder's words: “" + it.Why + "”", "The reviewer's words: “" + it.Verdict + "”",
			"Closing ends the task where it lives; for an issue it writes a comment saying why.",
			"If nobody closes it, it goes back to the queue on " + it.BackAt.UTC().Format("2 January 2006") + "."},
		Action: d.needPost("Close it", doneClosePath, "task", it.Task),
	}
}

// doneClosePress is POST /r/{owner}/{name}/already-done/close, Close it on
// an already-done item (form field task). Only a person on the pages with
// write access may press it: no access key or agent can.
func doneClosePress(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Only a person on Mergepace's pages can close a task that is already done: access keys, the server-wide access key and the connector can't. Open the repository's Today page and press Close it.", http.StatusForbidden)
			return
		}
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		if _, ok := s.personWith(w, r, repo, personAct{doing: "Closing a task that is already done", do: "close a task that is already done"}); !ok {
			return
		}
		task := strings.TrimSpace(r.PostFormValue("task"))
		c, cancel := context.WithTimeout(r.Context(), doneReadWait*3)
		claims, err := s.Router.DoneToClose(c, repo, alreadydone.MostKept)
		cancel()
		if err != nil {
			s.liveFail(w, r, repo, "Couldn't read the tasks already done just now. Nothing changed: try again in a minute.", http.StatusServiceUnavailable)
			return
		}
		cl, found := alreadydone.Find(claims, task)
		if !found || task == "" {
			s.liveFail(w, r, repo, "That task no longer waits to be closed. Nothing changed: reload the page to see it as it is.", http.StatusConflict)
			return
		}
		// The person's press is the opt-in for this one write.
		if err := s.Router.EndConfirmed(r.Context(), cl, doneIssueCloser(s, true)); err != nil {
			if route.WriteRefusal(err) != nil {
				s.liveFail(w, r, repo, "Mergepace may not change "+cl.Task+" (it needs Issues: write). Nothing changed: close it where it lives yourself.", http.StatusForbidden)
				return
			}
			s.Log.Warn("already done: couldn't close the task for a person", "repo", repo, "task", cl.Task, "err", err)
			s.liveFail(w, r, repo, "Couldn't reach the code host just now. Nothing changed: try again in a minute.", http.StatusBadGateway)
			return
		}
		if s.liveApply(w, r, repo, func(d *liveData) {
			var kept []doneCloseItem
			for _, it := range d.DoneClose {
				if it.Task != task {
					kept = append(kept, it)
				}
			}
			d.Waiting = max(d.Waiting-len(d.DoneClose)+len(kept), 0)
			d.DoneClose = kept
		}) {
			return
		}
		http.Redirect(w, r, "/r/"+repo, http.StatusSeeOther)
	}
}
