package web

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// hostEntry is what the repository page last learned by reading the
// repository itself from the git host.
type hostEntry struct {
	checked time.Time // the last read
	okAt    time.Time // the last read that worked; zero if none since start
	unread  bool      // the last read was refused or not found
	slow    bool      // the last read failed for another reason
	// reading is open while a read of the repository runs in the
	// background (hostRead), and closed when it ends; nil when none runs.
	reading chan struct{}
}

const (
	hostRecheck = 15 * time.Second // how long a read is reused across page loads
	hostKept    = 2000             // repositories remembered (bounded memory)
)

// limiter is a git host client that knows, without asking the host,
// whether a repository's rate limit is used up (github.Client.Limited).
type limiter interface {
	Limited(owner, name string) error
}

// personReader is a git host client that can read for a signed-in person
// with their own token, so pages keep loading on the person's own limit
// and the installation's budget stays for merges, dispatch and merge
// checks (github.Client.AsPerson; #3943).
type personReader interface {
	AsPerson(ctx context.Context, login, token string) context.Context
}

// asPerson is ctx with the git host reads made for the person signed in
// on r, with their own token, when a recent check found they can open repo
// (auth's ReadToken); ctx unchanged otherwise (no sign-in, no check yet, a
// source that reads only as the installation). The source still checks
// that the installation reaches repo and reads it itself when the person's
// read fails, and access answers never use the person's token, so only
// whose limit pays for a read changes.
func (s *Server) asPerson(ctx context.Context, r *http.Request, repo string) context.Context {
	if s.Auth == nil || s.Router == nil || s.Router.SrcOf(repo) == nil {
		return ctx
	}
	pr, ok := s.Router.SrcOf(repo).(personReader)
	if !ok {
		return ctx
	}
	login, tok, ok := s.Auth.ReadToken(r, repo)
	if !ok {
		return ctx
	}
	return pr.AsPerson(ctx, login, tok)
}

// hostLimit is the rate limit in force for repo, without calling the git
// host; nil when none is (or the source can't tell).
func (s *Server) hostLimit(repo string) integration.Limit {
	if s.Router == nil || s.Router.SrcOf(repo) == nil {
		return nil
	}
	lm, ok := s.Router.SrcOf(repo).(limiter)
	if !ok {
		return nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	if l, ok := integration.AsLimit(lm.Limited(owner, name)); ok {
		return l
	}
	return nil
}

// limitBanner says that repo's git host limit is used up, in the ui
// design's host_slow form (what's happening, numbers from when, what
// Mergepace does, agents keep their tasks): "GitHub's API limit for this
// installation is used up until 13:00 UTC (in 8 min). Numbers are from
// 12:41 UTC (11 minutes ago) and update after the reset; agents keep the tasks
// they hold." (with the date when the numbers are from another UTC day, as
// sinceText writes it). Only the Overview shows it, below its answer card,
// with a "What to do" link (the "hostlimit" template; #3182).
func (s *Server) limitBanner(repo string, l integration.Limit) string {
	now := s.Now()
	msg := l.LimitText(now)
	s.mu.Lock()
	e := s.hostSeen[repo]
	s.mu.Unlock()
	if !e.okAt.IsZero() {
		return msg + " Numbers are from " + sinceText(e.okAt, now) + " (" + agoText(now.Sub(e.okAt)) + ") and update after the reset; agents keep the tasks they hold."
	}
	return msg + " Numbers update after the reset; agents keep the tasks they hold."
}

// hostNotice says whether repo can't be read at all (the page shows one
// "can't read" page), or is readable but the git host isn't answering now
// (banner, with the time of the last good read), or its API limit is used
// up (limit: one sentence with the reset time; banner is then empty, so
// the page says it once). All empty when routing is off or all is well.
//
// It never waits on the git host (#3373): it answers from the last read
// kept (hostSeen) at once and, when that is hostRecheck old or there is
// none yet, starts the next read in the background (hostRead), so a stalled
// git host doesn't hold every tab. With no read kept yet (as after a
// restart) the page shows no banner; the next load after the read answers
// shows what it found. While a limit is in force that read fails at once,
// without calling the git host.
func (s *Server) hostNotice(ctx context.Context, repo string) (unreadable bool, banner, limit string) {
	if s.Router == nil || s.Router.SrcOf(repo) == nil {
		return false, "", ""
	}
	// A low budget is said in the banner, but the check below still runs
	// (an unreadable repository is still found). While a limit is used up,
	// that read fails at once without calling the git host.
	low := ""
	if l := s.hostLimit(repo); l != nil {
		low = s.limitBanner(repo, l)
	}
	now := s.Now()
	if at := s.Router.LastRead(repo); !at.IsZero() && now.Sub(at) < hostRecheck {
		// The router read the repository just now: that answers it, with
		// no read of its own (#573).
		s.mu.Lock()
		e := s.hostSeen[repo]
		e.checked, e.okAt, e.unread, e.slow = at, at, false, false
		s.keepHostLocked(repo, e)
		s.mu.Unlock()
		return false, "", low
	}
	s.mu.Lock()
	e, seen := s.hostSeen[repo]
	if (!seen || now.Sub(e.checked) >= hostRecheck) && e.reading == nil {
		done := make(chan struct{})
		next := e
		next.reading = done
		if s.keepHostLocked(repo, next) {
			s.goBackground("host check", func() { s.hostRead(ctx, repo, done) })
		}
	}
	s.mu.Unlock()
	// GitHub's health (hostStatus) is said here too, so a merge check or a
	// dispatch that found it down shows the banner before this page's own
	// read has.
	down := s.hostStatus().State == integration.Unavailable
	switch {
	case !seen && !down:
		return false, "", low
	case e.unread:
		return true, "", ""
	case low != "":
		return false, "", low
	case (e.slow || down) && e.okAt.IsZero():
		return false, "GitHub isn't answering. Mergepace tries again every minute.", ""
	case e.slow || down:
		return false, "GitHub isn't answering. Numbers are from " + sinceText(e.okAt, now) + " (" + agoText(now.Sub(e.okAt)) + ").", ""
	}
	return false, "", ""
}

// hostStatus is whether GitHub is answering, as every call to it recorded
// (github.Client.Status): the one place pages, the router and the merge
// check read it from. Working when there is no GitHub client.
func (s *Server) hostStatus() integration.Status {
	if s.GitHub == nil {
		return integration.Status{State: integration.Working}
	}
	return s.GitHub.Status()
}

// hostWait is how long the shared backoff says to leave GitHub alone after
// it failed repeatedly (0: call it now).
func (s *Server) hostWait() time.Duration {
	if s.GitHub == nil {
		return 0
	}
	return s.GitHub.RetryIn()
}

// hostRead reads repo from the git host for hostNotice, in the background
// (within 10 seconds, whatever the page that started it does), keeps what
// it learned and closes done. Only one runs per repository at a time: the
// entry's reading is done until it ends. A read the API limit refused
// changes nothing (the limit is said from hostLimit, and the next page
// load reads again, which fails at once while it lasts).
func (s *Server) hostRead(ctx context.Context, repo string, done chan struct{}) {
	defer close(done)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	owner, name, _ := strings.Cut(repo, "/")
	_, err := s.Router.SrcOf(repo).DefaultBranch(ctx, owner, name)
	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	e, seen := s.hostSeen[repo]
	if !seen || e.reading != done {
		return // not this read's entry any more
	}
	e.reading = nil
	if _, ok := integration.AsLimit(err); ok {
		if e.checked.IsZero() && e.okAt.IsZero() {
			// Nothing learned: drop the empty entry, so the next page load
			// reads again.
			delete(s.hostSeen, repo)
			return
		}
		s.keepHostLocked(repo, e)
		return
	}
	e.checked = now
	switch {
	case err == nil:
		e.okAt, e.unread, e.slow = now, false, false
	case cantRead(err):
		e.unread, e.slow = true, false
	default:
		e.unread, e.slow = false, true
	}
	s.keepHostLocked(repo, e)
}

// keepHostLocked keeps e as repo's entry in hostSeen, which holds at most
// hostKept repositories: when it is full, the entries not being read are
// dropped (a read in progress keeps its entry, so a repository never has
// two reads at once). False, and nothing kept, when it is still full: as
// many reads as hostKept run, and this one waits for a later page load.
// s.mu must be held.
func (s *Server) keepHostLocked(repo string, e hostEntry) bool {
	if s.hostSeen == nil {
		s.hostSeen = map[string]hostEntry{}
	}
	if _, ok := s.hostSeen[repo]; !ok && len(s.hostSeen) >= hostKept {
		for k, v := range s.hostSeen {
			if v.reading == nil {
				delete(s.hostSeen, k)
			}
		}
		if len(s.hostSeen) >= hostKept {
			return false
		}
	}
	s.hostSeen[repo] = e
	return true
}

// apiUser is a git host client that counts its calls per installation,
// across server copies when it can (github.Client.HourUse).
type apiUser interface {
	HourUse(ctx context.Context, owner, name string) (github.HourUse, bool)
}

// callerWords are the callers' names in plain words, for the API use line
// (integration.WithCaller names them). A name not listed shows as it is.
var callerWords = map[string]string{
	"merge check":  "merge checks",
	"page":         "pages",
	"rules page":   "pages",
	"dispatcher":   "dispatcher",
	"report":       "report",
	"webhook":      "GitHub events",
	"connector":    "agents",
	"api":          "API",
	"agent checks": "agent checks",
	"digest":       "digest",
	"refresher":    "refreshes",
	"app":          "GitHub App",
	"stats":        "stats",
	"other":        "other",
}

// apiUseLine says how much of repo's git host API budget is used this
// hour, for admins, summed across server copies: "GitHub calls this hour:
// 1,240 of 5,000 (merge checks 610, pages 300, dispatcher 200, report 130;
// 700 of them answered from the cache) · 3,760 left until 13:00 UTC." Empty
// when the source doesn't count calls or none was made yet.
func (s *Server) apiUseLine(repo string) string {
	if s.Router == nil || s.Router.SrcOf(repo) == nil {
		return ""
	}
	u, ok := s.Router.SrcOf(repo).(apiUser)
	if !ok {
		return ""
	}
	owner, name, _ := strings.Cut(repo, "/")
	use, ok := u.HourUse(context.Background(), owner, name)
	if !ok {
		return ""
	}
	return apiUseText(use)
}

// apiUseText is apiUseLine's words for use.
func apiUseText(use github.HourUse) string {
	total := callTotal(use.Calls)
	names, by := byWords(use.Calls)
	msg := "GitHub calls this hour: " + digits(total)
	if use.Limit > 0 {
		msg += " of " + digits(use.Limit)
	}
	var parts []string
	for _, w := range names {
		parts = append(parts, w+" "+digits(by[w]))
	}
	inside := strings.Join(parts, ", ")
	if use.FromCache > 0 {
		if inside != "" {
			inside += "; "
		}
		inside += digits(use.FromCache) + " of them answered from the cache"
	}
	if inside != "" {
		msg += " (" + inside + ")"
	}
	if use.Remaining >= 0 && use.Limit > 0 {
		msg += " · " + digits(use.Remaining) + " left"
		if !use.Reset.IsZero() {
			msg += " until " + use.Reset.UTC().Format("15:04") + " UTC"
		}
	}
	msg += "."
	if use.Elsewhere > 0 {
		if use.AllCopies {
			msg += " GitHub counted " + digits(use.Elsewhere) + " more calls than Mergepace made: another tool using the same app."
		} else {
			// This copy's counts only (no database, or it didn't answer).
			msg += " GitHub counted " + digits(use.Elsewhere) + " more calls than this server made: another tool using the same app, another copy of this server, or this server before it restarted."
		}
	}
	return msg
}

// digits writes n with a comma between thousands: 1,240.
func digits(n int) string { return orglimits.Thousands(n) }

// apiPast is a git host client that keeps its calls per installation for
// past hours, across server copies (github.Client.PastHours).
type apiPast interface {
	PastHours(ctx context.Context, owner, name string, n int) ([]github.HourCalls, error)
}

// reportCallers is how many callers "Main callers" names; the rest are
// summed as "everything else".
const reportCallers = 5

// reportCalls is the Report's "GitHub calls" card (#3312): the
// installation's calls this hour against GitHub's limit, the main callers
// in plain words (callerWords), the answers from the cache, when the limit
// resets, and the busiest hour of the last 24. It reads the counts already
// kept (HourUse, PastHours) and never calls GitHub.
type reportCalls struct {
	// Lines are the card's sentences, with times as "15:04 UTC" text for
	// localTimes.
	Lines []string
	// NoDatabase is true when the last 24 hours (and other server copies'
	// calls) can't be shown without a database; HostingDoc is its "How"
	// link, "" when there is none.
	NoDatabase bool
	HostingDoc string
}

// reportCallsFor is repo's "GitHub calls" card; nil when Mergepace isn't
// connected to a git host (the Report then has nothing to count).
func (s *Server) reportCallsFor(ctx context.Context, repo string) *reportCalls {
	if s.Router == nil || s.Router.SrcOf(repo) == nil {
		return nil
	}
	v := &reportCalls{}
	u, ok := s.Router.SrcOf(repo).(apiUser)
	if !ok {
		v.Lines = []string{"Mergepace doesn't count the calls of this connection, so there is nothing to show here."}
		return v
	}
	owner, name, _ := strings.Cut(repo, "/")
	use, known := u.HourUse(ctx, owner, name)
	var past []github.HourCalls
	pastErr := errNoPast
	if p, ok := s.Router.SrcOf(repo).(apiPast); ok {
		past, pastErr = p.PastHours(ctx, owner, name, github.PastHoursMax-1)
	}
	if errors.Is(pastErr, github.ErrNoCallStore) || errors.Is(pastErr, errNoPast) {
		v.NoDatabase = true
		if base := s.docsOutside(); base != "" {
			v.HostingDoc = base + "/hosting.md"
		}
	}
	v.Lines = reportCallsText(use, known, past, pastErr, s.Now())
	return v
}

// errNoPast is reportCallsFor's error when the source keeps no past hours.
var errNoPast = errors.New("no past hours kept")

// callsWord is "1 call" or "1,240 calls".
func callsWord(n int) string {
	if n == 1 {
		return "1 call"
	}
	return digits(n) + " calls"
}

// callTotal is the calls in calls, every caller's.
func callTotal(calls map[string]int) int {
	n := 0
	for _, v := range calls {
		if v > 0 {
			n += v
		}
	}
	return n
}

// byWords is calls summed by their plain words (callerWords), most first,
// a tie by name.
func byWords(calls map[string]int) ([]string, map[string]int) {
	by := map[string]int{}
	for caller, n := range calls {
		if n <= 0 {
			continue
		}
		w := callerWords[caller]
		if w == "" {
			w = caller
		}
		by[w] += n
	}
	names := make([]string, 0, len(by))
	for w := range by {
		names = append(names, w)
	}
	sort.Slice(names, func(i, j int) bool {
		if by[names[i]] != by[names[j]] {
			return by[names[i]] > by[names[j]]
		}
		return names[i] < names[j]
	})
	return names, by
}

// reportCallsText is the "GitHub calls" card's sentences for this hour's
// use (known false: no call counted yet) and the past hours (past, or
// pastErr when they couldn't be read), at now. What's left is said only
// while GitHub's window it was counted in lasts. For example:
//
//	This hour: 1,240 calls to GitHub, against a limit of 5,000 an hour; 3,760 left until 13:00 UTC.
//	Main callers: merge checks 610, pages 300, dispatcher 200, report 130.
//	700 of them were answered from the cache, which GitHub doesn't count.
//	Busiest hour in the last 24 hours: 2,100 calls, from Fri Nov 20, 21:00 UTC, mostly merge checks.
func reportCallsText(use github.HourUse, known bool, past []github.HourCalls, pastErr error, now time.Time) []string {
	total := 0
	if known {
		total = callTotal(use.Calls)
	}
	var lines []string
	if total == 0 && (pastErr != nil || len(past) == 0) {
		// Nothing counted yet: say so in one line, and when it shows.
		lines = []string{"No calls to GitHub counted yet this hour. They show here as soon as Mergepace reads this repository; reload the page in a minute."}
		if line := peopleLine(use); line != "" {
			lines = append(lines, line)
		}
		return lines
	}
	line := "This hour: " + callsWord(total) + " to GitHub"
	if known && use.Limit > 0 {
		line += ", against a limit of " + digits(use.Limit) + " an hour"
		if use.Remaining >= 0 && now.Before(use.Reset) {
			line += "; " + digits(use.Remaining) + " left"
			line += " until " + use.Reset.UTC().Format("15:04") + " UTC"
		}
	}
	lines = append(lines, line+".")
	if total > 0 {
		names, by := byWords(use.Calls)
		var parts []string
		rest := 0
		for i, w := range names {
			if i < reportCallers {
				parts = append(parts, w+" "+digits(by[w]))
			} else {
				rest += by[w]
			}
		}
		if rest > 0 {
			parts = append(parts, "everything else "+digits(rest))
		}
		lines = append(lines, "Main callers: "+strings.Join(parts, ", ")+".")
		if use.FromCache > 0 {
			lines = append(lines, digits(min(use.FromCache, total))+" of them were answered from the cache, which GitHub doesn't count.")
		}
	}
	if line := endpointsLine(use.Endpoints); line != "" {
		lines = append(lines, line)
	}
	if line := peopleLine(use); line != "" {
		lines = append(lines, line)
	}
	if use.Elsewhere > 0 {
		if use.AllCopies {
			lines = append(lines, "GitHub counted "+digits(use.Elsewhere)+" more calls than Mergepace made: another tool using the same app.")
		} else {
			lines = append(lines, "GitHub counted "+digits(use.Elsewhere)+" more calls than this server made: another tool using the same app, another copy of this server, or this server before it restarted.")
		}
	}
	switch {
	case errors.Is(pastErr, github.ErrNoCallStore) || errors.Is(pastErr, errNoPast):
		// The template says what the last 24 hours need.
	case pastErr != nil:
		lines = append(lines, "Couldn't read the last 24 hours this time. Reload the page to try again.")
	default:
		best, bestN := -1, total
		for i, h := range past {
			if n := callTotal(h.Calls); n > bestN {
				best, bestN = i, n
			}
		}
		if best < 0 {
			lines = append(lines, "Busiest hour in the last 24 hours: this one.")
			break
		}
		h := past[best]
		names, _ := byWords(h.Calls)
		line := "Busiest hour in the last 24 hours: " + callsWord(bestN) + ", from " + whenText(h.Hour)
		if len(names) > 0 {
			line += ", mostly " + names[0]
		}
		lines = append(lines, line+".")
	}
	return lines
}

// peopleLine is the card's line on the calls pages made with signed-in
// people's own GitHub sign-in this hour (#3943), apart from the
// installation's: they count against each person's own limit. "" when
// there were none. This server copy's counts only.
func peopleLine(use github.HourUse) string {
	if use.People <= 0 {
		return ""
	}
	line := "Pages also made " + callsWord(use.People) + " with signed-in people's own GitHub sign-in (this copy of Mergepace)"
	if use.PeopleFromCache > 0 {
		line += ", " + digits(min(use.PeopleFromCache, use.People)) + " of them answered from the cache"
	}
	return line + ". Those count against each person's own limit, not this installation's."
}

// reportEndpoints is how many endpoints the "GitHub calls" card names.
const reportEndpoints = 5

// endpointsLine is the card's line on which GitHub endpoints this server
// copy's counted calls went to most this hour (#3121), so the reads worth
// replacing with events show; "" when none were counted.
func endpointsLine(by map[string]int) string {
	if len(by) == 0 {
		return ""
	}
	names := make([]string, 0, len(by))
	for n := range by {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if by[names[i]] != by[names[j]] {
			return by[names[i]] > by[names[j]]
		}
		return names[i] < names[j]
	})
	var parts []string
	for i, n := range names {
		if i == reportEndpoints {
			break
		}
		parts = append(parts, n+" "+digits(by[n]))
	}
	return "Counted by GitHub, most this hour (this copy of Mergepace): " + strings.Join(parts, ", ") + "."
}

// frameAfter is a timer for how long the page frame waits for a read (tests
// replace it with a fake clock).
func (s *Server) frameAfter(d time.Duration) <-chan time.Time {
	if s.frameAfterFn != nil {
		return s.frameAfterFn(d)
	}
	return time.After(d)
}

// frameSetup is repo's last Setup numbers for the page frame and the
// refresh under way.
type frameSetup struct {
	st      setupState
	known   bool
	reading chan struct{} // open while a refresh runs; at most one per repository
}

// frameSetupState is setupStateFor for the page frame (the Setup badge, the
// menu's "Set up"). It never holds a page for more than frameWait: a slow
// read goes on in the background, one per repository at a time, and the
// page shows the numbers kept from the last read; known is false when there
// are none yet (the next load shows them).
func (s *Server) frameSetupState(ctx context.Context, repo string) (st setupState, known bool) {
	s.mu.Lock()
	if s.frameSetups == nil {
		s.frameSetups = map[string]*frameSetup{}
	}
	e := s.frameSetups[repo]
	if e == nil {
		if len(s.frameSetups) >= hostKept {
			for k, v := range s.frameSetups {
				if v.reading == nil {
					delete(s.frameSetups, k)
				}
			}
			if len(s.frameSetups) >= hostKept {
				s.mu.Unlock()
				return setupState{}, false
			}
		}
		e = &frameSetup{}
		s.frameSetups[repo] = e
	}
	if e.reading == nil {
		done := make(chan struct{})
		e.reading = done
		bg := context.WithoutCancel(ctx)
		s.goBackground("page frame setup", func() {
			defer close(done)
			bg, cancel := context.WithTimeout(bg, 10*time.Second)
			defer cancel()
			st := s.setupStateFor(bg, repo)
			s.mu.Lock()
			defer s.mu.Unlock()
			if e.reading == done {
				e.reading = nil
			}
			e.st, e.known = st, true
		})
	}
	done := e.reading
	s.mu.Unlock()
	select {
	case <-done:
	case <-s.frameAfter(pageWait(frameWait)):
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return e.st, e.known
}
