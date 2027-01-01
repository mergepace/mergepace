package web

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/tierread"
)

// foldLauncherRuns makes a launcher's runs one row (#3149): the names its
// runs used that hold and run nothing now (idle, not paused) fold into
// the row of its current run, as RanAs. The current run is the launcher's
// first row that works now or needs a person (neither idle nor paused),
// else its idle row seen most lately. Other rows that aren't idle keep
// their own row, a paused name with its Resume, so nothing that needs a
// person, or that works now, is hidden. The folded row's LastSeen is the
// latest of the names folded into it. out is sorted (sortStatuses) and
// stays in that order; rows on a machine are grouped by the machine, so
// they are left alone.
func foldLauncherRuns(out []agentStatus) []agentStatus {
	head, pausedHead := map[string]int{}, map[string]int{}
	foldable := func(a agentStatus) bool { return a.idle && !a.Paused }
	busy := func(a agentStatus) bool { return !a.idle && !a.Paused }
	for i, a := range out {
		if a.launcherPaused && !a.IsLauncher && a.Machine == "" && a.Launcher != "" {
			if _, ok := pausedHead[a.Launcher]; !ok {
				pausedHead[a.Launcher] = i
			}
		}
		if a.IsLauncher || a.Machine != "" || a.Launcher == "" || a.Paused {
			continue
		}
		h, ok := head[a.Launcher]
		switch {
		case !ok:
			head[a.Launcher] = i
		case busy(out[h]):
		case busy(a):
			head[a.Launcher] = i
		case a.LastSeen.After(out[h].LastSeen):
			head[a.Launcher] = i
		}
	}
	folded := map[string]bool{}
	for i, a := range out {
		if a.IsLauncher || a.Machine != "" || a.Launcher == "" || !foldable(a) {
			continue
		}
		h := head[a.Launcher]
		// A launcher paused on a row stops new runs of every name: they
		// fold into that row, not into a row that would show Pause again.
		if ph, ok := pausedHead[a.Launcher]; ok {
			h = ph
		}
		if h == i {
			continue
		}
		out[h].RanAs = append(out[h].RanAs, a.Name)
		if !out[h].Paused {
			out[h].pauses = append(out[h].pauses, a.pauses...)
		}
		if a.LastSeen.After(out[h].LastSeen) {
			out[h].LastSeen = a.LastSeen
		}
		folded[a.Name] = true
	}
	if len(folded) == 0 {
		return out
	}
	kept := out[:0]
	for _, a := range out {
		if !folded[a.Name] {
			sort.Strings(a.RanAs)
			kept = append(kept, a)
		}
	}
	return kept
}

// launcherLines adds each row's "This also pauses" line (the agents on its
// access key, its folded names' too) and its "Also stops new runs of" line, from the
// other agents only its launcher starts that still have a row of their own
// (the names folded into a row show as its "Also ran as").
func launcherLines(out []agentStatus) {
	shown := map[string]bool{}
	for _, a := range out {
		shown[a.Name] = true
	}
	for i := range out {
		if out[i].Paused {
			continue
		}
		pauses := slices.DeleteFunc(slices.Clone(out[i].pauses), func(n string) bool { return n == out[i].Name })
		sort.Strings(pauses)
		if pauses = slices.Compact(pauses); len(pauses) > 0 {
			out[i].Also = append(out[i].Also, "This also pauses: "+namesText(pauses))
		}
		names := slices.DeleteFunc(slices.Clone(out[i].sameLauncher), func(n string) bool { return !shown[n] })
		if len(names) > 0 {
			out[i].Also = append(out[i].Also, "Also stops new runs of: "+namesText(names))
		}
	}
}

// readKeysInChunks reads nonces' access keys, agenttoken.MaxGetMany at a
// time so that no key is left unread only because there were many (#1750:
// ReadMany reads at most that many missing keys per call and says
// ErrKeysUnread for the rest). unread holds the nonces of the chunks whose
// read failed; a key that doesn't exist is in neither answer.
func (s *Server) readKeysInChunks(ctx context.Context, nonces []string) (keys map[string]agenttoken.Issued, unread map[string]bool) {
	keys = map[string]agenttoken.Issued{}
	if s.Issued == nil || len(nonces) == 0 {
		return keys, nil
	}
	slices.Sort(nonces)
	nonces = slices.Compact(nonces)
	for chunk := range slices.Chunk(nonces, agenttoken.MaxGetMany) {
		got, err := s.Issued.ReadMany(ctx, chunk)
		for n, k := range got {
			keys[n] = k
		}
		if err == nil {
			continue
		}
		if unread == nil {
			unread = map[string]bool{}
		}
		for _, n := range chunk {
			if _, ok := got[n]; !ok {
				unread[n] = true
			}
		}
	}
	return keys, unread
}

// keysUnreadText is the Agents page's one notice above the list when an
// agent's access key couldn't be read just now (#1750, #2206).
const keysUnreadText = "Couldn't read some access keys; try again in a minute."

// Launcher rows on the Agents page (#1883): a launcher Mergepace stopped
// starting agents with (launcher.Broken) shows which one, since when and
// why, with what to do; one that started again within startedAgainShown
// says so, so the page explains the notification it was linked from.
const (
	statusStopped      = "Stopped starting"
	statusStartedAgain = "Started again"
	// A launcher that isn't stopped shows how its latest test went
	// (launcherTestRow, #2584).
	statusTesting    = "Testing…"
	statusConnected  = "Connected"
	statusTestFailed = "Test failed"
	// statusFailing and statusLimited are a launcher Mergepace holds back
	// after a failed start or a 429, until it tries it again (#5001).
	statusFailing    = "Failing"
	statusLimited    = "Limited"
	statusNoCallBack = "No call-back"
	statusNotTested  = "Not tested yet"
	// A launcher that has started agents but has no test or call-back in
	// the recent-starts window shows statusQuiet, with when it last started
	// one (#3049), in the neutral class (agentRow.StatusClass) and sorted
	// with Connected (rowRank); "Not tested yet" is only for one that never
	// started anything.
	startedAgainShown = 24 * time.Hour
	// launcherFixText is the one next action for a stopped launcher
	// (docs/launchers/README.md, "Broken launchers").
	launcherFixText = "Fix what's wrong where it runs (an expired token, a turned-off task, a receiver that's down), then press Test: " + launcherTestText
	// launcherRetestText follows a stop reason that names its own fix
	// (launcher.HasOwnFix, #2447), so the row has one next action.
	launcherRetestText = "Once that's fixed, press Test: " + launcherTestText
	launcherTestText   = "it starts agents again once the test run calls Mergepace. Mergepace also tests it on its own, first 30 minutes after its last start"
)

// launcherStatuses is a row for each of repo's launchers that is stopped
// now, and for each that started again within startedAgainShown of now,
// under its launcher's heading. The times come from the events kept
// (launcher_broken and launcher_fixed, by their launcher: events.Event's
// Launcher, or for older events the ID Detail starts with); a time no longer kept is left out. Waiting workers'
// launchers are never stopped (their health is per key). Launchers that
// can't be read show none.
func (s *Server) launcherStatuses(ctx context.Context, repo string, now time.Time) []agentStatus {
	if s.Launch.Store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, agentsSeenWait)
	defer cancel()
	all, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return nil
	}
	inherited := map[string]inheritedRow{}
	for _, in := range s.inheritedLaunchers(ctx, repo) {
		all = append(all, in.l)
		inherited[in.l.ID] = in
	}
	all = sizedLaunchers(ctx, s.Launch.Store, s.Log, repo, all)
	if len(all) == 0 {
		return nil
	}
	// The newest launcher_broken and launcher_fixed event of each launcher.
	broke, fixed := map[string]events.Event{}, map[string]events.Event{}
	moved := addressChanges(s.Events.KeptLonger(repo))
	for _, e := range s.Events.Recent(repo, events.KeepPerRepo) {
		var into map[string]events.Event
		switch e.Kind {
		case events.LauncherBroken:
			into = broke
		case events.LauncherFixed:
			into = fixed
		default:
			continue
		}
		id := e.Launcher
		if id == "" {
			// Recorded before the event kept its launcher: Detail starts
			// with the launcher's ID (describe).
			id, _, _ = strings.Cut(e.Detail, " ")
		}
		if prev, ok := into[id]; id != "" && (!ok || e.At.After(prev.At)) {
			into[id] = e
		}
	}
	var out []agentStatus
	var recent []launcher.Start
	recentRead := false
	var last map[string]time.Time
	lastRead := false
	var held24 []launcher.Start // the last day's starts, read once a launcher is checked for a hold
	held24Read := false
	var held settings.Settings // the paused agents, read once a launcher is paused
	heldRead := false
	// The launchers whose adder no longer has write access start nothing
	// (dispatch's AddersGone, #5313): from the access answers Mergepace
	// keeps, so a page load reads nothing new while nothing changes.
	gone := s.AddersGone(ctx, repo, all)
	off := agentsStopped(ctx, s, all, nil)
	seen := map[string][]seenLauncher{}
	titles := connTitles(all, func(k string) string { return s.kindTitle(k) })
	for _, l := range all {
		if l.Kind == launcher.KindWorker {
			continue
		}
		// Role names every role it starts, as its Change form does (#843).
		as := agentStatus{Name: l.ID, Launcher: l.ID, LauncherName: s.kindWords(string(l.Kind)), Role: connRoles(l), Tier: launcher.TierOf(l), IsLauncher: true}
		base := connTitle(s.kindTitle(string(l.Kind)), l)
		as.Title = titles[l.ID]
		as.SkillsTold = s.skillsTold(string(l.Kind))
		as.Same = sameLauncher(seen, l, base)
		if l.RunsAs != "" {
			as.Also = append(as.Also, "Runs as "+l.RunsAs)
		}
		if in, ok := inherited[l.ID]; ok {
			as.Inherited = in.info
		}
		b, wasBroken := broke[l.ID]
		switch f, ok := fixed[l.ID]; {
		case l.Broken != "":
			as.Status = statusStopped
			as.Detail = "Mergepace stopped starting agents with it"
			if wasBroken {
				as.Detail += " at " + pastClock(b.At, now)
				as.LastSeen = b.At
			}
			fix := launcherFixText
			if launcher.HasOwnFix(l.Broken) {
				fix = launcherRetestText
			}
			as.Detail = joinDetail(as.Detail+". "+strings.TrimSuffix(launcher.CleanReason(brokenWhy(s, l)), "."), fix)
		case ok && now.Sub(f.At) < startedAgainShown:
			as.Status, as.LastSeen = statusStartedAgain, f.At
			as.Detail = "Started again at " + pastClock(f.At, now) + ": its test run called Mergepace"
			if wasBroken && b.At.Before(f.At) {
				as.Detail = joinDetail("Stopped at "+pastClock(b.At, now), as.Detail)
			}
		default:
			if !recentRead {
				recentRead = true
				recent, _ = s.Launch.Store.RecentStarts(ctx, repo, now.Add(-startedAgainShown))
			}
			mine := startsSince(recent, l.ID, moved[l.ID])
			as.Status, as.Detail, as.LastSeen = launcherTestRow(l.ID, mine, now, func(id string) string {
				o, ok := s.Launch.Store.(startOutcomer)
				if !ok {
					return ""
				}
				_, d, _, _ := o.StartOutcome(ctx, repo, id)
				return d
			})
			if !lastRead {
				lastRead = true
				last = s.lastStartTimes(ctx, repo, recent)
			}
			lastAt := last[l.ID]
			if lastAt.Before(moved[l.ID]) {
				lastAt = time.Time{} // started at its old address: it asks for Test, as a new one does
			}
			as.Status, as.Detail, as.LastSeen = withLastStart(as.Status, as.Detail, as.LastSeen, lastAt, now)
		}
		// A row that already says its test failed, or is running, says more.
		if l.Broken == "" && as.Status != statusTesting && as.Status != statusTestFailed && as.Status != statusNoCallBack {
			if !held24Read {
				held24Read = true
				held24, _ = s.Launch.Store.RecentStarts(ctx, repo, now.Add(-dispatch.BudgetWindow))
			}
			if b, ok := dispatch.BackoffOf(l.ID, s.waitsForWork(l), held24, now); ok {
				as.Status, as.Detail, as.LastSeen = s.backoffRow(ctx, repo, b, now)
			}
		}
		if l.Paused {
			// Paused by an admin on its row or through the API: Resume on
			// the row starts it again (#2911). Paused by an agent's pause
			// (settings.LauncherHolder): only resuming that agent starts it
			// again (launcherHeldRefusal), so the row says so and offers no
			// Resume (agentRow.HeldByAgent, #3056).
			as.Paused = true
			if !heldRead {
				heldRead = true
				if _, st, err := s.pauseChecked(repo); err == nil {
					held = st
				}
			}
			if l.Broken == "" {
				// A failed test's cause stays on the row while it is
				// paused (#3056).
				if as.Status == statusTestFailed || as.Status == statusNoCallBack {
					as.Also = append(as.Also, as.Status+": "+as.Detail)
				}
				as.Status, as.Detail = statusPaused, launcherPausedText
			}
			if p := held.LauncherHolder(l.ID); p != nil {
				line := launcherHeldPrefix + p.Name + " · Resume the agent"
				if l.Broken == "" {
					as.Detail = line
				} else {
					as.Also = append(as.Also, line)
				}
			}
		}
		if as.Inherited != nil && as.Paused {
			as.Detail = as.Inherited.pausedText()
		}
		if why := gone[l.ID]; why != "" {
			// Its one next action is Set up again (handover.go), on the
			// repository's own launchers and on one set at the
			// organization or project (#6272): the page offers that one
			// only to the level's admins (setUpAgainAsks).
			as.Status, as.Detail = statusStopped, stoppedText(why)
			as.SetUpAgain = s.setUpAgainHref(repo, l)
		} else if why := off[l.ID]; why != "" {
			as.Status, as.Detail = statusStopped, stoppedText(why) // nothing to do here: it starts again by itself
		}
		if line, fix := s.approvalKeyLine(l); line != "" && as.Inherited == nil {
			as.Also = append(as.Also, line)
			as.RunsAsFix = fix
		}
		out = append(out, as)
	}
	s.replacedRows(ctx, repo, all, out) // #56
	return out
}

// addressChanges is when each launcher last got a new address (#843), from
// kept (the events kept longer): its row then asks for Test, as a new
// connection's does, until a test or a start after it. kept is newest
// first, so each launcher's first one is its latest.
func addressChanges(kept []events.Event) map[string]time.Time {
	out := map[string]time.Time{}
	for _, e := range kept {
		if _, seen := out[e.Launcher]; seen || e.Kind != events.LauncherAddressChanged || e.Launcher == "" {
			continue
		}
		out[e.Launcher] = e.At
	}
	return out
}

// startsSince are launcher id's starts among starts made at since or after
// (all of them when since is zero).
func startsSince(starts []launcher.Start, id string, since time.Time) []launcher.Start {
	var out []launcher.Start
	for _, st := range starts {
		if st.LauncherID == id && !st.At.Before(since) {
			out = append(out, st)
		}
	}
	return out
}

// launcherTitle is a launcher row's name: its kind's title and, when it has
// an address, the host it runs at ("Webhook at ci.example.com"); "" when the
// kind has no title.
func launcherTitle(kindTitle, addr string) string {
	if kindTitle == "" {
		return ""
	}
	if u, err := url.Parse(addr); err == nil && u.Host != "" {
		return kindTitle + " at " + u.Host
	}
	return kindTitle
}

// connTitle is launcher l's row name, its kind's title kindTitle: a start
// event connection names the workflow file it runs ("Start event (CI
// workflow): mergepace-launcher-2.yml"), so two CI agents of the same kind
// can be told apart (#1623); any other, launcherTitle's.
func connTitle(kindTitle string, l launcher.Launcher) string {
	if l.Kind == launcher.KindStartEvent && kindTitle != "" && l.URL != "" {
		return kindTitle + ": " + l.URL
	}
	return launcherTitle(kindTitle, l.URL)
}

// tierWords says a tier in plain words for a connection's name.
var tierWords = map[string]string{"light": "easy tasks", "standard": "normal tasks", "strong": "hard tasks"}

// connTitles names every non-worker launcher in all by its ID. A name two
// connections share ("Claude Code") gets the tier it serves (", hard tasks",
// ", normal tasks"), and a number after it where that isn't enough, so two
// connections of one kind differ by themselves (#1800). A name no other
// connection has stays as connTitle gives it.
func connTitles(all []launcher.Launcher, kindTitle func(kind string) string) map[string]string {
	base := map[string]string{}
	count := map[string]int{}
	for _, l := range all {
		if l.Kind == launcher.KindWorker {
			continue
		}
		t := connTitle(kindTitle(string(l.Kind)), l)
		base[l.ID] = t
		count[t]++
	}
	out := map[string]string{}
	used := map[string]int{}
	for _, l := range all {
		t, ok := base[l.ID]
		if !ok {
			continue
		}
		if count[t] > 1 && t != "" {
			if w := tierWords[launcher.TierOf(l)]; w != "" {
				t += ", " + w
			}
		}
		used[t]++
		if n := used[t]; n > 1 {
			t += " " + strconv.Itoa(n)
		}
		out[l.ID] = t
	}
	return out
}

// seenLauncher is a launcher noted by sameLauncher: its title and the
// account its runs sign in as.
type seenLauncher struct {
	title string
	l     launcher.Launcher
}

// sameAccount says whether two launchers run as the same account: by ID when
// both have one, else by login without regard to case. With no account
// known on both sides, accounts are the same only when neither has one.
func sameAccount(a, b launcher.Launcher) bool {
	if a.RunsAsID != 0 && b.RunsAsID != 0 {
		return a.RunsAsID == b.RunsAsID
	}
	if a.RunsAs == "" || b.RunsAs == "" {
		return a.RunsAs == b.RunsAs
	}
	return strings.EqualFold(a.RunsAs, b.RunsAs)
}

// sameLauncher notes l in seen (by kind, roles and task size) and says, when
// an earlier launcher is the same and runs as the same account, the line that
// flags the duplicate; "" for the first of its kind. Connections on different
// accounts are not duplicates: each account has its own usage limit.
func sameLauncher(seen map[string][]seenLauncher, l launcher.Launcher, title string) string {
	roles := make([]string, 0, 2)
	for _, r := range l.Serves() {
		roles = append(roles, string(r))
	}
	slices.Sort(roles)
	key := string(l.Kind) + "|" + strings.Join(roles, ",") + "|" + launcher.TierOf(l)
	if l.Kind == launcher.KindStartEvent {
		// Each workflow file is its own agent (#1623): only one running the
		// same file is the same.
		key += "|" + l.URL
	}
	var first *seenLauncher
	for i, e := range seen[key] {
		if sameAccount(e.l, l) {
			first = &seen[key][i]
			break
		}
	}
	seen[key] = append(seen[key], seenLauncher{title: title, l: l})
	if first == nil {
		return ""
	}
	name := first.title
	if name == "" {
		name = "another connection here"
	}
	acct := ""
	if l.RunsAs != "" {
		acct = ", same account (" + l.RunsAs + ")"
	}
	return "Same as " + name + ": same kind, role and size" + acct + ". One is enough; remove or change one."
}

// backoffRow is the status, line and time of a launcher Mergepace holds
// back (dispatch.BackoffOf): that it is failing or limited, when it last
// was, the cause it answered, and when Mergepace tries it again. Pressing
// Test tries it at once, and a passing test clears the hold.
func (s *Server) backoffRow(ctx context.Context, repo string, b dispatch.Backoff, now time.Time) (status, detail string, at time.Time) {
	var cause string
	if o, ok := s.Launch.Store.(startOutcomer); ok && b.StartID != "" {
		_, d, _, _ := o.StartOutcome(ctx, repo, b.StartID)
		cause = strings.TrimSuffix(launcher.CleanReason(d), ".")
	}
	status = statusFailing
	line := "Its last start failed at " + pastClock(b.Since, now)
	if b.Limited {
		status = statusLimited
		line = "It said its limit is reached at " + pastClock(b.Since, now)
	}
	if cause != "" {
		line += ": " + cause
	}
	line += ". Mergepace tries it again at " + pastClock(b.Until, now) + "."
	return status, line + " Press Test to try it now.", b.Since
}

// Lines of a launcher's row (#2911).
const (
	launcherPausedText = "Paused · Mergepace starts no agents with it until you resume it"
	// launcherHeldPrefix starts the line of a connection paused by an
	// agent's pause: "Paused with <agent> · Resume the agent" (#3056).
	launcherHeldPrefix = "Paused with "
	// noKeyRunsAsText is the row of a reviewer launcher whose runs get no
	// approval key only because it runs as no one (runsAsFixes).
	noKeyRunsAsText = "Its reviewer runs get no approval key, so their approvals don't count here: it doesn't say which GitHub account they sign in as. If its routine runs on your GitHub account, use your account for it."
)

// approvalKeyLine is the line a reviewer launcher's row adds when its
// reviewer runs get no approval key (givesApprovalKey false) and the row
// can fix it: only because the launcher runs as no one, which "Use my
// account for the reviewer connections" changes (runsAsFixes, #2908), so fix
// is true with it. Nothing for any other launcher: one this server can't
// give keys for at all, one whose kind gives its runs their own start keys,
// or one whose repository IDs are still being filled in (it isn't used
// meanwhile) has nothing to press on its row.
func (s *Server) approvalKeyLine(l launcher.Launcher) (line string, fix bool) {
	if s.runsAsFixes(l) {
		return noKeyRunsAsText, true
	}
	return "", false
}

// brokenWhy is why launcher l stopped, with the fix in its kind's own words
// where it has some (launcher.ReasonFor).
func brokenWhy(s *Server, l launcher.Launcher) string {
	if kind, ok := s.Launch.kindFor(l.Kind); ok {
		return launcher.ReasonFor(kind, l.Broken)
	}
	return l.Broken
}

// startOutcomer is the store's read of what a launcher answered a start
// (store.DB has it): the cause a failed test shows.
type startOutcomer interface {
	StartOutcome(ctx context.Context, repo, startID string) (runID, detail string, ok bool, err error)
}

// launcherTestRow says how launcher id's latest test went, from starts (the
// repository's recent ones): "Testing…" while its run may still call back,
// "Connected" once a run called back, and for a test that failed or never
// called back the cause with the one fix (#2584). A launcher no test or
// call-in is known for says to press Test. The latest start that is a test
// or that called in counts.
func launcherTestRow(id string, starts []launcher.Start, now time.Time, detailOf func(startID string) string) (status, detail string, at time.Time) {
	var last *launcher.Start
	for i := range starts {
		st := &starts[i]
		if st.LauncherID != id || (st.Rule != testRule && st.CalledIn.IsZero()) {
			continue
		}
		if last == nil || st.At.After(last.At) {
			last = st
		}
	}
	switch {
	case last == nil:
		return statusNotTested, "Press Test to check that it reaches your agent.", time.Time{}
	case launcher.CheckingCode(*last, now):
		return statusTesting, "It called back at " + pastClock(last.CalledIn, now) + " and is opening the code. This page updates when it has.", last.At
	case !last.CalledIn.IsZero():
		return statusConnected, "It called back at " + pastClock(last.CalledIn, now) + ".", last.CalledIn
	case last.Result == launcher.ResultFailed || last.Result == launcher.ResultLimited:
		return statusTestFailed, testFailureText(detailOf(last.ID)), last.At
	case now.Sub(last.At) < launcher.CallInWindow:
		return statusTesting, "Mergepace started a test run at " + pastClock(last.At, now) + ". This page updates when it calls back.", last.At
	}
	return statusNoCallBack, "The test run started at " + pastClock(last.At, now) + " never called Mergepace. Fix: check that the routine's prompt is the line from this page, so its run calls start_info, then press Test.", last.At
}

// lastStartTimes is when each of repo's launchers last started an agent
// (#3049): its newest start that was sent, is pending or called in, of any
// age (LastStartsReader, one read for every launcher), or, where the store
// can't read older starts or the read fails, of recent alone. A launcher
// that never started one has none.
func (s *Server) lastStartTimes(ctx context.Context, repo string, recent []launcher.Start) map[string]time.Time {
	out := map[string]time.Time{}
	note := func(starts []launcher.Start) {
		for _, st := range starts {
			if st.CalledIn.IsZero() && st.Result != launcher.ResultSent && st.Result != launcher.ResultPending {
				continue // never reached an agent: nothing was started
			}
			if st.At.After(out[st.LauncherID]) {
				out[st.LauncherID] = st.At
			}
		}
	}
	if r, ok := s.Launch.Store.(LastStartsReader); ok {
		if starts, err := r.LastStarts(ctx, repo, "", 1); err == nil {
			note(starts)
		}
	}
	note(recent)
	return out
}

// withLastStart is a launcher's row (launcherTestRow's status, detail and
// time) with when it last started an agent, at (zero when it never did,
// #3049): a launcher that started agents but has no test in the window is
// Quiet with "Last start <time>" rather than "Not tested yet", and a
// Connected one says its last start before its call-back. Other rows are
// about a test, which is what to look at: they stay as they are.
func withLastStart(status, detail string, seen, at, now time.Time) (string, string, time.Time) {
	if at.IsZero() {
		return status, detail, seen
	}
	switch status {
	case statusNotTested:
		return statusQuiet, "Last start " + pastClock(at, now) + ".", at
	case statusConnected:
		return status, "Last start " + pastClock(at, now) + ". " + detail, seen
	}
	return status, detail, seen
}

// testFailureText is a failed test's cause and the one fix to make, from
// what the launcher answered.
func testFailureText(detail string) string {
	d := launcher.CleanReason(detail)
	low := strings.ToLower(d)
	fix := "Check its address and token under Change on this row, then press Test."
	switch {
	case strings.Contains(low, "token was refused"), strings.Contains(low, " 401"), strings.Contains(low, " 403"), strings.Contains(low, "signing secret"):
		fix = "Fix: the token is wrong or was regenerated. Paste the current one under Change on this row."
	case strings.Contains(low, " 404"):
		fix = "Fix: the address is wrong, or the routine's API trigger was deleted. Put the trigger's address under Change on this row, with its token, then press Test."
	}
	if d == "" {
		return fix
	}
	return strings.TrimSuffix(d, ".") + ". " + fix
}

// agentKey is the access key ID a pause of a holds: the key its latest call
// used, "" through the connector (it has none).
func agentKey(a agents.Agent) string {
	if a.Via == agents.ViaConnector {
		return ""
	}
	return a.KeyID
}

// agentLauncher is the launcher a pause of a pauses: its start's, "" when
// its latest call wasn't a run Mergepace started.
func agentLauncher(a agents.Agent, launchers map[string]string) string {
	if a.Via != agents.ViaStart {
		return ""
	}
	return launchers[a.Name]
}

// sharing is which agents seen share an access key or a launcher.
type sharing struct {
	byKey, byLauncher map[string][]string
	launchers         map[string]string
}

// shareOf groups seen by key and by launcher.
func shareOf(seen []agents.Agent, launchers map[string]string) sharing {
	sh := sharing{byKey: map[string][]string{}, byLauncher: map[string][]string{}, launchers: launchers}
	for _, a := range seen {
		if k := agentKey(a); k != "" {
			sh.byKey[k] = append(sh.byKey[k], a.Name)
		}
		if l := agentLauncher(a, launchers); l != "" {
			sh.byLauncher[l] = append(sh.byLauncher[l], a.Name)
		}
	}
	return sh
}

// others are the other agents pausing a also holds: byKey those on its key
// (paused at once), byLauncher those only its launcher starts (it starts no
// new runs of them), each once, sorted.
func (sh sharing) others(a agents.Agent) (byKey, byLauncher []string) {
	if k := agentKey(a); k != "" {
		for _, n := range sh.byKey[k] {
			if n != a.Name && !slices.Contains(byKey, n) {
				byKey = append(byKey, n)
			}
		}
	}
	if l := agentLauncher(a, sh.launchers); l != "" {
		for _, n := range sh.byLauncher[l] {
			if n != a.Name && !slices.Contains(byKey, n) && !slices.Contains(byLauncher, n) {
				byLauncher = append(byLauncher, n)
			}
		}
	}
	sort.Strings(byKey)
	sort.Strings(byLauncher)
	return byKey, byLauncher
}

// namesShown is how many names namesText lists before "and N more".
const namesShown = 5

// namesText is names joined with ", ", the first namesShown, then "and N
// more".
func namesText(names []string) string {
	if len(names) <= namesShown {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:namesShown], ", ") + fmt.Sprintf(" and %d more", len(names)-namesShown)
}

// launchersFor is, for repo, its launchers by ID (found false when there
// is none, or they can't be read). It reads them once, and only when
// asked.
func (s *Server) launchersFor(ctx context.Context, repo string) func(id string) (launcher.Launcher, bool) {
	var (
		read bool
		all  []launcher.Launcher
	)
	return func(id string) (launcher.Launcher, bool) {
		if s.Launch.Store == nil || id == "" {
			return launcher.Launcher{}, false
		}
		if !read {
			read = true
			if ls, err := s.Launch.Store.RepoLaunchers(ctx, repo); err == nil {
				all = sizedLaunchers(ctx, s.Launch.Store, s.Log, repo, ls)
			}
		}
		for _, l := range all {
			if l.ID == id {
				return l, true
			}
		}
		return launcher.Launcher{}, false
	}
}

// sizedLaunchers is ls with each connection nobody picked a size for
// given the size read from its runs (tierread.Read, #1362), as the
// dispatcher gets them, so Team names the size its tasks go by. When the
// sizes can't be read, ls as it is: those count as standard there too.
// They are read from st when it is a tiersReader; a failure goes to log.
func sizedLaunchers(ctx context.Context, st LauncherStore, log *slog.Logger, repo string, ls []launcher.Launcher) []launcher.Launcher {
	reader, _ := st.(tiersReader)
	out, err := tierread.Read(ctx, reader, ls)
	if err != nil {
		log.Warn("team: couldn't read the connection sizes read from usage reports; those show as standard", "repo", repo, "err", err)
	}
	return out
}

// stillRuns is what still runs once launcher l is paused: its kind's words
// (launcher.StillRunner), "" when it has none.
func (s *Server) stillRuns(l launcher.Launcher) string {
	if k, ok := s.Launch.kindFor(l.Kind); ok {
		if sr, ok := k.(launcher.StillRunner); ok {
			return sr.StillRuns()
		}
	}
	return ""
}

// viaWords is how a connects, for its detail line: "Through the connector",
// "With an access key", "Started by Mergepace" ("" when unknown). For a run
// whose launcher is known (from), the launcher's kind leads, as its
// kind says how it runs ("Claude Code, cloud · started by Mergepace",
// kindWords); a waiting worker's run (`mergepace work`) is "Terminal".
func (s *Server) viaWords(a agents.Agent, from *launcher.Launcher) string {
	switch a.Via {
	case agents.ViaConnector:
		if route.HandGuided(a.Name) {
			// A person's own chat working by hand (#5719).
			return "Hand-guided · through the connector"
		}
		return "Through the connector"
	case agents.ViaKey:
		return "With an access key"
	case agents.ViaStart:
		if from != nil {
			if from.Kind == launcher.KindWorker {
				return "Terminal"
			}
			if words := s.kindWords(from.Kind); words != "" {
				return words + " · started by Mergepace"
			}
		}
		return "Started by Mergepace"
	}
	return ""
}

// kindWords is how a launcher kind's agents run, in a few words for
// people: its short text (launcher.HowItRunner), else its integration.Spec's
// Title; "" when the kind isn't known or has neither.
func (s *Server) kindWords(kind string) string {
	k, ok := s.Launch.kindFor(kind)
	if !ok {
		return ""
	}
	if hr, ok := k.(launcher.HowItRunner); ok {
		if w := hr.HowItRuns(); w != "" {
			return w
		}
	}
	return s.kindTitle(kind)
}

// kindTitle is a launcher kind's name for people (its integration.Spec's
// Title), "" when the kind isn't known or has none.
func (s *Server) kindTitle(kind string) string {
	k, ok := s.Launch.kindFor(kind)
	if !ok {
		return ""
	}
	sp, ok := k.(interface{ Spec() integration.Spec })
	if !ok {
		return ""
	}
	return sp.Spec().Title
}

// skillsTold says whether a launcher kind starts agents Mergepace doesn't
// run, so their skills are told in answers and not put in place (its
// Spec's PutsSkills is false). False for a kind that isn't known.
func (s *Server) skillsTold(kind string) bool {
	k, ok := s.Launch.kindFor(kind)
	if !ok {
		return false
	}
	sp, ok := k.(interface{ Spec() integration.Spec })
	return ok && !sp.Spec().PutsSkills
}

// neverTakesTasks says whether an agent that approves "never takes tasks":
// from the launcher that started it when known (from: it serves no builder
// role), else from the events kept (no claim among them, claimed false).
// A claim among the events always says it takes some.
func neverTakesTasks(claimed bool, from *launcher.Launcher) bool {
	if claimed {
		return false
	}
	return from == nil || !from.ServesRole(launcher.RoleBuilder)
}

// joinDetail joins a detail line's parts with " · ", leaving out empty ones.
func joinDetail(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, " · ")
}

// minutesIn is a duration in whole minutes, or hours and minutes from an
// hour: "20 min", "1 h", "2 h 5 min" (#47).
func minutesIn(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Hour {
		return strconv.Itoa(int(d/time.Minute)) + " min"
	}
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	if m == 0 {
		return strconv.Itoa(h) + " h"
	}
	return strconv.Itoa(h) + " h " + strconv.Itoa(m) + " min"
}

// keyEndsText is "Key ends in N days" (N at least 1; "Key ends in 1 day").
func keyEndsText(left time.Duration) string {
	n := int((left + 24*time.Hour - 1) / (24 * time.Hour))
	if n <= 1 {
		return statusKeyEnds + " 1 day"
	}
	return statusKeyEnds + " " + strconv.Itoa(n) + " days"
}
