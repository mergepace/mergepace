package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/route"
)

// "Undo this merge" (#1017; docs/design/trust, section 2): on a merge
// Mergepace made, or an agent made with Mergepace's yes (#1839), a person with write access asks the code host to open a
// pull request that reverts it. The host writes the revert (its own revert
// of the merged change, codehost.Reverter); Mergepace writes no code, and
// the revert goes through the merge rules like any change. The buttons on
// Today, the why page and the notification only link to the page here:
//
//   - GET /r/{owner}/{name}/undo/{n} asks first ("Undo #N? …"), or, once
//     undone, names the revert with a link;
//   - POST to the same address (the red button) opens the revert, records
//     merge_undone and leads back to that page.
//
// Which merges Mergepace made is read from the saved audit entries
// (merge_recorded), and for an agent's merge the answer it got (can_merge):
// a merge without an entry, one a person made, or an agent's without a kept
// yes is refused. A second press finds the saved merge_undone and
// links to the first revert instead of opening another.

// undoLabel marks a revert opened through "Undo this merge", only where
// label writes are switched on (labelsOn); otherwise its body line alone
// marks it.
const undoLabel = "mergepace-revert"

// undoTitleMax bounds the merged pull request's title in the revert's
// title (it is outside text: kept as data, never read as instructions).
const undoTitleMax = 200

// undoWait bounds the press's calls to the code host.
const undoWait = 30 * time.Second

// undoView is the Undo this merge page.
type undoView struct {
	// PR is the merge to undo; Host the code host's name.
	PR   int
	Host string
	// words are the host's for its changes ("pull request", "#12").
	words codehost.Nouns
	// Merged and Rule are from its saved audit entry: when Mergepace
	// merged it and the rule that allowed it ("" when not kept).
	Merged time.Time
	Rule   string
	// CanUndo: the viewer may press Undo this merge (admins and people
	// with write access).
	CanUndo bool
	// Revert is the pull request that undoes it, once opened (0: none).
	Revert int
	// Refused says why this merge can't be undone here, in plain words.
	Refused string
	// Why is the pull request's why page, linked as "Why it merged".
	Why string
	// By is who merged it, in words ("Mergepace", "the agent octo/builder-1",
	// "an agent"); ByAgent: an agent did, with Mergepace's yes.
	By      string
	ByAgent bool
	// Task is the task the merged change closed, as its saved pr_merged
	// event names it ("" when it names none), and TaskHref where it is
	// read on its tracker: after an undo, people open it again there
	// (Mergepace doesn't).
	Task, TaskHref string
	// MergesItself: Mergepace merges the revert by itself once its tests
	// pass (mergesHere), so its text says how to stop it instead.
	MergesItself bool
}

// Change is the host's word for a change; Ref is change n as the host writes it.
func (v *undoView) Change() string   { return v.words.Change }
func (v *undoView) Ref(n int) string { return cmp.Or(v.words.ChangePrefix, "#") + strconv.Itoa(n) }

func (s *Server) undoRoutes(mux *http.ServeMux) {
	mux.Handle("GET /r/{owner}/{name}/undo/{n}", s.ui(s.undoPage))
	mux.Handle("POST /r/{owner}/{name}/undo/{n}", s.ui(s.undoMerge))
}

// undoPage is GET /r/{owner}/{name}/undo/{n}: the question, or the revert
// once it is open.
func (s *Server) undoPage(w http.ResponseWriter, r *http.Request) {
	repo, n, ok := s.undoTarget(w, r)
	if !ok {
		return
	}
	v := s.undoFacts(repo, n)
	if v.Refused == "" && v.Revert == 0 {
		v.CanUndo, _, _ = s.pageAccess(r.Context(), r, repo, false)
	}
	s.renderUndo(w, r, repo, v, "", http.StatusOK)
}

// undoMerge is POST /r/{owner}/{name}/undo/{n}: the button. Only a person
// on the pages (not an access key), with write access asked fresh from
// the code host when people sign in, and only for a merge Mergepace made or
// allowed.
func (s *Server) undoMerge(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can undo a merge: access keys, the server-wide access key and the connector can't. Open the merge's page and press Undo this merge there.", http.StatusForbidden)
		return
	}
	repo, n, ok := s.undoTarget(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	w.Header().Set("Cache-Control", "no-store")
	may, who, problem := s.pageAccess(r.Context(), r, repo, true)
	if problem != "" {
		s.renderUndo(w, r, repo, s.undoFacts(repo, n), problem, http.StatusServiceUnavailable)
		return
	}
	if !may {
		s.renderUndo(w, r, repo, s.undoFacts(repo, n), "Only admins and people with write access to "+repo+" can undo a merge. Ask someone who has it.", http.StatusForbidden)
		return
	}
	// What another server copy recorded a moment ago counts: a press there
	// already opened the revert.
	s.Events.SharedKnown(repo)
	v := s.undoFacts(repo, n)
	if v.Revert != 0 {
		s.undoDone(w, r, repo, v)
		return
	}
	if v.Refused != "" {
		s.renderUndo(w, r, repo, v, v.Refused, http.StatusConflict)
		return
	}
	host := s.hostFor(repo)
	rv, can := host.(codehost.Reverter)
	if !can {
		s.renderUndo(w, r, repo, v, undoUnsupported(v.Host), http.StatusUnprocessableEntity)
		return
	}
	key := strings.ToLower(repo) + "#" + strconv.Itoa(n)
	s.mu.Lock()
	if s.undoing[key] {
		s.mu.Unlock()
		s.renderUndo(w, r, repo, v, "Mergepace is already undoing "+v.Ref(n)+". Reload this page in a moment to see its revert.", http.StatusConflict)
		return
	}
	if s.undoing == nil {
		s.undoing = map[string]bool{}
	}
	s.undoing[key] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.undoing, key)
		s.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(r.Context(), undoWait)
	defer cancel()
	// With saved reverts the button takes the merge commit there first, so
	// whichever comes first (this button or the automatic revert, on any
	// server copy) opens the only revert.
	repoID, taken, commit := "", "", ""
	if s.AutoReverts != nil {
		repoID, commit, taken = s.undoTake(ctx, host, repo, n, v.Ref(n))
		if taken != "" {
			code := http.StatusServiceUnavailable
			if taken == undoTakenBefore {
				taken, code = "Mergepace already tried to undo "+v.Ref(n)+". Reload this page in a moment to see its revert. If none shows, revert "+v.Ref(n)+" on "+v.Host+".", http.StatusConflict
			}
			s.renderUndo(w, r, repo, v, taken, code)
			return
		}
	}
	v.MergesItself = mergesHere(ctx, s, repo)
	revert, err := s.openRevert(ctx, host, rv, repoID, repo, n, undoBody(n, v, undoAskedBy(pagePauseBy(who))))
	if err != nil {
		code, msg := http.StatusBadGateway, "Couldn't reach "+v.Host+" just now, so nothing was undone. Try again in a minute, or revert "+v.Ref(n)+" on "+v.Host+"."
		if s.AutoReverts != nil {
			// The take stays (a lost answer may have opened the revert), so
			// a second press can't try again: say so.
			msg = "Couldn't reach " + v.Host + " just now, so Mergepace can't tell whether the revert of " + v.Ref(n) + " was opened. Look for it in the " + v.Change() + "s on " + v.Host + ". If there is none, revert " + v.Ref(n) + " on " + v.Host + "."
		}
		switch {
		case errors.Is(err, codehost.ErrUnsupported):
			code, msg = http.StatusUnprocessableEntity, undoUnsupported(v.Host)
		case errors.Is(err, codehost.ErrNotFound):
			code, msg = http.StatusForbidden, v.Host+" didn't let Mergepace open the revert: the app may lack write access to "+v.Change()+"s and code here. Revert "+v.Ref(n)+" on "+v.Host+"."
		}
		s.Log.Warn("undo this merge: the code host didn't open the revert", "repo", repo, "pr", n, "err", err)
		s.renderUndo(w, r, repo, v, msg, code)
		return
	}
	if s.AutoReverts != nil {
		if err := s.AutoReverts.SetAutoRevert(ctx, autoRevertKey(host, repoID), commit, revert); err != nil {
			s.Log.Warn("undo this merge: couldn't save the revert's number; its event still names it", "repo", repo, "pr", n, "revert", revert, "err", err)
		}
	}
	if s.labelsOn(ctx, repo) {
		s.labelRevert(ctx, host, repo, revert)
	}
	s.Events.Add(events.Event{At: s.Now(), Repo: repo, Kind: events.MergeUndone, PR: n, Agent: who, Detail: strconv.Itoa(revert)})
	s.Log.Info("undo this merge", "repo", repo, "pr", n, "revert", revert, "by", pagePauseBy(who))
	v.Revert = revert
	s.undoDone(w, r, repo, v)
}

// undoTakenBefore is undoTake's answer when the automatic revert or
// another press took the merge first.
const undoTakenBefore = "taken before"

// undoTake takes pull request n's merge commit in the saved reverts
// (AutoReverts, which must be set), the same take the automatic revert
// makes. It returns the repository's ID on the host and the commit, and
// problem: "" when this press may open the revert, undoTakenBefore when
// the automatic revert or another press took it first, otherwise words
// saying to try again (fail closed: whatever can't be read or saved
// opens nothing).
func (s *Server) undoTake(ctx context.Context, host codehost.Host, repo string, n int, ref string) (repoID, commit, problem string) {
	again := "Mergepace couldn't check whether " + ref + " was undone before, so it undid nothing. Try again in a minute."
	info, err := host.Repo(ctx, repo)
	if err != nil || info.ID == "" {
		s.Log.Warn("undo this merge: couldn't read the repository on the code host", "repo", repo, "pr", n, "err", err)
		return "", "", again
	}
	commit = s.undoMergeCommit(ctx, repo, n)
	if commit == "" {
		s.Log.Warn("undo this merge: couldn't read the merge's commit", "repo", repo, "pr", n)
		return "", "", again
	}
	first, err := s.takeAutoRevert(ctx, repo, autoRevertKey(host, info.ID), commit, n)
	if err != nil {
		s.Log.Warn("undo this merge: couldn't check whether the merge was undone before", "repo", repo, "pr", n, "err", err)
		return "", "", again
	}
	if !first {
		return "", "", undoTakenBefore
	}
	return info.ID, commit, ""
}

// undoMergeCommit is the commit pull request n's merge made (autoRevertCommit's form),
// or "" when it can't be read.
func (s *Server) undoMergeCommit(ctx context.Context, repo string, n int) string {
	p, err := s.mergedPull(ctx, repo, n)
	if err != nil {
		return ""
	}
	return autoRevertCommit(p.MergeCommitSHA)
}

// mergedPull reads change n from repo's own host.
func (s *Server) mergedPull(ctx context.Context, repo string, n int) (github.PullDetail, error) {
	if s.GitHub == nil && sourceElsewhere(s.Router, repo) == nil {
		return github.PullDetail{}, codehost.ErrUnsupported
	}
	owner, name, _ := strings.Cut(repo, "/")
	return pullReads(s, repo).GetPull(ctx, owner, name, n)
}

// undoDone answers a press whose revert is open: over htmx the card naming
// it, otherwise a redirect to the page that names it.
func (s *Server) undoDone(w http.ResponseWriter, r *http.Request, repo string, v *undoView) {
	if isHX(r) {
		s.renderUndo(w, r, repo, v, "", http.StatusOK)
		return
	}
	http.Redirect(w, r, undoMergePath(repo, v.PR), http.StatusSeeOther)
}

// undoTarget reads the repository and the pull request number from the
// address; false when it has answered (not found, or not yours to open).
func (s *Server) undoTarget(w http.ResponseWriter, r *http.Request) (string, int, bool) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return "", 0, false
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n <= 0 {
		s.notFound(w, r)
		return "", 0, false
	}
	return repo, n, true
}

// undoMergePath is the Undo this merge page of pull request n.
func undoMergePath(repo string, n int) string {
	return "/r/" + repo + "/undo/" + strconv.Itoa(n)
}

// hostTitle is the code host's name on screen: the connected host's title,
// or hostName when none is connected.
func (s *Server) hostTitle() string {
	if h := s.revertHost(); h != nil {
		if t := h.Info().Title; t != "" {
			return t
		}
	}
	return hostName
}

// hostBillingHint is the connected host's runner billing advice (empty when
// none is connected or it has none).
func (s *Server) hostBillingHint() string {
	if h := s.revertHost(); h != nil {
		return h.Info().BillingHint
	}
	return ""
}

// undoFacts reads what is saved about pull request n's merge: its audit
// entry, the agent's answer before it and the revert a press already
// opened. Without an entry saying Mergepace merged it, or an agent merged it
// with Mergepace's yes, Refused says so (fail closed: a merge Mergepace
// can't show it allowed is never undone from here).
func (s *Server) undoFacts(repo string, n int) *undoView {
	host := s.wordsOf(repo)
	v := &undoView{PR: n, Host: host.Title, words: host.Nouns, Why: whyPRPath(repo, n)}
	// Only this repository's own events count (#346): a new repository
	// given an old name must not offer Undo from the old one's merge. While
	// its creation time isn't known, nothing is offered (fail closed).
	since, known := HistorySince(s, repo)
	if !known {
		v.Refused = historyReading
		return v
	}
	merge, yes := undoMergeEvents(v, n, since, s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo))
	if v.Task != "" {
		v.TaskHref = s.taskHref(repo, route.Task{Ref: v.Task})
	}
	if refused := undoRefusal(v, merge, yes); v.Revert == 0 {
		v.Refused = refused
	}
	return v
}

// undoMergeEvents reads pull request n's saved events since since (lists,
// each newest first): the
// revert a press (or the automatic revert) opened, into v.Revert; the task
// its pr_merged event names, into v.Task; its
// audit entry (merge_recorded, nil without one); and the newest answer an
// agent got from can_merge on it up to that merge (nil when none is kept).
func undoMergeEvents(v *undoView, n int, since time.Time, lists ...[]events.Event) (merge, answer *events.Event) {
	var asked []events.Event
	for _, list := range lists {
		for _, e := range list { // newest first
			if e.PR != n || e.At.Before(since) {
				continue
			}
			switch e.Kind {
			case events.MergeUndone, events.AutoReverted:
				if num, err := strconv.Atoi(e.Detail); err == nil && num > 0 && v.Revert == 0 {
					v.Revert = num
				}
			case events.MergeRecorded:
				if merge == nil {
					merge = &e
				}
			case events.CanMerge:
				asked = append(asked, e)
			case events.PRMerged:
				if v.Task == "" {
					v.Task = strings.TrimSpace(e.Task)
				}
			}
		}
	}
	if merge == nil {
		return nil, nil
	}
	for i := range asked {
		e := asked[i]
		if e.At.After(merge.At) {
			continue
		}
		if answer == nil || e.At.After(answer.At) {
			answer = &e
		}
	}
	return merge, answer
}

// undoRefusal fills in who merged pull request v.PR and under which rule,
// and says why it can't be undone here ("" when it can). It can when
// Mergepace merged it, or an agent did with Mergepace's yes: its audit entry
// says the merged commit was allowed and the last answer the agent got
// before the merge (yes, a can_merge event) was yes. Where that answer isn't
// kept any more, nothing is offered (fail closed).
func undoRefusal(v *undoView, merge, yes *events.Event) string {
	ref := v.Ref(v.PR)
	if merge == nil {
		return "Mergepace has no record of merging " + ref + ", so it can't undo it here. To undo it, revert it on " + v.Host + "."
	}
	m := events.ParseMerge(merge.Detail)
	v.Merged, v.Rule = merge.At, m.Rule
	allowed := m.Rule != "" && m.Rule != outsideRulesByPerson && m.Rule != outsideRulesByOther
	switch m.By {
	case events.MergedByMergepace():
		v.By = "Mergepace"
		return ""
	case events.MergedByAgent():
		v.ByAgent, v.By = true, "an agent"
		if yes != nil && strings.TrimSpace(yes.Agent) != "" {
			v.By = "the agent " + strings.TrimSpace(yes.Agent)
		}
		switch {
		case !allowed:
			return "An agent merged " + ref + " without Mergepace's yes, so it can't be undone here. To undo it, revert it on " + v.Host + "."
		case yes == nil || !canMergeYes(yes.Detail):
			return "An agent merged " + ref + ", and Mergepace no longer keeps the yes it gave, so it can't be undone here. To undo it, revert it on " + v.Host + "."
		}
		return ""
	case events.MergedByPerson():
		who := "A person"
		if merge.Agent != "" {
			who = merge.Agent
		}
		return who + " merged " + ref + " on " + v.Host + " without Mergepace's yes, so undo it there: open " + ref + " and revert it."
	}
	return "Mergepace didn't merge " + ref + ", so it can't undo it here. To undo it, revert it on " + v.Host + "."
}

// undoUnsupported is the answer on a code host that can't undo a merge.
func undoUnsupported(host string) string {
	return host + " can't undo a merge from Mergepace yet. Revert it on " + host + "."
}

// revertHost is the core's code host: the one "Undo this merge" opens its
// revert on and the merge check is posted through (checkReporter).
// RevertHost when set, else GitHub through the GitHub client (nil without
// one), made once and kept, so what it learned about a repository (its
// stable ID and path) isn't read again on every call. Here is where another
// code host plugs in, as in codeHost.
func (s *Server) revertHost() codehost.Host {
	if s.RevertHost != nil {
		return s.RevertHost
	}
	if s.GitHub == nil {
		return nil
	}
	var appID int64
	if s.App != nil {
		appID = s.App.ID
	}
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.host == nil || q.hostFor != s.GitHub || q.hostApp != appID {
		q.host = githubhost.NewAdapter(s.GitHub, "github", s.webBase(), "").WithApp(appID)
		q.hostFor, q.hostApp = s.GitHub, appID
		q.repoIDs = map[string]string{}
	}
	return q.host
}

// hostFor is repo's own code host: the main one, or for a repository elsewhere
// its host with its group's connection, never the main one in its place. Nil
// when it isn't connected.
func (s *Server) hostFor(repo string) codehost.Host {
	src := sourceElsewhere(s.Router, repo)
	if src == nil {
		return s.revertHost()
	}
	if own, ok := src.(interface{ Host() (codehost.Host, bool) }); ok {
		if h, ok := own.Host(); ok {
			return h
		}
	}
	return nil
}

// wordsOf is what repo's own code host calls itself and its things.
func (s *Server) wordsOf(repo string) codehost.Info {
	if own := hostInfo(s.Router, repo); own != nil {
		return *own
	}
	return codehost.Info{Title: s.hostTitle(), Nouns: codehost.Nouns{Change: "pull request", ChangeShort: "PR", ChangePrefix: "#"}}
}

// openRevert asks the code host to revert pull request n with body
// (undoBody) and returns the revert's number. Both ways to undo a merge
// go through it: the button and the revert Mergepace opens by itself
// (autorevert.go). repoID is the repository's ID on the host when the
// caller read it already ("" reads it).
func (s *Server) openRevert(ctx context.Context, host codehost.Host, rv codehost.Reverter, repoID, repo string, n int, body string) (int, error) {
	if repoID == "" {
		info, err := host.Repo(ctx, repo)
		if err != nil {
			return 0, err
		}
		repoID = info.ID
	}
	c, err := rv.RevertChange(ctx, repoID, n, s.undoTitle(ctx, repo, n, host.Info().Nouns), body)
	if err != nil {
		return 0, err
	}
	if c.Number <= 0 {
		return 0, errors.New("the code host didn't say which pull request the revert opened")
	}
	return c.Number, nil
}

// ownUndo says whether pull request pr of repo is the revert Mergepace itself
// opened to undo a merge, by a person's press or after main broke: the event
// recorded when it opened names it. A title or text that only looks like one
// never counts, nor an older repository's event under the same name: while it
// isn't known since when this repository exists, the answer is no.
func (s *Server) ownUndo(ctx context.Context, repo string, pr int) bool {
	if pr <= 0 {
		return false
	}
	want := strconv.Itoa(pr)
	var undone []events.Event
	for _, list := range [][]events.Event{s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo)} {
		for _, e := range list {
			if (e.Kind == events.MergeUndone || e.Kind == events.AutoReverted) && e.Detail == want {
				undone = append(undone, e)
			}
		}
	}
	if len(undone) == 0 {
		return false
	}
	since, known := ownHistory(ctx, s, repo)
	return known && len(events.Since(undone, since)) > 0
}

// undoTitle is the revert's title: "Revert #N: <title>" in the host's words, or "Revert #N"
// when the merged pull request's title can't be read.
func (s *Server) undoTitle(ctx context.Context, repo string, n int, words codehost.Nouns) string {
	title := "Revert " + cmp.Or(words.ChangePrefix, "#") + strconv.Itoa(n)
	p, err := s.mergedPull(ctx, repo, n)
	if err != nil {
		return title
	}
	t := strings.Join(strings.Fields(p.Title), " ")
	if utf8.RuneCountInString(t) > undoTitleMax {
		t = string([]rune(t)[:undoTitleMax]) + "…"
	}
	if t == "" {
		return title
	}
	return title + ": " + t
}

// undoBody is the revert's body (design, "Pull request opened by
// Mergepace"): which merge it undoes and why, what to do with it, and for
// engineers when Mergepace merged it and under which rule. by is who asked
// (undoAskedBy); empty when Mergepace opened it by itself, which adds
// autoRevertLast to the engineers' lines.
func undoBody(n int, v *undoView, by string) string {
	rule := v.Rule
	if rule == "" {
		rule = "not kept"
	}
	ref := v.Ref(n)
	m := message.Message{
		Why:    "Undoes " + ref + ", which broke `main`: tests passed before it merged and failed after.",
		Next:   "merge this to get `main` working again, or close it if you fix it another way.",
		Detail: []string{"Merged by " + cmp.Or(v.By, "Mergepace") + " on " + v.Merged.UTC().Format("Mon 2 Jan, 15:04") + " UTC under \"" + rule + "\".", autoRevertLast},
	}
	if by != "" {
		m.Why = "Undoes " + ref + ", merged by " + cmp.Or(v.By, "Mergepace") + ". " + by + "."
		m.Next = "merge this to undo it, or close it to keep the change."
		m.Detail = m.Detail[:1]
	}
	if v.MergesItself {
		// Nobody has to merge it: the one thing a person may do is stop it.
		m.Next = undoMergesNext
	}
	return message.PullRequest(m).Body + "\n"
}

// undoMergesNext is a revert's Next where Mergepace merges it by itself.
const undoMergesNext = "Mergepace merges this when its tests pass. To stop it, close it now."

// undoAskedBy is the who of undoBody for a press of Undo this merge by by.
func undoAskedBy(by string) string {
	return by + " asked for it with Undo this merge on Mergepace"
}

// labelRevert adds undoLabel to the revert, on a code host with labels. A
// refusal (no "Issues: write" on GitHub) is logged: the body line still
// marks the revert.
func (s *Server) labelRevert(ctx context.Context, host codehost.Host, repo string, revert int) {
	l, ok := host.(codehost.Labeler)
	if !ok {
		return
	}
	var id string
	var err error
	if sourceElsewhere(s.Router, repo) == nil { // one elsewhere knows its own
		id, err = s.checkRepoID(ctx, repo, false)
	}
	if err == nil {
		err = l.AddChangeLabel(ctx, id, revert, undoLabel)
	}
	if err != nil {
		s.Log.Warn("undo this merge: couldn't add the revert label; its body still says what it undoes", "repo", repo, "revert", revert, "err", err)
	}
}

func (s *Server) renderUndo(w http.ResponseWriter, r *http.Request, repo string, v *undoView, problem string, code int) {
	if _, inTask := r.Context().Value(taskPressKey{}).(taskPress); inTask && problem != "" { // the task's panel says it
		http.Error(w, problem, code)
		return
	}
	d := s.page(r, pageData{Title: "Undo " + v.Ref(v.PR) + " in " + repo, Repo: repo, Tab: tabToday, Undo: v, Error: problem, Help: undoHelp})
	if s.renderHX(w, r, "undomerge", "undoblock", d) {
		return
	}
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
	}
	s.render(w, "undomerge", "layout.html", d)
}

// undoHelp is the header's Help link on the Undo this merge page.
const undoHelp = "/docs/how-to/undo-a-merge"
