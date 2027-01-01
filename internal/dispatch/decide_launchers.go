package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// RepoIDReader is a Store that reads a repository's current code host and
// ID (kept for a while, so most runs read nothing new): both "" when they
// can't be read now. The dispatcher's store in cmd/mergepace is one.
type RepoIDReader interface {
	RepoIDOf(ctx context.Context, repo string) (host, id string)
}

// ReplacedWhy is the hold's words for a launcher saved for an earlier
// repository of the same name (launcher.ErrReplaced, #56): it starts
// nothing until an admin presses "Use for this repository" on its row.
const ReplacedWhy = "from the replaced repository, so it starts nothing: an admin presses Use for this repository on its row on the Agents page"

// replacedLaunchers is gone (Runner.AddersGone's answer, may be nil) with
// each of repo's own launchers that belongs to an earlier repository of
// the same name (launcher.Launcher.UsableFor gives launcher.ErrReplaced)
// added with ReplacedWhy (#56): the Today page already says such
// launchers aren't used, so they start nothing either, and their reviewer
// runs never get approval keys bound to the old repository. Launchers at
// an organization or a project are found by the repository's ID already
// (store.LaunchersInForce) and aren't checked here.
//
// Only a known current ID that differs counts. While the ID can't be read
// (both ""), or the store can't read it, nothing is added: that is no sign
// of a replaced repository, and the run reads the repository's facts from
// the code host next, which stops it when the code host can't be reached.
func (r *Runner) replacedLaunchers(ctx context.Context, repo string, launchers []launcher.Launcher, gone map[string]string) map[string]string {
	ids, ok := r.Store.(RepoIDReader)
	if !ok {
		return gone
	}
	var host, id string
	read := false
	for _, l := range launchers {
		if l.Shared() || l.RepoID == "" || gone[l.ID] != "" {
			continue
		}
		if !read {
			host, id = ids.RepoIDOf(ctx, repo)
			read = true
			if host == "" || id == "" {
				return gone
			}
		}
		if !errors.Is(l.UsableFor(repo, host, id), launcher.ErrReplaced) {
			continue
		}
		if gone == nil {
			gone = map[string]string{}
		}
		gone[l.ID] = ReplacedWhy
	}
	return gone
}

// KindConnection is the connection a kind of work names for its builders
// to try first, and that kind's name.
type KindConnection struct {
	Kind       string
	Connection string
}

// FreeTask is what FirstConnections reads of one free task: its tier, and
// the paths and labels that call the kinds of work. Files and labels only:
// never the task's text.
type FreeTask struct {
	Tier   Tier
	Paths  []string
	Labels []string
}

// FirstConnections is, per tier, the connection named by the first free
// task of that tier (free, in hand-out order: the one a builder of that
// tier takes first): the first of the kinds it calls (reviewkinds.ForTask,
// the same kinds its builder is told) that names a connection. A tier whose
// first task names none has no entry, nor does a task with no tier (the
// fix-main task). Nil when no kind in force names a connection.
func FirstConnections(ks []reviewkinds.Kind, free []FreeTask) map[Tier]KindConnection {
	named := false
	for _, k := range ks {
		named = named || (k.Builders != nil && strings.TrimSpace(k.Builders.Connection) != "")
	}
	if !named {
		return nil
	}
	var out map[Tier]KindConnection
	seen := map[Tier]bool{}
	for _, t := range free {
		if t.Tier == "" || seen[t.Tier] {
			continue
		}
		seen[t.Tier] = true
		for _, k := range reviewkinds.ForTask(ks, reviewkinds.Task{Paths: t.Paths, Labels: t.Labels}) {
			if c := strings.TrimSpace(k.Builders.Connection); c != "" {
				if out == nil {
					out = map[Tier]KindConnection{}
				}
				out[t.Tier] = KindConnection{Kind: k.Name, Connection: c}
				break
			}
		}
	}
	return out
}

// connectionFirst starts new work s through the connection its first free
// task's kind of work names (RepoFacts.FirstConnection), while that one has
// a free place: usable now (BuilderLaunchers: not paused, broken, gone or
// at its limits), of the task's tier or stronger, and not already starting
// someone this run. Otherwise s is left as it was, so any other connection
// takes the task at once: an order, not a condition, and the same when its
// place is gone by the time the run starts it (Preferred, pickFor). The
// start counts in
// the same limits and budgets as any other (start), and its line says why
// this connection was picked.
func (d *decider) connectionFirst(s *StartRequest) {
	kc, ok := d.f.FirstConnection[ParseTier(string(s.Tier))]
	if !ok || kc.Connection == "" {
		return
	}
	for _, st := range d.out.Starts {
		if strings.EqualFold(st.Launcher, kc.Connection) {
			return // its place is taken this run
		}
	}
	for _, l := range d.f.BuilderLaunchers {
		if !strings.EqualFold(l.ID, kc.Connection) || !TierAtMost(s.Tier, l.Tier) {
			continue
		}
		s.Launcher, s.LauncherTier = l.ID, ParseTier(string(l.Tier))
		s.Preferred = fmt.Sprintf(" Started through %s: the first free task is %s work, which goes to that connection first.", l.ID, kc.Kind)
		s.Reason += s.Preferred
		return
	}
}

// Through is s as started through launcher id: a launcher s only preferred
// (Preferred) that isn't id leaves s naming none, without the sentence that
// said it was picked.
func (s StartRequest) Through(id string) StartRequest {
	if s.Preferred == "" || s.Launcher == id {
		return s
	}
	s.Reason = strings.Replace(s.Reason, s.Preferred, "", 1)
	s.Launcher, s.LauncherTier, s.Preferred = "", ParseTier(string(s.Tier)), ""
	return s
}

// CreditStore keeps the accounts held for credits (interrupted.AccountHold,
// each named by its interrupted.AccountKey: a login and a provider, or one
// connection; docs/design/resume/README.md, section 5; #1468, #1736):
// *store.DB through
// cmd/mergepace, interrupted.AccountMemory with the stops in tests. Without
// it (Runner.Credits nil) no account is held.
type CreditStore interface {
	// CreditStops is repo's runs that stopped for credits, received from
	// since on, the newest first, each as a fresh hold of its login, with
	// the provider its report named and the launcher of its start.
	CreditStops(ctx context.Context, repo string, since time.Time) ([]interrupted.AccountHold, error)
	// HoldAccount keeps a stop for its account (interrupted.MergeStop),
	// after what it holds is decided (interrupted.AccountHold.Scoped).
	HoldAccount(ctx context.Context, s interrupted.AccountHold) (interrupted.AccountHold, error)
	// AccountHolds is the holds of the logins accounts, every provider's,
	// and those that keep one of launchers
	// (interrupted.AccountHold.Launchers).
	AccountHolds(ctx context.Context, accounts, launchers []string) ([]interrupted.AccountHold, error)
	// TakeAccountTry takes the try at now of account's hold since since
	// while its latest try is still prev; true when this call took it.
	TakeAccountTry(ctx context.Context, account interrupted.AccountKey, since, prev, now time.Time) (bool, error)
	// FreeAccount frees account's hold since since at at.
	FreeAccount(ctx context.Context, account interrupted.AccountKey, since, at time.Time) (bool, error)
	// NoteAccountAnswer keeps the platform's answer to a try.
	NoteAccountAnswer(ctx context.Context, account interrupted.AccountKey, since time.Time, a interrupted.Answer) error
	// NoteAccountLaunchers adds launcher IDs to account's hold since since.
	NoteAccountLaunchers(ctx context.Context, account interrupted.AccountKey, since time.Time, ids []string) error
}

// creditStopsRead is how far back each run reads its repository's stops for
// credits. A stop already kept changes nothing (interrupted.MergeStop), so
// it is read again without a write. A day: a stop that came while no server
// copy ran still holds its account, and the starts a run reads go back as
// far, so one that called in since frees it.
const creditStopsRead = BudgetWindow

// creditHolds holds the launchers in p that use an account held for
// credits (interrupted.AccountHold.Covers: the login their runs sign in as
// and the provider their kind runs; pool.creditsHold), after saving repo's
// new stops for credits as holds, each for what it covers
// (interrupted.AccountHold.Scoped). A hold is freed once a run of its
// account started after the stop called in (a start among starts through a
// launcher it covers): a run of the same login and another provider frees
// nothing. When its try is due
// for repo (interrupted.AccountHold.TryAt: the repository whose run
// stopped first, then any other), one of the account's launchers here that
// could start a builder may make it; the try is taken only when that start
// is made (takeCreditsTry). The run wakes at the next try or follow. Holds
// only ever take launchers away from the run: the budget, the pace, a
// pause and Watch only still decide every start, the try's included. A
// read or a save that fails stops the run (nothing is started).
func (r *Runner) creditHolds(ctx context.Context, repo string, p *pool, starts []launcher.Start, now time.Time) error {
	cs := r.Credits
	if cs == nil {
		return nil
	}
	stops, err := cs.CreditStops(ctx, repo, now.Add(-creditStopsRead))
	if err != nil {
		return err
	}
	accounts, providers := launcherAccounts(p, starts), p.providers()
	provider := func(id string) string { return providers[id] }
	var logins, ids []string
	for _, s := range p.slots {
		ids = append(ids, s.l.ID)
		if a := accounts[s.l.ID]; a != "" {
			logins = append(logins, a)
		}
	}
	for _, s := range stops {
		logins = append(logins, s.Account)
	}
	list, err := cs.AccountHolds(ctx, logins, ids)
	if err != nil {
		return err
	}
	holds := map[interrupted.AccountKey]interrupted.AccountHold{}
	for _, h := range list {
		holds[h.Key()] = h
	}
	if err := r.holdCreditStops(ctx, repo, stops, holds, provider); err != nil {
		return err
	}
	for _, key := range slices.SortedFunc(maps.Keys(holds), interrupted.CompareKeys) {
		h := holds[key]
		if err := r.keepHeldLaunchers(ctx, p, &h, accounts, providers); err != nil {
			return err
		}
		if !h.Freed() {
			if at, ok := calledInSince(starts, h, providers); ok {
				freed, err := cs.FreeAccount(ctx, key, h.Since, at)
				if err != nil {
					return err
				}
				if freed && r.Events != nil && !h.ResetsAt.IsZero() {
					r.Events.Add(events.Event{At: at, Repo: h.Repo, Kind: events.CreditsBack, Detail: strconv.Itoa(int(max(0, at.Sub(h.ResetsAt)) / time.Minute))})
				}
				h.FreedAt = at
			}
		}
		if h.Over(now) {
			continue
		}
		p.creditsHold(h, accounts, providers, h.TryDueFor(repo, now), now)
		r.wakeAt(repo, p.creditsWake(key, repo, now), now)
	}
	return nil
}

// holdCreditStops keeps each of stops (the newest first) that changes
// anything as a hold (CreditStore.HoldAccount), the oldest first, each for
// what it covers (provider: launcher ID to the provider its kind runs), and
// leaves holds (by key) as kept: a stop whose report names its provider
// takes in the hold of one connection its last save made for the same
// start, which leaves holds, so one stop leaves one hold
// (interrupted.HoldStop; #1763). A save that fails stops the run, with
// every hold as it was.
func (r *Runner) holdCreditStops(ctx context.Context, repo string, stops []interrupted.AccountHold, holds map[interrupted.AccountKey]interrupted.AccountHold, provider func(string) string) error {
	for _, s := range slices.Backward(stops) { // the oldest first
		s = s.Scoped(provider)
		prev, ok := holds[s.Key()]
		var others []interrupted.AccountHold
		for _, k := range slices.SortedFunc(maps.Keys(holds), interrupted.CompareKeys) {
			if k.Account == s.Key().Account && k != s.Key() {
				others = append(others, holds[k])
			}
		}
		_, drop, changed := interrupted.HoldStop(ptrIf(prev, ok), s, others)
		if !changed {
			continue
		}
		h, err := r.Credits.HoldAccount(ctx, s)
		if err != nil {
			return err
		}
		for _, k := range drop {
			delete(holds, k)
		}
		holds[h.Key()] = h
		r.log().Info("dispatch: a run stopped for credits: the connections of its account wait", "repo", repo, "start", s.Start)
	}
	return nil
}

// takeCreditsTry takes h's due try for the start about to be made through
// it (TakeAccountTry: one across repositories and server copies), only
// once the run knows it makes that start, so a run with nothing to start
// leaves the try due. It says whether this run took it; a read that fails
// is logged and counts as not taken (nothing is started).
func (r *Runner) takeCreditsTry(ctx context.Context, h interrupted.AccountHold, now time.Time, log *slog.Logger) bool {
	if r.Credits == nil {
		return false
	}
	took, err := r.Credits.TakeAccountTry(ctx, h.Key(), h.Since, h.TriedAt, now)
	if err != nil {
		log.Warn("dispatch: not started: the try of an account out of credits couldn't be taken; the next run tries again", "error", err)
		return false
	}
	if !took {
		log.Info("dispatch: not started: another run took the try of the account out of credits")
	}
	return took
}

// giveBackCreditsTry gives back h's try taken at now when its start
// wasn't made after all (it no longer fits a budget, its record failed):
// the try is due again, as it was. A save that fails is logged; the try
// then waits its usual time.
func (r *Runner) giveBackCreditsTry(ctx context.Context, h interrupted.AccountHold, now time.Time, log *slog.Logger) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if _, err := r.Credits.TakeAccountTry(sctx, h.Key(), h.Since, now, h.TriedAt); err != nil {
		log.Warn("dispatch: the try of an account out of credits couldn't be given back; it comes again at its usual time", "error", err)
	}
}

// keepHeldLaunchers saves on h the IDs of p's launchers it covers
// (interrupted.AccountHold.Covers, with accounts and providers: launcher ID
// to login and to the provider its kind runs) that h doesn't keep yet: so
// they stay held once the starts that showed their login are older than a
// run reads. While h is held only; a save that fails stops the run.
func (r *Runner) keepHeldLaunchers(ctx context.Context, p *pool, h *interrupted.AccountHold, accounts, providers map[string]string) error {
	if h.Freed() {
		return nil
	}
	var ids []string
	for _, s := range p.slots {
		if h.Covers(s.l.ID, accounts[s.l.ID], providers[s.l.ID]) && !slices.Contains(h.Launchers, s.l.ID) {
			ids = append(ids, s.l.ID)
		}
	}
	next, added := h.WithLaunchers(ids)
	if !added {
		return nil
	}
	if err := r.Credits.NoteAccountLaunchers(ctx, h.Key(), h.Since, ids); err != nil {
		return err
	}
	*h = next
	return nil
}

// launcherAccounts is, per launcher ID of p, the account its runs sign in
// as (lower case): the connector login of its newest start among starts
// that called in with one, else the account it says its runs use
// (launcher.Launcher.RunsAs). A launcher with neither isn't known to use
// any.
func launcherAccounts(p *pool, starts []launcher.Start) map[string]string {
	out := map[string]string{}
	for _, s := range p.slots {
		if s.l.RunsAs != "" {
			out[s.l.ID] = strings.ToLower(s.l.RunsAs)
		}
	}
	newest := map[string]time.Time{}
	for _, st := range starts {
		if st.MCPLogin == "" || st.CalledIn.IsZero() {
			continue
		}
		if at, seen := newest[st.LauncherID]; seen && !st.At.After(at) {
			continue
		}
		out[st.LauncherID], newest[st.LauncherID] = strings.ToLower(st.MCPLogin), st.At
	}
	return out
}

// calledInSince is the first call-in among starts made after h.Since whose
// run signed in as h's login through a launcher h covers
// (interrupted.AccountHold.Covers; providers: launcher ID to the provider
// its kind runs): a run of the account working again. A run of the same
// login and another provider isn't one.
func calledInSince(starts []launcher.Start, h interrupted.AccountHold, providers map[string]string) (time.Time, bool) {
	var first time.Time
	for _, st := range starts {
		if st.CalledIn.IsZero() || !st.At.After(h.Since) || st.MCPLogin == "" || !h.Covers(st.LauncherID, st.MCPLogin, providers[st.LauncherID]) {
			continue
		}
		if first.IsZero() || st.CalledIn.Before(first) {
			first = st.CalledIn
		}
	}
	return first, !first.IsZero()
}

// ptrIf is &v when ok, else nil.
func ptrIf[T any](v T, ok bool) *T {
	if !ok {
		return nil
	}
	return &v
}
