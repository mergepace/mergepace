package web

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// ReviewersCantApprove says which of repo's launchers (by ID) start
// reviewers whose approvals can't count there (#1901), for
// dispatch.Runner.ReviewersCantApprove and the Setup page. It goes by what
// happened to the runs, not by who called in. A reviewer start (among
// starts, matched by the start ID its agent name ends with) is refused when
// its connector account was refused for the account rule
// (events.ApproveRefused: recorded by can_merge's hand-out, reviewerRun,
// and by approve_pr), that account being the one the start called in as
// (MakerID == MCPID: another account can't hold a launcher with a borrowed
// start ID). saveCallIn keeps MCPID only when the launcher's runs_as is
// that account. For a launcher without runs_as (runsAsNoOne, #2948) the
// account that took the start through start_info stands in for it
// (startAccount), and a start tied only that way names its launcher only
// when the refused or cleared start before it was refused too:
// start_info's first asker is the run's own account unless someone with
// write access took the start first, so one refusal alone doesn't hold
// it. It is cleared when the run itself was handed a head to review
// (events.ReviewHandedOut with its agent name: not the hand-out the
// dispatcher records when it makes the start, before the run calls in) or
// approved through Mergepace (events.Approved): only a run whose approval
// can count gets either. Only when it came through the start's own
// account or worker key (clearsHold, #2015): start IDs are public, so
// anyone could use the run's name. A launcher is
// named when the newest of its reviewer starts that was refused or cleared
// was refused, that start was made after the launcher was last edited or
// resumed (launchersFixed, #2016: a held launcher makes no new start that
// could clear it), its run had a way to make its approvals count (not
// startsWithoutKey, #2383: a run that took its start through start_info
// before its launcher gave approval keys doesn't hold it, since the next
// start gets one; a run that got a key but didn't use it, or never asked
// start_info, does; and so does the second such run in a row, #2429: the
// refused or cleared start before it, also made after the fix, was one
// too, so start_info keeps giving no key), and repo has no live access
// key that can review (reviewKeyFor). The newest start goes by
// when it was made, not by event order, so a run refused through the
// connector before it used its key isn't held. Any reviewer key that
// hasn't itself claimed tasks in repo lifts it (#2016),
// whenever it was made: a run that asks can_merge through the connector
// but approves with its key (the setup the launcher docs recommend) and
// only asks for changes never uses the key where Mergepace sees it, so
// once a key exists Mergepace can't tell it from a run without one.
// The answer says why for each launcher (dispatch.CantApprove): the same
// account, or two runs in a row with no key. Without a refusal kept
// (events.KeepLongerFor on a busy repository) none is named: the approvals still fail closed, and this only saves starts.
// A refusal recorded while GitHub didn't answer (refusedGitHubUnanswered,
// #3144) holds nothing: the run may have had a working key that couldn't
// be checked. And no hold lasts on its own: holdRetryAfter after the
// launcher's newest reviewer start, the launcher is named no more, so the
// dispatcher makes one more reviewer start through it; that start (made
// later than the one that held it) holds it again at once, until its run
// is refused again or clears it (#3144). The Setup page and the agent plan
// read the hold without that retry (reviewersHeld), so their warning
// stays until a run shows the setup works.
func (s *Server) ReviewersCantApprove(ctx context.Context, repo string, launchers []launcher.Launcher, starts []launcher.Start) map[string]dispatch.CantApprove {
	return s.reviewersHeld(ctx, repo, launchers, starts, true)
}

// holdRetryAfter is how long after a held reviewer launcher's newest
// reviewer start ReviewersCantApprove lets it make one more (#3144), so a
// hold that came from a short GitHub outage, or a setup fixed without an
// edit or a resume, doesn't stop reviews until a person steps in.
const holdRetryAfter = 30 * time.Minute

// reviewersHeld is ReviewersCantApprove; retry says whether a launcher held
// holdRetryAfter since its newest reviewer start is let go for one more.
func (s *Server) reviewersHeld(ctx context.Context, repo string, launchers []launcher.Launcher, starts []launcher.Start, retry bool) map[string]dispatch.CantApprove {
	reviews := map[string]launcher.Launcher{}
	for _, l := range launchers {
		if l.ServesRole(launcher.RoleReviewer) {
			reviews[l.ID] = l
		}
	}
	var deployed time.Time // when this server's commit was first seen here (#2972)
	if len(reviews) > 0 {
		// Before any early return, so a hold that first forms after the
		// deploy is judged against the deploy, not against its first look.
		deployed = s.deployedAt(repo)
	}
	byStart := map[string]launcher.Start{} // lower-case reviewer start ID → start
	for _, st := range starts {
		if _, ok := reviews[st.LauncherID]; ok && st.Role == launcher.RoleReviewer {
			byStart[strings.ToLower(st.ID)] = st
		}
	}
	if len(byStart) == 0 {
		return nil
	}
	account := map[string]int64{} // start ID → its run's account (startAccount)
	for id, st := range byStart {
		account[id] = startAccount(st, runsAsNoOne(reviews[st.LauncherID]))
	}
	refused := map[string]time.Time{} // start ID → its newest refusal
	cleared := map[string]bool{}      // start ID → handed a head or approved
	ownKeys := map[string]string{}    // start ID → startOwnKey, read once
	for _, e := range s.Events.KeptLonger(repo) {
		var id string
		switch e.Kind {
		case events.ApproveRefused, events.Approved:
			_, sid, ok := launcher.StartIDFromAgent(strings.TrimSpace(e.Agent))
			if !ok {
				continue
			}
			id = strings.ToLower(sid)
		case events.ReviewHandedOut:
			if strings.TrimSpace(e.Agent) == "" {
				continue // the dispatcher's, made with the start
			}
			_, sid, _ := strings.Cut(strings.TrimSpace(e.Detail), " ")
			id = strings.ToLower(sid)
		default:
			continue
		}
		st, ok := byStart[id]
		if !ok {
			continue
		}
		if e.Kind != events.ApproveRefused {
			own := ""
			if e.Holder != "" && !strings.HasPrefix(e.Holder, "account:") {
				k, ok := ownKeys[id]
				if !ok {
					k = s.startOwnKey(st)
					ownKeys[id] = k
				}
				own = k
			}
			if clearsHold(e.Holder, own, account[id], st) {
				cleared[id] = true
			}
		} else if e.MakerID != 0 && e.MakerID == account[id] && e.Holder != refusedGitHubUnanswered && e.At.After(refused[id]) {
			// One recorded while GitHub didn't answer holds nothing (#3144).
			refused[id] = e.At
		}
	}
	newest := map[string]launcher.Start{} // launcher ID → its newest refused or cleared start
	prev := map[string]launcher.Start{}   // launcher ID → the one before it
	for id, st := range byStart {
		if _, r := refused[id]; !r && !cleared[id] {
			continue
		}
		n, ok := newest[st.LauncherID]
		if !ok || st.At.After(n.At) {
			if ok {
				prev[st.LauncherID] = n
			}
			newest[st.LauncherID] = st
		} else if p, ok := prev[st.LauncherID]; !ok || st.At.After(p.At) {
			prev[st.LauncherID] = st
		}
	}
	var fixed map[string]time.Time // launcher ID → its newest edit or resume
	holds := func(st launcher.Start) bool {
		id := strings.ToLower(st.ID)
		if _, r := refused[id]; !r || cleared[id] {
			return false
		}
		if fixed == nil {
			fixed = s.launchersFixed(repo)
		}
		f, ok := fixed[st.LauncherID]
		return !ok || st.At.After(f) // not made before the launcher was edited or resumed
	}
	var lastStart map[string]time.Time // launcher ID → its newest reviewer start, for the retry
	if retry {
		lastStart = map[string]time.Time{}
		for _, st := range byStart {
			if st.At.After(lastStart[st.LauncherID]) {
				lastStart[st.LauncherID] = st.At
			}
		}
	}
	var held []launcher.Start   // the newest start of each launcher that still holds it
	var check []launcher.Start  // those, and the start before each that holds too
	before := map[string]bool{} // launcher ID → the start before its newest holds too
	for lid, st := range newest {
		if !holds(st) {
			continue
		}
		p, ok := prev[lid]
		ok = ok && holds(p)
		if !ok && (st.MCPID == 0 || s.givesApprovalKey(reviews[lid])) {
			// Tied to its run only through start_info (startAccount): one
			// refused run alone doesn't hold the launcher (#2948). Nor does
			// it for a launcher whose reviewer starts get their own
			// approval key (#2375): one run that got none (or didn't send
			// it) says nothing about the next, so only two refused runs in
			// a row hold it (#3202).
			continue
		}
		if retry && !s.Now().Before(lastStart[lid].Add(holdRetryAfter)) {
			// Held, but no reviewer start through it for holdRetryAfter:
			// one more is made (#3144). Its run clears the hold, or is
			// refused and holds it again; until then, being newer than
			// the start that held it, it keeps the launcher held.
			continue
		}
		held = append(held, st)
		check = append(check, st)
		if ok {
			check = append(check, p)
			before[lid] = true
		}
	}
	if len(held) == 0 {
		return nil
	}
	noKey, askedAgain := s.startsWithoutKey(ctx, repo, check, reviews)
	gotNone := func(st launcher.Start) bool { // its run had no key to approve with (#3202)
		id := strings.ToLower(st.ID)
		return noKey[id] || askedAgain[id]
	}
	var out map[string]dispatch.CantApprove
	keyChecked := false
	for _, st := range held {
		lid := st.LauncherID
		if noKey[strings.ToLower(st.ID)] && (!before[lid] || !noKey[strings.ToLower(prev[lid].ID)]) {
			// Its run had no approval key; the next one gets one (#2383).
			// Only one such run in a row is passed over (#2429): when
			// start_info keeps giving no key, the launcher is held.
			continue
		}
		if !keyChecked {
			if reviewKeyFor(s.Issued.LiveFor(repo, s.Now()), repo, s.keyClaimedFor(ctx, repo)) {
				return nil
			}
			keyChecked = true
		}
		if out == nil {
			out = map[string]dispatch.CantApprove{}
		}
		out[lid] = dispatch.CantApproveSameAccount
		if before[lid] && gotNone(st) && gotNone(prev[lid]) {
			// Two runs in a row that had no key, one that asked again after
			// its key was given among them (#3202): the hold says so, not
			// "same account". Which runs are passed over doesn't change.
			out[lid] = dispatch.CantApproveNoKey
		}
		if out[lid] == dispatch.CantApproveNoKey && st.At.Before(deployed) {
			// Held for no approval key before this commit was deployed: the
			// fix may be in it, so one more start is made (#2972). If that
			// run gets no key again, it and the one before it hold the
			// launcher again (two in a row). Held for the same account stays.
			delete(out, lid)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// deployedAt is when this server's commit was first seen at repo: the
// newest server_version_changed event for it, recorded now when there is
// none (the first look at repo since the server started on this commit).
// The event is kept longer and read back from the database however old,
// so a restart on the same commit and another server copy find it and
// record nothing. Zero for a build without a version.
func (s *Server) deployedAt(repo string) time.Time {
	commit := strings.TrimSpace(s.Commit)
	if !knownCommit(commit) {
		return time.Time{}
	}
	var at time.Time
	for _, e := range s.Events.KeptLonger(repo) {
		if e.Kind == events.ServerVersionChanged && e.Detail == commit && e.At.After(at) {
			at = e.At
		}
	}
	if at.IsZero() {
		at = s.Now()
		s.Events.AddOnce(events.Event{At: at, Repo: repo, Kind: events.ServerVersionChanged, Detail: commit}, "deploy "+commit, time.Time{})
	}
	return at
}

// knownCommit says whether commit tells one deploy from another: not empty,
// and not the placeholder a build without a version has.
func knownCommit(commit string) bool {
	return commit != "" && commit != "unknown"
}

// launchersFixed is when each of repo's launchers (by ID) was last edited
// (its tier changed) or resumed, from the events kept longer
// (events.Log.KeptLonger, #2220), so on a busy repository the many newer
// events don't push the fix out and bring the hold back (#2016): a start
// made before then no longer holds it (ReviewersCantApprove), since a held
// launcher makes no new start that could clear its hold. The launcher is
// the event's own (events.FixedLauncher), or for older events the start of
// its Detail (describe).
func (s *Server) launchersFixed(repo string) map[string]time.Time {
	out := map[string]time.Time{}
	for _, e := range s.Events.KeptLonger(repo) {
		if e.Kind != events.LauncherResumed && e.Kind != events.LauncherTierChanged {
			continue
		}
		lid := events.FixedLauncher(e)
		if lid == "" {
			continue
		}
		if e.At.After(out[lid]) {
			out[lid] = e.At
		}
	}
	return out
}

// keyClaimedFor says, for reviewKeyFor, whether the access key with nonce
// took a claim in repo under any name (keyClaimedIn, counted as its
// self-review key: ownKey), so its approvals can't count there (#2016).
// One that can't be told counts as claimed (fail closed: the hold stays).
// Each self-review key is asked once per call, and an answer that could be
// read is kept (sameAccountMemo.claims), so a held launcher doesn't read
// every key's claims on each dispatcher pass; one that couldn't is asked
// again next time. "Claimed" is kept for sameAccountTTL: a key that took a
// claim never stops having taken it. "Not claimed" is kept only for
// keyNotClaimedTTL, since the key's first claim makes it wrong: kept
// longer, it would lift the hold for one reviewer start more (whose
// approvals still fail closed when they are counted). The answer it gives
// is kept too: Setup and the agent plan read heldReviewers, which keeps a
// lifted hold (nothing held) for sameAccountTTL, so a key's first claim
// can take that long to bring the hold back there.
func (s *Server) keyClaimedFor(ctx context.Context, repo string) func(nonce string) bool {
	seen := map[string]bool{}
	return func(nonce string) bool {
		own := s.ownKey(nonce, s.Issued.Get)
		if yes, ok := seen[own]; ok {
			return yes
		}
		m := &s.sameAccount
		k := strings.ToLower(repo) + "\x00" + own
		now := s.Now()
		m.mu.Lock()
		m.init()
		got, ok := m.claims.Get(k)
		m.mu.Unlock()
		ttl := keyNotClaimedTTL
		if got.yes {
			ttl = sameAccountTTL
		}
		if ok && now.Sub(got.at) < ttl && !now.Before(got.at) {
			seen[own] = got.yes
			return got.yes
		}
		claimed, err := s.keyClaimedIn(ctx, repo, own)
		yes := err != nil || claimed
		seen[own] = yes
		if err == nil {
			m.mu.Lock()
			m.init()
			m.claims.Put(k, keyClaimRead{yes: yes, at: now})
			m.mu.Unlock()
		}
		return yes
	}
}

// reviewKeyFor says whether keys (repo's, Registry.LiveFor) hold an access
// key that can review in repo: an access key for repo that isn't a
// builder's, or a reviewer worker key that lists repo, which hasn't itself
// claimed tasks there (claimed: such a key's approvals can't count, #2016).
func reviewKeyFor(keys []agenttoken.Issued, repo string, claimed func(nonce string) bool) bool {
	for _, k := range keys {
		if keyCanReview(k, repo) && !claimed(k.Nonce) {
			return true
		}
	}
	return false
}

// keyCanReview says whether k is a key that could review in repo, if it
// hasn't claimed tasks there (reviewKeyFor).
func keyCanReview(k agenttoken.Issued, repo string) bool {
	switch k.Kind {
	case "":
		return k.Role != agenttoken.RoleBuilder && strings.EqualFold(k.Repo, repo)
	case agenttoken.KindWorker:
		return k.Role == agenttoken.RoleReviewer && slices.ContainsFunc(k.Repos, func(r string) bool { return strings.EqualFold(r, repo) })
	}
	return false
}

// reviewKeysMark is a short mark of repo's live keys that could review
// (keyCanReview): a key made or cancelled, on any server copy, changes it,
// so a kept heldReviewers answer that holds a launcher is read again at
// once (#2197). A kept answer that holds none isn't: a new key can only
// lift a hold. 0 when there are none.
func (s *Server) reviewKeysMark(repo string) uint64 {
	h := fnv.New64a()
	n := 0
	for _, k := range s.Issued.LiveFor(repo, s.Now()) {
		if keyCanReview(k, repo) {
			h.Write([]byte(k.Nonce))
			h.Write([]byte{0})
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return h.Sum64()
}

// sameAccountTTL is how long the Setup page's answer to "do reviewer
// runs here sign in as the builders' account?" is kept (sameAccountMemo):
// every repository page counts Setup's problems. sameAccountMax caps the
// repositories kept per server copy (when it's reached the oldest of the
// organization with the most goes, never another's, #3508).
// keyNotClaimedTTL is how long keyClaimedFor keeps a "not claimed" answer.
const (
	sameAccountTTL   = time.Minute
	sameAccountMax   = 1000
	keyNotClaimedTTL = 10 * time.Second
)

// sameAccountRead is one kept answer: the launchers held (by ID), and
// the mark of the keys that could review when it was read (keys, read
// with every answer that read the launchers and their starts, but
// compared only when something is held: a new key can only lift a hold).
// unbound and fixable are reviewersWithoutRunsAs' answers, and heldNoOne
// whether a launcher held for the same account runs as no one and is
// changed by "Use my account for the reviewer connections" (runsAsFixes,
// #2948), for the Setup page only (the dispatcher reads
// ReviewersCantApprove itself).
type sameAccountRead struct {
	held      map[string]dispatch.CantApprove
	unbound   bool
	fixable   bool
	heldNoOne bool
	// heldLogin and heldTier are the runs_as and tier of the launcher
	// held for the same account that comes first by ID (the Setup row's
	// words); empty when unknown.
	heldLogin, heldTier string
	keys                uint64
	at                  time.Time
}

// keyClaimRead is one kept keyClaimedFor answer.
type keyClaimRead struct {
	yes bool
	at  time.Time
}

// sameAccountMemo is one server's kept answers (Server.sameAccount): reads
// by lower-case repository, claims by lower-case repository and
// self-review key. gen is each repository's generation, set from next by
// forgetSameAccount: an answer read under an older one isn't kept. Each
// forget takes a new number, so a generation is never used twice, even
// after gen gives up an entry at sameAccountMax. A repository with no
// entry is at floor, set past every generation given when gen gives one
// up (#2220): a read that started before the forgets that did so then
// never matches, though its entry went with them. The three are made on
// first use (init) and bounded per organization (#3508).
type sameAccountMemo struct {
	mu     sync.Mutex
	reads  *listcache.LRU[string, sameAccountRead]
	claims *listcache.LRU[string, keyClaimRead]
	gen    *listcache.LRU[string, uint64]
	next   uint64
	floor  uint64
}

// init makes the caches when they aren't yet; m.mu is held.
func (m *sameAccountMemo) init() {
	if m.reads != nil {
		return
	}
	m.reads = listcache.NewLRU[string, sameAccountRead](sameAccountMax, sameAccountMax, repoOwnerOfKey)
	m.claims = listcache.NewLRU[string, keyClaimRead](sameAccountMax, sameAccountMax, repoOwnerOfKey)
	m.gen = listcache.NewLRU[string, uint64](sameAccountMax, sameAccountMax, repoOwnerOfKey)
}

// genOf is repository k's generation; m.mu is held and init has run.
func (m *sameAccountMemo) genOf(k string) uint64 {
	if g, ok := m.gen.Get(k); ok {
		return g
	}
	return m.floor
}

// forgetSameAccount drops repo's kept heldReviewers answer, and one being
// read now, so a change that can clear or make a hold (a resume or tier
// change, launchersFixed; a launcher added or removed) shows at once.
func (s *Server) forgetSameAccount(repo string) {
	m := &s.sameAccount
	k := strings.ToLower(repo)
	m.mu.Lock()
	m.init()
	m.reads.Delete(k)
	if _, ok := m.gen.Get(k); !ok && m.gen.Len() >= sameAccountMax {
		// Putting k gives up another's entry: no read that began
		// before this forget may match what it leaves.
		m.floor = m.next + 1
	}
	m.next++
	m.gen.Put(k, m.next)
	m.mu.Unlock()
}

// reviewersHeldRow is the Setup row for repo's launchers that start
// reviewers whose approvals can't count (heldReviewers): the same-account
// one when any launcher is held for that, else the no-key one; the
// no-runs_as one (reviewerRunsAsRow) when every launcher held for the same
// account runs as no one and "Use my account for the reviewer connections"
// changes it (#2948), since that is its fix. ok is false
// without the launcher store, when they can't be read, or when none is held:
// the row only shows when Mergepace knows.
//
// With nothing held, it is the no-runs_as one (reviewerRunsAsRow, #2908)
// when a reviewer launcher that runs as no one had its last run's approval
// refused (reviewersWithoutRunsAs): such a launcher is never held, since
// Mergepace can't tell whose its runs are. fixable says whether "Use my
// account for the reviewer connections" has a launcher to change.
func (s *Server) reviewersHeldRow(ctx context.Context, repo string) (row setupcheck.Row, fixable, ok bool) {
	read := s.reviewersRead(ctx, repo)
	for _, why := range read.held {
		switch why {
		case dispatch.CantApproveSameAccount:
			if read.heldNoOne {
				return reviewerRunsAsRow, read.fixable, true
			}
			return reviewerAccountRow(read.heldLogin, read.heldTier), read.fixable, true
		case dispatch.CantApproveNoKey:
			row, ok = reviewerNoKeyRow, true
		}
	}
	if !ok && read.unbound {
		row, ok = reviewerRunsAsRow, true
	}
	return row, read.fixable, ok
}

// heldReviewers is which of repo's launchers (by ID) start reviewers whose
// approvals can't count (ReviewersCantApprove), from its launchers and the
// starts of the last dispatch.BudgetWindow, kept for sameAccountTTL, or
// until forgetSameAccount or a change to the keys that could review
// (reviewKeysMark). None without the launcher store or when they can't be
// read.
func (s *Server) heldReviewers(ctx context.Context, repo string) map[string]dispatch.CantApprove {
	return s.reviewersRead(ctx, repo).held
}

// reviewersRead is heldReviewers' kept answer, with the Setup page's
// reviewersWithoutRunsAs, read and kept with it. A kept answer that names
// a launcher without runs_as is read again at once when the keys that
// could review change, as one that holds a launcher is.
func (s *Server) reviewersRead(ctx context.Context, repo string) sameAccountRead {
	if s.Launch.Store == nil {
		return sameAccountRead{}
	}
	m := &s.sameAccount
	k := strings.ToLower(repo)
	now := s.Now()
	m.mu.Lock()
	m.init()
	got, ok := m.reads.Get(k)
	gen := m.genOf(k)
	m.mu.Unlock()
	if ok && now.Sub(got.at) < sameAccountTTL && !now.Before(got.at) &&
		((len(got.held) == 0 && !got.unbound) || got.keys == s.reviewKeysMark(repo)) {
		return got
	}
	read := sameAccountRead{at: now}
	if ls, err := s.Launch.Store.RepoLaunchers(ctx, repo); err == nil && slices.ContainsFunc(ls, func(l launcher.Launcher) bool { return l.ServesRole(launcher.RoleReviewer) }) {
		if starts, err := s.Launch.Store.RecentStarts(ctx, repo, now.Add(-dispatch.BudgetWindow)); err == nil {
			// The mark is read first: a key made during the read
			// changes it, so the answer is read again next time.
			read.keys = s.reviewKeysMark(repo)
			read.held = s.reviewersHeld(ctx, repo, ls, starts, false)
			read.unbound, read.fixable = s.reviewersWithoutRunsAs(ctx, repo, ls, starts)
			read.heldNoOne = heldNoOne(read.held, ls, s.runsAsFixes)
			read.heldLogin, read.heldTier = heldSameAccount(read.held, ls)
		}
	}
	m.mu.Lock()
	if m.genOf(k) == gen { // not forgotten while it was read
		m.reads.Put(k, read)
	}
	m.mu.Unlock()
	return read
}

// heldNoOne reports whether every launcher in held (by ID, among
// launchers) held for the same account runs as no one and fixes says
// "Use my account for the reviewer connections" changes it (#2948): false
// when none is held for that, or one that isn't such a launcher is.
func heldNoOne(held map[string]dispatch.CantApprove, launchers []launcher.Launcher, fixes func(launcher.Launcher) bool) bool {
	found := false
	for _, l := range launchers {
		if held[l.ID] != dispatch.CantApproveSameAccount {
			continue
		}
		if !fixes(l) {
			return false
		}
		found = true
	}
	return found
}

// heldSameAccount is the runs_as and tier of the launcher among launchers
// held for the same account that comes first by ID, for the Setup row's
// words.
func heldSameAccount(held map[string]dispatch.CantApprove, launchers []launcher.Launcher) (login, tier string) {
	var first *launcher.Launcher
	for i, l := range launchers {
		if held[l.ID] == dispatch.CantApproveSameAccount && (first == nil || l.ID < first.ID) {
			first = &launchers[i]
		}
	}
	if first == nil {
		return "", ""
	}
	return strings.TrimSpace(first.RunsAs), launcher.TierOf(*first)
}

// runsAsFixes says whether reviewer launcher l gives its reviewer starts
// no approval key only because it runs as no one (#2908): with runs_as
// set, it would (givesApprovalKey). Only such a launcher is changed by
// "Use my account for the reviewer connections".
func (s *Server) runsAsFixes(l launcher.Launcher) bool {
	if !l.ServesRole(launcher.RoleReviewer) || strings.TrimSpace(l.RunsAs) != "" || s.givesApprovalKey(l) {
		return false
	}
	l.RunsAs = "someone"
	return s.givesApprovalKey(l)
}

// reviewersWithoutRunsAs says, for the Setup page (#2908), whether one of
// launchers (repo's) gives no approval key only because it runs as no one
// (runsAsFixes: fixable), and whether such a launcher's newest reviewer
// start whose approval Mergepace heard about (among starts) had it refused
// through the connector (events.ApproveRefused with an account; an
// events.Approved naming the start is one that counted), while repo has
// no reviewer key whose approvals could count (reviewKeyFor): unbound.
// This only shows a step to fix, never holds a start, and start IDs being
// public changes no rule: such a launcher is held only after two refused
// runs in a row (ReviewersCantApprove, #2948).
func (s *Server) reviewersWithoutRunsAs(ctx context.Context, repo string, launchers []launcher.Launcher, starts []launcher.Start) (unbound, fixable bool) {
	fix := map[string]bool{}
	for _, l := range launchers {
		if s.runsAsFixes(l) {
			fix[l.ID] = true
		}
	}
	if len(fix) == 0 {
		return false, false
	}
	byStart := map[string]launcher.Start{} // lower-case start ID → start
	for _, st := range starts {
		if fix[st.LauncherID] && st.Role == launcher.RoleReviewer {
			byStart[strings.ToLower(st.ID)] = st
		}
	}
	refused := map[string]bool{}
	heard := map[string]bool{}
	for _, e := range s.Events.KeptLonger(repo) {
		if e.Kind != events.ApproveRefused && e.Kind != events.Approved {
			continue
		}
		_, sid, ok := launcher.StartIDFromAgent(strings.TrimSpace(e.Agent))
		if !ok {
			continue
		}
		id := strings.ToLower(sid)
		if _, ok := byStart[id]; !ok {
			continue
		}
		switch {
		case e.Kind == events.Approved:
			heard[id] = true
			refused[id] = false
		case e.MakerID != 0 && !heard[id]:
			heard[id] = true
			refused[id] = true
		}
	}
	newest := map[string]launcher.Start{} // launcher ID → its newest start heard about
	for id := range heard {
		st := byStart[id]
		if n, ok := newest[st.LauncherID]; !ok || st.At.After(n.At) {
			newest[st.LauncherID] = st
		}
	}
	for _, st := range newest {
		if refused[strings.ToLower(st.ID)] {
			unbound = true
		}
	}
	if unbound && reviewKeyFor(s.Issued.LiveFor(repo, s.Now()), repo, s.keyClaimedFor(ctx, repo)) {
		unbound = false
	}
	return unbound, true
}

// LauncherRunsAsSetter is a LauncherStore that gives a launcher that runs
// as no one a login, its account ID and that person as its maker, and
// changes nothing else (store.DB.SetLauncherRunsAs, #2908). *store.DB is
// one. Without it, "Use my account for the reviewer connections" changes
// nothing.
type LauncherRunsAsSetter interface {
	SetLauncherRunsAs(ctx context.Context, repo, id, login string, accountID int64) (bool, error)
}

// Messages of "Use my account for the reviewer connections".
const (
	runsAsNoSignIn  = "This needs sign-in with GitHub on this server, so Mergepace knows which account to use. Ask whoever runs it to turn sign-in on."
	runsAsAdminOnly = "Only the repository's admins can do this."
	runsAsNothing   = "Nothing to change: every reviewer connection here already says which account its runs sign in as."
)

// reviewerLauncherName is how the button's answer names launcher l:
// "Reviewer launcher · standard", as its row on the Agents tab does, or
// "Launcher · standard" for one that starts other roles too.
func reviewerLauncherName(l launcher.Launcher) string {
	name := "Connection"
	if r := l.Serves(); len(r) == 1 && r[0] == launcher.RoleReviewer {
		name = "Reviewer connection"
	}
	return name + " · " + launcher.TierOf(l)
}

// reviewersRunAsMe is "Use my account for the reviewer connections" on the
// Setup page (POST /r/{owner}/{name}/setup/reviewers-run-as-me, #2908): a
// repository admin signed in with GitHub, asked fresh (fail closed when
// GitHub can't answer), gives each of repo's reviewer launchers that gets
// no approval key only because it runs as no one (runsAsFixes) their own
// login and account ID as its runs_as, and makes them its maker, so its
// next reviewer start's run gets an approval key from start_info. Nothing
// else about the launcher changes. A launcher that runs as another login
// is never changed: the answer lists it. Each change is logged (launcher
// ID and login, nothing secret) and recorded as a launcher_runs_as_changed
// event in the Activity, with the admin as who; a change clears the kept reviewer answer
// (forgetSameAccount) and asks the dispatcher to run. The page answers
// with what changed, on the row's card.
func (s *Server) reviewersRunAsMe(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Use the button on Set up.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	p := setupProblem{Key: keyReviewerNoKey}
	if row, _, ok := s.reviewersHeldRow(ctx, repo); ok {
		p.Key = row.Key
	}
	answer := func(status int, problem string) {
		w.WriteHeader(status)
		p.Text = problem
		s.renderSetupPage(w, r, repo, p)
	}
	if s.Auth == nil {
		answer(http.StatusForbidden, runsAsNoSignIn)
		return
	}
	login, id := s.userID(r)
	if login == "" || id <= 0 {
		answer(http.StatusForbidden, runsAsAdminOnly)
		return
	}
	switch ok, err := s.editAccess(ctx, r, repo, true); {
	case err != nil:
		msg := runsAsAccessFailed
		if m, often := refusedTooOftenMsg(err); often {
			msg = m
		}
		answer(http.StatusServiceUnavailable, msg)
		return
	case !ok:
		answer(http.StatusForbidden, runsAsAdminOnly)
		return
	}
	if s.Launch.Store == nil {
		answer(http.StatusServiceUnavailable, launchersNoDB)
		return
	}
	setter, ok := s.Launch.Store.(LauncherRunsAsSetter)
	if !ok {
		answer(http.StatusServiceUnavailable, launchersNoDB)
		return
	}
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		msg := launchersCantRead
		if errors.Is(err, ErrNoDatabase) {
			msg = launchersNoDBNow
		}
		answer(http.StatusServiceUnavailable, msg)
		return
	}
	ls = sizedLaunchers(ctx, s.Launch.Store, s.Log, repo, ls)
	held := s.heldReviewers(ctx, repo)
	var changed, others []string
	saveErr := false
	for _, l := range ls {
		if !strings.EqualFold(l.Repo, repo) || !l.ServesRole(launcher.RoleReviewer) {
			continue
		}
		if runsAs := strings.TrimSpace(l.RunsAs); runsAs != "" {
			if _, isHeld := held[l.ID]; !strings.EqualFold(runsAs, login) && (isHeld || !s.givesApprovalKey(l)) {
				others = append(others, reviewerLauncherName(l)+" runs as "+runsAs)
			}
			continue
		}
		if !s.runsAsFixes(l) {
			continue
		}
		ok, err := setter.SetLauncherRunsAs(ctx, repo, l.ID, login, id)
		if err != nil {
			saveErr = true
			s.Log.Warn("setup: setting a reviewer launcher's runs_as", "repo", repo, "launcher", l.ID, "err", err)
			continue
		}
		if !ok {
			continue // removed, or given a login meanwhile: left as it is
		}
		s.Log.Info("setup: reviewer launcher now runs as the admin who pressed", "repo", repo, "launcher", l.ID, "runs_as", login, "by", login)
		s.Events.Add(events.Event{Repo: l.Repo, Kind: events.LauncherRunsAsChanged, Agent: login, Launcher: l.ID,
			Detail: describe(l) + ": now runs as " + login + " (was no one)"})
		changed = append(changed, reviewerLauncherName(l))
	}
	if len(changed) > 0 {
		s.forgetSameAccount(repo) // the Setup row reads the launchers again
		s.Launch.kick(repo)
	}
	var b strings.Builder
	if len(changed) > 0 {
		verb := "now runs"
		if len(changed) > 1 {
			verb = "now run"
		}
		fmt.Fprintf(&b, "Done: %s %s as %s. Their next reviews count.", andList(changed), verb, login)
	}
	if len(others) > 0 {
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		fmt.Fprintf(&b, "Not changed: %s; ask them, or remove the connection and add it again.", strings.Join(others, "; "))
	}
	switch {
	case saveErr:
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		b.WriteString(runsAsCantSave)
		answer(http.StatusServiceUnavailable, b.String())
	case b.Len() == 0:
		p.Done = true
		answer(http.StatusOK, runsAsNothing)
	default:
		p.Done = true
		answer(http.StatusOK, b.String())
	}
}

// Errors made from internal/message's shared sentences.
var (
	runsAsAccessFailed = tryAgainText("Couldn't check your access", "Nothing changed")
	runsAsCantSave     = message.CouldntSave("the change").Text()
)
