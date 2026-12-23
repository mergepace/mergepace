package github

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/par"
	"net/http"
	"net/url"
	"slices"
)

// Check states.
const (
	ChecksPassing = "passing"
	ChecksFailing = "failing"
	ChecksPending = "pending"
	ChecksNone    = "none"
	// ChecksStopped: nothing failed, but a check was cancelled, went stale
	// or waits for a person (action_required), and no green commit status
	// of its name was made after it (a status counts like a check run of
	// its name). It needs running again, not fixing. Like every state but
	// passing, it never counts as green.
	ChecksStopped = "stopped"
)

// CommitChecks sums up the checks and statuses on a commit, leaving out
// check runs named skip (Mergepace's own; "" leaves nothing out) made by
// the GitHub App skipApp. With skipApp 0 (the app isn't known) every run
// named skip is left out: Mergepace's own check must never count as CI
// (#870), so that name is reserved for it (docs/merge-rules.md, #910).
// Failing wins over pending, pending over stopped. A conclusion it doesn't
// know counts as failing.
func (c *Client) CommitChecks(ctx context.Context, owner, name, sha, skip string, skipApp int64) (string, error) {
	ci, err := c.CommitCI(ctx, owner, name, sha, skip, skipApp)
	return ci.State, err
}

// CI is what the checks on a commit say.
type CI struct {
	// State sums them up (ChecksPassing …), as CommitChecks says.
	State string
	// QueuedSince is when the oldest check run that hasn't started yet
	// (queued or requested: no runner has taken it) was created;
	// zero when every check run has started. A run waiting for a person
	// (an environment's approval) doesn't count: no runner is missing.
	QueuedSince time.Time
	// StoppedSince is, with State ChecksStopped, when the oldest stopped
	// check run that still counts ended (cancelled, stale or waiting for
	// approval); zero when not known (a run with no end time).
	StoppedSince time.Time
	// ActionsOnly: every check run and status fits the clean-up test's
	// first part (CleanupOnly reads it instead of the checks again): the
	// check runs fit in one page, all finished, each failed one is from
	// GitHub Actions (whose steps Mergepace can read), none was cancelled
	// or timed out, and the combined status, if any, is success.
	ActionsOnly bool
	// Failed is the check runs that failed (a finished run whose
	// conclusion is none of success, neutral, skipped, cancelled, stale
	// or action_required), the first maxFailedChecks of them; FailedMore
	// is true when there were more, or not every run was read.
	Failed     []FailedCheck
	FailedMore bool
	// StatusFailed: a commit status failed (other CI that reports
	// statuses): CommitCI reads the combined status, CommitCIFor each
	// status name's newest one that counts. Neither keeps which app made
	// it (a status names only the account that posted it), so
	// OtherAppsOnly counts this as a failure to fix.
	StatusFailed bool
	// RequiredUnread: CommitCIFor couldn't read which checks the base
	// branch requires, so CI stays pending (fail closed) however green
	// the head's checks are. RequiredRateLimited is the same when the
	// read was refused for GitHub's rate limit (a *RateLimitError): CI
	// stays pending too, but waiting fixes it, not the App's permissions.
	// At most one of them is set.
	RequiredUnread, RequiredRateLimited bool
	// WaitsOnApp lists the required checks pinned to an app that keep CI
	// pending because that app has no green run (or status) of the name
	// on the head, whoever else's run of it is green: the first
	// maxFailedChecks, by check name then app ID; WaitsOnAppMore is true
	// when there were more. It only reports: State is the same with or
	// without it.
	WaitsOnApp     []PinnedWait
	WaitsOnAppMore bool
	// DroppedStatuses (CommitCIFor, #5884) are the green commit statuses
	// left out only because the account that posted them is one of the
	// untrusted (it made commits in the pull request, opened it, or is an
	// agent account) and no ci.trusted_statuses pair names it: per status
	// name, the newest status, when it is such a success (it would have
	// decided the name otherwise). The first maxFailedChecks, by name;
	// a status naming no account isn't listed. TrustedStatuses are the
	// green statuses that counted only because a pair names them. Both
	// come from the statuses already read: no other call is made.
	// StatusesAllRead says every status on the head was read, so a pair
	// missing from DroppedStatuses isn't dropped on this head.
	DroppedStatuses, TrustedStatuses []StatusAccount
	StatusesAllRead                  bool
	// HeadSuite (CommitCIFor, #169): the empty queued check suites, as
	// HeadSuites keeps them for the head.
	HeadSuite
}

// HeadSuite is what a strict CI read (CommitCIFor) found keeping a head's
// CI from being decided: check suites queued with no check runs (#169), and
// required checks that never reported (#418).
type HeadSuite struct {
	// SuiteWaitUntil is when the last such suite that still counts as
	// running stops counting (suiteWait after it was made), when nothing
	// else of the suites is running; zero otherwise. Deciding again then
	// sees CI without it.
	SuiteWaitUntil time.Time
	// NotWaitedFor lists the apps noted as making no check runs in the
	// repository (KeepNoRunApps) whose empty queued suite on the head was
	// left out at once, by app ID.
	NotWaitedFor []NoRunApp
	// WaitingFor lists, by app ID, the apps whose empty queued suites on
	// the head are all CI still waits for (#270): set only when nothing
	// else keeps CI from being decided (no check run, status or required
	// check pending, failed or stopped, and no other suite running), so
	// the merge check can name them. It only reports: the wait and its end
	// (SuiteWaitUntil) are the same with or without it.
	WaitingFor []NoRunApp
	// Missing names, sorted, the required checks that never reported on the
	// head (#418; a pinned check: not from its app), set only when they are
	// all CI still waits for: something ran there, and all that did passed.
	// A green status left out for who posted it did report. It only
	// reports: a missing check never counts as passed.
	Missing []string
}

// NoRunApp is an app whose check suites stay queued with no check runs
// in a repository: its ID, and its slug and name as GitHub shows them.
type NoRunApp struct {
	ID         int64
	Slug, Name string
}

// Label is the app's name to show a person.
func (a NoRunApp) Label() string { return appName(FailedCheck{App: a.Slug, AppName: a.Name}) }

// NoRunNotes keeps, per repository ("owner/name"), the apps whose check
// suites stay queued with no check runs (store.DB, through cmd/mergepace),
// for every server copy and across restarts.
type NoRunNotes interface {
	NoRunApps(ctx context.Context, repo string) ([]NoRunApp, error)
	NoteNoRunApps(ctx context.Context, repo string, apps []NoRunApp) error
	ClearNoRunApps(ctx context.Context, repo string, apps []int64) error
}

// noRunWait bounds one read or write of the NoRunNotes.
const noRunWait = 2 * time.Second

// headSuitesKept is how many heads HeadSuites keeps; past it the least
// recently used head goes, one at a time, and the rest stay.
const headSuitesKept = 1000

// KeepNoRunApps lets strict CI reads learn which apps make no check runs
// in a repository (#169). Once an app's check suite on a head has stayed
// queued with no check runs for suiteWait, it is noted in notes, and from
// then on that app's empty queued suites don't count as CI still running
// in that repository. Any check run from the app (a run on the head, or a
// suite of it with runs) removes the note. Required checks are read apart
// and still waited for: a note never covers one. Without it every empty
// queued suite counts for suiteWait.
func (c *Client) KeepNoRunApps(notes NoRunNotes) {
	c.noRunMu.Lock()
	c.noRuns = notes
	c.noRunMu.Unlock()
}

func (c *Client) noRunNotes() NoRunNotes {
	c.noRunMu.Lock()
	defer c.noRunMu.Unlock()
	return c.noRuns
}

// HeadSuites is what the last strict CI read of sha in owner/name found of
// its empty queued check suites (CI.HeadSuite), from memory: false when no
// such read was made on this server copy lately.
func (c *Client) HeadSuites(owner, name, sha string) (HeadSuite, bool) {
	return c.headSuiteLRU().Get(headSuiteKey(owner, name, sha))
}

// headSuiteLRU is the kept heads, made on first use.
func (c *Client) headSuiteLRU() *listcache.LRU[string, HeadSuite] {
	c.headSuitesOnce.Do(func() {
		c.headSuites = listcache.NewLRU[string, HeadSuite](headSuitesKept, headSuitesKept, nil)
	})
	return c.headSuites
}

func headSuiteKey(owner, name, sha string) string {
	return strings.ToLower(owner + "/" + name + "@" + sha)
}

func (c *Client) keepHeadSuite(owner, name, sha string, h HeadSuite) {
	c.headSuiteLRU().Put(headSuiteKey(owner, name, sha), h)
}

// StatusAccount is a commit status name and the account that posted it:
// its login, as GitHub shows it, and its ID (0 when GitHub didn't say).
type StatusAccount struct {
	Name, Login string
	ID          int64
}

// PinnedWait is a required check waiting for the app it is pinned to.
type PinnedWait struct {
	// Check is the required check's name.
	Check string
	// AppID is the app it is pinned to; App is that app's slug and AppName
	// its name as GitHub shows it, both empty when the app has no check
	// run or suite on the head (it hasn't reported).
	AppID        int64
	App, AppName string
}

// FailedCheck is a failed check run, as CommitCI reads it.
type FailedCheck struct {
	// Name is the check run's name, as a required check names it.
	Name string
	// App is the slug of the app that made it ("github-actions" for
	// GitHub Actions; empty when GitHub didn't say), AppName its name as
	// GitHub shows it (e.g. "Cloudflare Pages").
	App, AppName string
	// URL is the check run's page on the git host (its html_url), from the
	// same read: for GitHub Actions it is the failed job's page. Empty when
	// the host didn't say.
	URL string
}

// maxFailedChecks is how many failed check runs CI.Failed keeps.
const maxFailedChecks = 20

// CommitCI is CommitChecks, plus since when a check run has been queued,
// from the same reads.
func (c *Client) CommitCI(ctx context.Context, owner, name, sha, skip string, skipApp int64) (CI, error) {
	return c.commitCI(ctx, owner, name, sha, skip, skipApp, nil)
}

// CommitCIFor is CommitCI for a decision to merge into base (#1632): CI
// is green only when nothing on the head may still change that.
//   - Every check required on base (by its rulesets or classic branch
//     protection, as requiredCheckApps reads them), except skip, must be
//     on the head and green, as a check run or a status that counts. A
//     check pinned to an app counts only from a check run that app made,
//     or a status it posted (as "<slug>[bot]", that app as the head's
//     check runs and suites name it) (#1754): runs and statuses of that
//     name from other sources don't. Only the newest status that counts
//     of each name is kept, so a newer green one from another source
//     hides an older one from the pinned app (stricter than GitHub, safe).
//     Missing counts as pending; required checks that can't be read leave
//     CI pending (fail closed).
//   - A check suite still running counts as pending (a check not made
//     yet); one queued with no check runs only for suiteWait after it was
//     made (apps leave suites queued for a push they don't build), then
//     it is left out, and its app is noted as making no runs in the
//     repository (KeepNoRunApps): a noted app's empty queued suites are
//     left out at once, until it makes a check run. skipApp's suites are
//     left out.
//   - Statuses are read one by one: per name, a success made by one of
//     untrusted (logins, any case: the pull request's author, the head's
//     author and committer, the agent accounts) doesn't count, and the
//     newest of the rest decides. A failure or pending one from anyone
//     still counts. trusted (ci.trusted_statuses, #5884) are the only
//     exceptions: a success whose name and creator match one of its
//     pairs (config.TrustedStatus.Matches) counts even from an untrusted
//     account. Nothing else changes.
//
// A read of these that fails leaves CI pending, never green.
func (c *Client) CommitCIFor(ctx context.Context, owner, name, sha, skip string, skipApp int64, base string, untrusted []string, trusted []config.TrustedStatus) (CI, error) {
	st := &ciStrict{base: base, untrusted: map[string]bool{}, trusted: config.TrustedStatusesIn(trusted)}
	for _, l := range untrusted {
		if l != "" {
			st.untrusted[strings.ToLower(l)] = true
		}
	}
	return c.commitCI(ctx, owner, name, sha, skip, skipApp, st)
}

// ciStrict is what CommitCIFor adds to CommitCI's reads.
type ciStrict struct {
	base      string
	untrusted map[string]bool // lower case
	trusted   []config.TrustedStatus
}

// trustedStatusRead is trustedStatuses' answer: per status name the state
// of its newest status that counts, all false when there were more than
// ciPages pages of statuses (not all read), and the green statuses
// dropped or kept only for who posted them (CI.DroppedStatuses).
type trustedStatusRead struct {
	states           map[string]statusState
	all              bool
	dropped, trusted []StatusAccount
}

// suiteWait is how long a check suite queued with no check runs counts as
// pending (CommitCIFor).
const suiteWait = 10 * time.Minute

// SuiteWait is suiteWait, for the words that say how long it is.
const SuiteWait = suiteWait

// ciPages is how many pages of check runs, suites or statuses a CI read
// takes; more than that is not all read, so not green.
const ciPages = 10

func (c *Client) commitCI(ctx context.Context, owner, name, sha, skip string, skipApp int64, strict *ciStrict) (CI, error) {
	var out CI
	green := map[string]bool{}               // names with a green check run or status that counts (strict)
	greenFrom := map[string]map[int64]bool{} // per name, the apps with a green check run (strict)
	appInfo := map[int64]PinnedWait{}        // app ID to its slug and name, from the head's check runs and suites
	appIDs := map[string]int64{}             // app slug (lower case) to ID, from the head's check runs and suites (strict)
	failing, pending, seen := false, false, false
	stoppedAt := map[string]time.Time{}        // per name, when its newest stopped check run ended (zero: not known)
	stoppedFrom := map[string]map[int64]bool{} // per name, the apps with a stopped check run
	greenStatusAt := map[string]time.Time{}    // per name, when a green commit status that counts was made
	actions := true                            // see CI.ActionsOnly
	// With strict, the reads after the check runs need nothing from them:
	// they start now, together, and are taken below in the order they
	// were read one after another, so what fails still fails there. The
	// check suites keep the app IDs they find apart (suiteApps), added to
	// appIDs once read.
	var (
		statusesL *par.Later[trustedStatusRead]
		suitesL   *par.Later[suiteRead]
		notesL    *par.Later[map[int64]NoRunApp]
		notes     = c.noRunNotes()
		requiredL *par.Later[map[string]map[int64]bool]
		// keepSuites: the suites were read, so out.HeadSuite is kept for
		// the head (HeadSuites); emptyWait: CI waits for empty suites
		// (HeadSuite.WaitingFor), and maybe for more.
		keepSuites, emptyWait = false, false
		suiteApps             = map[string]int64{}
		suiteInfo             = map[int64]PinnedWait{}
	)
	if strict != nil {
		rctx, stop := context.WithCancel(ctx)
		defer stop()
		statusesL = par.Go(rctx, func(ctx context.Context) (trustedStatusRead, error) {
			return c.trustedStatuses(ctx, owner, name, sha, strict.untrusted, strict.trusted)
		})
		suitesL = par.Go(rctx, func(ctx context.Context) (suiteRead, error) {
			return c.suitesRunning(ctx, owner, name, sha, skipApp, suiteApps, suiteInfo)
		})
		if notes != nil {
			notesL = par.Go(rctx, func(ctx context.Context) (map[int64]NoRunApp, error) {
				return readNoRunApps(ctx, notes, owner+"/"+name), nil
			})
		}
		if strict.base != "" {
			requiredL = par.Go(rctx, func(ctx context.Context) (map[string]map[int64]bool, error) {
				return c.requiredCheckApps(ctx, owner, name, strict.base)
			})
		}
	}
	for page := 1; page <= ciPages; page++ {
		var batch struct {
			TotalCount int `json:"total_count"`
			CheckRuns  []struct {
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				HTMLURL    string `json:"html_url"`
				// StartedAt is, for a run still queued, when it was
				// created.
				StartedAt   time.Time  `json:"started_at"`
				CompletedAt *time.Time `json:"completed_at"`
				App         struct {
					ID   int64  `json:"id"`
					Slug string `json:"slug"`
					Name string `json:"name"`
				} `json:"app"`
			} `json:"check_runs"`
		}
		if err := c.get(ctx, fmt.Sprintf("%s/commits/%s/check-runs?per_page=100&filter=latest&page=%d", repoPath(owner, name), sha, page), &batch); err != nil {
			// The rules read can trip the rate-limit gate before this
			// read is sent, so the gate refuses it: whichever read ends
			// first, a rate-limited rules read is the same answer,
			// pending (fail closed, nothing read counts as green).
			var limited *RateLimitError
			if requiredL != nil && errors.As(err, &limited) {
				if _, rerr := requiredL.Wait(); errors.As(rerr, &limited) {
					return CI{State: ChecksPending, RequiredRateLimited: true}, nil
				}
			}
			return CI{}, err
		}
		// More than one page: a first page that says it doesn't hold them
		// all, or a later page with runs on it. Exactly 100 runs fill one
		// page, and the empty page read after it doesn't count.
		if (page > 1 && len(batch.CheckRuns) > 0) || (page == 1 && batch.TotalCount > len(batch.CheckRuns)) {
			actions = false
		}
		for _, r := range batch.CheckRuns {
			if r.App.Slug != "" && r.App.ID != 0 {
				appIDs[strings.ToLower(r.App.Slug)] = r.App.ID
			}
			if r.App.ID != 0 {
				appInfo[r.App.ID] = PinnedWait{App: r.App.Slug, AppName: r.App.Name}
			}
			if skip != "" && r.Name == skip && (skipApp == 0 || r.App.ID == skipApp) {
				continue
			}
			seen = true
			done := r.Status == "completed" && (r.Conclusion == "success" || r.Conclusion == "neutral" || r.Conclusion == "skipped" || r.Conclusion == "failure")
			if !done || (r.Conclusion == "failure" && r.App.Slug != "github-actions") {
				actions = false
			}
			switch r.Status {
			case "queued", "requested":
				// Not "pending": on GitHub Actions that is mostly a wait in
				// a concurrency group, not a missing runner.
				if !r.StartedAt.IsZero() && (out.QueuedSince.IsZero() || r.StartedAt.Before(out.QueuedSince)) {
					out.QueuedSince = r.StartedAt
				}
			}
			switch {
			case r.Status != "completed":
				pending = true
			case r.Conclusion == "success" || r.Conclusion == "neutral" || r.Conclusion == "skipped":
				green[r.Name] = true
				if greenFrom[r.Name] == nil {
					greenFrom[r.Name] = map[int64]bool{}
				}
				greenFrom[r.Name][r.App.ID] = true
			case r.Conclusion == "cancelled" || r.Conclusion == "stale" || r.Conclusion == "action_required":
				var at time.Time
				if r.CompletedAt != nil {
					at = *r.CompletedAt
				}
				noteStopped(stoppedAt, r.Name, at)
				if stoppedFrom[r.Name] == nil {
					stoppedFrom[r.Name] = map[int64]bool{}
				}
				stoppedFrom[r.Name][r.App.ID] = true
			default:
				failing = true
				if len(out.Failed) == maxFailedChecks {
					out.FailedMore = true
				} else {
					out.Failed = append(out.Failed, FailedCheck{Name: r.Name, App: r.App.Slug, AppName: r.App.Name, URL: r.HTMLURL})
				}
			}
		}
		if len(batch.CheckRuns) < 100 {
			break
		}
		if page == ciPages {
			pending = true // more than 1,000 checks: not all read, so not green
			out.FailedMore = true
		}
	}
	if strict != nil {
		// The reads below only ever make CI less green: one that fails
		// leaves it pending (fail closed) rather than failing the whole
		// read, unless the caller gave up.
		read, err := statusesL.Wait()
		statuses, all := read.states, read.all
		if err == nil {
			out.DroppedStatuses, out.TrustedStatuses, out.StatusesAllRead = read.dropped, read.trusted, all
		}
		statusBy := map[string]string{} // per name, who made the green status that counts (lower case)
		if err != nil {
			if ctx.Err() != nil {
				return CI{}, err
			}
			// Who made each status isn't known: a failure still counts
			// (the combined status), a success doesn't.
			// Nil: none of its successes may outweigh a stopped run.
			if err := c.combinedStatus(ctx, owner, name, sha, &seen, &actions, &pending, &failing, &out, nil); err != nil {
				return CI{}, err
			}
			statuses, all = nil, false
		}
		if !all {
			pending, actions = true, false
		}
		// One status per name: the newest that counts (trustedStatuses).
		// An older green one from a pinned app behind a newer green one
		// from another source is not seen, so that pinned check stays
		// pending: stricter than GitHub, never looser.
		for ctxName, st := range statuses {
			seen = true
			actions = actions && st.State == "success"
			switch st.State {
			case "success":
				green[ctxName] = true
				statusBy[ctxName] = st.Creator
				greenStatusAt[ctxName] = st.At
			case "pending":
				pending = true
			default:
				failing = true
				out.StatusFailed = true
			}
		}
		// The apps with a check run on the head, before the suites' apps
		// join appInfo: a note of one of them goes (KeepNoRunApps).
		ranHere := map[int64]bool{}
		for id := range appInfo {
			ranHere[id] = true
		}
		suites, err := suitesL.Wait()
		for slug, id := range suiteApps {
			appIDs[slug] = id
		}
		for id, in := range suiteInfo {
			if _, ok := appInfo[id]; !ok {
				appInfo[id] = in
			}
		}
		if err != nil && ctx.Err() != nil {
			return CI{}, err
		}
		if err == nil {
			var noted map[int64]NoRunApp
			if notesL != nil {
				noted, _ = notesL.Wait()
			}
			var running bool
			running, out.HeadSuite = c.emptySuites(ctx, notes, owner, name, suites, noted, ranHere)
			keepSuites = true
			if running {
				// Only empty suites waited for: pending all the same, but
				// whether they are all CI waits for is known only at the
				// end (emptyWait below).
				seen = true
				if len(out.WaitingFor) > 0 {
					emptyWait = true
				} else {
					pending = true
				}
			}
		} else {
			seen, pending = true, true
		}
		var required map[string]map[int64]bool
		if strict.base == "" {
			pending = true // the base isn't known, so neither is what it requires
		} else if required, err = requiredL.Wait(); err != nil {
			if ctx.Err() != nil {
				return CI{}, err
			}
			// Fail closed: any check may be required.
			pending = true
			var limited *RateLimitError
			if errors.As(err, &limited) {
				out.RequiredRateLimited = true
			} else {
				out.RequiredUnread = true
			}
		}
		// Only required checks left to wait for: something ran, and nothing
		// else keeps CI pending (HeadSuite.Missing).
		onlyRequired := seen && !pending && !emptyWait
		var waits []PinnedWait
		for check, apps := range required {
			for app := range apps {
				// Mergepace's own check isn't on the head yet; a pin to
				// another app still has to be met by that app.
				if check == skip && (app == anyApp || skipApp == 0 || app == skipApp) {
					continue
				}
				// Unpinned: a green run or status from any source counts.
				// Pinned to an app: only that app's green run, or a green
				// status that app posted, does.
				if (app == anyApp && green[check]) || (app != anyApp && greenFrom[check][app]) {
					continue
				}
				if app != anyApp && statusFromApp(statusBy[check], app, appIDs) {
					continue
				}
				seen = true
				// Its run was stopped (cancelled, stale or waiting for
				// approval): that is the answer, "stopped", which the
				// board reports. Pending would say nothing for days
				// (#7). It still isn't green, so nothing merges.
				if stoppedFrom[check] != nil && (app == anyApp || stoppedFrom[check][app]) {
					continue
				}
				pending = true // not on the head yet, or not green
				if onlyRequired && !slices.Contains(out.Missing, check) {
					out.Missing = append(out.Missing, check)
				}
				if app != anyApp {
					in := appInfo[app]
					waits = append(waits, PinnedWait{Check: check, AppID: app, App: in.App, AppName: in.AppName})
				}
			}
		}
		sort.Slice(waits, func(i, j int) bool {
			if waits[i].Check != waits[j].Check {
				return waits[i].Check < waits[j].Check
			}
			return waits[i].AppID < waits[j].AppID
		})
		if len(waits) > maxFailedChecks {
			waits, out.WaitsOnAppMore = waits[:maxFailedChecks], true
		}
		out.WaitsOnApp = waits
		sort.Strings(out.Missing)
		if slices.ContainsFunc(out.DroppedStatuses, func(d StatusAccount) bool { return slices.Contains(out.Missing, d.Name) }) {
			out.Missing = nil // one did report: that isn't "never ran"
		}
	} else if err := c.combinedStatus(ctx, owner, name, sha, &seen, &actions, &pending, &failing, &out, greenStatusAt); err != nil {
		return CI{}, err
	}
	out.ActionsOnly = actions
	passedAnyway(stoppedAt, stoppedFrom, greenFrom)
	stopped, stoppedSince := stoppedSince(stoppedAt, greenStatusAt)
	if emptyWait {
		// The empty suites keep CI pending either way; they are named
		// only when nothing else would decide it.
		if pending || failing || stopped {
			out.WaitingFor = nil
		}
		pending = true
	}
	if failing || stopped {
		out.Missing = nil
	}
	if keepSuites {
		c.keepHeadSuite(owner, name, sha, out.HeadSuite)
	}
	switch {
	case failing:
		out.State = ChecksFailing
	case pending:
		out.State = ChecksPending
	case stopped:
		out.State = ChecksStopped
		out.StoppedSince = stoppedSince
	case !seen:
		out.State = ChecksNone
	default:
		out.State = ChecksPassing
	}
	return out, nil
}

// combinedStatus notes the head's combined commit status, as CommitCI
// reads it: any account's newest status of each name counts. green, when
// not nil, gets when each name's newest status was made, for the names
// whose newest status is a success (the first page of 100 names).
func (c *Client) combinedStatus(ctx context.Context, owner, name, sha string, seen, actions, pending, failing *bool, out *CI, green map[string]time.Time) error {
	// The combined state covers every status context, however many; the
	// list holds each name's newest status, the first 100 of them, in
	// the same one read.
	var st struct {
		State      string `json:"state"`
		TotalCount int    `json:"total_count"`
		Statuses   []struct {
			State     string    `json:"state"`
			Context   string    `json:"context"`
			CreatedAt time.Time `json:"created_at"`
		} `json:"statuses"`
	}
	if err := c.get(ctx, fmt.Sprintf("%s/commits/%s/status?per_page=100", repoPath(owner, name), sha), &st); err != nil {
		return err
	}
	if green != nil {
		for _, s := range st.Statuses {
			if s.State == "success" && !s.CreatedAt.IsZero() {
				green[s.Context] = s.CreatedAt
			}
		}
	}
	if st.TotalCount > 0 {
		*seen = true
		// Statuses come from other CI, never from GitHub Actions: one
		// that fails, or hasn't finished, has no steps to read.
		*actions = *actions && st.State == "success"
		switch st.State {
		case "success":
		case "pending":
			*pending = true
		default:
			*failing = true
			out.StatusFailed = true
		}
	}
	return nil
}

// trustedStatuses gives, per status name on the head, the state of its
// newest status that counts: a success made by one of untrusted doesn't,
// unless its name and creator are one of trusted's pairs. It also notes,
// from the same statuses, the successes dropped for who made them and
// those kept only by a trusted pair (trustedStatusRead).
func (c *Client) trustedStatuses(ctx context.Context, owner, name, sha string, untrusted map[string]bool, trusted []config.TrustedStatus) (trustedStatusRead, error) {
	type status struct {
		State     string    `json:"state"`
		Context   string    `json:"context"`
		CreatedAt time.Time `json:"created_at"`
		Creator   *struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"creator"`
	}
	var list []status
	out := trustedStatusRead{all: true}
	for page := 1; page <= ciPages; page++ {
		var batch []status
		if err := c.get(ctx, fmt.Sprintf("%s/commits/%s/statuses?per_page=100&page=%d", repoPath(owner, name), sha, page), &batch); err != nil {
			return trustedStatusRead{}, err
		}
		list = append(list, batch...)
		if len(batch) < 100 {
			break
		}
		if page == ciPages {
			out.all = false
		}
	}
	// GitHub lists them newest first; keep that order for equal times.
	sort.SliceStable(list, func(i, j int) bool { return list[i].CreatedAt.After(list[j].CreatedAt) })
	out.states = map[string]statusState{}
	dropped := map[string]bool{} // names whose newest status was dropped
	for _, s := range list {
		if _, done := out.states[s.Context]; done {
			continue
		}
		if s.State == "success" && s.Creator != nil && untrusted[strings.ToLower(s.Creator.Login)] {
			who := StatusAccount{Name: s.Context, Login: s.Creator.Login, ID: s.Creator.ID}
			if !trustedPair(trusted, s.Context, s.Creator.Login, s.Creator.ID) {
				// A success nobody trusted made doesn't count. Only the
				// newest of its name is noted: it would have decided it.
				if !dropped[s.Context] {
					dropped[s.Context] = true
					out.dropped = append(out.dropped, who)
				}
				continue
			}
			out.trusted = append(out.trusted, who)
		}
		if s.State == "success" && s.Creator == nil {
			continue // a success nobody can be named for doesn't count
		}
		st := statusState{State: s.State, At: s.CreatedAt}
		if s.Creator != nil {
			st.Creator = strings.ToLower(s.Creator.Login)
		}
		out.states[s.Context] = st
	}
	out.dropped = firstStatusAccounts(out.dropped)
	out.trusted = firstStatusAccounts(out.trusted)
	return out, nil
}

// firstStatusAccounts sorts list by name (then login) and keeps the first
// maxFailedChecks.
func firstStatusAccounts(list []StatusAccount) []StatusAccount {
	sort.Slice(list, func(i, j int) bool {
		if list[i].Name != list[j].Name {
			return list[i].Name < list[j].Name
		}
		return list[i].Login < list[j].Login
	})
	if len(list) > maxFailedChecks {
		list = list[:maxFailedChecks]
	}
	return list
}

// trustedPair says whether a status named name, made by login (account ID
// id), is one of the ci.trusted_statuses pairs.
func trustedPair(trusted []config.TrustedStatus, name, login string, id int64) bool {
	for _, t := range trusted {
		if t.Matches(name, login, id) {
			return true
		}
	}
	return false
}

// statusState is, in trustedStatuses' answer, a status name's state, who
// made the status that decides it (login, lower case) and when.
type statusState struct {
	State, Creator string
	At             time.Time
}

// statusFromApp says whether creator, who made a green status, is the bot
// account of the GitHub App app: a status a GitHub App posts is made by
// "<slug>[bot]" (#1754). ids maps app slugs to IDs as the head's own check
// runs and check suites name them, so no other call is made: an app with
// neither on the head isn't known, and its status says no (fail closed).
// GitHub makes a check suite on each push for every app that may write
// checks, so the apps that post required statuses are normally there.
func statusFromApp(creator string, app int64, ids map[string]int64) bool {
	slug, ok := strings.CutSuffix(creator, "[bot]")
	if !ok || slug == "" {
		return false
	}
	id, known := ids[slug]
	return known && id != 0 && id == app
}

// suiteRead is suitesRunning's answer: running says a suite may still
// make or finish a check run whatever the notes say (or not every suite
// was read); empty are the suites queued with no check runs, which count
// as running only as emptySuites decides; withRuns are the apps with a
// suite that has check runs.
type suiteRead struct {
	running  bool
	empty    []checkSuite
	withRuns map[int64]bool
}

// suitesRunning reads the check suites on the head (not skipApp's): one
// not completed that has check runs or has started is running, and stops
// the read; one queued with none is kept in empty. More than ciPages
// pages of suites counts as running (not all read). It notes each suite's
// app slug and ID in appIDs (when not nil), up to the first running one.
func (c *Client) suitesRunning(ctx context.Context, owner, name, sha string, skipApp int64, appIDs map[string]int64, info map[int64]PinnedWait) (suiteRead, error) {
	out := suiteRead{withRuns: map[int64]bool{}}
	all, err := c.eachSuite(ctx, owner, name, sha, func(s checkSuite) bool {
		if appIDs != nil && s.App.Slug != "" && s.App.ID != 0 {
			appIDs[strings.ToLower(s.App.Slug)] = s.App.ID
		}
		if info != nil && s.App.ID != 0 {
			info[s.App.ID] = PinnedWait{App: s.App.Slug, AppName: s.App.Name}
		}
		if s.Runs > 0 && s.App.ID != 0 {
			out.withRuns[s.App.ID] = true
		}
		if s.Status == "completed" || (skipApp != 0 && s.App.ID == skipApp) {
			return false
		}
		queued := s.Status == "queued" || s.Status == "requested"
		if s.Runs > 0 || !queued {
			out.running = true
			return true
		}
		out.empty = append(out.empty, s)
		return false
	})
	if err != nil {
		return suiteRead{}, err
	}
	out.running = out.running || !all
	return out, nil
}

// emptySuites decides whether r's suites keep CI running, and what the
// head's empty queued suites say (HeadSuite). An empty queued suite counts
// as running for suiteWait after it was made, unless its app is noted
// (noted) as making no check runs here and has made none on the head (not
// in ranHere, nor with a suite with runs): then it is left out at once.
// With notes, an app whose empty suite is past suiteWait is noted, and a
// noted app that made a check run on the head is no longer: both kept for
// owner/name, best effort (one that fails is done by a later read; a note
// not made only waits longer).
func (c *Client) emptySuites(ctx context.Context, notes NoRunNotes, owner, name string, r suiteRead, noted map[int64]NoRunApp, ranHere map[int64]bool) (bool, HeadSuite) {
	ran := func(id int64) bool { return ranHere[id] || r.withRuns[id] }
	var (
		out       HeadSuite
		learn     []NoRunApp
		learnSeen = map[int64]bool{}
		leftSeen  = map[int64]bool{}
		waitSeen  = map[int64]bool{}
		forget    []int64
		now       = c.now()
		waiting   = false
	)
	for id := range noted {
		if ran(id) {
			forget = append(forget, id)
		}
	}
	sort.Slice(forget, func(i, j int) bool { return forget[i] < forget[j] })
	for _, s := range r.empty {
		id := s.App.ID
		if a, ok := noted[id]; ok && id != 0 && !ran(id) {
			if !leftSeen[id] {
				leftSeen[id] = true
				out.NotWaitedFor = append(out.NotWaitedFor, a)
			}
			continue
		}
		if end := s.CreatedAt.Add(suiteWait); now.Before(end) {
			waiting = true
			if end.After(out.SuiteWaitUntil) {
				out.SuiteWaitUntil = end
			}
			if !waitSeen[id] {
				waitSeen[id] = true
				out.WaitingFor = append(out.WaitingFor, NoRunApp{ID: id, Slug: s.App.Slug, Name: s.App.Name})
			}
			continue
		}
		if _, ok := noted[id]; id != 0 && !ok && !ran(id) && !learnSeen[id] {
			learnSeen[id] = true
			learn = append(learn, NoRunApp{ID: id, Slug: s.App.Slug, Name: s.App.Name})
		}
	}
	sort.Slice(out.NotWaitedFor, func(i, j int) bool { return out.NotWaitedFor[i].ID < out.NotWaitedFor[j].ID })
	sort.Slice(out.WaitingFor, func(i, j int) bool { return out.WaitingFor[i].ID < out.WaitingFor[j].ID })
	if r.running {
		out.SuiteWaitUntil = time.Time{} // something else runs: its end isn't known
		out.WaitingFor = nil             // and the empty suites aren't all CI waits for
	}
	if notes != nil && (len(learn) > 0 || len(forget) > 0) && ctx.Err() == nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), noRunWait)
		defer cancel()
		repo := owner + "/" + name
		if len(forget) > 0 {
			if err := notes.ClearNoRunApps(wctx, repo, forget); err != nil {
				c.log().Debug("github: couldn't forget the apps that made check runs; a later read tries again", "repo", repo, "err", err)
			}
		}
		if len(learn) > 0 {
			if err := notes.NoteNoRunApps(wctx, repo, learn); err != nil {
				c.log().Debug("github: couldn't note the apps whose check suites stay empty; they are waited for", "repo", repo, "err", err)
			}
		}
	}
	return r.running || waiting, out
}

// readNoRunApps reads the apps noted for repo, by ID: none when they can't
// be read (every empty suite is then waited for, the stricter answer).
func readNoRunApps(ctx context.Context, notes NoRunNotes, repo string) map[int64]NoRunApp {
	rctx, cancel := context.WithTimeout(ctx, noRunWait)
	defer cancel()
	list, err := notes.NoRunApps(rctx, repo)
	if err != nil {
		return nil
	}
	out := make(map[int64]NoRunApp, len(list))
	for _, a := range list {
		if a.ID != 0 {
			out[a.ID] = a
		}
	}
	return out
}

// activeRunsRead is how many of a head's newest CI runs HeadRuns reads.
const activeRunsRead = 20

// ActionsRun is one GitHub Actions run on a head, as HeadRuns reads it.
type ActionsRun struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	RunAttempt int    `json:"run_attempt"`
}

// ActionsRuns is a head's newest GitHub Actions runs (HeadRuns): Total is
// how many GitHub has on the head, Runs the newest activeRunsRead of them.
type ActionsRuns struct {
	Total int          `json:"total_count"`
	Runs  []ActionsRun `json:"workflow_runs"`
}

// Active says whether one of the runs is queued or still running, a
// re-run of a finished one included (its status goes back to queued). A
// re-run keeps its run's place in the list, so not only the newest one
// counts. A run waiting for a person to approve a deployment ("waiting")
// counts too: it goes on once approved.
func (r ActionsRuns) Active() bool {
	for _, run := range r.Runs {
		switch run.Status {
		case "queued", "in_progress", "requested", "pending", "waiting":
			return true
		}
	}
	return false
}

// HeadRuns reads the newest activeRunsRead GitHub Actions runs on sha,
// once for both questions asked of them: are any still active
// (ActionsRuns.Active), and did the head fail only in a clean-up step
// (CleanupOnly). Only GitHub Actions runs are read: other CI's re-runs
// show only through their checks going back to pending. Without Actions
// (turned off, or not given to the app) it gives no runs.
func (c *Client) HeadRuns(ctx context.Context, owner, name, sha string) (ActionsRuns, error) {
	var runs ActionsRuns
	err := c.get(ctx, fmt.Sprintf("%s/actions/runs?head_sha=%s&per_page=%d", repoPath(owner, name), url.QueryEscape(sha), activeRunsRead), &runs)
	var ge *Error
	if errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound) &&
		!strings.Contains(strings.ToLower(ge.Body), "rate limit") {
		return ActionsRuns{}, nil // Actions is off, or not given to the app
	}
	if err != nil {
		return ActionsRuns{}, err
	}
	return runs, nil
}

// StillRequired says whether branch of owner/name still requires one of
// checks, from what CommitCIFor reads (kept for a minute).
func (c *Client) StillRequired(ctx context.Context, owner, name, branch string, checks []string) (bool, error) {
	required, err := c.requiredCheckApps(ctx, owner, name, branch)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(checks, func(check string) bool { return len(required[check]) > 0 }), nil
}
