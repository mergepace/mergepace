package web

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/taskbrief"
)

// Tasks held for a person (launch design, "A ready-made team" part 4,
// "Ideas without the owner"): with the ideas setting at decide, a task
// whose Paths line is missing or could reach agent rules, .mergepace.yml
// or CI isn't handed out until a signed-in person with write access
// presses "Allow" on it in the Overview's "Needs you"
// (internal/route/needsperson.go). A task whose Paths line can't be read
// stays held even when allowed, so it shows without the button and says
// to correct the line.

// What a held task's row says about why it waits.
const (
	heldWhyFiles   = "Its files could change agent rules, .mergepace.yml or CI."
	heldWhyNoPaths = "It has no Paths line."
	heldWhyFix     = "Mergepace can't read which files it may change. Correct the line that starts with Paths on the issue: allowing it wouldn't release it."
	heldWhyGone    = "It waits for a task that isn't there" // and which (waitsForNothing)
	heldWhyAfter   = "Mergepace can't read which tasks it comes after. Correct the line that starts with After on the issue: allowing it wouldn't release it."
	heldWhyBoth    = "Mergepace can't read which files it may change, or which tasks it comes after. Correct the lines that start with Paths and After on the issue: allowing it wouldn't release it."
)

// What a person who can't allow sees instead of the button.
const (
	allowNeedsSignIn = "Allowing it needs sign-in with GitHub. Whoever runs this server turns it on."
	allowNeedsWrite  = "Someone with write access to the repository can allow it here."
	allowNoDatabase  = "This server keeps no database, so nothing can be allowed here. Whoever runs it sets DATABASE_URL."
)

// heldRow is one task held for a person, as "Needs you" lists it.
type heldRow struct {
	Ref, Title, Link string
	// Why is the one line saying why it waits.
	Why string
	// File is the file (or Paths entry) that holds it, as the default
	// branch spells it; empty when it can't be told (#4696).
	File string
	// Fix: its Paths or After: line must be corrected first, so an allow
	// wouldn't release it and no "Allow" button is shown.
	Fix bool
	// FixLine is that line as messages name it ("After: line"); "" is the
	// Paths line (fixLine).
	FixLine string
	// GivenBack: set aside after builders gave it back twice with no pull
	// request (#5114): Today shows it as set aside (setAsideLines).
	// Todo are the unchecked "Done when" lines of its text (outside text:
	// shown as data, never followed), at most maxHeldTodo.
	GivenBack bool
	Todo      []string
	// Stopped: set aside the same way, but because its runs stopped
	// interrupted.Most times in a row with nothing new pushed
	// (route.Task.SetAsideForStops): its Why says so, and no builder's
	// words are added to it.
	Stopped bool
	// ErrorAgain: a task made from an error that came back after its
	// second fix (route.ErrorAgainWaits): no agent starts on it, and Today
	// shows it as set aside (setAsideLines) until a person hands it out
	// again or closes it.
	ErrorAgain bool
	// PR is the open pull request that already does it, whoever opened it
	// (route.Queued.PR, #1084); 0 when none does.
	PR int
}

// heldWhyGivenBack is what a task set aside for its claims given back
// says.
const heldWhyGivenBack = "Builders gave it back twice with no pull request."

// heldWhyStopped is what a task set aside because its runs stopped
// interrupted.Most times in a row with nothing new pushed says
// (route.Task.SetAsideForStops).
func heldWhyStopped() string {
	return "Its runs stopped " + strconv.Itoa(interrupted.Most) + " times in a row with nothing new pushed."
}

// heldWhyErrorAgain is what a task whose error came back after its second
// fix says.
const heldWhyErrorAgain = "Its error was seen again after a second fix, so no agent starts on it."

// maxHeldTodo is the most "Done when" lines a held row lists.
const maxHeldTodo = 5

// heldRows are the tasks of the queue that are held for an allow (or a
// corrected Paths line), in the queue's order (route.Queue lists at most
// route.MaxQueue tasks).
func heldRows(web changeLinks, repo string, queue []route.Queued) []heldRow {
	return heldForAllow(heldRowsWith(web, repo, queue, nil))
}

// heldRowsWith is heldRows with fileOf, when set, naming the file behind
// each hold from the task's Paths (route.Router.HeldBy).
func heldRowsWith(web changeLinks, repo string, queue []route.Queued, fileOf func(paths []string) string) []heldRow {
	var out []heldRow
	for _, q := range queue {
		row := heldRow{Ref: q.Ref, Title: q.Title, Link: q.URL, PR: q.PR}
		if row.Link == "" && q.Number > 0 && strings.HasPrefix(q.Ref, "#") {
			row.Link = issueURL(web, repo, q.Number)
		}
		switch {
		case q.WaitsFor == route.GivenBackWaits:
			row.Why, row.GivenBack, row.Todo = heldWhyGivenBack, true, uncheckedDoneWhen(q.Check.Body)
			if q.SetAsideForStops() {
				// No builder gave it back: its runs stopped, so no
				// builder's words are added to it (withGiveBackWhys).
				row.Why, row.Stopped = heldWhyStopped(), true
			}
		case q.WaitsFor == route.ErrorAgainWaits:
			row.Why, row.ErrorAgain = heldWhyErrorAgain, true
			if row.Link == "" {
				row.Link = whyTaskPath(repo, q.Ref)
			}
		case q.WaitsFor == route.NeedsFixWaits:
			row.Why, row.Fix = fixWhy(q.PathsUnread), true
			if line := q.PathsUnread.Line(); line != pathsLine {
				row.FixLine = line
			}
		case waitsForNothing(q) != "":
			row.Why, row.Fix, row.FixLine = waitsForNothing(q), true, afterLine
		case q.WaitsFor != route.NeedsPersonWaits:
			continue
		case len(q.Paths) == 0:
			row.Why = heldWhyNoPaths
		default:
			row.Why = heldWhyFiles
			if fileOf != nil {
				if row.File = fileOf(q.Paths); row.File != "" {
					row.Why = "It reaches " + row.File + ", which could change agent rules, .mergepace.yml or CI."
				}
			}
		}
		out = append(out, row)
	}
	return out
}

// waitsForNothing says that q waits for a task that doesn't exist, so it
// waits for good until a person corrects its After: line; "" when it doesn't.
func waitsForNothing(q route.Queued) string {
	said := route.NotInTool(q.WaitsFor)
	for _, n := range q.AfterMissing {
		said = append(said, "#"+strconv.Itoa(n)+" doesn't exist")
	}
	if len(said) == 0 {
		return ""
	}
	return heldWhyGone + ": " + strings.Join(said, ", ") + ". Correct its After: line."
}

// The lines of a task a person may have to correct, as messages name them.
const (
	pathsLine    = "Paths line"
	afterLine    = "After: line"
	pathsOrAfter = "Paths or After: line"
)

// fixWhy is why a task whose line can't be read (u) waits.
func fixWhy(u route.PathsUnread) string {
	switch {
	case u.Both():
		return heldWhyBoth
	case u.IsAfter():
		return heldWhyAfter
	}
	return heldWhyFix
}

// fixLine is the line h's task needs corrected.
func (h heldRow) fixLine() string { return cmp.Or(h.FixLine, pathsLine) }

// heldRowsFor is heldRows for repo with each hold's file named, read from
// the router's cached tree.
func (s *Server) heldRowsFor(ctx context.Context, repo string, queue []route.Queued) []heldRow {
	rows := heldRowsWith(linksOf(s), repo, queue, func(paths []string) string {
		if s.Router == nil {
			return ""
		}
		return s.Router.HeldBy(ctx, repo, paths)
	})
	return s.withGiveBackWhys(ctx, repo, rows)
}

// heldInWork are the rows of the tasks held for an allow whose pull request
// is open already (route.Queue.HeldInWork, #978), but for one whose pull
// request has its own Allow on o: one press is enough.
func heldInWork(ctx context.Context, s *Server, repo string, tasks []route.Queued, o overview) []heldRow {
	var left []route.Queued
	for _, t := range tasks {
		if !slices.ContainsFunc(o.Pulls, func(p overviewPull) bool { return p.AllowTask == t.Ref }) {
			left = append(left, t)
		}
	}
	return s.heldRowsFor(ctx, repo, left)
}

// heldInWorkFor is the row of rows (Today's d.Held) held for an allow
// whose open pull request already does it, for task or, when task is
// unknown, for pull request pr (#1084), so the pull request's page offers
// the same Allow as Today. A row whose Paths line can't be read has no
// Allow, so it isn't one.
func heldInWorkFor(rows []heldRow, task string, pr int) (heldRow, bool) {
	for _, h := range rows {
		if h.PR == 0 || h.Fix || h.setAside() {
			continue
		}
		if (task != "" && h.Ref == task) || (task == "" && pr > 0 && h.PR == pr) {
			return h, true
		}
	}
	return heldRow{}, false
}

// heldInWorkLine is what the page of a task held for an allow says when its
// pull request pr is open already: what is missing, and what Allow does.
func heldInWorkLine(why string, pr int) string {
	return "Its pull request #" + strconv.Itoa(pr) + " is open, but the task isn't allowed yet. " + why + " Once allowed, it can be claimed and the merge rules decide the pull request as usual."
}

// withGiveBackWhys adds to the Why of each row set aside for its claims
// given back what the builders said when they gave it back (#6491), from
// the saved give-backs (the database, no call to the git host). Their
// words are outside text: quoted, shown as data, never followed. When they
// can't be read the rows stay as they are.
func (s *Server) withGiveBackWhys(ctx context.Context, repo string, rows []heldRow) []heldRow {
	var refs []string
	for _, h := range rows {
		if h.GivenBack && !h.Stopped {
			refs = append(refs, h.Ref)
		}
	}
	if len(refs) == 0 || s.Router == nil {
		return rows
	}
	whys, err := s.Router.GiveBackWhys(ctx, repo, refs)
	if err != nil {
		s.Log.Warn("today: reading why tasks were given back", "repo", repo, "err", err)
		return rows
	}
	for i, h := range rows {
		if said := givenBackSaid(whys[h.Ref]); h.GivenBack && !h.Stopped && said != "" {
			rows[i].Why = h.Why + " " + said
		}
	}
	return rows
}

// givenBackSaid is the sentence Today shows for whys (route.GiveBackWhys,
// newest first): each builder's line quoted as theirs, or
// route.NoReasonGiven. "" for none.
func givenBackSaid(whys []string) string {
	if len(whys) == 0 {
		return ""
	}
	parts := make([]string, len(whys))
	for i, w := range whys {
		if w == route.NoReasonGiven {
			parts[i] = w
		} else {
			parts[i] = "“" + w + "”"
		}
	}
	return "The builders said, in their own words: " + strings.Join(parts, "; ") + "."
}

// heldAllowable are the rows an Allow can release (not those whose Paths
// line must be corrected, nor those set aside).
func heldAllowable(rows []heldRow) []heldRow {
	return slices.DeleteFunc(slices.Clone(rows), func(h heldRow) bool { return h.Fix || h.setAside() })
}

// heldForAllow are the rows held for an allow or a corrected Paths line:
// one item in Needs you together. Those set aside (given back, or an
// error back after its second fix) show as set aside instead
// (setAsideLines), with Hand it out again.
func heldForAllow(rows []heldRow) []heldRow {
	return slices.DeleteFunc(slices.Clone(rows), func(h heldRow) bool { return h.setAside() })
}

// setAside says the row shows as set aside, not as held for an allow.
func (h heldRow) setAside() bool { return h.GivenBack || h.ErrorAgain }

// uncheckedDoneWhen are the unchecked "Done when" lines ("- [ ] …") of
// body, the start of a task's text, at most maxHeldTodo: what is left to
// do (taskbrief.DoneWhen reads the list).
func uncheckedDoneWhen(body string) []string {
	var keep []string
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "- [x]") || strings.HasPrefix(t, "- [X]") || strings.HasPrefix(t, "* [x]") || strings.HasPrefix(t, "* [X]") {
			continue // done
		}
		keep = append(keep, line)
	}
	out, _ := taskbrief.DoneWhen(strings.Join(keep, "\n"))
	return out[:min(len(out), maxHeldTodo)]
}

// allowShown says whether the person on r may allow held tasks in repo,
// for showing the button (the access answer may be a few minutes old;
// allowTask asks again), and if not, the line they see instead.
func (s *Server) allowShown(ctx context.Context, r *http.Request, repo string) (bool, string) {
	switch signedIn, may := s.writeShown(ctx, r, repo); {
	case !signedIn:
		return false, allowNeedsSignIn
	case !may:
		return false, allowNeedsWrite
	}
	if s.AllowTask == nil {
		return false, allowNoDatabase
	}
	return true, ""
}

// writeShown says whether the person on r is signed in with GitHub
// (allowWho) and has write access to repo, for showing a button that only
// they may press (the access answer may be a few minutes old: the press
// asks again, personWith).
func (s *Server) writeShown(ctx context.Context, r *http.Request, repo string) (signedIn, may bool) {
	who, ok := s.allowWho(r)
	if !ok {
		return false, false
	}
	may, _ = s.accessCheck().Shown(ctx, who, access.Work, access.Repo(repo))
	return true, may
}

// allowWho is the person signed in with GitHub on r; ok is false without
// sign-in (or without the GitHub App to check their access), when no one
// can allow.
func (s *Server) allowWho(r *http.Request) (access.Who, bool) {
	if s.Auth == nil || s.App == nil {
		return access.Who{}, false
	}
	u := s.Auth.Current(r)
	if u == nil {
		return access.Who{}, false
	}
	return access.Who{Login: u.Login, AccountID: u.ID}, true
}

// allowedBy is who may release a task held for a person in repo (Allow,
// or Use these on a held task): a person signed in with GitHub, with
// write access asked fresh from GitHub. When there is none it answers the
// refusal on w and reports false (fail closed: without sign-in, or while
// GitHub can't say, no one may).
func (s *Server) allowedBy(w http.ResponseWriter, r *http.Request, repo string) (access.Who, bool) {
	return s.personWith(w, r, repo, personAct{doing: "Changing this task", do: "change this task"})
}

// personAct names a person-only action on a task in personWith's refusals.
type personAct struct {
	// doing starts a sentence ("Changing this task"); do follows "can" ("change
	// this task"). The words fit Allow and Use these alike (#4708).
	doing, do string
}

// personWith is who may take act on repo's tasks: a person signed in with
// GitHub on the pages, with write access asked fresh from GitHub. When
// there is none it answers the refusal on w and reports false (fail
// closed: without sign-in, or while GitHub can't say, no one may).
func (s *Server) personWith(w http.ResponseWriter, r *http.Request, repo string, act personAct) (access.Who, bool) {
	who, ok := s.allowWho(r)
	if !ok {
		s.liveFail(w, r, repo, act.doing+" needs sign-in with GitHub and the GitHub App on this server, so Mergepace can check you have write access to "+repo+". Whoever runs this server sets them up.", http.StatusForbidden)
		return access.Who{}, false
	}
	may, why := s.accessCheck().Can(r.Context(), who, access.Work, access.Repo(repo))
	if why.Reason == access.NotAnswered {
		s.Log.Warn(act.do+": access check", "repo", repo, "err", why.Err)
		s.liveFail(w, r, repo, accessProblem(why.Err), http.StatusServiceUnavailable)
		return access.Who{}, false
	}
	if !may {
		s.liveFail(w, r, repo, "Only people with write access to "+repo+" can "+act.do+". Ask someone who has it.", http.StatusForbidden)
		return access.Who{}, false
	}
	return who, true
}

// needsPersonFacts are Facts.NeedsPerson and Facts.NeedsPersonFiles for
// a pull request with facts f (its Task, Files and Partial read), and
// noTask when it names no task Mergepace can find, so Today shows it with
// no Allow button (#4823). Only an agent's pull request can need a person;
// route.Router.PullNeedsPerson decides it, where handing the task out
// holds it: with ideas at decide any task, and at any level a task
// Mergepace wrote for a planner (#964). With no router, ideas at decide
// fails closed: no allow can be read.
func (s *Server) needsPersonFacts(ctx context.Context, repo string, cfg config.Config, f mergerule.Facts) (needs bool, files []string, noTask bool) {
	h := needsPersonHold(ctx, s.Router, repo, cfg, f)
	return h.Needs, h.Files, h.NoTask
}

// needsPersonHold is needsPersonFacts as route's PullHold, which also says
// when the hold is because the task's planner record can't be read.
func needsPersonHold(ctx context.Context, router *route.Router, repo string, cfg config.Config, f mergerule.Facts) route.PullHold {
	if !f.ByAgent {
		return route.PullHold{}
	}
	if router == nil {
		files := route.NeedsPersonChanged(f.Files)
		if cfg.IdeasLevel() != config.IdeasDecide || (len(files) == 0 && !f.Partial) {
			return route.PullHold{}
		}
		return route.PullHold{Needs: true, Files: files, NoTask: f.Task == ""}
	}
	return router.PullNeedsPerson(ctx, repo, cfg, f.Task, f.Files, f.Partial)
}

// heldForPerson says whether q waits for a person to allow it (or to correct its
// Paths line).
func heldForPerson(q route.Queued) bool {
	return q.WaitsFor == route.NeedsPersonWaits || q.WaitsFor == route.NeedsFixWaits
}

// allowTask is POST /r/{owner}/{name}/tasks/allow, the "Allow" button of
// a held task (form field task, its reference such as "#12"). Only a
// person signed in with GitHub on the pages, with write access asked
// fresh from GitHub, may press it (the pages' same-site check comes
// first, s.ui). The task is found again in Mergepace's own queue, and the
// allow is saved for the Paths line Mergepace read (route.PathsKey), never
// for paths from the form, with who pressed it. Anything that can't be
// checked or saved refuses (fail closed). The next next_task hands it out.
func (s *Server) allowTask(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can allow a task: access keys, the server-wide access key and the connector can't. Open the repository's Today page and press Allow under Needs you.", http.StatusForbidden)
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
	who, ok := s.allowedBy(w, r, repo)
	if !ok {
		return
	}
	if s.AllowTask == nil || s.Router == nil {
		s.liveFail(w, r, repo, allowNoDatabase, http.StatusServiceUnavailable)
		return
	}
	refs := allowRefs(r.PostForm["task"])
	ref := ""
	if len(refs) > 0 {
		ref = refs[0]
	}
	if pr := strings.TrimSpace(r.PostFormValue("pr")); pr != "" {
		s.allowPullTask(w, r, repo, ref, pr, who)
		return
	}
	q, err := s.Router.Queue(r.Context(), repo)
	if err != nil {
		s.Log.Warn("allow a task: the queue", "repo", repo, "err", err)
		s.liveFail(w, r, repo, "Couldn't read the tasks from GitHub just now, so nothing was allowed. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	// One task is Allow; several are Allow all: each is saved as Allow
	// saves it, for the Paths line Mergepace read. A task that is no
	// longer held, or whose line can't be read, is passed over when
	// others can be allowed.
	tasks := slices.Concat(q.Tasks, q.HeldInWork)
	var todo []route.Queued
	var fix, line, gone string
	for _, want := range refs {
		i := slices.IndexFunc(tasks, func(t route.Queued) bool { return t.Ref == want })
		switch {
		case i < 0 || !heldForPerson(tasks[i]):
			gone = want
		case tasks[i].WaitsFor == route.NeedsFixWaits:
			fix, line = want, tasks[i].PathsUnread.Line()
		default:
			todo = append(todo, tasks[i])
		}
	}
	if len(todo) == 0 {
		if fix != "" && gone == "" {
			s.liveFail(w, r, repo, fix+"'s "+line+" can't be read, so allowing it wouldn't release it. Correct it on the issue.", http.StatusConflict)
			return
		}
		msg := "That task isn't waiting to be allowed any more. Reload Today to see what still waits."
		if isHX(r) && s.Router != nil {
			// The answer already shows the cards as they are now.
			msg = "That task isn't waiting to be allowed any more."
		}
		s.liveFail(w, r, repo, msg, http.StatusConflict)
		return
	}
	var saved []string
	for _, task := range todo {
		if err := s.AllowTask(r.Context(), repo, task.Ref, route.PathsKey(task.Paths), who.Login, s.Now()); err != nil {
			s.Log.Warn("allow a task: save", "repo", repo, "task", task.Ref, "err", err)
			if len(saved) > 0 {
				s.allowed(w, r, repo, who, saved...)
				return
			}
			s.liveFail(w, r, repo, "Couldn't save the allow, so "+task.Ref+" stays held. Try again in a minute.", http.StatusServiceUnavailable)
			return
		}
		saved = append(saved, task.Ref)
	}
	s.allowed(w, r, repo, who, saved...)
}

// maxAllowAll is the most tasks one Allow all releases.
const maxAllowAll = route.MaxQueue

// allowRefs are the task references of an Allow post: trimmed, without
// repeats or blanks, at most maxAllowAll.
func allowRefs(vals []string) []string {
	var out []string
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) && len(out) < maxAllowAll {
			out = append(out, v)
		}
	}
	return out
}

// allowed answers an allow that was saved: the decisions kept for repo are
// dropped (a pull request of the task is decided again with it), and an
// agent may be started for it.
func (s *Server) allowed(w http.ResponseWriter, r *http.Request, repo string, who access.Who, refs ...string) {
	s.Log.Info("tasks allowed", "repo", repo, "tasks", refs, "by", who.Login)
	s.dropAnswers(repo)
	s.Launch.kick(repo)
	if s.liveApply(w, r, repo, allowedCards(refs...)) {
		return
	}
	http.Redirect(w, r, workBackTo(r, repo), http.StatusSeeOther) // the Work board when pressed there
}

// allowPullTask is allowTask for the task of open pull request pr (form
// field pr), whose decision needs a person because the task, not allowed,
// changes agent rules, .mergepace.yml or CI (Facts.NeedsPerson, #4630).
// The pull request's decision must say so for that very task, and the
// allow is saved for the task's Paths line as Mergepace reads it
// (route.Router.TaskAllowOf), never for paths from the form. Anything that
// can't be read refuses (fail closed).
func (s *Server) allowPullTask(w http.ResponseWriter, r *http.Request, repo, ref, pr string, who access.Who) {
	number, err := strconv.Atoi(pr)
	if err != nil || number <= 0 || ref == "" {
		s.liveFail(w, r, repo, "That pull request isn't waiting for its task to be allowed. Reload Today to see what still waits.", http.StatusBadRequest)
		return
	}
	ans, err := s.decideMerge(r.Context(), repo, number)
	if err != nil || !ans.hasFacts {
		s.Log.Warn("allow a task: the pull request's decision", "repo", repo, "pr", number, "err", err)
		s.liveFail(w, r, repo, "Couldn't check the pull request on GitHub just now, so nothing was allowed. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	if !ans.facts.NeedsPerson || ans.facts.Task != ref {
		s.liveFail(w, r, repo, "That pull request isn't waiting for its task to be allowed any more. Reload Today to see what still waits.", http.StatusConflict)
		return
	}
	a, err := s.Router.TaskAllowOf(r.Context(), repo, ref)
	switch {
	case err != nil:
		s.Log.Warn("allow a task: the task", "repo", repo, "task", ref, "err", err)
		s.liveFail(w, r, repo, "Couldn't read the tasks from GitHub just now, so nothing was allowed. Try again in a minute.", http.StatusServiceUnavailable)
		return
	case !a.Found:
		s.liveFail(w, r, repo, ref+" isn't an open task Mergepace can find, so it can't be allowed. Approve the pull request on GitHub instead, or close it.", http.StatusConflict)
		return
	case a.Unread:
		s.liveFail(w, r, repo, ref+"'s Paths or After: line can't be read, so allowing it wouldn't release it. Correct it on the issue.", http.StatusConflict)
		return
	}
	if !a.Allowed {
		if err := s.AllowTask(r.Context(), repo, ref, a.Key, who.Login, s.Now()); err != nil {
			s.Log.Warn("allow a task: save", "repo", repo, "task", ref, "err", err)
			s.liveFail(w, r, repo, "Couldn't save the allow, so #"+pr+" still needs a person. Try again in a minute.", http.StatusServiceUnavailable)
			return
		}
	}
	s.queueCheck(repo, number) // its merge check says it may go on now
	s.allowed(w, r, repo, who, ref)
}

// setAsideLines are the set-aside lines of the queue's tasks set aside
// after builders gave them back, since the newest give-back, or after their
// error came back past a second fix (rows, from heldRowsFor); a task
// already listed as set aside (have) isn't listed twice.
func setAsideLines(rows []heldRow, queue []route.Queued, have []stuckLine) []stuckLine {
	var out []stuckLine
	for _, h := range rows {
		if !h.setAside() || slices.ContainsFunc(have, func(l stuckLine) bool { return l.SetAside == h.Ref }) {
			continue
		}
		why := h.Ref + " was tried twice and no pull request came of it"
		if h.ErrorAgain {
			why = h.Ref + "'s error was seen again after a second fix"
		}
		l := stuckLine{Item: stuck.Item{Kind: stuck.Held, Ref: h.Ref, Why: why},
			URL: h.Link, SetAside: h.Ref, GivenBack: h.GivenBack, ErrorAgain: h.ErrorAgain, Title: h.Title, Reason: h.Why, Todo: h.Todo}
		if i := slices.IndexFunc(queue, func(q route.Queued) bool { return q.Ref == h.Ref }); i >= 0 && h.GivenBack {
			l.Since = queue[i].GivenBackAt()
		}
		out = append(out, l)
	}
	return out
}
