package web

// Facts for each role and the planner lists (split from dispatch.go).

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// improverLookback is how far back the improver's last start and the
// activity since it are looked for: an improver that never ran, or last ran
// longer ago, looks at this much (the team report's longest period).
const improverLookback = 7 * 24 * time.Hour

// improverFacts fills f's improver facts (dispatch.RepoFacts.ImproverLast
// and the rest): the newest improver start in the last improverLookback,
// the newest merge among evs and the newest Stuck now item's start. A start
// record that can't be read sets ImproverUnread, so none starts (fail
// closed); without a database nothing is known, which counts the same.
//
// stuckOf gives Stuck now's items with the task queue (stuckLists.Full).
func (s *Server) improverFacts(ctx context.Context, repo string, f *dispatch.RepoFacts, stuckOf func() []stuck.Item, evs []events.Event) {
	if s.Launch.Store == nil {
		f.ImproverUnread = true
		return
	}
	now := s.Now()
	since := now.Add(-improverLookback)
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, since)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't read the improver starts, so no improver starts this run", "repo", repo, "err", err)
		}
		f.ImproverUnread = true
		return
	}
	for _, st := range starts {
		if st.Role == launcher.RoleImprover && dispatch.Rule(st.Rule) == dispatch.RuleImprover && st.Result != launcher.ResultFailed && st.Result != launcher.ResultLimited && st.At.After(f.ImproverLast) {
			f.ImproverLast = st.At
		}
	}
	for _, e := range evs {
		if e.Kind == events.PRMerged && e.At.After(f.ImproverMergedAt) && e.At.After(since) {
			f.ImproverMergedAt = e.At
		}
	}
	for _, it := range stuckOf() {
		if it.Since.After(f.ImproverStuckAt) && it.Since.After(since) && !it.Since.After(now) {
			f.ImproverStuckAt = it.Since
		}
	}
}

// qaLookback is how far back the QA tester's last start is looked for: a
// daily run is due again after a day, so two days always cover it. An
// after_deploy run looks back further, to the deploy itself, so a deploy
// that was already tested is never tested again once its start is older.
const qaLookback = 48 * time.Hour

// qaAddressOf is the app's address the QA tester is told, and when the
// deploy fact says the default branch was deployed (zero: not deployed or
// unknown). The address is qa_url, else the deploy fact's environment
// address when it is a plain https:// one, else "". Only saved facts are
// read: nothing opens the address.
func (s *Server) qaAddressOf(ctx context.Context, repo string, cfg config.Config) (addr string, deployedAt time.Time, err error) {
	addr = cfg.QAAddress()
	if s.Deploys == nil {
		return addr, time.Time{}, nil
	}
	df, found, err := s.Deploys.DeployFact(ctx, repo)
	if err != nil || !found {
		return addr, time.Time{}, err
	}
	if df.Deployed {
		deployedAt = df.DeployedAt
	}
	if addr == "" && df.URL != "" && config.QAURLError(df.URL) == nil {
		addr = df.URL
	}
	return addr, deployedAt, nil
}

// qaAddress is qaAddressOf for the repository's saved settings, for the
// QA tester's role text; "" when there is none or it can't be read.
func (s *Server) qaAddress(ctx context.Context, repo string) string {
	cfg, err := s.repoConfigSaved(ctx, repo)
	if err != nil {
		return ""
	}
	addr, _, _ := s.qaAddressOf(ctx, repo, cfg)
	return addr
}

// qaFacts fills f's QA tester facts (dispatch.RepoFacts.QAAddress and the
// rest) from what Mergepace has saved: qa_url (or the deploy fact's
// environment address when qa_url is empty), when the deploy fact says the
// default branch was deployed, and the newest QA start. It reads no
// outside service and never opens the address. A saved fact or start that
// can't be read sets QAUnread, so none starts (fail closed).
func (s *Server) qaFacts(ctx context.Context, repo string, f *dispatch.RepoFacts, cfg config.Config) {
	addr, deployedAt, err := s.qaAddressOf(ctx, repo, cfg)
	f.QAAddress, f.QADeployedAt = addr, deployedAt
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't read the deploy fact, so no QA tester starts this run", "repo", repo, "err", err)
		}
		f.QAUnread = true
	}
	if s.Launch.Store == nil {
		f.QAUnread = true
		return
	}
	since := s.Now().Add(-qaLookback)
	if config.CleanQA(cfg.QALevel()) == config.QAAfterDeploy && !deployedAt.IsZero() && deployedAt.Before(since) {
		since = deployedAt
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, since)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't read the QA starts, so no QA tester starts this run", "repo", repo, "err", err)
		}
		f.QAUnread = true
		return
	}
	for _, st := range starts {
		if st.Role == launcher.RoleQA && dispatch.Rule(st.Rule) == dispatch.RuleQA && st.Result != launcher.ResultFailed && st.Result != launcher.ResultLimited && st.At.After(f.QALast) {
			f.QALast = st.At
		}
	}
	if len(starts) >= launcher.MaxStartsRead && f.QALast.IsZero() {
		f.QAUnread = true // the read was cut: an older QA start may be missing (fail closed)
	}
}

// securityLookback is how far back the security reviewer's last start and
// the merges since are looked for: a weekly review is due a week after the
// last, so eight days always cover it.
const securityLookback = 8 * 24 * time.Hour

// securityFacts fills f's security reviewer facts (dispatch.RepoFacts.
// SecurityRiskyAt and the rest): the newest saved risky_merged and
// merge_recorded events among evs (the kept ones, which survive a restart)
// and the newest security start. A start record that can't be read sets
// SecurityUnread, so none starts (fail closed); without a database nothing
// is known, which counts the same.
func (s *Server) securityFacts(ctx context.Context, repo string, f *dispatch.RepoFacts, evs []events.Event) {
	if s.Launch.Store == nil {
		f.SecurityUnread = true
		return
	}
	since := s.Now().Add(-securityLookback)
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, since)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't read the security starts, so no security reviewer starts this run", "repo", repo, "err", err)
		}
		f.SecurityUnread = true
		return
	}
	for _, st := range starts {
		if st.Role == launcher.RoleSecurity && dispatch.Rule(st.Rule) == dispatch.RuleSecurity && st.Result != launcher.ResultFailed && st.Result != launcher.ResultLimited && st.At.After(f.SecurityLast) {
			f.SecurityLast = st.At
		}
	}
	if len(starts) >= launcher.MaxStartsRead && f.SecurityLast.IsZero() {
		f.SecurityUnread = true // the read was cut: an older security start may be missing (fail closed)
	}
	for _, e := range evs {
		if !e.At.After(since) {
			continue
		}
		switch e.Kind {
		case events.RiskyMerged:
			if e.At.After(f.SecurityRiskyAt) {
				f.SecurityRiskyAt = e.At
			}
		case events.PRMerged:
			if e.At.After(f.SecurityMergedAt) {
				f.SecurityMergedAt = e.At
			}
		}
	}
}

// triageLookback is how far back the outside issues waiting for triage
// and the triage starts are looked for: an issue-opened event is saved
// only while it is recent (hookRecentFor, 3 days), so a day more covers
// every start made for one, and an issue that waited longer is left to
// people.
const triageLookback = 4 * 24 * time.Hour

// triageMost is the most outside issues one run hands the dispatcher.
const triageMost = 200

// triageFacts fills f.TriageAsked: the issues people without write access
// opened (the saved events.TriageAsked among evs, which survive a
// restart), oldest first, without those closed since or already given a
// triage start in the lookback (the saved starts). A start record that
// can't be read sets TriageUnread, so none starts (fail closed); without a
// database nothing is known, which counts the same.
func (s *Server) triageFacts(ctx context.Context, repo string, f *dispatch.RepoFacts, evs []events.Event) {
	if s.Launch.Store == nil {
		f.TriageUnread = true
		return
	}
	since := s.Now().Add(-triageLookback)
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, since)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't read the triage starts, so no triage agent starts this run", "repo", repo, "err", err)
		}
		f.TriageUnread = true
		return
	}
	if len(starts) >= launcher.MaxStartsRead {
		f.TriageUnread = true // the read was cut: an older triage start may be missing (fail closed)
		return
	}
	done := map[string]bool{}
	for _, st := range starts {
		if st.Role == launcher.RoleTriage && dispatch.Rule(st.Rule) == dispatch.RuleTriage && st.Result != launcher.ResultFailed && st.Result != launcher.ResultLimited {
			done[st.Task] = true
		}
	}
	asked := map[string]time.Time{}
	for _, e := range evs {
		if !e.At.After(since) {
			continue
		}
		switch e.Kind {
		case events.IssueClosed:
			done[e.Task] = true
		case events.TriageAsked:
			if at, ok := asked[e.Task]; !ok || e.At.Before(at) {
				asked[e.Task] = e.At
			}
		}
	}
	type wait struct {
		n  int
		at time.Time
	}
	var waits []wait
	for task, at := range asked {
		n, err := strconv.Atoi(strings.TrimPrefix(task, "#"))
		if err != nil || n <= 0 || done[task] {
			continue
		}
		waits = append(waits, wait{n, at})
	}
	slices.SortFunc(waits, func(a, b wait) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.n, b.n)) })
	for _, w := range waits[:min(len(waits), triageMost)] {
		f.TriageAsked = append(f.TriageAsked, w.n)
	}
}

// plannerStarts reads repo's planner starts by rule (plans, ideas or
// follow-ups) made since the oldest of items (when its plan or idea label
// was added, or when it merged), when that is more than the dispatcher's
// day of starts ago (dispatch.RepoFacts.PlanStarts, IdeaStarts and
// FollowUpStarts), and from when they
// are all known. When they can't be read, from is zero: items older than a
// day then start nothing (fail closed). When the read hit its cap, from is
// just after the oldest start read, so items before it start nothing
// either.
func (s *Server) plannerStarts(ctx context.Context, repo string, rule dispatch.Rule, plans []dispatch.PlannerQuestion) (list []dispatch.Start, from time.Time) {
	if s.Launch.Store == nil || len(plans) == 0 {
		return nil, time.Time{}
	}
	oldest := plans[0].At
	for _, p := range plans[1:] {
		if p.At.Before(oldest) {
			oldest = p.At
		}
	}
	if !oldest.Before(s.Now().Add(-dispatch.BudgetWindow)) {
		return nil, time.Time{} // the day's starts cover it
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, oldest)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't read the planner starts; what waits for the planner since more than a day ago waits until they can be read", "repo", repo, "rule", string(rule), "err", err)
		}
		return nil, time.Time{}
	}
	from = oldest
	if len(starts) >= maxStartsRead {
		from = starts[len(starts)-1].At.Add(time.Nanosecond) // newest first: older ones are missing
	}
	for _, st := range starts {
		if st.Role == launcher.RolePlanner && dispatch.Rule(st.Rule) == rule {
			list = append(list, dispatch.Start{ID: st.ID, Role: dispatch.RolePlanner, Rule: rule, Task: st.Task, Head: st.Head, At: st.At, Ended: !st.Ended.IsZero()})
		}
	}
	return list, from
}

// taskSeenReader is the part of the launcher store that lists when tasks
// were first seen (store.DB).
type taskSeenReader interface {
	TaskSeenTimes(ctx context.Context, repo string, from, to time.Time) ([]time.Time, error)
}

// plannerSeen reads when tasks were first seen in repo's ready list over the
// day the planner's daily limit covers and the 3 hours a run lasts before
// it, from the saved task_seen events (dispatch.RepoFacts.PlannerSeen): a
// planner run that wrote a task doesn't use up the limit (#4700). unread is
// true when they couldn't be read: then every planner start counts (fail
// closed). Without a database none are kept, which is the same.
func (s *Server) plannerSeen(ctx context.Context, repo string) (seen []time.Time, unread bool) {
	db, ok := s.Launch.Store.(taskSeenReader)
	if !ok {
		return nil, true
	}
	now := s.Now()
	seen, err := db.TaskSeenTimes(ctx, repo, now.Add(-dispatch.BudgetWindow), now)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("dispatch: couldn't read when tasks were first seen, so every planner start counts toward its daily limit this run", "repo", repo, "err", err)
		}
		return nil, true
	}
	return seen, false
}

// followUpPuller is the part of the launcher store that lists the pull
// requests with open follow-ups (store.DB).
type followUpPuller interface {
	FollowUpPulls(ctx context.Context, repo string, limit int) ([]int, error)
}

// followUpPullsRead is the most pull requests with open follow-ups one
// dispatcher run reads, the ones waiting longest first.
const followUpPullsRead = 200

// mergedFollowUps lists repo's merged pull requests with open follow-ups
// (dispatch.RepoFacts.FollowUps): each pull request the store keeps open
// follow-ups for that evs or the events kept longer show merged, with when
// it merged. Without a database none are kept, so none waits. unread is
// true when the follow-ups couldn't be read: then no follow-up start is
// made (fail closed).
func (s *Server) mergedFollowUps(ctx context.Context, repo string, evs []events.Event) (list []dispatch.PlannerQuestion, unread bool) {
	db, ok := s.Launch.Store.(followUpPuller)
	if !ok {
		return nil, false
	}
	prs, err := db.FollowUpPulls(ctx, repo, followUpPullsRead)
	if err != nil {
		if errors.Is(err, ErrNoDatabase) {
			return nil, false
		}
		if ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't read which pull requests have follow-ups, so no planner starts for them this run", "repo", repo, "err", err)
		}
		return nil, true
	}
	if len(prs) == 0 {
		return nil, false
	}
	merged := map[int]time.Time{}
	for _, l := range [][]events.Event{evs, s.Events.KeptLonger(repo)} {
		for _, e := range l {
			if e.Kind == events.PRMerged && e.PR > 0 && e.At.After(merged[e.PR]) {
				merged[e.PR] = e.At
			}
		}
	}
	for _, pr := range prs {
		if at, ok := merged[pr]; ok {
			list = append(list, dispatch.PlannerQuestion{Ref: "#" + strconv.Itoa(pr), At: at})
		}
	}
	return list, false
}

// plannerQuestions keeps one plannerLists per router, so the questions
// waiting for the planner are read at most once a minute per repository.
// It stays a package variable for now: it is keyed by the router, not the
// server, and its callers in dispatch.go were held by another task (#406).
var plannerQuestions sync.Map // *route.Router → *plannerLists

// questionsOf is r's questions and plans waiting for the planner.
func questionsOf(r *route.Router) *plannerLists {
	if q, ok := plannerQuestions.Load(r); ok {
		return q.(*plannerLists)
	}
	q, _ := plannerQuestions.LoadOrStore(r, &plannerLists{q: &route.Questions{Router: r}})
	return q.(*plannerLists)
}

// plannerLists is route.Questions where a caller that comes while a read
// of the same list for the same repository is under way waits for that
// read's answer (#2564). route.Questions answers such a caller at once
// with the last answer, and on a cold read there is none, so it says
// "unread": two work checks at once would both find no work, for a reason
// that isn't true. A joiner waits at most as long as its own ctx allows,
// then gets "unread" (can't tell: nothing starts). Only reads under way
// are kept, so it holds no more than the calls running. Safe for
// concurrent use.
type plannerLists struct {
	q *route.Questions

	mu      sync.Mutex
	reading map[string]*plannerRead // list kind and lower-case repo → the read under way
}

// plannerRead is one read under way; list and unread are set before done
// is closed.
type plannerRead struct {
	done    chan struct{}
	list    []route.Question
	unread  bool
	joiners int // callers waiting for it (for tests)
}

// Waiting is route.Questions.Waiting, joining a read under way.
func (p *plannerLists) Waiting(ctx context.Context, repo string) ([]route.Question, bool) {
	return p.join(ctx, "questions", repo, p.q.Waiting)
}

// Asked is route.Questions.AskedSince, joining a read under way.
func (p *plannerLists) Asked(ctx context.Context, repo string) ([]route.Question, bool) {
	return p.join(ctx, "asked", repo, p.q.AskedSince)
}

// AskedKept is route.Questions.AskedSinceKept: the last answer, read
// from nothing.
func (p *plannerLists) AskedKept(repo string) ([]route.Question, bool) {
	return p.q.AskedSinceKept(repo)
}

// Plans is route.Questions.Plans, joining a read under way.
func (p *plannerLists) Plans(ctx context.Context, repo string) ([]route.Plan, bool) {
	return p.join(ctx, "plans", repo, p.q.Plans)
}

// Ideas is route.Questions.Ideas, joining a read under way.
func (p *plannerLists) Ideas(ctx context.Context, repo string) ([]route.Plan, bool) {
	return p.join(ctx, "ideas", repo, p.q.Ideas)
}

// join runs read for repo, or waits for the same read under way. The
// answer is shared: don't change it.
func (p *plannerLists) join(ctx context.Context, kind, repo string, read func(context.Context, string) ([]route.Question, bool)) ([]route.Question, bool) {
	key := kind + "\x00" + strings.ToLower(repo)
	p.mu.Lock()
	if r, ok := p.reading[key]; ok {
		r.joiners++
		p.mu.Unlock()
		select {
		case <-r.done:
			return r.list, r.unread
		case <-ctx.Done():
			return nil, true // gave up waiting: can't tell
		}
	}
	if p.reading == nil {
		p.reading = map[string]*plannerRead{}
	}
	// unread until the read answers, so a read that panics leaves
	// joiners with "can't tell".
	r := &plannerRead{done: make(chan struct{}), unread: true}
	p.reading[key] = r
	p.mu.Unlock()
	// The read runs apart from the first caller (its own time limit), so
	// that caller's request ending doesn't give the others "unread".
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), plannerReadFor)
	go func() {
		defer cancel()
		defer func() {
			recover() // a read that panics leaves "can't tell"
			p.mu.Lock()
			delete(p.reading, key)
			p.mu.Unlock()
			close(r.done)
		}()
		r.list, r.unread = read(rctx, repo)
	}()
	select {
	case <-r.done:
		return r.list, r.unread
	case <-ctx.Done():
		return nil, true // gave up waiting: can't tell
	}
}

// plannerReadFor is how long one shared read of a planner list may take.
const plannerReadFor = 30 * time.Second

// joinersOf is how many callers wait for the read of kind for repo under
// way (0 when none is), for tests.
func (p *plannerLists) joinersOf(kind, repo string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r, ok := p.reading[kind+"\x00"+strings.ToLower(repo)]; ok {
		return r.joiners
	}
	return 0
}

// fillQuestionLabel names the question label (label: the repository's, as
// the page's settings read it) when f has none but needs one: a pull
// request carries it, or the router couldn't read which tasks carry it
// because it couldn't read the settings (route.Router.Asked: unread, no
// label). The dispatcher holds fixers only with a label to name, so
// without this an unread list wouldn't hold them (fail closed).
func fillQuestionLabel(f *dispatch.RepoFacts, label string) {
	if (len(f.AskedPRs) > 0 || f.AskedUnread) && f.QuestionLabel == "" {
		f.QuestionLabel = cmp.Or(label, config.DefaultQuestionLabel)
	}
}

// prAsked reports whether pull request p carries the question label
// (tasks.question_label; "" when off), compared as GitHub compares label
// names, without regard to case.
func prAsked(p codehost.Change, label string) bool {
	if label == "" {
		return false
	}
	for _, l := range p.Labels {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

// prTask is the task pull request p does: the first task its description
// says it closes ("Closes #12", "Done LIN-482": route.ClosingRefs) that
// exists (route.Router.KnownRefs: a "#" ref always, any other only when a
// task source has it or a claim on it is in force), else the first issue
// it says it is part of ("Part of #12", as the router counts it the task's
// own pull request), else its branch. A failed read is an error, not the
// branch: a wrong task would say nobody holds it.
func (s *Server) prTask(ctx context.Context, owner, name string, p codehost.Change) (string, error) {
	task, _, err := s.prTaskRead(ctx, owner, name, p)
	return task, err
}

// prTaskRead is prTask that also gives the pull request's detail as read
// (nil when the source can't read one), so the same read serves the
// changed-files count (noChangesPRs).
func (s *Server) prTaskRead(ctx context.Context, owner, name string, p codehost.Change) (string, *github.PullDetail, error) {
	if getter, ok := s.Router.SrcOf(owner + "/" + name).(pullGetter); ok {
		d, err := getter.GetPull(ctx, owner, name, p.Number)
		if err != nil {
			return "", nil, err
		}
		if refs := route.ClosingRefs(d.Body); len(refs) > 0 {
			known, err := s.Router.KnownRefs(ctx, owner+"/"+name, refs)
			if err != nil {
				return "", nil, err
			}
			if len(known) > 0 {
				return known[0].Ref, &d, nil
			}
		}
		if refs := github.PartOf(d.Body); len(refs) > 0 {
			return "#" + strconv.Itoa(refs[0]), &d, nil
		}
		return p.Head, &d, nil
	}
	return p.Head, nil, nil
}

// emptyRead is what d says of whether head changes no files: only an answer
// that names head, with no added or removed lines, counts (the code host
// sent its counts for this commit); anything else is not empty (#1135).
func emptyRead(d github.PullDetail, head string) bool {
	return head != "" && d.Head.SHA == head && d.ChangedFiles == 0 && d.Additions == 0 && d.Deletions == 0
}
