package notify

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/faults"
	"github.com/mergepace/mergepace/internal/wording"
)

// Draft is a notification before it has a person: what happened and who it
// is for.
type Draft struct {
	Item
	To Audience
	// Ends: the pull request merged or closed, so its follows end once
	// this is delivered.
	Ends bool
	// Happened is when the change happened (the event's time). People who
	// started following, or first opened the repository, after it don't
	// get it: it is older than their interest. Zero for something that is
	// still true now (a Stuck now item), which anyone following gets.
	Happened time.Time
	// By is the login of the person who made the change the draft is
	// about. When they are the only admin to tell, it's kept as they saved
	// it and not put to them again (they saw its "Looser:" lines when they
	// saved it); any other admin is still told. Empty for anything else.
	By string
}

// Links makes a draft's link: the pull request's page on the code host,
// and the repository's page on Mergepace. Either may be nil (no link).
type Links struct {
	PR   func(repo string, pr int) string
	Repo func(repo string) string
}

func (l Links) pr(repo string, pr int) string {
	if l.PR == nil {
		return ""
	}
	return l.PR(repo, pr)
}

func (l Links) repo(repo string) string {
	if l.Repo == nil {
		return ""
	}
	return l.Repo(repo)
}

// FromEvent is what event e means as a notification, if anything. head is
// the pull request's head commit when e was recorded ("" when unknown), so
// failing tests count once per head however many runs fail.
//
// On a followed pull request: merged, closed, changes asked, tests failed.
// Alerts: tests failing on main, everything paused, a launcher Mergepace
// stopped using, CI not starting, an agent's account merging in Hand out
// work. Other events aren't notifications.
func FromEvent(e events.Event, head string, l Links) (Draft, bool) {
	d := Draft{Item: Item{Repo: e.Repo, PR: e.PR}, Happened: e.At}
	ref := fmt.Sprintf("#%d", e.PR)
	switch e.Kind {
	case events.PRMerged, events.PRClosed:
		if e.PR <= 0 {
			return Draft{}, false
		}
		d.Kind, d.Text, d.Key = KindMerged, ref+" in "+e.Repo+" was merged.", fmt.Sprintf("%s:%d", KindMerged, e.PR)
		if e.Kind == events.PRClosed {
			d.Kind, d.Text, d.Key = KindClosed, ref+" in "+e.Repo+" was closed without merging.", fmt.Sprintf("%s:%d", KindClosed, e.PR)
		}
		d.Ends = true
		d.Link = l.pr(e.Repo, e.PR)
	case events.Review:
		verdict, commit, _ := strings.Cut(e.Detail, " ")
		if e.PR <= 0 || verdict != "changes_asked" {
			return Draft{}, false
		}
		d.Kind, d.Link = KindChangesAsked, l.pr(e.Repo, e.PR)
		d.Text = "Changes were asked on " + ref + " in " + e.Repo + "."
		if who := CleanText(e.Agent, 60); who != "" {
			d.Text = fit(who+" asked for changes on "+ref+" in "+e.Repo+".", d.Text)
		}
		d.Key = fmt.Sprintf("%s:%d:%s:%s", KindChangesAsked, e.PR, strings.ToLower(e.Agent), cmpOr(commit, e.At.UTC().Format(time.RFC3339)))
	case events.CIFailed:
		if e.PR <= 0 {
			return Draft{}, false
		}
		d.Kind, d.Link = KindCIRed, l.pr(e.Repo, e.PR)
		d.Text = "Tests failed on " + ref + " in " + e.Repo + "."
		d.Key = fmt.Sprintf("%s:%d:%s", KindCIRed, e.PR, cmpOr(head, e.At.UTC().Format(time.RFC3339)))
	case events.MainRed:
		d.To, d.Kind, d.PR, d.Link = Writers, KindMainRed, 0, l.repo(e.Repo)
		d.Text = fit("Tests are failing on main in "+e.Repo+". Nothing merges until they pass.", "Tests are failing on main in "+e.Repo+".")
		d.Key = KindMainRed + ":" + cmpOr(e.Detail, e.At.UTC().Format(time.RFC3339))
	case events.PausedEverything:
		d.To, d.Kind, d.PR, d.Link = Writers, KindPaused, 0, l.repo(e.Repo)
		d.Text = "Everything is paused in " + e.Repo + "."
		if who := CleanText(e.Agent, 60); who != "" {
			d.Text = fit(who+" paused everything in "+e.Repo+".", d.Text)
		}
		d.Key = KindPaused + ":" + e.At.UTC().Format(time.RFC3339Nano)
	case events.LauncherBroken:
		d.To, d.Kind, d.PR, d.Link = Writers, KindLauncherBroken, 0, l.repo(e.Repo)
		d.Text = "Mergepace stopped starting agents in " + e.Repo + "."
		which, _ := launcherOf(e.Detail)
		if which != "" {
			// Named by its roles (never its ID, kind or host), so launchers
			// that stop together are told apart, and linked to the Agents
			// page, which shows it (#1883).
			// The reason is on the page this links to: a notification
			// is one short sentence.
			d.Text = fit("Mergepace can't start the "+launcherRoles(which)+" in "+e.Repo+".", d.Text)
		}
		if d.Link != "" {
			d.Link += "/agents"
			if id := launcherID(which); id != "" {
				d.Link += "?open=connections#launcher-" + id // that launcher's row
			}
		}
		d.Key = KindLauncherBroken + ":" + strings.ToLower(cmp.Or(e.Launcher, launcherID(which), e.Agent)) + ":" + e.At.UTC().Format(time.RFC3339Nano)
	case events.LauncherFixed:
		d.To, d.Kind, d.PR, d.Link = Writers, KindLauncherFixed, 0, l.repo(e.Repo)
		which, _ := launcherOf(e.Detail)
		d.Text = "Agents start again in " + e.Repo + "."
		if which != "" {
			d.Text = fit("The "+launcherRoles(which)+" works again in "+e.Repo+".", d.Text)
		}
		if d.Link != "" {
			d.Link += "/agents"
		}
		d.Key = KindLauncherFixed + ":" + strings.ToLower(cmp.Or(e.Launcher, launcherID(which), e.Agent)) + ":" + e.At.UTC().Format(time.RFC3339Nano)
	case events.MainGreen, events.MainFixed:
		// main_fixed: the fix-main flow saw main pass again. It reads the same
		// as main_green, so it ends the "failing" line even when no main_green
		// was recorded (#2926). Its key is its own: the caller gives it only
		// when no main_green came with it (MainFixedAlone).
		d.To, d.Kind, d.PR, d.Link = Writers, KindMainGreen, 0, l.repo(e.Repo)
		d.Text = "Tests pass again on main in " + e.Repo + "."
		d.Key = KindMainGreen + ":" + cmpOr(e.Detail, e.At.UTC().Format(time.RFC3339))
		if e.Kind == events.MainFixed {
			d.Key = KindMainGreen + ":fixed:" + e.At.UTC().Format(time.RFC3339Nano)
		}
	case events.CIHoldStarted:
		d.To, d.Kind, d.PR, d.Link = Writers, KindCINotStarted, 0, l.repo(e.Repo)
		d.Text = "Tests aren't starting in " + e.Repo + ", so new work waits."
		d.Key = KindCINotStarted + ":" + cmpOr(e.Detail, e.At.UTC().Format(time.RFC3339))
	case events.AgentMergedInHandOut:
		if e.PR <= 0 {
			return Draft{}, false
		}
		// An alert for writers, linking to the pull request: people merge
		// in this mode, so an agent merging is news to all of them.
		d.To, d.Kind, d.Link = Writers, KindAgentMerged, l.pr(e.Repo, e.PR)
		d.Text = fmt.Sprintf("An agent merged %s in %s, but only people should merge there.", ref, e.Repo)
		d.Key = fmt.Sprintf("%s:%d", KindAgentMerged, e.PR)
	case events.AutoReverted:
		revert, err := strconv.Atoi(e.Detail)
		if e.PR <= 0 || err != nil || revert <= 0 {
			return Draft{}, false
		}
		// News for writers, linking to the revert: it goes through the
		// merge rules like any change, so someone may need to look at it.
		d.To, d.Kind, d.Link = Writers, KindAutoReverted, l.pr(e.Repo, revert)
		d.Text = fmt.Sprintf("Mergepace undid %s in %s because it broke main.", ref, e.Repo)
		d.Key = fmt.Sprintf("%s:%d", KindAutoReverted, e.PR)
	default:
		return Draft{}, false
	}
	return d, true
}

// KindAutoReverted: Mergepace undid a merge it made because main's tests
// failed on it (merge.auto_revert, #5307). News for writers: the revert
// is open and goes through the merge rules like any change.
const KindAutoReverted = "auto_reverted"

// MainFixedAlone says the main_fixed event at evs[i] (evs newest first) is
// the only record that main passes again: no main_green was recorded between
// the newest main_red before it and the next main_red after that one, so
// FromEvent's line for it isn't a repeat. A main_green from a later break
// doesn't count.
func MainFixedAlone(evs []events.Event, i int) bool {
	at := evs[i].At
	var red time.Time
	for _, e := range evs {
		if e.Kind == events.MainRed && !e.At.After(at) && e.At.After(red) {
			red = e.At
		}
	}
	var next time.Time // the next main_red after red: zero when none
	for _, e := range evs {
		if e.Kind == events.MainRed && e.At.After(red) && (next.IsZero() || e.At.Before(next)) {
			next = e.At
		}
	}
	for _, e := range evs {
		if e.Kind == events.MainGreen && !e.At.Before(red) && (next.IsZero() || e.At.Before(next)) {
			return false
		}
	}
	return true
}

// maxLauncherWhy bounds why a launcher stopped in its notification.
const maxLauncherWhy = 320

// launcherOf reads a launcher_broken event's Detail, "<launcher> (<kind>
// <roles>, <host>): <why>": the launcher as the event names it and why it
// stopped, each cleaned and bounded; both "" when Detail names none (an
// event from before launchers were named).
func launcherOf(detail string) (which, why string) {
	which, why, _ = strings.Cut(detail, ": ")
	// Bounded: Detail is saved text. why fits a refusal's reason with its
	// fix whole (launcher.RefusedReason, #2447).
	which, why = CleanText(which, 120), CleanText(why, maxLauncherWhy)
	if which == "" {
		return "", ""
	}
	return which, why
}

// launcherRoles says which agents a launcher starts, in plain words, from
// launcherOf's launcher ("l-1a2b (claude_code_task builder+reviewer,
// api.example.com)": "builder and reviewer"). It never gives the ID, kind
// or host; "agents" when no role is named.
func launcherRoles(which string) string {
	_, in, _ := strings.Cut(which, "(")
	in, _, _ = strings.Cut(in, ",")
	_, roles, _ := strings.Cut(in, " ")
	roles = strings.TrimSpace(strings.ReplaceAll(roles, "+", " and "))
	if roles == "" {
		return "agents"
	}
	return roles + " agent"
}

// launcherID is the ID at the start of launcherOf's launcher ("l-1a2b (…)"),
// for an event recorded before events.Event.Launcher was kept.
func launcherID(which string) string {
	id, _, _ := strings.Cut(which, " ")
	return id
}

// Stuck is a Stuck now item (internal/stuck's Item, by its fields: this
// package is below stuck's callers).
type Stuck struct {
	Kind, Ref, Why string
	Since          time.Time
	// NoRunner and OtherApp are stuck.Item's: CI that got no runner, and
	// the other apps whose checks are all that failed.
	NoRunner bool
	OtherApp string
}

// FromStuck is a Stuck now item about one pull request (its Ref "PR #N")
// as a notification for that pull request's followers; other items aren't.
// The item counts once per kind and start, so it isn't repeated while it
// stays stuck. It is still stuck now, so someone who follows the pull
// request after it got stuck is told too (the draft has no Happened).
func FromStuck(repo string, it Stuck, l Links) (Draft, bool) {
	var pr int
	if _, err := fmt.Sscanf(it.Ref, "PR #%d", &pr); err != nil || pr <= 0 || it.Ref != fmt.Sprintf("PR #%d", pr) {
		return Draft{}, false
	}
	d := Draft{Item: Item{Repo: repo, PR: pr, Kind: KindStuck, Link: l.pr(repo, pr)}}
	switch {
	case it.NoRunner:
		// Not the code: nothing was tested, and no builder comes.
		d.Kind = KindCINotRun
		d.Text = fmt.Sprintf("Tests didn't run on #%d in %s: no machine picked them up.", pr, repo)
		d.Key = fmt.Sprintf("%s:%d:%d", KindCINotRun, pr, it.Since.Unix())
		return d, true
	case it.OtherApp != "":
		// Not the repository's own CI and not required: no builder
		// comes, a person must look.
		d.Kind = KindOtherCheckFailed
		d.Text = fit(fmt.Sprintf("A check from %s failed on #%d in %s. Mergepace can't fix it.", CleanText(it.OtherApp, 30), pr, repo),
			fmt.Sprintf("A check from another app failed on #%d in %s.", pr, repo))
		d.Key = fmt.Sprintf("%s:%d:%d", KindOtherCheckFailed, pr, it.Since.Unix())
		return d, true
	}
	d.Text = withTail(fmt.Sprintf("#%d is stuck in %s: ", pr, repo), CleanText(it.Why, 300), fmt.Sprintf("#%d is stuck in %s. Open it to see why.", pr, repo))
	d.Key = fmt.Sprintf("%s:%d:%s:%d", KindStuck, pr, it.Kind, it.Since.Unix())
	return d, true
}

// Recipients finds who a notification goes to: a pull request's followers,
// or a repository alert's Viewers seen within SeenFor. Access checks each
// one's access now (the access they had when they followed or looked may be
// gone), failing closed: an error leaves them out. Without Access, a
// follower counts with read access (they could see the repository when
// they followed) and a viewer with the access they had when they looked.
type Recipients struct {
	Access func(ctx context.Context, v Viewer) (string, error)
	// Most bounds the people one notification goes to (200 when unset).
	Most int
	// Away is a repository's away mode now (settings.Away): while it is
	// on, a draft AwayKeeps doesn't keep is held, not delivered. Nil:
	// never away.
	Away func(repo string) Away
}

// Deliver gives d to the people it is for, at now, and ends the pull
// request's follows when d says so. It says how many notifications were
// new. Each notification is dated now, when it is delivered, not when the
// thing happened (a Stuck now item may have started hours ago): so it
// counts as new, the bell counts it and the digest sends it. The time it
// happened stays in its Key. A change that happened before someone
// followed the pull request, or before they first opened the repository
// (d.Happened), isn't given to them: it isn't news of what they follow.
// While the repository is in away mode (r.Away), a draft AwayKeeps doesn't
// keep is given to nobody (the follows a merge or close ends still end).
func Deliver(ctx context.Context, st Store, d Draft, r Recipients, now time.Time) (int, error) {
	d.At = now
	if r.Away != nil && !AwayKeeps(d.Kind, r.Away(d.Repo)) {
		if d.Ends && d.PR > 0 {
			return 0, st.EndFollows(ctx, d.Repo, d.PR)
		}
		return 0, nil
	}
	most := r.Most
	if most <= 0 {
		most = 200
	}
	// before says the person's interest started after d happened.
	before := func(start time.Time) bool { return !d.Happened.IsZero() && start.After(d.Happened) }
	access := func(v Viewer) (string, bool) {
		if r.Access == nil {
			return v.Access, true
		}
		a, err := r.Access(ctx, v)
		return a, err == nil
	}
	var to []int64
	var logins []string
	switch d.To {
	case Followers:
		fs, err := st.Followers(ctx, d.Repo, d.PR, now)
		if err != nil {
			return 0, err
		}
		for _, f := range fs {
			if len(to) >= most {
				break
			}
			if before(f.Since) {
				continue
			}
			if a, ok := access(Viewer{Person: f.Person, Login: f.Login, Repo: f.Repo, Access: "read", Seen: f.Since}); ok && Reads(a) {
				to = append(to, f.Person)
			}
		}
	case Writers, Admins:
		vs, err := st.Viewers(ctx, d.Repo, now.Add(-SeenFor))
		if err != nil {
			return 0, err
		}
		for _, v := range vs {
			if len(to) >= most {
				break
			}
			if before(cmpOrTime(v.First, v.Seen)) {
				continue
			}
			a, ok := access(v)
			if ok && ((d.To == Writers && Writes(a)) || (d.To == Admins && a == "admin")) {
				to = append(to, v.Person)
				logins = append(logins, v.Login)
			}
		}
		// The only admin made the change: nothing to confirm to themselves.
		if d.To == Admins && d.By != "" && len(to) == 1 && strings.EqualFold(logins[0], d.By) {
			to = nil
		}
	}
	items := make([]Item, 0, len(to))
	for _, p := range to {
		if p == 0 {
			continue
		}
		it := d.Item
		it.Person = p
		items = append(items, it)
	}
	n := 0
	if len(items) > 0 {
		var err error
		if n, err = st.AddItems(ctx, items); err != nil {
			return 0, err
		}
	}
	if d.Ends && d.PR > 0 {
		if err := st.EndFollows(ctx, d.Repo, d.PR); err != nil {
			return n, err
		}
	}
	return n, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func cmpOrTime(a, b time.Time) time.Time {
	if !a.IsZero() {
		return a
	}
	return b
}

// RaiseBudgetHint ends the text of a used-up start budget: where to raise
// it (the Today banner leaves it out where it offers "Raise the
// limit" itself).
const RaiseBudgetHint = " To allow more, raise “Agent starts a day” on Agents › How much."

// LimitHeldAfter is how long another limit must hold waiting work before
// its admins are told (launch design, part 3, "Limits that hold work
// back").
const LimitHeldAfter = 30 * time.Minute

// The dispatcher's hold codes FromHeld reads (dispatch.HoldBudget,
// dispatch.HeldBudgetNear, dispatch.HoldReviewParallel,
// dispatch.HeldMostAgents, dispatch.HoldHourlyLimit,
// dispatch.HoldCodeHostLimit), by value: this
// package is below the dispatcher's callers.
const (
	heldBudget         = "budget"
	heldBudgetNear     = "budget_near"
	heldReviewParallel = "review_parallel"
	heldMostAgents     = "most_agents"
	heldHourlyLimit    = "hourly_limit"
	heldCodeHostLimit  = "code_host_limit"
)

// Held is one reason the dispatcher held work back in its last run
// (dispatch.HeldReason, by its fields), since when it has held in a row.
type Held struct {
	Code, Role, Why string
	Since           time.Time
	// Used and Limit are the start budget's numbers (budget codes only)
	// and Resets when the hold ends by itself: the next start the budget
	// allows, or the code host's limit's reset (zero when unknown).
	Used, Limit int
	Resets      time.Time
	// Host is the code host's name, its adapter's title ("" when unknown).
	Host string
}

// FromHeld is a reason the dispatcher held work back as an alert for the
// repository's admins, if it is one (launch design, part 3, "Limits that
// hold work back"):
//   - most of the start budget (agent starts a day) is used, or all of it: once a day per
//     repository each (the day, in UTC, is in the key);
//   - the "Reviewers at once" or "Most agents at once" setting, a launcher's hourly limit or the
//     code host's limit has held a start of waiting work for
//     LimitHeldAfter: once per hold, so a new one comes only after it ended
//     and held again.
//
// Holds a person chose (a pause, Watch only) and those another alert
// already gives (CI not starting, main broken, no working launcher) aren't
// alerts here. The text is the dispatcher's own words and numbers.
func FromHeld(repo string, h Held, now time.Time, l Links) (Draft, bool) {
	d := Draft{To: Admins, Item: Item{Repo: repo, Link: l.repo(repo)}}
	// The limits have one home (#3135): these alerts open it.
	if d.Link != "" {
		d.Link += "/agents?open=atonce"
	}
	if (h.Code == heldBudgetNear || h.Code == heldBudget) && d.Link != "" {
		d.Link = l.repo(repo) + "/agents?open=z_starts"
	}
	day := now.UTC().Format("2006-01-02")
	switch h.Code {
	case heldBudgetNear:
		if h.Limit <= 0 || h.Used <= 0 {
			return Draft{}, false
		}
		d.Kind, d.Key = KindBudgetNear, KindBudgetNear+":"+day
		d.Text = fmt.Sprintf("%d of the %d agent starts a day in %s are used.", h.Used, h.Limit, repo)
	case heldBudget:
		d.Kind, d.Key = KindBudgetUsedUp, KindBudgetUsedUp+":"+day
		d.Text = fmt.Sprintf("The agent starts a day in %s are used up", repo)
		if h.Limit > 0 {
			d.Text = fmt.Sprintf("All %d agent starts a day in %s are used up", h.Limit, repo)
		}
		if !h.Resets.IsZero() && h.Resets.After(now) {
			d.Text += " until " + resetOn(h.Resets)
		}
		d.Text += "."
	case heldReviewParallel, heldMostAgents, heldHourlyLimit, heldCodeHostLimit:
		// Only a hold about a start of waiting work (it names its role);
		// the dispatcher's "no launcher is working" before reading any
		// work has none.
		if h.Role == "" || h.Since.IsZero() || now.Sub(h.Since) < LimitHeldAfter {
			return Draft{}, false
		}
		d.Kind = KindLimitHeld
		d.Key = fmt.Sprintf("%s:%s:%s:%d", KindLimitHeld, h.Code, h.Role, h.Since.Unix())
		d.Text = fmt.Sprintf("Work in %s has waited %s: %s", repo, waited(now.Sub(h.Since)), CleanText(h.Why, 300))
		if h.Code == heldCodeHostLimit && h.Resets.After(now) {
			d.Text += " Resets " + resetOn(h.Resets) + "."
		}
	default:
		return Draft{}, false
	}
	return d, true
}

// FromHeldNotice is FromHeld as a notification: the same alert and key, in
// one sentence of at most 90 characters with the repository's name. What
// holds and what to do is on the page its button opens, which keeps FromHeld's
// longer words (the Overview's banners and the status issue use them).
func FromHeldNotice(repo string, h Held, now time.Time, l Links) (Draft, bool) {
	d, ok := FromHeld(repo, h, now, l)
	if !ok {
		return d, false
	}
	switch d.Kind {
	case KindBudgetNear:
		d.Text = fmt.Sprintf("%s used %d of its %d agent starts a day.", repo, h.Used, h.Limit)
	case KindBudgetUsedUp:
		d.Text = repo + " used all its agent starts of the last 24 hours."
		if h.Limit > 0 {
			d.Text = fmt.Sprintf("%s used all %d agent starts of the last 24 hours.", repo, h.Limit)
		}
		if !h.Resets.IsZero() && h.Resets.After(now) {
			d.Text = fit(d.Text+" More from "+resetOn(h.Resets)+".", d.Text)
		}
	case KindLimitHeld:
		d.Text = fmt.Sprintf("Work in %s has waited %s because a limit is reached.", repo, waited(now.Sub(h.Since)))
		if h.Code == heldCodeHostLimit && h.Resets.After(now) {
			limit := "an API limit"
			if h.Host != "" {
				limit = h.Host + "'s limit"
			}
			d.Text = fit(fmt.Sprintf("Work in %s waits for %s. It resets %s.", repo, limit, resetOn(h.Resets)), d.Text)
		}
	}
	return d, true
}

// ResetAt says when a hold that ends by itself ends (wording.ResetAt),
// kept here for the dispatcher and the notifications.
func ResetAt(until, now time.Time) string { return wording.ResetAt(until, now) }

// resetOn is until in UTC with its day, "2 Jan 15:04 UTC", always: a
// notification is kept and read later, so a time alone ("15:04 UTC",
// ResetAt's on the same day) would name the wrong day once read the next
// day and shown in the viewer's zone (#3332).
func resetOn(until time.Time) string { return until.UTC().Format("2 Jan 15:04 UTC") }

// waited is how long, in plain words: minutes under two hours, then hours.
func waited(d time.Duration) string {
	if d < 2*time.Hour {
		return fmt.Sprintf("%d min", int(d/time.Minute))
	}
	return fmt.Sprintf("%d h", int(d/time.Hour))
}

// SuggestionApplied is the notice for repo's admins that Mergepace applied
// an auto suggestion (stats design, "Suggestions that act", kind 2):
// "Mergepace [did] because [because]." with Undo on the Report's line for
// it (the link). did and because are Mergepace's own words and numbers
// ("added internal/web/server.go to “One pull request at a time”", "Most
// pull requests at once: 4"). rule and target say which change it was, and
// at when it was made: they make its key, so one applied row gives one
// notice per person, from any server copy or a second delivery.
func SuggestionApplied(repo, rule, target, did, because string, at time.Time, l Links) (Draft, bool) {
	did, because = CleanText(did, 200), CleanText(because, 300)
	if repo == "" || rule == "" || target == "" || did == "" || at.IsZero() {
		return Draft{}, false
	}
	d := Draft{To: Admins, Happened: at, Item: Item{Repo: repo, Kind: KindSuggestionApplied, Link: l.repo(repo)}}
	if d.Link != "" {
		d.Link = strings.TrimRight(d.Link, "/") + "/report?open=rp6#applied"
	}
	d.Text = "Mergepace made a change in " + repo + ". See it on the Report."
	if full := "Mergepace " + did + " in " + repo + "."; because == "" {
		d.Text = fit(full, d.Text)
	} else {
		d.Text = fit(strings.TrimSuffix(full, ".")+" because "+because+".", fit(full, d.Text))
	}
	d.Key = fmt.Sprintf("%s:%s:%s:%s:%d", KindSuggestionApplied, strings.ToLower(repo), rule, target, at.UnixNano())
	return d, true
}

// maxText is the longest a notification's sentence may be, the repository's
// name included (design, "Notification").
const maxText = 90

// fit is full when it fits a notification, else short: the same news with
// less in it. short always fits, because it is made of Mergepace's own words
// and the repository's name.
func fit(full, short string) string {
	if utf8.RuneCountInString(full) <= maxText {
		return full
	}
	return short
}

// withTail is prefix and tail when they fit a notification, else prefix and
// as much of tail as fits when that is a useful part of it (at least 20
// characters), else short.
func withTail(prefix, tail, short string) string {
	room := maxText - utf8.RuneCountInString(prefix)
	switch {
	case utf8.RuneCountInString(tail) <= room:
		return prefix + tail
	case room >= 20:
		return prefix + wording.Shorten(tail, room-1)
	}
	return short
}

// KindOperatorCase: a new operator case needs a person (docs/design/operator,
// "What becomes a case"). It goes only to the server's operators, names no
// repository, and carries numbers and Mergepace's own words only.
const KindOperatorCase = "operator_case"

// OperatorCaseDrafts are the notifications for cases that just opened (ids),
// one per case. inMinute is how many cases opened in the last minute,
// those in ids included: from faults.Together on, they make one
// "N new cases need you" for that minute, so a burst never fills the list.
// base is Mergepace's address ("" for a link with no address). Repeating a
// call gives the same keys, so a person gets each once.
func OperatorCaseDrafts(ids []int64, inMinute int, now time.Time, base string) []Draft {
	base = strings.TrimSuffix(base, "/")
	if faults.OneForAll(inMinute) {
		minute := now.UTC().Truncate(time.Minute).Format("200601021504")
		return []Draft{{Item: Item{
			Kind: KindOperatorCase, Text: strconv.Itoa(inMinute) + " new cases need you.",
			Link: base + "/admin", Key: "operator_cases:" + minute,
		}}}
	}
	out := make([]Draft, 0, len(ids))
	for _, id := range ids {
		n := strconv.FormatInt(id, 10)
		out = append(out, Draft{Item: Item{
			Kind: KindOperatorCase, Text: "A new case needs you.",
			Link: base + "/admin/case/" + n, Key: "operator_case:" + n,
		}})
	}
	return out
}

// NewOrgsFullDraft is the operators' notification that today's cap new
// organizations (new_orgs_per_day) are in, so the next one is turned away:
// one a day, whichever server copy sees it first. It opens the list of
// workspaces, and names none.
func NewOrgsFullDraft(cap int, now time.Time, base string) Draft {
	return Draft{Item: Item{
		Kind: KindOperatorCase, Text: fmt.Sprintf("Today's %d new workspaces are in. Anyone else is turned away until tomorrow.", cap),
		Link: strings.TrimSuffix(base, "/") + OperatorOrgsPath, Key: "new_orgs_full:" + now.UTC().Format("20060102"),
	}}
}

// OperatorOrgsPath is the operators' list of workspaces, which
// NewOrgsFullDraft opens.
const OperatorOrgsPath = "/admin/workspaces"

// KindReportAnswer: Mergepace's team answered someone's report
// (docs/design/operator, "Report a problem"). It goes only to the report's
// sender, names the team and never who in it wrote, quotes nothing, and
// names no repository.
const KindReportAnswer = "report_answer"

// ReportAnswerDraft is the notification the sender of the report on case
// caseID gets for the team's message msg: one per message, so a second
// server copy delivering it adds nothing. It opens their report. base is
// Mergepace's address ("" for a link with no address).
func ReportAnswerDraft(caseID, msg int64, base string) Draft {
	return reportDraft(KindReportAnswer, "Mergepace's team answered your report.", base, "/support/", caseID, "report_answer:", msg)
}

// reportDraft is a notification about message msg on the report on case
// caseID: its link is base and path, then the case's ID; its key key, then
// msg's ID.
func reportDraft(kind, text, base, path string, caseID int64, key string, msg int64) Draft {
	return Draft{Item: Item{Kind: kind, Text: text,
		Link: strings.TrimSuffix(base, "/") + path + strconv.FormatInt(caseID, 10),
		Key:  key + strconv.FormatInt(msg, 10)}}
}

// ReportMessageDraft is the operators' notification that the sender of the
// report on case caseID wrote message msg: the case needs a person again.
// One per message, so each message tells them once, however many server
// copies deliver it. It quotes nothing of the message.
func ReportMessageDraft(caseID, msg int64, base string) Draft {
	return reportDraft(KindOperatorCase, "Someone answered on their report: it needs you.", base, "/admin/case/", caseID, "operator_report_message:", msg)
}

// DeliverToOperators gives d to each of people (the operators who have
// signed in, or a report's sender for ReportAnswerDraft), dated now, at most most of them (200 when 0). A person's
// notification is kept once per key, so a second server copy telling the
// same case adds nothing. It says how many were new.
func DeliverToOperators(ctx context.Context, st Store, d Draft, people []int64, most int, now time.Time) (int, error) {
	if most <= 0 {
		most = 200
	}
	d.At = now
	d.Repo = ""
	items := make([]Item, 0, len(people))
	for _, p := range people {
		if p == 0 || len(items) >= most {
			continue
		}
		it := d.Item
		it.Person = p
		items = append(items, it)
	}
	if len(items) == 0 {
		return 0, nil
	}
	return st.AddItems(ctx, items)
}
