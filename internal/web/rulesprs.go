package web

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/stats"
)

// "What this means for your open pull requests" on the Rules page (ui
// design, "Rules and settings without typing", build step 1): every open
// pull request, newest first, with what would happen under the rules the
// page shows (saved or not) and what decided it. It decides from the facts
// Mergepace already holds (the merge check's kept decisions, or this
// page's own last read), so changing the rules on the page reads nothing
// from the git host. Facts are kept for the head they were read at until
// an event about the pull request (a push, a review, a comment, CI) drops
// them (dropAnswer, dropHeadAnswers): with the GitHub App, whose webhooks
// bring those events, for rulesFactsKeep at most (a backstop for a missed
// webhook), without it for rulesFactsFresh. A read that failed is tried
// again after rulesFactsFresh. Reads are at most rulesRefreshes per page
// view, at normal priority (#573: they pause before merge checks when the
// budget runs low). A view waits for those
// reads at most rulesPageWait, then shows what is held while they finish
// in the background (the next view uses them). A pull request whose
// facts can't be read shows "Can't check right now" and never counts as
// fine. Facts read while approvals were sorted differently than the page
// shows (other accounts trusted as reviewer agents, Policy.Reviewers, or
// Review.OtherPerson set otherwise) may count them differently, so a pull
// request with approvals among them shows "Can't check right now" too, as
// does one with more changed files than are kept (keptFactsFiles): a rule
// on files may decide otherwise on the full list.
const (
	rulesPRsShown   = 20  // before "Show all"
	rulesPRsAll     = 200 // "Show all" shows at most this many
	rulesFactsFresh = 10 * time.Minute
	// rulesFactsKeep is how long facts are kept while events drop them
	// (rulesKeep): a backstop should a webhook be missed.
	rulesFactsKeep = time.Hour
	rulesRefreshes = 20   // reads per page view
	rulesFactsMax  = 2000 // pull requests whose facts this page keeps
	// keptFactsFiles is how many changed files are kept with a decision's
	// facts. Facts are kept in the merge check's decisions (s.merges, up
	// to 2,000), with the checks queued (up to 10,000) and in this page's
	// reads (rulesFactsMax): at 300 paths each, at most about 4 million
	// paths in all, and far fewer in practice (most pull requests change
	// a few files). A longer list isn't kept (keptFacts).
	keptFactsFiles = 300
)

// rulesPageWait is how long a view waits for reads, rulesReadsAtOnce how
// many of its reads run at once, and rulesReadWait a read's own deadline,
// waiting for a slot included (variables so tests can change them).
var (
	rulesPageWait    = 3 * time.Second
	rulesReadsAtOnce = 4
	rulesReadWait    = 15 * time.Second
	// rulesReadWaitShort, when set (tests of a read that runs out), is the
	// read's deadline as it is; otherwise it goes through pageWait, so a
	// busy test runner never runs a read out (#6480).
	rulesReadWaitShort time.Duration
)

// rulesPR is one row of the list.
type rulesPR struct {
	Number int
	Title  string
	// Link is the pull request's page on the code host.
	Link string
	// Text is what would happen ("Merges after a reviewer agent
	// approves"), Decided what decided it; Unknown when the facts can't be
	// read ("Can't check right now").
	Text, Decided string
	Waits         bool
	Unknown       bool
	// Head is the latest commit the row was decided at, and Checks the
	// checks agents reported on it, each with "Mark as not run here" for
	// someone who may change the setup (agentcheck_notrun.go, #6308).
	Head   string
	Checks []rulesCheck
}

// rulesPRList is the list as the page shows it.
type rulesPRList struct {
	Rows []rulesPR
	// Total is how many pull requests are open; More is true when Rows
	// shows fewer than that ("Show all"), All when "Show all" was pressed.
	Total     int
	More, All bool
	// Unread is how many rows show "Can't check right now".
	Unread int
	// Err: the open pull requests can't be listed right now.
	Err bool
	// Problem: the rules shown have a problem (uncheck).
	Problem bool
	// Reading: some reads didn't finish within rulesPageWait, or another
	// view's reads were under way; they go on in the background, so
	// reloading shows them.
	Reading bool
	// Resorted: rows with approvals show "Can't check right now" because
	// the page shows other trusted reviewer accounts, or another "Only
	// another person's approval counts", than the saved rules: approvals
	// are counted under the saved ones until a save.
	Resorted bool
	// CanFollow: the person can follow pull requests here ("Follow" on each
	// row, notify.go); Followed are the ones they follow.
	CanFollow bool
	Followed  map[int]bool
}

// uncheck shows every row as "Can't check right now": the rules shown
// have a problem, so they may be only partly read and decide nothing.
func (l *rulesPRList) uncheck() {
	l.Problem = true
	for i, r := range l.Rows {
		if !r.Unknown {
			l.Rows[i] = rulesPR{Number: r.Number, Title: r.Title, Link: r.Link, Unknown: true}
			l.Unread++
		}
	}
}

// rulesFactsEntry is this page's own last read of a pull request's facts.
type rulesFactsEntry struct {
	done  chan struct{} // closed once the read ends
	at    time.Time     // when the read started
	facts mergerule.Facts
	ok    bool // the read worked
	// sortedBy: how the read sorted approvals (approvalsKey of the saved
	// policy when it started).
	sortedBy string
	// cut: more files changed than are kept (keptFacts).
	cut bool
	// listed: the head the open pull requests listing showed when the read
	// started. While the listing still shows it, the read counts as fresh
	// even if it found a newer head (the listing lags), and a failed read
	// stops another only while the listing shows it.
	listed string
	// changed: heads whose CI or reviews changed while the read was under
	// way (dropHeadRulesFacts); if the read finds one of them, it is
	// dropped once it ends. Under its repository's lock (rulesFactsIndex),
	// at most maxChangedHeads (past that the read is dropped at once).
	changed []string
}

const maxChangedHeads = 8

// heldFact is a pull request's facts with how they sorted approvals
// (approvalsKey) and whether their file list was cut (keptFacts).
type heldFact struct {
	facts    mergerule.Facts
	sortedBy string
	cut      bool
}

// approvalsKey is how facts read under p were read, as one comparable
// string: openedByKey first when a line of p asks who opened the pull
// request (asksOpenedBy: the read then counts a pull request whose task an
// agent claimed as an agent's), then what sorts its approvals into
// people's and reviewer agents': Review.OtherPerson, then the trusted
// reviewer accounts (Policy.Reviewers) lower case, sorted, without
// repeats.
func approvalsKey(p mergerule.Policy) string {
	l := make([]string, 0, len(p.Reviewers))
	for _, r := range p.Reviewers {
		if r = strings.ToLower(strings.TrimSpace(r)); r != "" {
			l = append(l, r)
		}
	}
	slices.Sort(l)
	k := strconv.FormatBool(p.Review.OtherPerson) + "\n" + strings.Join(slices.Compact(l), "\n")
	if asksOpenedBy(p) {
		k = openedByKey + k
	}
	return k
}

// openedByKey starts the approvals key of facts read the way a line asking
// opened_by reads them (claims included).
const openedByKey = "opened_by\n"

// readsOpenedBy says whether facts with approvals key k were read with
// claims, so they can decide a line asking opened_by. Facts read without
// them may take a claimed task's pull request for a person's.
func readsOpenedBy(k string) bool { return strings.HasPrefix(k, openedByKey) }

// sameApprovals says whether approvals keys a and b sort approvals the same
// way, whether or not each read claims.
func sameApprovals(a, b string) bool {
	return strings.TrimPrefix(a, openedByKey) == strings.TrimPrefix(b, openedByKey)
}

// rulesUnread is the approvals key of facts read while the rules couldn't
// be: approvalsKey never gives it, so such facts never count as fine.
const rulesUnread = "unread"

// keptFacts is f as kept with a decision. With more than keptFactsFiles
// changed files the list isn't kept at all and cut is true: a rule on files
// ("touches", "at most N files") may decide otherwise on a shorter list, so
// such facts never decide a pull request again.
func keptFacts(f mergerule.Facts) (kept mergerule.Facts, cut bool) {
	if len(f.Files) > keptFactsFiles {
		f.Files, f.Outside = nil, nil // Outside is some of Files
		return f, true
	}
	return f, false
}

// rulesPRs is the list for repo under policy (the rules the page shows).
// all is "Show all"; changed: the rules shown were changed on the page and
// aren't saved yet.
// Its reads are made as ctx says: the Rules page sends one with the
// signed-in person's own token (asPerson; #4243), and the reads it leaves
// running in the background (openFacts) keep it.
func (s *Server) rulesPRs(ctx context.Context, repo string, policy mergerule.Policy, all, changed bool) *rulesPRList {
	if s.Router == nil {
		return nil
	}
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		return &rulesPRList{Err: true}
	}
	slices.SortFunc(open, func(a, b codehost.Change) int {
		if c := b.Created.Compare(a.Created); c != 0 {
			return c
		}
		return cmp.Compare(b.Number, a.Number)
	})
	l := &rulesPRList{Total: len(open), All: all}
	limit := rulesPRsShown
	if all {
		limit = rulesPRsAll
	}
	if len(open) > limit {
		open, l.More = open[:limit], !all || len(open) > rulesPRsAll
	}
	openedBy := asksOpenedBy(policy)
	facts, reading := s.openFacts(ctx, repo, open, openedBy)
	l.Reading = reading
	sortedBy := approvalsKey(policy)
	// The sets every pull request here is decided with besides the rules
	// shown, as the merge decision does (mergeChain): none of them can be
	// told while the settings at levels can't be read, and then no row is
	// fine.
	floors, floorsKnown := s.rulesFloors(ctx, repo)
	// Saved rules that can't be read now count as changed: no row is fine.
	saved, err := s.policyChecked(ctx, repo)
	unsaved := settingsStop(err) || !sameApprovals(sortedBy, approvalsKey(saved))
	// The rules shown are the ones in force (nothing changed on the page,
	// and the same as those decisions read): a pull request is decided as
	// its merge decision would decide it, with a reviewer agent on the
	// built-in rules' risky-files and security-alert lines where nobody
	// besides its opener can approve (soloRules, #3405). Rules changed on
	// the page would be saved, even the same ones, and saved rules are
	// never changed that way: they show as they are.
	inForce := !changed && err == nil && reflect.DeepEqual(policy, saved)
	soloPolicy, soloOK := riskyByReviewerAgent(policy)
	for i, p := range open {
		row := rulesPR{Number: p.Number, Title: p.Title, Link: pullURL(s.webBase(), repo, p.Number)}
		h, ok := facts[i]
		if ok && openedBy && !readsOpenedBy(h.sortedBy) {
			// Read without claims: a claimed task's pull request may show
			// as a person's. A backstop: openFacts (heldFacts) already
			// leaves such facts out, using the page's own fresh read (made
			// with claims) instead when it holds one and reading them
			// again otherwise, and the page's own reads are always marked
			// as reading claims, so this isn't reached today; it keeps a
			// fact read without claims from ever counting should that
			// change.
			ok = false
		}
		if ok && !sameApprovals(h.sortedBy, sortedBy) && (h.facts.Approvals > 0 || len(h.facts.Reviewers) > 0) {
			// Its approvals were sorted into people's and reviewer agents'
			// otherwise than the rules shown would: they may count
			// differently now, so it never counts as fine.
			ok = false
			l.Resorted = l.Resorted || unsaved
		}
		if ok && h.cut {
			// Its files weren't all kept: a rule on files may decide
			// otherwise on the full list.
			ok = false
		}
		var e mergerule.Expectation
		if ok {
			shown := policy
			if inForce && soloOK && s.soloAsksAgent(ctx, repo, p.AuthorLogin, policy, h.facts) {
				shown = soloPolicy
			}
			e, ok = expectChain(shown, h.facts, floors)
			ok = ok && floorsKnown
		}
		if ok {
			row.Text, row.Decided, row.Waits = e.Text, e.Decided, e.Waits
			// The same state words as Today (pullStateWords): running and
			// failing tests read differently, a held-back pull request says
			// what it waits for, and one in conflict says so.
			d := e.Decision
			ans, kept := s.savedAnswer(repo, p.Number, h.facts.Head)
			if kept {
				d = ans.Decision // as Today words it
			}
			held := s.heldReason(repo, p.Number, h.facts.Head)
			ph := stats.Phase(h.facts, policy, d, s.testsSeen(repo, s.Now()))
			if kept {
				ph.Phase = conflictPhase(ph.Phase, ans)
			}
			if w, ok := pullStateWords(ph.Phase, held, ans.base); ok {
				row.Text, row.Decided, row.Waits = w, "", true
			}
			if h.facts.Head != "" && (p.HeadSHA == "" || strings.EqualFold(h.facts.Head, p.HeadSHA)) && (len(h.facts.AgentChecks) > 0 || h.facts.AgentChecksUnread) {
				// The checks on the commit the row was decided at, read
				// from the database only for rows whose facts had checks
				// (or couldn't read them): most have none. Marking one
				// asks the code host for the latest commit again.
				row.Head = h.facts.Head
				row.Checks = s.rulesRowChecks(ctx, repo, p.Number, h.facts.Head)
			}
		} else {
			row.Unknown = true
			l.Unread++
		}
		l.Rows = append(l.Rows, row)
	}
	return l
}

// rulesFloor is a set of rules a pull request is decided with before the
// repository's own (the projects design's "Only stricter"): the server's
// minimum (lock.merge), or a merge set at levels locked "only stricter"
// above the set in force. Each sees the pull request's facts its own way.
type rulesFloor struct {
	name    string // as answers name it: "this server's minimum", "project Mobile app"
	policy  mergerule.Policy
	risky   []string // its risky files
	trusted func(approvedBy []string) []string
}

// rulesFloors are the sets above the rules shown that repo's pull requests
// are decided with, as the merge decision reads them (mergeChain,
// configLevels). known is false while the settings at levels can't be
// read: nothing is told then.
func (s *Server) rulesFloors(ctx context.Context, repo string) (floors []rulesFloor, known bool) {
	if floor, level, ok := s.Config.Lock.MergeFloor(s.Config.Merge); ok {
		trusted := s.Config.Merge.Reviewers
		floors = append(floors, rulesFloor{name: level, policy: floor, risky: slices.Clone(mergerule.Sensitive),
			trusted: func(by []string) []string {
				return slices.DeleteFunc(slices.Clone(by), func(l string) bool {
					return !slices.ContainsFunc(trusted, func(t string) bool { return strings.EqualFold(strings.TrimSpace(t), strings.TrimSpace(l)) })
				})
			}})
	}
	if !s.levelsOn(ctx) {
		return floors, true
	}
	rid := s.readRepoID(ctx, repo)
	lv, err := s.readLevels(ctx, repo, rid)
	if err != nil {
		return nil, false
	}
	_, _, sets, err := s.configLevels(ctx, repo, rid, lv)
	if settingsStop(err) {
		return nil, false
	}
	for i := 0; i+1 < len(sets); i++ {
		set := sets[i]
		floors = append(floors, rulesFloor{name: levels.SetName(set.Level), policy: set.Policy, risky: slices.Clone(set.RiskyFiles), trusted: set.Trusted})
	}
	return floors, true
}

// expectChain is what would happen to a pull request with facts f (as the
// rules shown, policy, see them) once every floor decides it too, as the
// merge decision does (mergerule.DecideChain): the strictest set that
// doesn't allow it decides, and when every set allows it the repository's
// own line is shown unless a floor asks strictly more; while tests haven't
// passed, the same with them passing (the own line then says it waits for
// them). ok is false when the facts kept can't tell (none today: kept for
// callers).
func expectChain(policy mergerule.Policy, f mergerule.Facts, floors []rulesFloor) (mergerule.Expectation, bool) {
	own := policy.Expect(f)
	if len(floors) == 0 {
		return own, true
	}
	chain := make([]mergerule.Set, 0, len(floors)+1)
	// An approval counted because the rules shown trust its account counts
	// for a floor only when the floor trusts the account too (floorFacts,
	// levelSetFacts).
	var byTrusted []string
	for _, r := range f.Reviewers {
		if slices.ContainsFunc(policy.Reviewers, func(t string) bool { return strings.EqualFold(strings.TrimSpace(t), strings.TrimSpace(r)) }) {
			byTrusted = append(byTrusted, r)
		}
	}
	for _, fl := range floors {
		ff := f
		ff.RiskyFiles = append(append(slices.Clone(fl.risky), f.RiskyFiles...), policy.RiskyPaths()...)
		kept := fl.trusted(byTrusted)
		if len(kept) != len(byTrusted) {
			ff.Reviewers = slices.DeleteFunc(slices.Clone(f.Reviewers), func(r string) bool {
				return slices.Contains(byTrusted, r) && !slices.Contains(kept, r)
			})
		}
		chain = append(chain, mergerule.Set{Level: fl.name, Policy: fl.policy, Facts: ff})
	}
	chain = append(chain, mergerule.Set{Policy: policy, Facts: f})
	last := len(chain) - 1
	// The repository's own line is shown when it decides, or when every
	// set allows it and no floor asks strictly more: as the facts are, and
	// with tests passing (its own words say when it waits for them).
	ownDecides := func(cd mergerule.ChainDecision, own mergerule.Outcome) bool {
		return cd.Set < 0 || cd.Set == last || cd.Allowed && mergerule.Stricter(own, cd.Outcome) == own
	}
	cd := mergerule.DecideChain(chain)
	if ownDecides(cd, own.Outcome) {
		return own, true
	}
	if !cd.Allowed && cd.WaitsForCI {
		green := slices.Clone(chain)
		for i := range green {
			green[i].Facts.CI = mergerule.Passing
		}
		gf := f
		gf.CI = mergerule.Passing
		if ownDecides(mergerule.DecideChain(green), policy.Decide(gf).Outcome) {
			return own, true
		}
	}
	e := chain[cd.Set].Policy.Expect(chain[cd.Set].Facts)
	e.Decided += ", from " + cd.Level
	return e, true
}

// openFacts are the facts of each pull request of open (by index), for
// those that have any. It waits for the reads it starts at most
// rulesPageWait; reading is true when some are still under way (they
// finish in the background, and until then what is held is used),
// another view's included. With openedBy (the rules shown ask opened_by),
// facts read without claims (the merge check's, under saved rules that
// don't ask it) aren't used, and are read again.
func (s *Server) openFacts(ctx context.Context, repo string, open []codehost.Change, openedBy bool) (out map[int]heldFact, reading bool) {
	out = map[int]heldFact{}
	now := s.Now()
	type read struct {
		i int
		p codehost.Change
	}
	var reads []read
	for i, p := range open {
		f, fresh, ok, busy := s.heldFacts(repo, p, now, openedBy)
		if ok {
			out[i] = f
		}
		// A read of another view under way with nothing held is waited for
		// (startRulesFacts gives back that same entry, so no second read), so
		// it counts as still reading only if the wait runs out.
		wait := busy && !ok && len(reads) < rulesRefreshes
		reading = reading || (busy && !wait)
		if wait || (!fresh && len(reads) < rulesRefreshes) {
			reads = append(reads, read{i, p})
		}
	}
	if len(reads) == 0 {
		return out, reading
	}
	type result struct {
		i  int
		f  heldFact
		ok bool
	}
	// Each read's entry is made now, before it waits for one of the
	// rulesReadsAtOnce slots: a view that stops waiting leaves reads under
	// way that the next view waits on, rather than reading the same pull
	// request again.
	entries := make([]*rulesFactsEntry, len(reads))
	mine := make([]bool, len(reads))
	for k, rd := range reads {
		entries[k], mine[k] = s.startRulesFacts(ctx, repo, rd.p.Number, rd.p.HeadSHA)
	}
	// Reads have their own deadline, so a page given up on (or one that
	// stopped waiting) doesn't stop them, nor fail another view waiting
	// on the same read.
	results := make(chan result, len(reads))
	base := integration.WithCaller(context.WithoutCancel(ctx), "rules page")
	// Read now: the reads outlive the view, and tests change these after
	// it.
	readWait, atOnce := pageWait(rulesReadWait), rulesReadsAtOnce
	if rulesReadWaitShort > 0 {
		readWait = rulesReadWaitShort
	}
	s.goBackground("rules page reads", func() {
		rctx, cancel := context.WithTimeout(base, readWait)
		defer cancel()
		var wg sync.WaitGroup
		sem := make(chan struct{}, atOnce)
		for k, rd := range reads {
			wg.Add(1)
			safe.Go("rules page read", func() {
				defer wg.Done()
				e := entries[k]
				if !mine[k] {
					f, ok := waitRulesFacts(rctx, e) // another view's read
					results <- result{rd.i, f, ok}
					return
				}
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-rctx.Done(): // no slot in time: finishRulesFacts drops it unread
				}
				f, ok := s.finishRulesFacts(rctx, repo, rd.p.Number, e)
				results <- result{rd.i, f, ok}
			})
		}
		wg.Wait()
	})
	wait := time.NewTimer(rulesPageWait)
	defer wait.Stop()
	for range reads {
		select {
		case r := <-results:
			if r.ok {
				out[r.i] = r.f
			} else {
				// A failed read never counts as fine, whatever older
				// facts said.
				delete(out, r.i)
			}
		case <-wait.C:
			return out, true
		case <-ctx.Done():
			return out, true
		}
	}
	return out, reading
}

// heldFacts are the facts Mergepace holds for p's current head: the merge
// check's kept decision or this page's own read, the newer of the two.
// With openedBy, the kept decision counts only when it was read with
// claims (readsOpenedBy); this page's own reads always are.
//
// fresh is true (no read is needed now) when:
//   - a read of the pull request is under way;
//   - the facts held are younger than rulesKeep (events about the pull
//     request drop them before that);
//   - this page read the head listed within rulesKeep, and found that
//     head or a newer one (the listing lags: reading again would find the
//     same), or failed in the last rulesFactsFresh.
//
// A new listed head is read again at once, even after a failed read.
//
// ok is false after a read of the head listed that failed in the last
// rulesFactsFresh, with nothing newer kept since: it never counts as
// fine. busy is true while a read of the pull request is under way.
func (s *Server) heldFacts(repo string, p codehost.Change, now time.Time, openedBy bool) (f heldFact, fresh, ok, busy bool) {
	var at time.Time
	keep := s.rulesKeep()
	if ans, kept, has := s.keptDecision(repo, p.Number); has && ans.hasFacts && ans.Head == p.HeadSHA && (!openedBy || readsOpenedBy(ans.sortedBy)) {
		f, at, ok = heldFact{ans.facts, ans.sortedBy, ans.cut}, kept, true
	}
	e := s.rulesFacts.get(repo, p.Number)
	if e == nil {
		return f, ok && now.Sub(at) < keep, ok, false
	}
	select {
	case <-e.done:
	default:
		return f, true, ok, true // a read is under way: use what is held
	}
	switch {
	case rulesStale(e, now, keep):
		// This page's read is too old to stop another.
	case !e.ok:
		if e.listed != p.HeadSHA {
			// It failed on another head: the new one may read fine.
			break
		}
		if !at.After(e.at) {
			return heldFact{}, true, false, false
		}
		return f, true, true, false
	case e.facts.Head == p.HeadSHA:
		if e.at.After(at) {
			f, at = heldFact{e.facts, e.sortedBy, e.cut}, e.at
		}
		return f, true, true, false
	case e.listed == p.HeadSHA:
		// The read found a newer head than the listing still shows: those
		// facts are the pull request's latest, and reading again before
		// the listing catches up would find the same.
		return heldFact{e.facts, e.sortedBy, e.cut}, true, true, false
	}
	return f, ok && now.Sub(at) < keep, ok, false
}

// rulesKeep is how long facts read fine are kept for their head: while
// the GitHub App's webhooks drop them on every event about the pull
// request, rulesFactsKeep; without the App nothing drops them, so
// rulesFactsFresh.
func (s *Server) rulesKeep() time.Duration {
	if s.checksOn() {
		return rulesFactsKeep
	}
	return rulesFactsFresh
}

// rulesStale says whether this page's read e, finished, is too old to
// stand at now: one that failed after rulesFactsFresh (so it is tried
// again), one read fine after keep (rulesKeep).
func rulesStale(e *rulesFactsEntry, now time.Time, keep time.Duration) bool {
	age := now.Sub(e.at)
	if !e.ok {
		return age >= rulesFactsFresh
	}
	return age >= keep
}

func rulesFactsKey(repo string, pr int) string { return strings.ToLower(repo) + "#" + strconv.Itoa(pr) }

// rulesFactsIndex holds the Rules page's own reads by repository (lower
// case) and then pull request, each repository under its own lock, so a
// change in one repository looks only at that repository's reads and waits
// for no other's. mu guards byRepo only and is never held while waiting for
// a repository's lock (the order is: a repository's lock, then mu; then
// Server.mu, see mergeHead). A repository with no reads left is dropped
// from byRepo and marked gone, so a caller that found it before then looks
// it up again.
type rulesFactsIndex struct {
	mu     sync.Mutex
	byRepo map[string]*repoRulesFacts
	n      atomic.Int64 // reads held, all repositories together (rulesFactsMax)
}

// repoRulesFacts is one repository's reads, by pull request, under mu.
type repoRulesFacts struct {
	mu    sync.Mutex
	x     *rulesFactsIndex
	key   string // lower-case repository
	reads map[int]*rulesFactsEntry
	gone  bool // dropped from x.byRepo: look the repository up again
}

// lock gives repo's reads with their lock held (give it back with
// unlock), made when there are none if add is set; nil (nothing locked)
// when there are none and add isn't set.
func (x *rulesFactsIndex) lock(repo string, add bool) *repoRulesFacts {
	key := strings.ToLower(repo)
	for {
		x.mu.Lock()
		r := x.byRepo[key]
		if r == nil {
			if !add {
				x.mu.Unlock()
				return nil
			}
			if x.byRepo == nil {
				x.byRepo = map[string]*repoRulesFacts{}
			}
			r = &repoRulesFacts{x: x, key: key, reads: map[int]*rulesFactsEntry{}}
			x.byRepo[key] = r
		}
		x.mu.Unlock()
		r.mu.Lock()
		if !r.gone {
			return r
		}
		r.mu.Unlock()
	}
}

// unlock gives r's lock back, dropping r from the index once it holds no
// reads.
func (r *repoRulesFacts) unlock() {
	if len(r.reads) == 0 && !r.gone {
		r.x.mu.Lock()
		if r.x.byRepo[r.key] == r {
			delete(r.x.byRepo, r.key)
		}
		r.x.mu.Unlock()
		r.gone = true
	}
	r.mu.Unlock()
}

// put keeps e as pull request pr's read (r locked).
func (r *repoRulesFacts) put(pr int, e *rulesFactsEntry) {
	if _, ok := r.reads[pr]; !ok {
		r.x.n.Add(1)
	}
	r.reads[pr] = e
}

// del drops pull request pr's read (r locked); it may do so while ranging
// over r.reads.
func (r *repoRulesFacts) del(pr int) {
	if _, ok := r.reads[pr]; ok {
		delete(r.reads, pr)
		r.x.n.Add(-1)
	}
}

// get gives pull request pr's read, or nil.
func (x *rulesFactsIndex) get(repo string, pr int) *rulesFactsEntry {
	r := x.lock(repo, false)
	if r == nil {
		return nil
	}
	defer r.unlock()
	return r.reads[pr]
}

// put keeps e as pull request pr's read.
func (x *rulesFactsIndex) put(repo string, pr int, e *rulesFactsEntry) {
	r := x.lock(repo, true)
	defer r.unlock()
	r.put(pr, e)
}

// del drops pull request pr's read.
func (x *rulesFactsIndex) del(repo string, pr int) {
	if r := x.lock(repo, false); r != nil {
		r.del(pr)
		r.unlock()
	}
}

// delRepo drops all of repo's reads.
func (x *rulesFactsIndex) delRepo(repo string) {
	if r := x.lock(repo, false); r != nil {
		for pr := range r.reads {
			r.del(pr)
		}
		r.unlock()
	}
}

// repos gives the repositories holding reads now.
func (x *rulesFactsIndex) repos() []*repoRulesFacts {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]*repoRulesFacts, 0, len(x.byRepo))
	for _, r := range x.byRepo {
		out = append(out, r)
	}
	return out
}

// readRulesFacts reads pull request pr's facts for the Rules page, one read
// at a time for each pull request (others viewing the page wait for the
// same read), and keeps them. listed is the head the open pull requests
// listing shows.
func (s *Server) readRulesFacts(ctx context.Context, repo string, pr int, listed string) (heldFact, bool) {
	e, mine := s.startRulesFacts(ctx, repo, pr, listed)
	if !mine {
		return waitRulesFacts(ctx, e)
	}
	return s.finishRulesFacts(ctx, repo, pr, e)
}

// startRulesFacts finds pull request pr's read under way (mine false: wait
// for it with waitRulesFacts), or makes its entry, under way from now, for
// the caller to read (mine true: finishRulesFacts). Room is checked before
// the repository's lock is taken, so reads starting together may each add
// an entry past rulesFactsMax: by at most one per read under way, and the
// next start evicts again.
func (s *Server) startRulesFacts(ctx context.Context, repo string, pr int, listed string) (e *rulesFactsEntry, mine bool) {
	now := s.Now()
	// How approvals are sorted is taken before the read, so a save during
	// it leaves facts marked as sorted the old way: never as fine. Rules
	// that can't be read now (policyChecked) give a key no rules have.
	// The page's reads always read claims (rulesPageFacts).
	sortedBy := rulesUnread
	if policy, err := s.policyChecked(ctx, repo); !settingsStop(err) {
		sortedBy = approvalsKey(policy)
	}
	sortedBy = openedByKey + strings.TrimPrefix(sortedBy, openedByKey)
	// Room is made first, with no repository's lock held: eviction takes
	// each one's in turn.
	if s.rulesFacts.n.Load() >= rulesFactsMax {
		s.evictRulesFacts(now)
	}
	r := s.rulesFacts.lock(repo, true)
	defer r.unlock()
	if e := r.reads[pr]; e != nil {
		select {
		case <-e.done:
		default: // under way: wait for the same read
			return e, false
		}
	}
	e = &rulesFactsEntry{done: make(chan struct{}), at: now, sortedBy: sortedBy, listed: listed}
	r.put(pr, e)
	return e, true
}

// waitRulesFacts waits for the read e, under way, and gives its answer.
func waitRulesFacts(ctx context.Context, e *rulesFactsEntry) (heldFact, bool) {
	select {
	case <-e.done:
		return heldFact{e.facts, e.sortedBy, e.cut}, e.ok
	case <-ctx.Done():
		return heldFact{}, false
	}
}

// errReadPanicked is a rules page read that panicked: shown as not
// checked, as for a failed read.
var errReadPanicked = errors.New("the read panicked")

// finishRulesFacts reads pull request pr's facts into e (from
// startRulesFacts, mine) and ends the read. A read whose time ran out
// before it began (it waited for a slot) is dropped unread, so the next
// view reads it rather than taking it as failed; the views waiting on it
// meanwhile get ok false, as for a failed read (never fine).
func (s *Server) finishRulesFacts(ctx context.Context, repo string, pr int, e *rulesFactsEntry) (heldFact, bool) {
	if ctx.Err() != nil {
		if r := s.rulesFacts.lock(repo, false); r != nil {
			if r.reads[pr] == e {
				r.del(pr)
			}
			r.unlock()
		}
		close(e.done)
		return heldFact{}, false
	}
	var f mergerule.Facts
	err := errReadPanicked
	// A read that panics ends as a failed one, so its waiters are let go.
	safe.Do("rules page read", func() {
		f, err = s.rulesPageFacts(integration.WithPriority(ctx, integration.Normal), repo, pr)
	})
	if err != nil && !errors.Is(err, errClosed) && ctx.Err() == nil {
		s.Log.Warn("rules page: couldn't read a pull request; it shows as not checked", "repo", repo, "pr", pr, "err", err)
	}
	// e.changed is written under the repository's lock. A read under way
	// can be dropped from the index meanwhile (dropRulesFacts,
	// forgetRulesFacts, dropHeadRulesFacts; eviction keeps it), so it is
	// deleted below only while r.reads[pr] is still e; its waiters get its
	// answer either way.
	r := s.rulesFacts.lock(repo, true)
	e.facts, e.cut = keptFacts(f)
	e.ok = err == nil
	if slices.Contains(e.changed, e.facts.Head) && r.reads[pr] == e {
		// Its CI or reviews changed while it read: the next view reads
		// again (waiters still get this answer).
		r.del(pr)
	}
	r.unlock()
	close(e.done)
	return heldFact{e.facts, e.sortedBy, e.cut}, e.ok
}

// rulesPageFacts reads pull request pr's facts as prFacts does, and also
// whether an agent claimed its task through Mergepace, as a line asking
// opened_by reads it, so the page can preview rules that ask it before
// they are saved. Only opened_by lines look at that fact (Facts.ByAgent),
// so it decides nothing else; the merge check reads its own facts.
func (s *Server) rulesPageFacts(ctx context.Context, repo string, pr int) (mergerule.Facts, error) {
	cfg, err := s.repoConfigChecked(ctx, repo)
	if settingsStop(err) {
		return mergerule.Facts{}, err
	}
	if !asksOpenedBy(cfg.Merge) {
		// A line no pull request is decided by, there only so the read
		// asks for claims; it needs no reviewer (MostReviewers).
		cfg.Merge.Rules = append(slices.Clip(cfg.Merge.Rules), mergerule.Rule{When: mergerule.Cond{OpenedBy: mergerule.ByAgent}})
	}
	f, _, err := s.prFactsWith(ctx, repo, pr, cfg, &prWho{})
	return f, err
}

// evictRulesFacts makes room in s.rulesFacts, across all repositories
// (with no repository's lock held: it takes each one's in turn): it drops
// the finished reads too old to stand (rulesStale), then the oldest finished
// reads until a tenth of rulesFactsMax is free, successful reads before
// failed ones (a failed read's marker keeps the next read of that head
// rulesFactsFresh away). Reads under way are kept, so viewers waiting on
// them still get their answer and no second read of the same pull request
// starts: the cap is soft while most entries are under way, but those are
// at most rulesRefreshes for each page view in progress.
func (s *Server) evictRulesFacts(now time.Time) {
	type done struct {
		repo string
		pr   int
		e    *rulesFactsEntry
	}
	var finished []done
	keep := s.rulesKeep()
	for _, r := range s.rulesFacts.repos() {
		r.mu.Lock()
		if r.gone {
			r.mu.Unlock()
			continue
		}
		for pr, e := range r.reads {
			select {
			case <-e.done:
			default:
				continue // under way
			}
			if rulesStale(e, now, keep) {
				r.del(pr)
				continue
			}
			finished = append(finished, done{r.key, pr, e})
		}
		r.unlock()
	}
	over := int(s.rulesFacts.n.Load()) - rulesFactsMax*9/10
	if over <= 0 {
		return
	}
	slices.SortFunc(finished, func(a, b done) int {
		if a.e.ok != b.e.ok {
			if a.e.ok {
				return -1
			}
			return 1
		}
		return a.e.at.Compare(b.e.at)
	})
	for _, d := range finished[:min(over, len(finished))] {
		if r := s.rulesFacts.lock(d.repo, false); r != nil {
			if r.reads[d.pr] == d.e { // not read again meanwhile
				r.del(d.pr)
			}
			r.unlock()
		}
	}
}

// dropRulesFacts drops this page's own read of pull request pr (it
// changed).
func (s *Server) dropRulesFacts(repo string, pr int) {
	s.rulesFacts.del(repo, pr)
}

// dropHeadRulesFacts drops this page's own reads of repo's pull requests
// at head sha (its CI or reviews changed), under repo's lock only. A read
// under way of head sha as listed is dropped too (it may have read before
// the change); one of another listed head is marked, and dropped when it
// ends only if it found sha (finishRulesFacts). When sha is known as
// another pull request's head (this page listed it or read it there),
// reads of the other pull requests aren't marked: in a busy repository the
// marks are then the ones that may concern each read, and stay under
// maxChangedHeads. Two pull requests can share a head (two branches on one
// commit), so a read is still marked when its own listed head isn't known,
// or the merge check last found the pull request at sha too.
func (s *Server) dropHeadRulesFacts(repo, sha string) {
	if sha == "" {
		return
	}
	r := s.rulesFacts.lock(repo, false)
	if r == nil {
		return
	}
	defer r.unlock()
	owners := map[int]bool{} // the pull requests known at head sha
	for pr, e := range r.reads {
		known := e.listed == sha
		select {
		case <-e.done:
			known = known || e.facts.Head == sha
		default:
		}
		if known {
			owners[pr] = true
		}
	}
	for pr, e := range r.reads {
		select {
		case <-e.done:
			if e.facts.Head != sha && e.listed != sha {
				continue
			}
		default: // under way
			if e.listed != sha && e.listed != "" && len(owners) > 0 && !owners[pr] && !s.mergeHead(rulesFactsKey(repo, pr), sha) {
				continue // sha is another pull request's head
			}
			// A read listed at another head is marked; with too many marks
			// it is dropped at once, as if listed at sha.
			if e.listed != sha && len(e.changed) < maxChangedHeads {
				if !slices.Contains(e.changed, sha) {
					e.changed = append(e.changed, sha)
				}
				continue
			}
		}
		r.del(pr)
	}
}

// mergeHead reports whether the merge check's last decision for the pull
// request at key ("repo#pr") was about head sha. It takes s.mu, so it may
// be called with a repository's lock of s.rulesFacts held, never the other
// way round.
func (s *Server) mergeHead(key, sha string) bool {
	s.mu.Lock()
	m := s.merges[key]
	s.mu.Unlock()
	if m == nil {
		return false
	}
	select {
	case <-m.done:
		return m.err == nil && m.ans.Head == sha
	default:
		return false
	}
}

// forgetRulesFacts drops this page's own reads for repo (its rules were
// saved).
func (s *Server) forgetRulesFacts(repo string) {
	s.rulesFacts.delRepo(repo)
}
