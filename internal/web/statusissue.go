package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/wording"
)

// The status issue (docs/design/ui, "When you're away"): with
// alerts: {issue: true} in a repository's own .mergepace.yml on its
// default branch, Mergepace keeps one issue there, "Mergepace: waiting for
// you", up to date with the Waiting-for-you list and the Setup problems. It
// closes the issue when both are empty and reopens it when they aren't.
// It writes to the repository, so it is off unless the repository turns
// it on; the server's own file never does.

// StatusIssueTitle is the status issue's title, which is also how
// Mergepace finds it again (among the issues it opened itself).
const StatusIssueTitle = "Mergepace: waiting for you"

const (
	// statusIssueEvery is how often each repository's issue is brought up
	// to date (the Setup checks' pace), the starts spread over it.
	statusIssueEvery = 15 * time.Minute
	// statusIssueTimeout bounds one repository's update.
	statusIssueTimeout = time.Minute
	// statusIssueFresh is how long the Setup page uses a read of the
	// repository's file before asking for its default branch's head
	// again; the loop always asks.
	statusIssueFresh = time.Minute
	// statusIssueMax bounds the repositories kept in memory.
	statusIssueMax = 10000
	// statusIssueMarker starts the issue's body, so a person reading it
	// in an editor knows who keeps it.
	statusIssueMarker = "<!-- Mergepace keeps this issue up to date; edits here are replaced. -->"
)

// repoAlerts is what a repository's own .mergepace.yml says about the
// status issue, as last read.
type repoAlerts struct {
	// On is Yes when the file turns the status issue on, No when it
	// doesn't (no file, no alerts section, or a file Mergepace can't
	// parse: fail closed), NotRead while it couldn't be read.
	On setupcheck.Check
	// AlertsBroken is true when the file's alerts can't be parsed: On is
	// No, but the person didn't say off, so nothing is closed for it.
	AlertsBroken bool
	// CreateLabel is Yes when the file turns tasks.create_label on (the
	// first run's step 2), with the same fail-closed reading as On.
	CreateLabel setupcheck.Check
	// StartEvent is true when the file turns launch.start_event on ("Add
	// agents › CI"), read the same fail-closed way.
	StartEvent bool
	// FlakyIssues is true when the file turns flaky.issues on, read the
	// same fail-closed way.
	FlakyIssues bool
	// RerunFailedOnMain is true when the file turns
	// ci.rerun_failed_on_main on, read the same fail-closed way.
	RerunFailedOnMain bool
	// RerunStoppedOnPulls is true when the file turns
	// ci.rerun_stopped_on_pulls on, read the same fail-closed way.
	RerunStoppedOnPulls bool
	// RerunReportedFlakyOnPulls is true when the file turns
	// ci.rerun_reported_flaky_on_pulls on, read the same fail-closed way.
	RerunReportedFlakyOnPulls bool
	// RerunOff is, for each of config.RerunKeys, whether the file keeps it
	// off: false there, or any value that isn't true (config.RepoRerunOff),
	// so Mergepace's default doesn't turn it on (#1918). A file that
	// isn't there keeps nothing off.
	RerunOff rerunOff
	// NotMineOtherPRs is the file's ci.not_mine_other_prs (2 to 20), or 0
	// when not set or not readable.
	NotMineOtherPRs int
	// Router is the file's handoff.open_pull_request and agents.authors,
	// for the router's settings (#6598), read the same fail-closed way.
	Router config.RepoRouterSettings
	// AppErrorsRefused says why the file's app_errors.orgs doesn't count
	// (config.RepoAppErrors), for the Repository files row; "" when the
	// file doesn't name it. It never counts either way: only the server's
	// file names who is offered errors from their app.
	AppErrorsRefused string
	// LabelHow and LabelLines say how to turn tasks.create_label on in
	// the existing file without breaking it (config.CreateLabelChange);
	// Broken: the file can't be parsed, so nothing can be added to it
	// until it is fixed.
	LabelHow, LabelLines string
	Broken               bool
	// Exists is true when the default branch has a .mergepace.yml.
	Exists bool
	// Branch and Head are the default branch and the commit the file was
	// read at.
	Branch, Head string
	at           time.Time // when Head was last asked for
	// refused is when the code host last refused to say the head (an empty
	// repository, or one the App can't read); zero once it said it.
	refused time.Time
}

// statusIssueSync is how the last update of a repository's issue went.
type statusIssueSync struct {
	// Refused is route.ErrNotAllowed or route.ErrIssuesOff when the code
	// host refused the last write or read; nil otherwise.
	Refused error
	// Number is the issue, once found or opened; 0 before.
	Number int
	// OffDone is true once the status issue was found turned off and
	// Mergepace's open issue was closed (or there was none to close), so
	// no round asks the code host again while it stays off.
	OffDone bool
	// at is when Refused was last known (zero: not known here).
	at time.Time
}

// issueRefusals are the status issue's refusals as Setup notes keep them
// (setupcheck.Noted.IssueRefused).
var issueRefusals = map[string]error{
	setupcheck.IssueNotAllowed: route.ErrNotAllowed,
	setupcheck.IssueIssuesOff:  route.ErrIssuesOff,
}

// issueNote is how the last write of repo's status issue went, as Setup
// notes keep it: refused is nil when it worked.
func issueNote(refused error, at time.Time) setupcheck.Noted {
	n := setupcheck.Noted{IssueAt: at}
	for k, e := range issueRefusals {
		if errors.Is(refused, e) {
			n.IssueRefused = k
		}
	}
	return n
}

// issueSync is how the last update of repo's issue went: this copy's own
// (only the copy that keeps the issues writes them), or what any copy noted
// (Server.noted) when that is newer, so every copy and a restart show it.
// A refusal this version doesn't know is not read: memory's answer stands.
func (s *Server) issueSync(repo string) (statusIssueSync, bool) {
	r, ok := s.statusIssue.getSync(repo)
	n := s.noted(repo)
	if n.IssueAt.IsZero() || (ok && !n.IssueAt.After(r.at)) {
		return r, ok
	}
	refused, known := issueRefusals[n.IssueRefused]
	if n.IssueRefused != "" && !known {
		return r, ok
	}
	r.Refused, r.at = refused, n.IssueAt
	return r, true
}

// statusIssueState is kept per repository (lower-case), at most
// statusIssueMax of each; a repository no longer installed is dropped at
// the next round. Its zero value is ready.
type statusIssueState struct {
	mu     sync.Mutex
	alerts *listcache.LRU[string, repoAlerts]
	synced *listcache.LRU[string, statusIssueSync]
	locks  map[string]*repoLock // held while a repository's file is read or its issue written
	flaky  *listcache.LRU[string, flakyIssueState]
}

// The three kept maps are made on first use (st.mu held), grouped by the
// repository's owner: when one is full, the busiest organization gives up
// its oldest entry, never another organization's (listcache.LRU).
func (st *statusIssueState) alertsMap() *listcache.LRU[string, repoAlerts] {
	if st.alerts == nil {
		st.alerts = listcache.NewLRU[string, repoAlerts](statusIssueMax, statusIssueMax, ownerOf)
	}
	return st.alerts
}

func (st *statusIssueState) syncedMap() *listcache.LRU[string, statusIssueSync] {
	if st.synced == nil {
		st.synced = listcache.NewLRU[string, statusIssueSync](statusIssueMax, statusIssueMax, ownerOf)
	}
	return st.synced
}

func (st *statusIssueState) flakyMap() *listcache.LRU[string, flakyIssueState] {
	if st.flaky == nil {
		st.flaky = listcache.NewLRU[string, flakyIssueState](statusIssueMax, statusIssueMax, ownerOf)
	}
	return st.flaky
}

// forgetAlerts drops repo's kept alerts.
func (st *statusIssueState) forgetAlerts(repo string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.alertsMap().Delete(strings.ToLower(repo))
}

// repoLock is one repository's lock and how many callers hold or wait for
// it; only one nobody uses may be dropped.
type repoLock struct {
	mu   sync.Mutex
	refs int
}

func (st *statusIssueState) lock(repo string) func() {
	k := strings.ToLower(repo)
	st.mu.Lock()
	if st.locks == nil {
		st.locks = map[string]*repoLock{}
	}
	l, ok := st.locks[k]
	if !ok {
		if len(st.locks) >= statusIssueMax {
			for key, m := range st.locks {
				if m.refs == 0 {
					delete(st.locks, key) // idle: held or awaited ones stay
				}
			}
		}
		l = &repoLock{}
		st.locks[k] = l
	}
	l.refs++
	st.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		st.mu.Lock()
		l.refs--
		st.mu.Unlock()
	}
}

func (st *statusIssueState) getAlerts(repo string) (repoAlerts, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	a, ok := st.alertsMap().Get(strings.ToLower(repo))
	return a, ok
}

func (st *statusIssueState) putAlerts(repo string, a repoAlerts) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.alertsMap().Put(strings.ToLower(repo), a)
}

func (st *statusIssueState) getSync(repo string) (statusIssueSync, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.syncedMap().Get(strings.ToLower(repo))
	return r, ok
}

func (st *statusIssueState) putSync(repo string, r statusIssueSync) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.syncedMap().Put(strings.ToLower(repo), r)
}

// clearOffDone forgets that repo's issue was closed for being off.
func (st *statusIssueState) clearOffDone(repo string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	k := strings.ToLower(repo)
	if r, ok := st.syncedMap().Get(k); ok && r.OffDone {
		r.OffDone = false
		st.syncedMap().Put(k, r)
	}
}

// keep drops every repository not in repos.
func (st *statusIssueState) keep(repos []string) {
	in := make(map[string]bool, len(repos))
	for _, r := range repos {
		in[strings.ToLower(r)] = true
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	notIn := func(k string) bool { return !in[k] }
	st.alertsMap().DeleteFunc(notIn)
	st.syncedMap().DeleteFunc(notIn)
}

// statusIssuesOn says whether this server can keep status issues.
func (s *Server) statusIssuesOn() bool { return s.RepoFiles != nil && s.StatusIssues != nil }

// defaultHeadSince is rf.DefaultHead; was is the default branch at the last
// read ("" when there was none). A code host that can (HeadSince) then reads
// the branch's name and its head side by side: a page waits for this once a
// minute (#997).
func defaultHeadSince(ctx context.Context, rf route.RepoFiles, owner, name, was string) (branch, head string, err error) {
	if h, ok := rf.(interface {
		DefaultHeadSince(ctx context.Context, owner, name, was string) (branch, head string, err error)
	}); ok && was != "" {
		return h.DefaultHeadSince(ctx, owner, name, was)
	}
	return rf.DefaultHead(ctx, owner, name)
}

// repoAlertsFor reads what repo's own .mergepace.yml says about the
// status issue. A read newer than fresh is used as it is; otherwise the
// default branch's head is asked for, and the file is read again only
// when the head moved (a push), so each repository costs one file read per
// push. While the head or the file can't be read, the last good read is
// kept; without one the answer is NotRead (off). A refusal (cantRead: an
// empty repository, or one the App can't read) isn't asked about again
// within fresh, so the parts of one page don't each wait for it (#997); any
// other failure is.
func (s *Server) repoAlertsFor(ctx context.Context, repo string, fresh time.Duration) repoAlerts {
	if s.RepoFiles == nil {
		return repoAlerts{}
	}
	defer s.statusIssue.lock(repo)()
	now := s.Now()
	last, kept := s.statusIssue.getAlerts(repo)
	if kept && fresh > 0 && (now.Sub(last.at) < fresh || now.Sub(last.refused) < fresh) {
		return last
	}
	owner, name, _ := strings.Cut(repo, "/")
	branch, head, err := defaultHeadSince(ctx, s.RepoFiles, owner, name, last.Branch)
	if err != nil {
		s.Log.Warn("repository file: couldn't read the default branch", "repo", repo, "err", err)
		if cantRead(err) {
			last.refused = now
			s.statusIssue.putAlerts(repo, last)
		}
		return last
	}
	if kept && last.Head == head && last.Branch == branch {
		last.at, last.refused = now, time.Time{}
		s.statusIssue.putAlerts(repo, last)
		return last
	}
	body, found, err := s.RepoFiles.ReadFile(ctx, owner, name, head, config.FileName)
	if err != nil {
		s.Log.Warn("repository file: couldn't read the repository's settings file", "repo", repo, "err", err)
		return last
	}
	a := repoAlerts{On: setupcheck.No, CreateLabel: setupcheck.No, Exists: found, Branch: branch, Head: head, at: now}
	if found {
		if how, lines, err := config.CreateLabelChange(body); err != nil {
			a.Broken = true
		} else {
			a.LabelHow, a.LabelLines = how, lines
		}
		switch on, err := config.RepoCreateLabel(body); {
		case err != nil:
			s.Log.Info("repository file: the repository's settings file can't be read, so creating the label is off", "repo", repo, "err", err)
		case on:
			a.CreateLabel = setupcheck.Yes
		}
		a.StartEvent = config.RepoStartEvent(body)
		a.FlakyIssues = config.RepoFlakyIssues(body)
		a.RerunFailedOnMain = config.RepoRerunFailedOnMain(body)
		a.RerunStoppedOnPulls = config.RepoRerunStoppedOnPulls(body)
		a.RerunReportedFlakyOnPulls = config.RepoRerunReportedFlakyOnPulls(body)
		a.RerunOff = rerunOffIn(body)
		a.NotMineOtherPRs = config.RepoNotMineOtherPRs(body)
		a.Router = config.RepoRouter(body)
		if err := config.RepoAppErrors(body); err != nil {
			a.AppErrorsRefused = err.Error()
		}
		al, err := config.RepoAlerts(body)
		switch {
		case err != nil:
			// It counts as off (fail closed); the Setup row offers to
			// turn it on, which shows the file.
			s.Log.Info("repository file: the repository's settings file can't be read, so the status issue is off", "repo", repo, "err", err)
			a.AlertsBroken = true
		case al.Issue:
			a.On = setupcheck.Yes
		}
	}
	s.statusIssue.putAlerts(repo, a)
	return a
}

// waitingLine is one line of the status issue.
type waitingLine struct {
	Text, Link string
	// Action is the link's text: it names where it goes ("See what
	// failed"). Empty reads "See details".
	Action string
	// FYI: nobody has to do anything (a limit that clears by itself, a
	// change Mergepace already made), so it isn't counted.
	FYI bool
}

// waitingLines is repo's Waiting-for-you list as the status issue shows
// it: tests failing on main, the pull requests that wait for people, and
// each Setup problem, from the same reads as All repositories. ok is
// false when they couldn't be read: the issue is then left as it is, never
// closed for want of facts. No outside text goes in: pull requests show by
// number, which the code host links itself.
func (s *Server) waitingLines(ctx context.Context, repo string) (lines []waitingLine, ok bool) {
	if s.Router == nil || s.Setup == nil {
		return nil, false
	}
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		return nil, false
	}
	st, err := s.Router.Status(ctx, repo)
	if err != nil {
		return nil, false
	}
	rows, _, checked := s.Setup.Latest(repo)
	if !checked {
		return nil, false
	}
	// Only ForYou is read here: red false skips the main_red scan.
	ov := s.overviewOf(ctx, repo, s.withCheckHeld(repo, open), false, nil)
	var q *route.Queue // no task items: they are not alerts
	page := s.mergepaceLink(repoPath(repo))
	lines = append(lines, stallLines(s.stuckNow(ctx, repo, st, q), s.Now(), page)...)
	lines = append(lines, limitLines(s.limitHolds(repo, s.Now()), page)...)
	for _, p := range ov.ForYou {
		lines = append(lines, waitingLine{Text: "#" + strconv.Itoa(p.Number) + " " + p.Needs + "."})
	}
	// Tasks held for a person: by reference only, never the title (outside
	// text), read from the cached queue like All repositories does.
	_, _, tasksKnown := s.Router.CachedReadyTasks(repo)
	for _, h := range s.heldNow(ctx, repo, tasksKnown) {
		name := "A task"
		if strings.HasPrefix(h.Ref, "#") {
			name = "Task " + h.Ref
		}
		lines = append(lines, waitingLine{Text: name + " " + heldWaits(h) + ".", Link: page})
	}
	for _, l := range s.appliedWaiting(ctx, repo, s.Now()) {
		l.FYI = true
		lines = append(lines, l)
	}
	setup := s.mergepaceLink(setupAt(repo))
	idStop := s.setupIDStop(ctx, repo) != nil
	off := s.putOff(ctx, repo)
	for _, r := range rows {
		if r.State != setupcheck.Problem || hiddenPutOff(r, off) || (idStop && r.Key == setupcheck.KeyTaskLabel) {
			continue
		}
		lines = append(lines, waitingLine{Text: "Setup: " + r.Title + ".", Link: setup})
	}
	if r, gap := s.agentPlanRow(repo); gap {
		lines = append(lines, waitingLine{Text: "Setup: " + r.Title + ".", Link: setup})
	}
	// "Add the connection": read fresh (one read per sync, not per page
	// view); while it can't be read, as last seen here.
	if r, failed := s.ciOfferRow(ctx, repo); failed || s.ciOfferFailed(repo) {
		if !failed {
			r.Title = "Add the connection"
		}
		lines = append(lines, waitingLine{Text: "Setup: " + r.Title + ".", Link: setup})
	}
	return lines, true
}

// mainRedAlertAfter is how long main must have been red before the status
// issue says so (the stuck item shows from stuck.MainRedAfter; a person is
// told only if it lasts).
const mainRedAlertAfter = 30 * time.Minute

// stallLines are the status issue's lines for the stalls that need a
// person, one per item and kept the same word for word until it clears, so
// the issue is written once when it appears and once when it clears:
// main red for more than mainRedAlertAfter, CI not starting, a start that
// no launcher can serve (none, broken or paused) and a merge the code host
// refused. Only Mergepace's own words and pull request numbers go in: an
// item's Why can carry the code host's answer, so it stays out. page is
// where "Open" leads (the repository's page; "" for none), main red
// included: a link to the failing run would change with each new failing
// run on main, and rewrite the issue while the stall lasts.
func stallLines(items []stuck.Item, now time.Time, page string) []waitingLine {
	var out []waitingLine
	for _, it := range items {
		switch it.Kind {
		case stuck.MainRed:
			if it.Since.IsZero() || now.Sub(it.Since) <= mainRedAlertAfter {
				continue
			}
			out = append(out, waitingLine{Text: "`main` is broken: tests have failed for over 30 min.", Link: page, Action: "See what failed"})
		case stuck.CINotStarted:
			out = append(out, waitingLine{Text: "Tests aren't starting on pull requests.", Link: page, Action: "See why"})
		case stuck.StartBlocked:
			out = append(out, waitingLine{Text: "Some work can't start: no working connection fits it.", Link: page, Action: "See why"})
		case stuck.MergeFailed:
			ref := strings.TrimPrefix(it.Ref, "PR ")
			if !strings.HasPrefix(ref, "#") {
				continue
			}
			out = append(out, waitingLine{Text: ref + " couldn't merge: " + hostName + " refused it.", Link: page, Action: "See why"})
		}
	}
	return out
}

// limitLineText are the status issue's lines for the limits holding work
// back (limitHolds), by code, in the order they are listed: Mergepace's
// own words, with no number or time, so a line stays the same word for
// word while its hold lasts.
var limitLineText = []struct {
	code dispatch.HoldCode
	text string
}{
	{dispatch.HoldBudget, "All agent starts of the last 24 hours are used, so no agent starts. To allow more, raise “Agent starts a day”."},
	{dispatch.HeldBudgetNear, "Most agent starts of the last 24 hours are used."},
	{dispatch.HeldMostAgents, "Work is waiting for a free agent: as many are working as “Agents at once” allows."},
	{dispatch.HoldReviewParallel, "Work is waiting for a free reviewer: as many are working as “How many at once?” under Reviewers allows."},
	{dispatch.HoldHourlyLimit, "Work is waiting: the connections are near their hourly limit."},
	{dispatch.HoldCodeHostLimit, "Work is waiting for " + hostName + "'s request limit to reset."},
}

// limitLines are the status issue's lines for holds, the limits holding
// work back that the Overview shows as banners (#1465; launch design, part
// 3, "Limits that hold work back"): one per kind of limit however many
// holds it has, so the issue is written once when one appears and once
// when it clears. page is where "Open" leads: the Overview, where "Raise
// the limit" is.
func limitLines(holds []limitHold, page string) []waitingLine {
	var out []waitingLine
	for _, l := range limitLineText {
		if slices.ContainsFunc(holds, func(h limitHold) bool { return h.Code == l.code }) {
			out = append(out, waitingLine{Text: l.text, Link: page, Action: "See why", FYI: true})
		}
	}
	return out
}

// mergepaceLink is path on this server's public address, or "" when it
// has none.
func (s *Server) mergepaceLink(path string) string {
	base := strings.TrimRight(s.PublicURL, "/")
	if base == "" {
		return ""
	}
	return base + path
}

// statusIssueBody is the issue's body for lines (none: nothing waits), as
// the design's "Status issue" has it: a bold first line, one line per
// thing that needs a person with a link that names the action, and how to
// turn it off for engineers.
func statusIssueBody(lines []waitingLine, overview string) string {
	var b strings.Builder
	b.WriteString(statusIssueMarker + "\n")
	if len(lines) == 0 {
		b.WriteString("**Nothing needs a person now.** Mergepace reopens this issue when something does.\n")
	} else {
		fyi := slices.DeleteFunc(slices.Clone(lines), func(l waitingLine) bool { return !l.FYI })
		first := "Nothing needs a person now."
		if n := len(lines) - len(fyi); n > 0 {
			first = wording.Count(n, "thing needs", "things need") + " a person."
		}
		b.WriteString("**" + first + "** Mergepace updates this list and closes the issue when nothing is left.\n\n")
		writeWaiting(&b, slices.DeleteFunc(slices.Clone(lines), func(l waitingLine) bool { return l.FYI }))
		if len(fyi) > 0 {
			if len(fyi) < len(lines) {
				b.WriteString("\n")
			}
			b.WriteString("**For your information.** You don't have to do anything about these.\n\n")
			writeWaiting(&b, fyi)
		}
	}
	if overview != "" {
		b.WriteString("\n[Open Mergepace](" + overview + ")\n")
	}
	b.WriteString("\n<details><summary>For engineers</summary>\n\nTo stop these updates, remove `alerts` from `.mergepace.yml`.\n\n</details>\n")
	return b.String()
}

// writeWaiting writes lines as a list, each with its link.
func writeWaiting(b *strings.Builder, lines []waitingLine) {
	for _, l := range lines {
		b.WriteString("- " + l.Text)
		if l.Link != "" {
			b.WriteString(" [" + cmp.Or(l.Action, "See details") + "](" + l.Link + ")")
		}
		b.WriteString("\n")
	}
}

// sameBody compares two issue bodies as the code host keeps them.
func sameBody(a, b string) bool {
	norm := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	return norm(a) == norm(b)
}

// offIssueBody is the status issue's body when it is closed because the
// repository's file turned it off.
const offIssueBody = "**Mergepace closed this issue.** The status issue is turned off.\n\n**Next:** to get it again, add `alerts: {issue: true}` to `.mergepace.yml`."

// syncStatusIssue brings repo's status issue up to date: with the
// repository's own file turning it on, it opens the issue when something
// waits and there is none, updates or reopens it when the list changed,
// and closes it when nothing waits. With the file turning it off, it
// closes Mergepace's open issue once (closeStatusIssueOff). It writes only
// when something changed. A refusal (no permission, issues off) is kept
// for the Setup row and logged.
func (s *Server) syncStatusIssue(ctx context.Context, repo string) {
	if !s.statusIssuesOn() {
		return
	}
	switch a := s.repoAlertsFor(ctx, repo, 0); {
	case a.On == setupcheck.No && !a.AlertsBroken:
		s.closeStatusIssueOff(ctx, repo)
		return
	case a.On != setupcheck.Yes:
		return // not read, or not parsed: nothing changes (fail closed)
	}
	s.statusIssue.clearOffDone(repo) // on again: the next off closes it again
	lines, ok := s.waitingLines(ctx, repo)
	if !ok {
		return
	}
	s.putStatusIssue(ctx, repo, lines)
}

// putStatusIssue makes repo's status issue show lines (none: nothing
// waits), writing only what changed.
func (s *Server) putStatusIssue(ctx context.Context, repo string, lines []waitingLine) {
	defer s.statusIssue.lock(repo)()
	prev, _ := s.statusIssue.getSync(repo)
	note := func(r statusIssueSync, err error) {
		known := true // whether it worked or why not
		if err != nil {
			r.Refused = route.WriteRefusal(err)
			if r.Refused == nil {
				s.Log.Warn("status issue: couldn't update it; trying again next round", "repo", repo, "err", err)
				r.Refused, r.at, known = prev.Refused, prev.at, false // not a refusal: keep what was known
			} else if !errors.Is(prev.Refused, r.Refused) {
				s.Log.Warn("status issue: the code host refused", "repo", repo, "why", r.Refused)
			}
		}
		if known {
			r.at = s.Now()
		}
		s.statusIssue.putSync(repo, r)
		if known {
			s.note(ctx, repo, issueNote(r.Refused, r.at)) // saved only when it changed
		}
	}
	owner, name, _ := strings.Cut(repo, "/")
	if !slices.ContainsFunc(lines, func(l waitingLine) bool { return !l.FYI }) {
		lines = nil // only things to know: they don't open the issue or keep it open
	}
	body := statusIssueBody(lines, s.mergepaceLink(repoPath(repo)))
	num, open, old, err := s.StatusIssues.FindIssue(ctx, owner, name, StatusIssueTitle)
	if err != nil {
		note(statusIssueSync{Number: prev.Number}, err)
		return
	}
	r := statusIssueSync{Number: num}
	// Paused until someone resumes (as "Stop using Mergepace" leaves it):
	// the issue isn't opened or reopened, so a closed one stays closed. An
	// open one is still kept up to date and closed when nothing waits.
	quiet := s.pausedUntilResumed(repo)
	switch {
	case num == 0 && len(lines) == 0:
	case (num == 0 || !open) && quiet:
	case num == 0:
		r.Number, err = s.StatusIssues.CreateIssue(ctx, owner, name, StatusIssueTitle, body)
		if err == nil {
			s.Log.Info("status issue: opened", "repo", repo, "issue", r.Number)
		}
	case len(lines) == 0:
		if open {
			if err = s.StatusIssues.EditIssue(ctx, owner, name, num, body, false); err == nil {
				s.Log.Info("status issue: closed, nothing needs a person", "repo", repo, "issue", num)
			}
		}
	case !open || !sameBody(old, body):
		if err = s.StatusIssues.EditIssue(ctx, owner, name, num, body, true); err == nil && !open {
			s.Log.Info("status issue: reopened", "repo", repo, "issue", num)
		}
	}
	note(r, err)
}

// pausedUntilResumed reports whether repo is paused with no end: only a
// person's Resume ends it.
func (s *Server) pausedUntilResumed(repo string) bool {
	p, known := s.pauseOf(repo)
	return known && p != nil && p.Until.IsZero()
}

// closeStatusIssue closes repo's status issue, when Mergepace opened one
// and it is open, with body. closed is false when there was none to close.
func (s *Server) closeStatusIssue(ctx context.Context, repo, body string) (closed bool, err error) {
	if !s.statusIssuesOn() {
		return false, nil
	}
	defer s.statusIssue.lock(repo)()
	owner, name, _ := strings.Cut(repo, "/")
	num, open, _, err := s.StatusIssues.FindIssue(ctx, owner, name, StatusIssueTitle)
	if err != nil || num == 0 || !open {
		return false, err
	}
	if err := s.StatusIssues.EditIssue(ctx, owner, name, num, body, false); err != nil {
		return false, err
	}
	s.statusIssue.putSync(repo, statusIssueSync{Number: num, at: s.Now()})
	s.Log.Info("status issue: closed", "repo", repo, "issue", num)
	return true, nil
}

// closeStatusIssueOff closes repo's status issue once after the
// repository's file turned it off: the person asked for it to go away, so
// closing Mergepace's own open issue is the asked-for change. It never
// reopens one, and once done (closed, none open, or the code host refused)
// it asks the code host nothing more while the issue stays off; an error
// that isn't a refusal is tried again next round.
func (s *Server) closeStatusIssueOff(ctx context.Context, repo string) {
	if r, ok := s.statusIssue.getSync(repo); ok && r.OffDone {
		return
	}
	closed, err := s.closeStatusIssue(ctx, repo, offIssueBody)
	if err != nil {
		if route.WriteRefusal(err) == nil {
			s.Log.Warn("status issue: couldn't close it after it was turned off; trying again next round", "repo", repo, "err", err)
			return
		}
		s.Log.Warn("status issue: the code host refused closing it after it was turned off", "repo", repo, "why", route.WriteRefusal(err))
	}
	defer s.statusIssue.lock(repo)()
	r, _ := s.statusIssue.getSync(repo)
	r.OffDone = true
	s.statusIssue.putSync(repo, r)
	if closed {
		s.Log.Info("status issue: it was turned off", "repo", repo, "issue", r.Number)
	}
}

// KeepStatusIssues keeps every installed repository's status issue up to date
// until ctx ends: a job on the due-work scheduler, or, without a database
// (one copy), a round every statusIssueEvery, the repositories spread evenly
// over it (no burst on start or on a round). Without the GitHub App, or a
// code host that can keep the issue, it returns at once.
func (s *Server) KeepStatusIssues(ctx context.Context) {
	ctx = background(ctx, "status issue")
	if s.App == nil || !s.statusIssuesOn() {
		return
	}
	if s.Due != nil {
		s.keepStatusIssueJob(ctx)
		return
	}
	wait := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
	// The first round starts at a random point, so copies restarting
	// together don't read at once.
	if !wait(rand.N(statusIssueEvery / 4)) {
		return
	}
	for {
		lctx, cancel := context.WithTimeout(ctx, statusIssueTimeout)
		repos, err := s.App.InstalledRepos(lctx)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("status issue: couldn't list the installed repositories; trying again next round", "err", err)
			}
			if !wait(statusIssueEvery) {
				return
			}
			continue
		}
		s.statusIssue.keep(repos)
		gap := statusIssueEvery
		if len(repos) > 0 {
			gap = statusIssueEvery / time.Duration(len(repos))
		}
		for _, repo := range repos {
			safe.Step(ctx, "status issue", func() {
				rctx, cancel := context.WithTimeout(ctx, statusIssueTimeout)
				defer cancel()
				s.syncStatusIssue(rctx, repo)
			})
			if !wait(gap) {
				return
			}
		}
		if len(repos) == 0 && !wait(gap) {
			return
		}
	}
}

// statusIssueJobName names the status issue's due-work job and its saved
// rows.
const statusIssueJobName = "status-issues"

// keepStatusIssueJob is KeepStatusIssues with a database. The update is one job on the server's scheduler, one pair per
// installed repository, each due again after statusIssueEvery (plus a
// jitter, so the repositories spread out). The pair's lease keeps
// two copies from updating one issue at once. It
// returns when ctx ends.
func (s *Server) keepStatusIssueJob(ctx context.Context) {
	s.registerStatusIssueJob()
	<-ctx.Done()
}

// registerStatusIssueJob adds the job to the scheduler.
func (s *Server) registerStatusIssueJob() {
	err := s.Due.Register(duework.Job{
		Name: statusIssueJobName,
		Loop: true,
		Repos: func(ctx context.Context) ([]string, error) {
			repos, err := s.App.InstalledRepos(ctx)
			if err == nil {
				s.statusIssue.keep(repos)
			}
			return repos, err
		},
		Run: func(rctx context.Context, repo string, now time.Time) (time.Time, error) {
			rctx = background(rctx, "status issue")
			safe.Step(rctx, "status issue", func() {
				cctx, cancel := context.WithTimeout(rctx, statusIssueTimeout)
				defer cancel()
				s.syncStatusIssue(cctx, repo)
			})
			if err := rctx.Err(); err != nil {
				return time.Time{}, err
			}
			return now.Add(statusIssueEvery + rand.N(statusIssueEvery/4)), nil
		},
	})
	if err != nil {
		s.Log.Warn("status issue: couldn't register its job", "err", err)
	}
}

// statusIssueSetup is the status issue's Setup row for repo, and what its
// card offers; ok is false when this server keeps no status issues.
func (s *Server) statusIssueSetup(ctx context.Context, repo string, canEdit bool) (row setupcheck.Row, view *statusIssueView, ok bool) {
	if !s.statusIssuesOn() {
		return setupcheck.Row{}, nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	a := s.repoAlertsFor(ctx, repo, statusIssueFresh)
	synced, _ := s.issueSync(repo)
	f := setupcheck.StatusIssue{Host: hostName, On: a.On, IssuesOff: errors.Is(synced.Refused, route.ErrIssuesOff)}
	view = &statusIssueView{Web: s.webBase(), Links: linksOf(s), Repo: repo, Branch: a.Branch, Exists: a.Exists, Number: synced.Number, CanEdit: canEdit}
	// What the code host allows, read only when it changes the card: the
	// issue is on, or the person may turn it on.
	if host := s.codeHost(); host != nil && (a.On == setupcheck.Yes || canEdit) {
		t := codehost.Plan(ctx, host, repo, codehost.StatusIssue)
		view.Trip = t
		if len(t.Ask) == 0 {
			// The card's fallback link: the install read just now, cached.
			view.Install = s.installPage(ctx, repo)
		}
		switch {
		case t.Unread:
		case t.Ready():
			f.Allowed = setupcheck.Yes
			if errors.Is(synced.Refused, route.ErrNotAllowed) {
				// Accepted since the last round: the tab's number
				// stops counting it now, not at the next round.
				synced.Refused, synced.at = nil, s.Now()
				s.statusIssue.putSync(repo, synced)
				s.note(ctx, repo, issueNote(nil, synced.at))
			}
		default:
			f.Allowed = setupcheck.No
		}
	}
	if f.Allowed == setupcheck.NotRead && errors.Is(synced.Refused, route.ErrNotAllowed) {
		f.Allowed = setupcheck.No
	}
	return setupcheck.StatusIssueRow(f), view, true
}

// statusIssueProblem says whether repo's status issue is on and the last
// update was refused, from memory and the notes Setup reads with its rows
// (issueSync), for the Setup tab's number, which reads nothing more.
func (s *Server) statusIssueProblem(repo string) bool {
	if !s.statusIssuesOn() {
		return false
	}
	a, ok := s.statusIssue.getAlerts(repo)
	r, synced := s.issueSync(repo)
	return ok && synced && a.On == setupcheck.Yes && r.Refused != nil
}

// statusIssueView is what the status issue's Setup card offers.
type statusIssueView struct {
	// Web is the code host's web address, for its links.
	Web string
	// Links makes the addresses of its issue on the repository's own host.
	Links        changeLinks
	Repo, Branch string
	// Exists: the default branch has a .mergepace.yml, so the lines are
	// added by hand (the host's new-file page can't add to a file).
	Exists bool
	// Number is the issue, once Mergepace found or opened it.
	Number  int
	CanEdit bool
	// Why says why the last press of "Open the pull request" opened
	// nothing (settingsWhy); "" when it didn't fail.
	Why string
	// Trip is what the code host still needs to allow (codehost.Plan).
	Trip codehost.Trip
	// Install is where the install's permissions are accepted
	// (installPage); empty: the host's list of installations.
	Install codehost.Link
}

// links are the card's links for row r, in order; copyText is the lines
// to add by hand when the file exists (the Copy fallback), and note what
// to do with them or with the permission.
func (v *statusIssueView) links(r setupcheck.Row) (out []setupLink, copyText, note string) {
	gh := v.Web + "/" + v.Repo
	allow := func() {
		switch {
		case len(v.Trip.Ask) > 0 && v.Trip.Link != "":
			out = append(out, setupLink{Text: v.Trip.Ask[0].Button + " ↗", Href: v.Trip.Link})
			note = "It needs one more permission on " + hostName + ": " + v.Trip.Ask[0].Permission + ". Accept it there first."
		case slices.Contains(v.Trip.Cannot, codehost.StatusIssue):
			note = "Whoever runs this server must first give the Mergepace " + hostName + " App the Issues permission (read and write)."
		}
	}
	switch r.State {
	case setupcheck.Optional:
		if !v.CanEdit || v.Branch == "" {
			return nil, "", ""
		}
		allow()
		// One button opens the pull request; the person merges it. The
		// copy steps stay only for when it couldn't be opened.
		out = append(out, setupLink{Text: "Open the pull request", Primary: true, Action: settingsChangeAction(v.Repo, "status-issue", setupAt(v.Repo)), Reload: true})
		if v.Why == "" {
			break
		}
		more := v.Why
		if v.Exists {
			out = append(out, setupLink{Text: "Turn it on ↗", Href: editLink(v.Web, v.Repo, v.Branch, config.FileName)})
			copyText = config.StatusIssueLines
			more += " Add these lines to " + config.FileName + ", then commit:"
		} else {
			out = append(out, setupLink{Text: "Turn it on ↗", Href: newFileLink(v.Web, v.Repo, v.Branch, config.FileName, config.StatusIssueLines)})
		}
		if note != "" {
			note += " " + more
		} else {
			note = more
		}
	case setupcheck.Problem:
		switch r.Problem {
		case "status_issue_permission":
			allow()
			if len(out) == 0 && !slices.Contains(v.Trip.Cannot, codehost.StatusIssue) {
				if l, ok := installOr(hostWeb(v.Web), v.Repo, v.Install); ok {
					out = append(out, setupLink{Text: l.Text + " ↗", Href: l.URL})
				}
			}
			if v.CanEdit {
				out = append(out, setupLink{Text: "I accepted it, check again", Action: "/r/" + v.Repo + "/setup/" + setupCheck})
			}
			if !strings.Contains(note, "Whoever runs") {
				note = ""
			}
		case "status_issue_issues_off":
			out = append(out, setupLink{Text: "Open settings on GitHub ↗", Href: gh + "/settings"})
		}
	}
	return out, copyText, note
}

// links are the view's change links: its Links, or the main host's at Web.
func (v *statusIssueView) changeLinks() changeLinks {
	if v.Links.Web == "" {
		return changeLinks{Web: v.Web}
	}
	return v.Links
}

// doneLink is the done row's link: the issue once known, else the issues.
func (v *statusIssueView) doneLink() (text, href string) {
	if v.Number > 0 {
		return "Open it ↗", issueURL(v.changeLinks(), v.Repo, v.Number)
	}
	l, ok := hostWeb(v.Web).PageLink(codehost.PageIssues, v.Repo)
	if !ok || l.URL == "" {
		return "Open it ↗", v.Web + "/" + v.Repo
	}
	return l.Text + " ↗", l.URL
}

const (
	// flakyUnitsPerEvent is the most tests one flaky event writes issues
	// for, and flakyOpenMax the most new flaky issues one repository gets
	// in flakyOpenWindow, so a broken run can't fill a repository with
	// issues.
	flakyUnitsPerEvent = 5
	// flakyGroupScan is the most names of one event read for a grouped
	// issue; the issue lists route.FlakyGroupListMax of them.
	flakyGroupScan  = 200
	flakyOpenMax    = 10
	flakyOpenWindow = time.Hour
	// flakyRefusedWait is how long a refusal (no "Issues: write", or
	// issues off) is believed before the code host is asked again.
	flakyRefusedWait = time.Hour
)

// flakyIssueState is what one repository's flaky issues remember in memory
// (only limits: what was opened and commented is read from the issues).
type flakyIssueState struct {
	windowStart time.Time
	opened      int
	refusedAt   time.Time
}

// flakyIssuesOn says whether this server can write flaky test issues.
func (s *Server) flakyIssuesOn() bool {
	if !s.statusIssuesOn() {
		return false
	}
	_, ok := s.StatusIssues.(route.FlakyIssues)
	return ok
}

// flakyIssueNote keeps the limits of repo's flaky issues: it says whether a
// new issue may be opened now (counting it), and whether the code host
// refused lately.
func (st *statusIssueState) flakyAllow(repo string, now time.Time, opening bool) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	k := strings.ToLower(repo)
	f, _ := st.flakyMap().Get(k)
	if !f.refusedAt.IsZero() && now.Sub(f.refusedAt) < flakyRefusedWait {
		return false
	}
	if opening {
		if now.Sub(f.windowStart) >= flakyOpenWindow || f.windowStart.IsZero() {
			f.windowStart, f.opened = now, 0
		}
		if f.opened >= flakyOpenMax {
			return false
		}
		f.opened++
	}
	st.put(k, f)
	return true
}

func (st *statusIssueState) flakyRefused(repo string, now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	k := strings.ToLower(repo)
	f, _ := st.flakyMap().Get(k)
	f.refusedAt = now
	st.put(k, f)
}

// put stores f under k (st.mu held).
func (st *statusIssueState) put(k string, f flakyIssueState) {
	st.flakyMap().Put(k, f)
}

// writeFlakyIssues opens (the first time) or comments on (at most once a
// day) the task issue of each test a flaky event names, when the
// repository's own .mergepace.yml turns flaky.issues on, GitHub issues are
// one of its task sources and the code host allows it. Otherwise it does nothing: Stuck now still shows the test
// with the same text to copy. Everything it writes says only names and
// commit IDs from the event, never outside text as instructions.
//
// An issue it opens this way waits for a person with write access to add
// the task label: a test's name can come from a stranger's pull request
// (writeOwnFlakyIssues is for the repository's own runs).
func (s *Server) writeFlakyIssues(ctx context.Context, repo string, e events.Event, run string) {
	s.flakyIssues(ctx, repo, e, run, false)
}

// writeOwnFlakyIssues is writeFlakyIssues for a flaky event of code only
// people with write access could have run here (ownRunEvent, or an agent's
// report about main): an issue it opens is handed out as Mergepace wrote
// it, while its text stays the same (route.OwnTaskText, #616).
func (s *Server) writeOwnFlakyIssues(ctx context.Context, repo string, e events.Event, run string) {
	s.flakyIssues(ctx, repo, e, run, true)
}

// ownRunEvent says whether a CI run started by event (the git host's name
// for it) ran code already in the repository, put there by someone with
// write access. A pull request's run may be a stranger's, and an event that
// isn't known counts as one (fail closed).
func ownRunEvent(event string) bool {
	switch event {
	case "push", "schedule", "workflow_dispatch", "merge_group":
		return true
	}
	return false
}

// approveOpened saves body, the text of issue n that Mergepace just opened
// with the task label, as approved by by: the person who pressed the button
// (their access was asked fresh for the press), or route.OwnTaskText for
// one Mergepace opens itself. The label comes from Mergepace's own App,
// which approves nothing, so without this the task is never handed out
// (#616). With no store of task texts, or nobody signed in, nothing is
// saved and the issue waits for a person's label, as before.
func (s *Server) approveOpened(ctx context.Context, repo string, n int, body, by string) error {
	texts := s.taskTexts()
	if texts == nil || by == "" {
		return nil
	}
	// The git host's time of the text isn't known here (zero): that only
	// makes the edited-after-label hold stricter.
	return texts.ApproveTaskText(ctx, repo, "#"+strconv.Itoa(n), route.TextKey(body), by, s.Now(), time.Time{})
}

// approveFlaky saves the text of issue n, just opened, as Mergepace's own
// when own is true. A failure leaves the issue waiting for a person's
// label, and is only logged.
func (s *Server) approveFlaky(ctx context.Context, repo string, n int, body string, own bool) {
	if !own {
		return
	}
	if err := s.approveOpened(ctx, repo, n, body, route.OwnTaskText); err != nil {
		s.Log.Warn("flaky tests: couldn't save the new issue's text, so it waits for a person to add the task label", "repo", repo, "issue", n, "err", err)
	}
}

func (s *Server) flakyIssues(ctx context.Context, repo string, e events.Event, run string, own bool) {
	if !s.flakyIssuesOn() || !flakyTasksOn(ctx, s, repo, statusIssueFresh) {
		return
	}
	// The issue is a task only when GitHub issues are one of the repository's
	// task sources, so write nothing otherwise (and when the sources can't
	// be read): Stuck now still shows the test.
	if cfg, err := s.repoConfigSaved(ctx, repo); err != nil || !cfg.SourceOn(config.SourceGitHub) {
		return
	}
	w := s.StatusIssues.(route.FlakyIssues)
	owner, name, _ := strings.Cut(repo, "/")
	// Tests that fail together share a cause: one issue for the job, never
	// one per test (route.FlakyTogether). Only the count decides.
	if all, _, jobOnly := route.FlakyUnitFiles(e.Detail, flakyGroupScan); !jobOnly && len(all) >= route.FlakyTogether {
		s.writeFlakyGroup(ctx, w, repo, owner, name, all, e.Detail, run, own)
		return
	}
	names, files, jobOnly := route.FlakyUnitFiles(e.Detail, flakyUnitsPerEvent)
	for i, n := range names {
		if !s.statusIssue.flakyAllow(repo, s.Now(), false) {
			return
		}
		if !s.writeFlakyIssue(ctx, w, repo, owner, name, n, files[i], jobOnly, e.Detail, run, own) {
			return
		}
	}
}

// writeFlakyIssue does one test's write; false means stop (refused or
// failed: the next flaky event tries again).
func (s *Server) writeFlakyIssue(ctx context.Context, w route.FlakyIssues, repo, owner, name, test, file string, jobOnly bool, detail, run string, own bool) bool {
	defer s.statusIssue.lock(repo)()
	fail := func(err error) bool {
		if r := route.WriteRefusal(err); r != nil {
			s.statusIssue.flakyRefused(repo, s.Now())
			s.Log.Info("flaky tests: the code host refused to write the issue, so Stuck now only (Mergepace needs Issues: write, and issues turned on)", "repo", repo, "why", r)
		} else {
			s.Log.Warn("flaky tests: couldn't write the issue; the next flaky event tries again", "repo", repo, "err", err)
		}
		return false
	}
	title := route.FlakyIssueTitle(test)
	num, open, err := w.FindTitledIssue(ctx, owner, name, title)
	if err != nil {
		return fail(err)
	}
	if num == 0 {
		if !s.statusIssue.flakyAllow(repo, s.Now(), true) {
			return false
		}
		labels := s.flakyIssueLabels(ctx, repo)
		body := route.FlakyIssueBody(test, jobOnly, detail, run, file)
		n, err := w.OpenIssue(ctx, owner, name, title, body, labels)
		if err != nil {
			return fail(err)
		}
		s.Log.Info("flaky tests: opened the issue", "repo", repo, "issue", n)
		s.approveFlaky(ctx, repo, n, body, own)
		return true
	}
	// A closed issue opens again, with one comment (#331): the test is
	// flaky again, whoever closed it. A code host that can't open it
	// again only gets the comment, at most once a day.
	if closer, ok := w.(route.FlakyCloser); ok && !open {
		if err := closer.ReopenIssue(ctx, owner, name, num); err != nil {
			return fail(err)
		}
		s.Log.Info("flaky tests: opened the issue again", "repo", repo, "issue", num)
		if err := w.AddComment(ctx, owner, name, num, route.FlakyIssueReopenComment(test, jobOnly, detail, run)); err != nil {
			return fail(err)
		}
		return true
	}
	recent, err := w.ActiveSince(ctx, owner, name, num, s.Now().Add(-route.FlakyCommentEvery))
	if err != nil {
		return fail(err)
	}
	if recent {
		return true
	}
	if err := w.AddComment(ctx, owner, name, num, route.FlakyIssueComment(test, jobOnly, detail, run)); err != nil {
		return fail(err)
	}
	return true
}

// quarantinedFailed is route.Router.QuarantinedFailed: a quarantined test
// failed on main. Each commit and test is written once (saved, so a
// restart or another copy doesn't repeat it), on a worker, never on the
// caller's path.
func (s *Server) quarantinedFailed(_ context.Context, repo string, f route.QuarantinedFailure) {
	if !s.flakyIssuesOn() {
		return
	}
	key := "quarantined:" + f.SHA + ":" + f.Test
	s.webhookWork().add("quarantined|"+strings.ToLower(repo)+"|"+f.SHA+"|"+f.Test, false, func() {
		ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "webhook"), mainRunWait)
		defer cancel()
		if !s.firstEventOnce(repo, key) {
			return
		}
		s.writeQuarantinedFailure(ctx, repo, f)
	})
}

// writeQuarantinedFailure comments on the flaky issue of a quarantined
// test that failed on main, at most once a day, under the same rules as
// writeFlakyIssues (flaky.issues on, GitHub issues a task source). An
// issue that is closed stays as it is.
func (s *Server) writeQuarantinedFailure(ctx context.Context, repo string, f route.QuarantinedFailure) {
	if !s.flakyIssuesOn() || !flakyTasksOn(ctx, s, repo, statusIssueFresh) {
		return
	}
	if cfg, err := s.repoConfigSaved(ctx, repo); err != nil || !cfg.SourceOn(config.SourceGitHub) {
		return
	}
	if !s.statusIssue.flakyAllow(repo, s.Now(), false) {
		return
	}
	w := s.StatusIssues.(route.FlakyIssues)
	owner, name, _ := strings.Cut(repo, "/")
	defer s.statusIssue.lock(repo)()
	num := f.Issue
	if num == 0 {
		n, open, err := w.FindTitledIssue(ctx, owner, name, route.FlakyIssueTitle(f.Test))
		if err != nil || n == 0 || !open {
			return
		}
		num = n
	}
	recent, err := w.ActiveSince(ctx, owner, name, num, s.Now().Add(-route.FlakyCommentEvery))
	if err != nil || recent {
		return
	}
	run := ""
	if f.RunID != 0 {
		run = fmt.Sprintf("%s/%s/actions/runs/%d", s.webBase(), repo, f.RunID)
	}
	if err := w.AddComment(ctx, owner, name, num, route.QuarantinedFailureComment(f.Test, f.SHA, run)); err != nil {
		if r := route.WriteRefusal(err); r != nil {
			s.statusIssue.flakyRefused(repo, s.Now())
		} else {
			s.Log.Warn("flaky tests: couldn't comment on the quarantined test's issue", "repo", repo, "err", err)
		}
	}
}
