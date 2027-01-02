package web

import (
	"cmp"
	"context"
	"fmt"
	"github.com/mergepace/mergepace/internal/whoseturn"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/needslist"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
	"github.com/mergepace/mergepace/internal/wording"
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

// FirstNeed is the first item of Needs you by its kind, so the banner can name it ("Set up the usage report · Fix it");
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
		r := unreadRows(d.Unread, d.Repo)[0]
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
		case h.Fix && strings.HasPrefix(h.Why, heldWhyGone):
			out = append(out, h.Ref+" isn't handed out: "+lowerFirst(h.Why))
		case h.Fix:
			out = append(out, h.Ref+" isn't handed out: its "+h.fixLine()+" can't be read. Correct it on the issue.")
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

// needKindTitles say what to do about each stuck kind; the pull request or
// task it is about comes after (needTitle).
var needKindTitles = map[string]string{
	stuck.ReviewWaiting:      "Review",
	stuck.ReviewNotStarted:   "Get a reviewer for",
	stuck.ChangesNotFixed:    "Fix the changes asked on",
	stuck.ChangesUnchecked:   "Check the changes asked on",
	stuck.FailingNotFixed:    "Fix the failing tests on",
	stuck.ApprovedNotMerged:  "Merge",
	stuck.MergeFailed:        "Fix the refused merge of",
	stuck.StartBlocked:       "Let an agent start",
	stuck.MergeConflict:      "Fix the merge conflict on",
	stuck.ClaimQuiet:         "Check the quiet agent on",
	stuck.NoAgent:            "Get an agent working",
	stuck.WaitingDone:        "Add the task label to",
	stuck.MainRed:            "Fix the tests on main",
	stuck.NoMerges:           "See why nothing merges",
	stuck.Held:               "See what holds",
	stuck.CINotStarted:       "Get CI to start",
	stuck.CIBlocked:          "Give the tests a machine",
	stuck.CIStopped:          "Get CI going on",
	stuck.FlakyTest:          "Fix a random test failure",
	stuck.ReviewNotCounted:   "Review again",
	stuck.NoChanges:          "Close or update",
	stuck.NeedsAnswer:        "Answer the question on",
	stuck.QuestionSettled:    "Hand back",
	stuck.PathsUnread:        "Correct the files of",
	stuck.WaitingNotTask:     "Fix what blocks",
	stuck.SendBackRounds:     "Fix or close",
	stuck.TaskDoneElsewhere:  "Close or update",
	stuck.IssueDoneElsewhere: "Close",
	stuck.AbandonedDraft:     "Finish or close",
	stuck.PullBlocksTasks:    "Review or close",
	stuck.ChecksMissing:      "Run the checks on",
	stuck.PausedWork:         "Resume", // pausedRow says how many changes wait
}

// needTitle is a title: what to do, and to what ("Merge #12 “Add search”").
func (d liveData) needTitle(do, ref string) string { return do + " " + d.named(ref) }

// named is a pull request ("PR #12") or a task ("#12") with its title, from
// what the page already has.
func (d liveData) named(ref string) string {
	ref = strings.TrimSpace(ref)
	pr, err := strconv.Atoi(strings.TrimPrefix(ref, "PR #"))
	title := ""
	if err == nil {
		ref = "#" + strconv.Itoa(pr)
		if d.host != nil {
			ref = d.host.Nouns.ChangeRef(pr)
		}
		for _, p := range slices.Concat(d.Over.ForYou, d.Over.Pulls) {
			if p.Number == pr {
				title = cmp.Or(title, p.Title)
			}
		}
	} else {
		for _, t := range d.Queue {
			if t.Ref == ref {
				title = cmp.Or(title, t.Title)
			}
		}
		for _, h := range d.Held {
			if h.Ref == ref {
				title = cmp.Or(title, h.Title)
			}
		}
	}
	return withTitle(ref, title)
}

// withTitle is ref with its title, cut to what a line holds.
func withTitle(ref, title string) string {
	if title = squashSpace(title); title == "" {
		return ref
	}
	return ref + " “" + wording.AtWord(title, needNameMax) + "”"
}

// needNameMax is how much of a task's own title a Needs you title shows.
const needNameMax = 70

// needBoard is what waits here, to count what each item holds up.
func (d liveData) needBoard() needslist.Board {
	w := d.Waits
	return needslist.Board{Behind: d.PullBlocks, Tasks: d.Queue, Pulls: len(d.Over.Pulls),
		Waiting: max(w.Ready+w.AfterTask+w.Folder+w.Files+w.Person+w.Other, len(d.Queue))}
}

// stuckHolds is how many tasks and pull requests l holds up. One that is
// about the whole repository holds up everything it stops; every stuck thing
// but a finished one holds up at least itself.
func (d liveData) stuckHolds(l stuckLine) int {
	b := d.needBoard()
	refs := append(slices.Clone(l.Refs), l.Ref)
	switch l.Kind {
	case stuck.FlakyTest:
		return 0
	case stuck.IssueDoneElsewhere:
		return b.After(l.Ref)
	case stuck.MainRed, stuck.CINotStarted, stuck.CIBlocked, stuck.NoMerges:
		return max(b.Pulls, 1)
	case stuck.StartBlocked, stuck.Held, stuck.NoAgent, stuck.PausedWork:
		switch _, pr, ok := kindWaits(l); {
		case ok:
			return b.Up("PR #" + strconv.Itoa(pr))
		case len(l.Refs) > 0:
			return b.Up(l.Refs...)
		case l.SetAside == "" && !strings.Contains(l.Ref, "#"):
			return max(b.Waiting, 1)
		}
	}
	if l.SetAside != "" {
		refs = []string{l.SetAside}
	}
	return max(b.Up(refs...), 1)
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
	r.Holds, r.Since = d.stuckHolds(l), l.Since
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
		r.Title, r.Holds = "Connect a strong agent: "+plural(n, "task waits", "tasks wait"), n
		r.Details = []string{l.Why, "Strong tasks never run on a lighter model. Add a connection that runs a strong model: Mergepace reads its size from its first run."}
		r.Action = needLink("Add a strong connection", repoPath(repo)+"/agents?open=addagent&role=builder&tier=strong")
		r.Also = nil
	}
	if kind, pr, ok := kindWaits(l); ok {
		// A needed kind's review that no agent can do (#1234): connect
		// one, or a person approves (that counts for the kind).
		r.Title, r.Change = d.needTitle("Get the "+kind+" review of", "PR #"+strconv.Itoa(pr)), pr
		r.Details = []string{l.Why, "Or approve it yourself on the code host: a person's approval counts for the " + kind + " review."}
		r.Action = needLink("Add a strong reviewer", repoPath(repo)+"/agents?open=addagent&role=reviewer&tier=strong")
		r.Also = []*uiAction{needLink("Open it", whyPRPath(repo, pr))}
		return r
	}
	ref := strings.TrimSpace(l.Ref)
	switch {
	case l.SetAside != "":
		r.Href = whyTaskPath(repo, l.SetAside)
		r.Also = append(r.Also, needWhy(r.Href))
	case l.Kind == stuck.NeedsAnswer && strings.HasPrefix(ref, "#"):
		r.Href = whyTaskPath(repo, ref)
	}
	if strings.HasPrefix(ref, "#") && (l.Kind == stuck.NeedsAnswer || l.Kind == stuck.WaitingNotTask) {
		// "Fix what blocks #12" and the question on #12 are one problem.
		r.Cause = "task " + ref
	}
	if l.Kind == stuck.Held && ref == "" && len(l.Refs) == 1 {
		// A hold about one pull request is that pull request's problem.
		ref = strings.TrimSpace(l.Refs[0])
	}
	switch {
	case strings.HasPrefix(ref, "PR #"):
		if n, err := strconv.Atoi(strings.TrimPrefix(ref, "PR #")); err == nil && n > 0 {
			r.Href, r.Change = whyPRPath(repo, n), n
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
			if r.Line = squashSpace(q); r.LineHTML != "" {
				line += "<br>" + r.LineHTML
			}
			r.LineHTML, r.Details = line, r.Details[1:]
		}
		// A question's options as buttons, for a person who may answer
		// (#5269); after a press, what it did instead. Decisions are one
		// link away for everyone.
		switch {
		case l.Note != "":
			r.Note = &uiNotice{Tone: toneOK, Text: l.Note}
		case d.CanAnswer:
			r.Answers = d.answerButtons(l)
			r.Reply = d.replyBox(l)
		}
		r.Also = append(r.Also, needLink("See all decisions", decisionsAt(repo)))
	}
	return r
}

// replyBox is the box a person types an answer in, for a question they may
// answer: the whole question as its asker wrote it, and the files its task
// is about. nil when the question couldn't be read: the row then links the
// task, as before. The question and files are outside text, drawn as text.
func (d liveData) replyBox(l stuckLine) *uiReply {
	q := strings.TrimSpace(askedWords(l))
	if q == "" || !strings.HasPrefix(strings.TrimSpace(l.Ref), "#") {
		return nil
	}
	var files []string
	for _, t := range d.Queue {
		if t.Ref == strings.TrimSpace(l.Ref) {
			files = t.Paths
		}
	}
	return &uiReply{Task: d.named(strings.TrimSpace(l.Ref)), Files: files, Post: repoPath(d.Repo) + answerPath, Target: "#live", Swap: "innerHTML",
		Fields: []uiField{{Name: "ref", Value: l.Ref}}, Name: "reply", Label: "Send and let it go on"}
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
		r.Title = "Hand out again or close " + withTitle(l.SetAside, l.Title)
		r.LineHTML = "Given back twice with no pull request"
		r.Details = []string{l.Reason, "Read its last comments: if it is already done, close it; if not, correct it if needed and hand it out again."}
		for _, t := range l.Todo {
			r.Details = append(r.Details, "Still to do: "+t)
		}
	case l.ErrorAgain:
		r.Title = "Hand out again or close " + withTitle(l.SetAside, l.Title)
		r.LineHTML = "Its error came back after a second fix"
		r.Details = []string{l.Reason, errorAgainNext}
	case l.SetAside != "":
		r.Title = d.needTitle("Hand out again or split", l.SetAside)
		r.LineHTML = "Needs a person or a split: " + template.HTML(plural(l.Rounds, "review round", "review rounds"))
		r.Details = []string{l.PageFix()}
	default:
		r.Title = needKindTitles[l.Kind]
		switch {
		case r.Title == "":
			r.Title = "Look at"
		case l.Kind == stuck.StartBlocked && len(l.Refs) > 0:
			r.Title = "Let a reviewer start" // it stands for pull requests that wait for one
		}
		if strings.HasPrefix(l.Ref, "#") || strings.HasPrefix(l.Ref, "PR #") {
			r.Title = d.needTitle(r.Title, l.Ref)
		} else if l.Kind == stuck.Held {
			r.Title = "See what holds new work" // no task named: the repository's new work
		} else if l.Kind == stuck.FlakyTest && len(l.Refs) > 0 {
			// Named by its first test: several groups can be in one job.
			r.Title = r.Title + ": " + strings.TrimSuffix(cutRunes(l.Refs[0], 80), ".") + " and " + plural(len(l.Refs)-1, "more test", "more tests") + " failed together"
		} else if ref := strings.TrimSpace(l.Ref); l.Kind == stuck.FlakyTest && ref != "" {
			// Which test, as its issue's title says it: several of these
			// rows would otherwise read the same.
			r.Title = r.Title + ": " + cutRunes(ref, 80)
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
	case l.Kind == stuck.FailingNotFixed && l.URL != "":
		// The same two buttons on every page (#1809): Start an agent
		// again (startBuilderRow) and the failing test.
		r.Action = needLink(whoseturn.SeeFailingAction, l.URL)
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
	open, label, who := uiAction{Href: todayPath(d.Repo) + "?open=pause", Get: repoPath(d.Repo) + "/panel/pause"}, "Resume", "resume it"
	if l.Fix == stuck.ResumeStartsFix {
		open, label, who = uiAction{Href: agentsAt(d.Repo, "z_nostart"), Get: repoPath(d.Repo) + "/panel/z_nostart"}, "Resume starts", "resume starts"
	}
	r.Title = label + ": new work waits"
	if n := len(l.Refs); n > 0 {
		r.Title = label + ": " + plural(n, "change waits", "changes wait")
		r.Fold = groupedRefsFold(l)
	}
	r.Pill, r.Href = &uiPill{Text: "Paused", Tone: toneWarn}, open.Href
	r.Details = []string{l.Why}
	if !d.CanResume {
		r.Title = "Ask an admin to " + lowerFirst(r.Title)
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
	ref := "PR #" + strconv.Itoa(p.Number)
	r.Title = d.needTitle(r.Title, ref)
	r.Change, r.Holds, r.Since = p.Number, d.needBoard().Up(ref), p.Opened
	if d.host == nil {
		return r
	}
	r.Line = inWordsOf(d.host, r.Line)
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

// pullRow is pullNeedRow in the main host's words, its Title only what to do.
func (d liveData) pullRow(p overviewPull) uiRow {
	r := uiRow{Title: "Approve", Href: whyPRPath(d.Repo, p.Number), Pill: &uiPill{Text: "Needs you", Tone: toneWarn}, Details: []string{p.Facts}, Fold: approverFold(p.Summary)}
	open := &uiAction{Label: "Open on GitHub ↗", Href: p.Link}
	switch {
	case p.CouldntTry != nil:
		r = d.couldntTryRow(p, r)
	case p.Unclaimed:
		r.Title, r.Line, r.Details = "Merge", p.Turn.Short, []string{p.Turn.Words}
		r.Action = &uiAction{Label: p.Turn.Action + " ↗", Href: p.Link}
	case p.Turn.Who == whoseturn.Author:
		r.Title, r.Line, r.Details = "Yours", p.Turn.Words, nil
		r.Action = &uiAction{Label: p.Turn.Action, Href: whyPRPath(d.Repo, p.Number)}
	case p.YouMerge:
		r.Title = "Merge"
		r.Line, r.Details = "Ready to merge. People merge here.", []string{"Tests pass and the merge rules allow it."}
		r.Action = &uiAction{Label: "Merge on GitHub ↗", Href: p.Link}
	case p.AllowTask != "":
		r.Title = "Allow or close"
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
		r.Title = "Approve or close"
		r.Line = "Approve it on GitHub, or close it there."
		r.Action = &uiAction{Label: "Approve on GitHub ↗", Href: p.Link}
	case p.Short:
		r.Title = "Find an approver for"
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
		if p.Can > 0 {
			// Not the person's to approve: others can, so it isn't counted for them.
			r.Title, r.Pill = "Approval of", &uiPill{Text: waitingPill, Tone: toneWarn}
			r.Line = "Only 1 other person can approve it."
			if p.Can > 1 {
				r.Line = fmt.Sprintf("Only %d other people can approve it.", p.Can)
			}
		}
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

// NeedRows is Needs you as shared rows: one for each pull request, what
// holds up the most tasks and pull requests first, then the oldest
// (needslist.Order). The first button is the filled one: one per list.
func (d liveData) NeedRows() []uiRow {
	repo := repoPath(d.Repo)
	var out []uiRow
	// quiet are the buttons that stay outlined (a split that goes ahead on
	// its own after 24 hours).
	quiet := map[*uiAction]bool{}
	add := func(r uiRow, q ...bool) {
		r.Include = seenInclude
		out = append(out, r)
		quiet[r.Action] = len(q) > 0 && q[0]
	}
	board := d.needBoard()
	// everything is what one thing that stops the whole repository holds up.
	everything := max(board.Waiting, 1)
	if d.PullsUnread {
		add(uiRow{Title: "Read the pull requests again: it didn't work", Holds: board.Pulls + everything, Line: "Some may wait for you. Try again in a moment.",
			Pill:   &uiPill{Text: "Check", Tone: toneWarn},
			Action: &uiAction{Label: "Try again", Href: repo, Get: repo + "/live", Target: "#live", Swap: "innerHTML"}})
	}
	for _, a := range d.Seen.Waiting {
		r := uiRow{Title: "Accept a new agent", Holds: everything, LineHTML: "It gets no work until an admin accepts it", Pill: &uiPill{Text: "New agent", Tone: toneWarn},
			Details: []string{a.Line}, Action: needLink("Open Agents", repo+"/agents?open="+agentspage.Known)}
		if d.Seen.Admin {
			r.Action = d.needPost("Accept", "/agents/accept", "agent", a.Name)
		}
		add(r)
	}
	if n := d.Seen.WaitingMore; n > 0 {
		add(uiRow{Title: "Accept " + plural(n, "more agent", "more agents"), Holds: everything, Line: "They get no work until an admin accepts them.",
			Pill: &uiPill{Text: "New agent", Tone: toneWarn}, Action: needLink("See agents", d.Seen.OpenLink())})
	}
	if n := d.TokenReport; n != nil {
		if len(n.List) > 0 {
			add(d.tokenRow(*n))
		}
		for _, r := range d.silentRows(*n) {
			add(r)
		}
	}
	// Before what is stuck, so one of them that is stuck too keeps its buttons.
	for _, p := range d.Over.ForYou {
		row := d.pullNeedRow(p)
		row.Details = append(row.Details, checklistNeedLines(p)...)
		row.Also = append(row.Also, needWhy(whyPRPath(d.Repo, p.Number)))
		add(row)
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
	// After them: a check about one pull request joins that one's row.
	if n := d.Recovery; n != nil {
		if !n.NoCheck {
			add(onItRow(d.recoveryRow(*n), n.onIt(d.Stuck)))
		}
		for _, f := range n.Apart {
			add(d.teamFixRow(f, n.TeamAdmin))
		}
	}
	for _, it := range d.FlakyClose {
		add(d.flakyCloseRow(it))
	}
	for _, it := range d.DoneClose {
		add(d.doneCloseRow(it))
	}
	if n := d.NewDefaults; n != nil {
		add(d.newDefaultsRow(*n))
	}
	if len(d.Held) > 0 {
		r := uiRow{Title: d.heldDo(), Line: "An agent can take each one once it is allowed.", Pill: &uiPill{Text: "Held", Tone: toneWarn}}
		for _, h := range d.Held {
			line := h.Ref
			if h.Title != "" {
				line += " “" + h.Title + "”"
			}
			r.Details = append(r.Details, line+": "+h.Why)
			r.Holds += board.Up(h.Ref)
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
		// A task whose Paths or After: line can't be read is corrected on its issue.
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
		r := uiRow{Title: "Turn Mergepace on", Holds: everything, Line: "Agents get no tasks until you turn it on.", Pill: &uiPill{Text: "Off", Tone: toneWarn}, Action: d.needPost("Turn on", "/mode", "mode", n.Mode)}
		if n.Mode == "" {
			r.Title = "Ask an admin to turn Mergepace on"
			r.Line, r.Action = "Agents get no tasks until an admin turns it on.", needLink("Open Merging", repo+"/merging?open=who")
		}
		add(r)
	}
	if n := d.RunsAs; n != nil {
		add(uiRow{Title: "See a change: reviewer approvals now count", Line: "A reviewer now runs as an account.", Pill: &uiPill{Text: "Looser", Tone: toneWarn},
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
			r := uiRow{Title: "Accept or ignore new test files", Line: "Accept them to count them as tests.", Pill: &uiPill{Text: "Looser", Tone: toneWarn},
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
	if n := d.Over.CouldntTry; n != nil {
		add(d.couldntTryStreakRow(*n))
	}
	for _, n := range d.Joined {
		add(d.joinedRow(n))
	}
	for _, row := range d.skillNeedRows() {
		add(row)
	}
	for _, n := range d.Refused {
		add(n.row())
	}
	for _, row := range unreadRows(d.Unread, d.Repo) {
		add(row)
	}
	for _, w := range d.Waive {
		id := fmt.Sprintf("let-merge-%d-%s", w.PR, w.Principle)
		use := d.needPost("Let it merge", "/principles/let-merge", "pr", strconv.Itoa(w.PR), "head", w.Head, "principle", w.Principle, "looser", "yes")
		add(uiRow{ID: id, Title: d.needTitle("Fix or close", "PR #"+strconv.Itoa(w.PR)), Href: w.Link, Line: w.Text, Change: w.PR, Holds: board.Up("PR #" + strconv.Itoa(w.PR)), Pill: &uiPill{Text: "Blocked", Tone: toneWarn},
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
			u.Title, u.Pill = looserDo+u.Title, &uiPill{Text: "Looser", Tone: toneWarn}
			if len(u.Also) > 0 {
				u.Also[0].Plain, u.Also[0].Target = true, ""
				u.Also[0].Fields = append(u.Also[0].Fields, uiField{Name: "back", Value: repo})
			}
			add(u)
		}
	}
	for _, rc := range d.Reached {
		add(uiRow{Title: "Raise a usage budget that is full", Holds: everything, Line: "Agents wait until it starts over.", Pill: &uiPill{Text: "Limit", Tone: toneWarn},
			Details: []string{rc.Text}, Action: needLink("Open Agents", rc.Link)})
	}
	if a := d.RepoAsk; a != nil && len(a.Rows) > 0 {
		add(uiRow{ID: "repo-ask-row", Title: "Answer what the required files ask", Line: "Pick below and Mergepace adds them.", Pill: &uiPill{Text: "Setup", Tone: toneWarn},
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
		add(uiRow{Title: n.Action + ": " + n.Text, Holds: everything, Line: "Until then, some work may wait.", Pill: &uiPill{Text: "Setup", Tone: toneWarn}, Action: act})
	case d.SetupReq() > 0:
		add(uiRow{Title: "Finish setup", Holds: everything, Line: plural(d.SetupReq(), "step", "steps") + " left.", Pill: &uiPill{Text: "Setup", Tone: toneWarn}, Action: needLink("Open setup", setupAt(d.Repo))})
	}
	out = needslist.OnePerChange(out)
	needslist.Order(out)
	for i := range out {
		tidyLine(&out[i]) // after the join, which reads the plain line
	}
	for i := range out {
		if len(out[i].Answers) > 0 {
			break // its recommended answer is filled, or none is
		}
		if a := out[i].Action; a != nil && !quiet[a] {
			a.Primary = true
			break
		}
	}
	return out
}

// looserDo starts the title of a change that made something looser.
const looserDo = "Keep or undo: "

// heldDo is the title of the held tasks' row: what to do, and the task when
// there is one.
func (d liveData) heldDo() string {
	do, tasks := "Allow", d.HeldAllowable()
	if len(tasks) == 0 {
		do, tasks = "Correct the files of", d.Held
	}
	if len(tasks) == 1 {
		return do + " " + withTitle(tasks[0].Ref, tasks[0].Title)
	}
	return do + " " + plural(len(tasks), "task", "tasks")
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
	return uiRow{Title: n.Action() + ": " + n.Text(), Line: n.Line(), Pill: &uiPill{Text: "Sign-in", Tone: toneWarn},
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
			out = append(out, unreadRef{Title: refs[i].Title, From: agentrules.Repository(repo, nil).From, Own: true, Source: refs[i].Source, NoText: row.NotRead, Must: refs[i].MustRead,
				Why: refs[i].Why(row.Problem), Open: knowledgeAt(repo, knowledge.DocKey(refs[i]))})
		}
	}
	return out
}

// unreadRow is one document that can't be read, as a Needs you row that opens
// it on Knowledge.
func unreadRow(u unreadRef, repo string) uiRow {
	row := uiRow{Title: "Fix “" + u.Title + "”: it can't be read", Line: "Agents must read it, but Mergepace has no text of it.", Pill: &uiPill{Text: "Must read", Tone: toneWarn}}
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
		Title: "Close " + d.named(it.Task) + ": it is already done", Holds: d.needBoard().After(it.Task),
		Line: "A reviewer agent agreed. Close it?",
		Pill: &uiPill{Text: "Needs you", Tone: toneWarn},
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

// tidyLine makes the line under a title start with a capital and show code
// as code, not with its marks (#1619). A line that holds times is left to
// the page, which marks them. A line that starts with a name (LineName)
// keeps it as written (#1653).
func tidyLine(r *uiRow) {
	if r.LineHTML != "" || r.Line == "" {
		return
	}
	if !r.LineName {
		r.Line = needslist.Capital(r.Line)
	}
	if needslist.HasCode(r.Line) && !strings.Contains(r.Line, "\uE000") {
		r.LineHTML, r.Line = needslist.CodeHTML(r.Line), ""
	}
}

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

// couldntTryRow is p's Needs you row, r being its usual one, while a
// needed kind couldn't try it (p.CouldntTry): connect an agent that can
// start the app, or approve it as a person.
func (d liveData) couldntTryRow(p overviewPull, r uiRow) uiRow {
	n := p.CouldntTry
	kinds := wording.AndList(n.Kinds)
	r.Title = "Get the " + kinds + " " + wording.Plural(len(n.Kinds), "review", "reviews") + " of"
	r.Line = "It couldn't start the app on " + short(n.Head) + ", so this pull request waits."
	r.Details = []string{"Why, as the agent said it: " + message.Quote(n.Why, 300),
		"Connect an agent that can run a program (and open a browser, when the app has pages), or approve it yourself on GitHub: a person's approval counts for the " + kinds + " review."}
	r.Action = needLink("Connect an agent", addFor(d.Repo, launcher.RoleReviewer))
	r.Also = []*uiAction{{Label: "Approve on GitHub ↗", Href: p.Link}}
	return r
}

// couldntTryStreakRow is the repository's row for n: it says so, and opens
// Try the app's panel. It holds nothing of its own: each pull request it
// holds has its own row.
func (d liveData) couldntTryStreakRow(n couldntTryStreak) uiRow {
	refs := make([]string, len(n.PRs))
	for i, pr := range n.PRs {
		refs[i] = "#" + strconv.Itoa(pr)
	}
	return uiRow{Title: "Help " + reviewkinds.TryItName + " start your app", Pill: &uiPill{Text: "Check", Tone: toneWarn},
		Line: "It couldn't start it on the last " + strconv.Itoa(len(n.PRs)) + " pull requests: " + wording.AndList(refs) + ".",
		Details: []string{"Why, the last time, as the agent said it: " + message.Quote(n.Why, 300),
			"Check the “" + reviewkinds.StartHeading + "” steps in " + reviewkinds.GuideFile + " on the default branch, and that the reviewer's connection can run a program. It keeps trying each new pull request; it never turns itself off."},
		Action: needLink("Open "+reviewkinds.TryItName, agentsAt(d.Repo, reviewkindsui.ID(reviewkinds.TryItName)))}
}

// What became on by default (#1916; defaults design, section 3): one
// notice per repository, for the people who may change its settings, with
// a Turn off for each line and one Keep them on. It reads what is saved
// only (newDefaultsOf), never the code host. The words and the list are in
// internal/newdefaults.

// newDefaultsPath is the notice's buttons' route, under the repository's.
const newDefaultsPath = "/new-defaults"

// newDefaultsNeed is the notice: what became on and nobody answered yet.
type newDefaultsNeed struct {
	Open []newdefaults.Told
	At   time.Time // when it was read
}

// newDefaultsNeedFor is repo's notice for a viewer who may change its
// settings; nil when there is none, or it can't be read.
func newDefaultsNeedFor(ctx context.Context, s *Server, r *http.Request, repo string) *newDefaultsNeed {
	db := newDefaultsOf(s)
	if db == nil {
		return nil
	}
	if ok, err := s.editAccess(ctx, r, repo, false); err != nil || !ok {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, pageWait(newDefaultsWait))
	defer cancel()
	told, err := db.NewDefaultsTold(c, repo)
	if err != nil {
		return nil
	}
	now := s.Now()
	if open := newdefaults.Open(told, now); len(open) > 0 {
		return &newDefaultsNeed{Open: open, At: now}
	}
	return nil
}

// newDefaultsRow is the notice as a Needs-you row.
func (d liveData) newDefaultsRow(n newDefaultsNeed) uiRow {
	nt := newdefaults.NoticeFor(d.Repo, n.Open, n.At)
	line := template.HTMLEscapeString(nt.Rest)
	if !nt.Starts.IsZero() {
		line = template.HTMLEscapeString(nt.Lead) + string(when(nt.Starts)) + line
	}
	r := uiRow{Title: nt.Title, LineHTML: template.HTML(line), Pill: &uiPill{Text: "Needs you", Tone: toneWarn},
		Action: d.needPost(nt.Keep, newDefaultsPath, "answer", newdefaults.AnswerKept)}
	r.Action.Primary = true
	for _, l := range nt.Lines {
		off := d.needPost("Turn off", newDefaultsPath, "answer", newdefaults.AnswerOff, "setting", l.Key)
		off.Beside, off.Aria = l.Line, "Turn off: "+l.Line
		r.Answers = append(r.Answers, off)
	}
	r.Details = []string{"Each can be turned off later too, in its own panel."}
	return r
}

// newDefaultsPress is POST /r/{owner}/{name}/new-defaults: Turn off (answer
// off, with setting) or Keep them on (answer kept). Only a person on the
// pages who may change the repository's settings may press it, asked
// fresh. Turn off saves the setting off first, as its panel would, with its
// line in What changed here; the answer is saved only after that worked.
func newDefaultsPress(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Only a person on Mergepace's pages can answer this notice: access keys and the connector can't. Open the repository's Today page and answer it under Needs you.", http.StatusForbidden)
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
		switch may, problem := s.mayEdit(r.Context(), r, repo); {
		case problem != "":
			w.Header().Set("Retry-After", "60")
			s.liveFail(w, r, repo, problem, http.StatusServiceUnavailable)
			return
		case !may:
			s.liveFail(w, r, repo, "Only people who may change "+repo+"'s settings can answer this. Ask one of them.", http.StatusForbidden)
			return
		}
		db := newDefaultsOf(s)
		if db == nil || s.Settings == nil {
			s.liveFail(w, r, repo, "This server keeps no settings, so nothing changed. Whoever runs it connects a database.", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
		defer cancel()
		told, err := db.NewDefaultsTold(ctx, repo)
		if err != nil {
			w.Header().Set("Retry-After", "60")
			s.liveFail(w, r, repo, "Couldn't read the notice just now. Nothing changed: try again in a minute.", http.StatusServiceUnavailable)
			return
		}
		answer, keys := r.PostFormValue("answer"), newDefaultsKeys(newdefaults.Open(told, s.Now()), r)
		if len(keys) == 0 {
			s.liveFail(w, r, repo, "That no longer waits for an answer. Nothing changed: reload the page to see it as it is.", http.StatusConflict)
			return
		}
		if answer == newdefaults.AnswerOff {
			if _, _, err := s.updateHeld(ctx, s.heldByOf(r), repo, func(st *settings.Settings) {
				for _, key := range keys {
					newDefaultOff(st, key)
				}
				st.UpdatedBy, st.UpdatedAt = s.user(r), s.Now().UTC()
			}); err != nil {
				code, msg, held := heldRefused(err, saveErrCode(w, err))
				if !held {
					msg = "Nothing was turned off: " + msg
				}
				s.liveFail(w, r, repo, msg, code)
				return
			}
		}
		if _, err := db.AnswerNewDefaults(ctx, repo, keys, answer, s.Now()); err != nil {
			s.Log.Warn("new defaults: couldn't save the answer", "repo", repo, "err", err)
			w.Header().Set("Retry-After", "60")
			s.liveFail(w, r, repo, "Couldn't save your answer just now. Try again in a minute.", http.StatusServiceUnavailable)
			return
		}
		s.Log.Info("new defaults answered", "repo", repo, "answer", answer, "settings", keys, "by", s.user(r))
		if s.liveApply(w, r, repo, func(d *liveData) {
			if d.NewDefaults != nil {
				d.Waiting = max(d.Waiting-1, 0)
				d.NewDefaults = nil
			}
		}) {
			return
		}
		http.Redirect(w, r, repoPath(repo), http.StatusSeeOther)
	}
}

// newDefaultOff saves key off in st, as its panel's "off" does, and
// reports whether it knows key: a setting it can't turn off can't be
// answered off either.
func newDefaultOff(st *settings.Settings, key string) bool {
	switch key {
	case newdefaults.BranchUpdates:
		st.BranchUpdates = "off"
	case newdefaults.HandoffOpen:
		st.OpenPulls, st.OpenPullsOff = false, true
	default:
		return false
	}
	return true
}

// newDefaultsKeys are the settings a press answers: every open line for
// Keep them on, the one named for Turn off when newDefaultOff can turn it
// off; none for anything else.
func newDefaultsKeys(open []newdefaults.Told, r *http.Request) []string {
	switch r.PostFormValue("answer") {
	case newdefaults.AnswerKept:
		var keys []string
		for _, t := range open {
			keys = append(keys, t.Setting)
		}
		return keys
	case newdefaults.AnswerOff:
		key := strings.TrimSpace(r.PostFormValue("setting"))
		if _, ok := newdefaults.Find(open, key); ok && newDefaultOff(&settings.Settings{}, key) {
			return []string{key}
		}
	}
	return nil
}
