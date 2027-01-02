package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// workerLine is one waiting worker on the repository's Agents tab.
type workerLine struct {
	By   string
	Role string
	// Name is its agent and its computer ("Codex on build-1"), "" when
	// it says neither.
	Name string
	// Next is when an agent that couldn't work is tried again (zero: not
	// said, or it isn't one).
	Next  time.Time
	Users string // who its agents run as, in plain words; "" when it didn't say
	// Agent: its agent isn't ready, in plain words ("" when it is); Run,
	// the one command to run on its machine, and InContainer, the same in
	// the worker's container ("" when Mergepace doesn't know the agent).
	Agent, Run, InContainer string
	// Update: the worker is too old for this server (it was told so and
	// stopped); UpdateLine is the line to update it on its machine ("" when
	// this server can't make one).
	Update     bool
	UpdateLine string
	// Start is the command that starts the worker again on its computer,
	// without the PATH and with its setup's name where it needs one
	// (#1798). Left: it doesn't wait on this server copy now (it may be
	// busy, waiting on another copy or stopped, so the page says nothing
	// of which), and waited here in the last day.
	Start string
	Left  bool
	// At is when one that left was last here.
	At time.Time
	// Key is the worker key's ID (never the key), to match saved starts.
	Key string
	// Busy is "works on #55" for a computer whose agent works now, and
	// Href the link to that task or change ("" when it names none). Such
	// a computer stays listed: one line, however many runs it has.
	Busy, Href string
}

// computersWait bounds one save of a computer, and one read for the
// Agents page.
const computersWait = 2 * time.Second

// computerOf is w's computer as it is saved once its wait ended at now
// (h.mu held): no key, no address, only the key's ID.
func computerOf(w *waiter, now time.Time) workerstate.Computer {
	repos := make([]string, 0, len(w.repos))
	for r := range w.repos {
		repos = append(repos, r)
	}
	sort.Strings(repos)
	return workerstate.Computer{KeyID: w.key.Nonce, Repos: repos, Role: w.key.Role, Machine: w.machine, Agent: w.agentName, Start: w.start, At: now}
}

// book is where the computers of every server copy are kept: the shared
// waits' database, when it keeps them; nil with one copy and no database.
func (h *workHub) book() workerstate.Book {
	if sh := h.shared(); sh != nil {
		if b, ok := sh.db.(workerstate.Book); ok {
			return b
		}
	}
	return nil
}

// saveComputer saves c, a computer whose wait just ended, for every
// server copy. Never with h.mu held. On a failure, the key's next wait
// saves it again.
func (h *workHub) saveComputer(ctx context.Context, c workerstate.Computer) error {
	b := h.book()
	if b == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), computersWait)
	defer cancel()
	err := b.SaveComputer(ctx, c)
	if err != nil {
		h.mu.Lock()
		h.left.Unsaved(c.KeyID)
		h.mu.Unlock()
	}
	if errors.Is(err, ErrNoDatabase) {
		return nil
	}
	return err
}

// computersOf is repo's computers for the Agents page's Connections: those
// that wait now and those that left, on any server copy. When the saved
// ones can't be read, this copy's own, as waitingWorkers lists them.
func computersOf(ctx context.Context, s *Server, repo string) []workerLine {
	var saved []workerstate.Computer
	read := false
	if b := s.hub.book(); b != nil && repo != "" {
		ctx, cancel := context.WithTimeout(ctx, pageWait(computersWait))
		got, err := b.ComputersLeft(ctx, repo, s.Now())
		cancel()
		if err == nil {
			saved, read = got, true
		} else if !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("reading the computers that left", "repo", repo, "err", err)
		}
	}
	lines := workersWith(s, repo, saved, read)
	return withBusy(ctx, s, repo, lines, saved)
}

// withBusy marks the computers of lines that work now, from the saved
// starts that still run (so it is the same on every server copy and after
// a restart), and lists one that works and isn't waiting or saved as left.
// When the starts can't be read, lines stay as they are.
func withBusy(ctx context.Context, s *Server, repo string, lines []workerLine, saved []workerstate.Computer) []workerLine {
	if s.Launch.Store == nil || repo == "" {
		return lines
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(computersWait))
	defer cancel()
	now := s.Now()
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, now.Add(-startRunLimit))
	if err != nil {
		s.Log.Warn("reading the starts that work on computers", "repo", repo, "err", err)
		return lines
	}
	by := map[string][]dispatch.BusyRun{}
	var order []string
	for _, b := range dispatch.BusyRuns(starts, now) {
		if _, ok := by[b.Holder]; !ok {
			order = append(order, b.Holder)
		}
		by[b.Holder] = append(by[b.Holder], b)
	}
	for _, key := range order {
		runs := by[key]
		i := slices.IndexFunc(lines, func(l workerLine) bool { return l.Key == key })
		if i < 0 {
			l := workerLine{By: "this server", Key: key}
			for _, c := range saved {
				if c.KeyID == key {
					l.Role = c.Role
					l.Name = workerstate.Agent{Title: agentTitle(c.Agent), Machine: workerstate.Machine(c.Machine)}.Name()
				}
			}
			lines = append(lines, l)
			i = len(lines) - 1
		}
		lines[i].Left = false
		lines[i].Start = ""
		lines[i].Busy = "works on " + busyRefs(runs)
		if len(runs) == 1 {
			lines[i].Href = busyHref(repo, runs[0])
		}
	}
	return lines
}

// busyRefs is the runs' references ("#55 and #56").
func busyRefs(runs []dispatch.BusyRun) string {
	refs := make([]string, 0, len(runs))
	for _, r := range runs {
		refs = append(refs, r.Ref())
	}
	return strings.Join(refs, " and ")
}

// busyHref is the link to the change a run works on, or its task when it
// is a number; "" otherwise.
func busyHref(repo string, r dispatch.BusyRun) string {
	n := r.PR
	if n == 0 && strings.HasPrefix(r.Task, "#") {
		n, _ = strconv.Atoi(r.Task[1:])
	}
	if n <= 0 {
		return ""
	}
	return "/r/" + repo + "/pr/" + strconv.Itoa(n)
}

// ComputerNames is dispatch.Runner.ComputerNames for s: its computers'
// names by worker key ID, from the saved ones and those waiting here.
func ComputerNames(s *Server) func(context.Context, string) map[string]string {
	return func(ctx context.Context, repo string) map[string]string {
		out := map[string]string{}
		for _, l := range computersOf(ctx, s, repo) {
			if l.Key != "" && l.Name != "" {
				out[l.Key] = l.Name
			}
		}
		return out
	}
}

// goneOf is w as Stops remembers it once its wait ended at now.
func goneOf(w *waiter, now time.Time) workerstate.Stopped {
	repos := make([]string, 0, len(w.repos))
	for r := range w.repos {
		repos = append(repos, r)
	}
	return workerstate.Stopped{Key: w.key.Nonce, Repos: repos, Role: w.key.Role, Name: workerAgent(w).Name(), Start: w.start, At: now}
}

// workerAgent is w's agent as the pages name it.
func workerAgent(w *waiter) workerstate.Agent {
	out := workerstate.Agent{Machine: w.machine, State: w.agentState, Why: w.agentWhy, Next: w.agentNext}
	if a, ok := agentpkg.For(w.agentName); ok {
		out.Title = a.Spec().Title
	}
	return out
}

// agentLine fills l's Name, and its Agent, Next, Run and InContainer for a
// wait whose agent isn't ready.
func agentLine(l *workerLine, w *waiter) {
	named := workerAgent(w)
	l.Name = named.Name()
	if w.agentState == workerstate.TurnedOff {
		l.Agent = "Stopped: " + w.agentOff + "."
		return
	}
	l.Agent, l.Next = named.Line(), w.agentNext
	a, ok := agentpkg.For(w.agentName)
	if !ok {
		return
	}
	switch w.agentState {
	case workerstate.NotSignedIn:
		l.Run = a.Setup().SignIn
	case workerstate.NotInstalled:
		l.Run = a.Setup().Install
	default:
		return
	}
	l.InContainer = "docker exec -it mergepace-worker " + l.Run
}

// waitingWorkers lists the workers waiting for repo now, each with who its
// agents run as (what its last wait said, ?agents=). At most 20, in a
// steady order.
func (s *Server) waitingWorkers(repo string) []workerLine {
	return workersWith(s, repo, nil, false)
}

// workersWith is waitingWorkers with saved, the computers that left as the
// database keeps them (read: it could be read), listed too
// (workerstate.AllLeft).
func workersWith(s *Server, repo string, saved []workerstate.Computer, read bool) []workerLine {
	if repo == "" {
		return nil
	}
	now := s.Now()
	h := &s.hub
	h.mu.Lock()
	var out []workerLine
	listed := map[string]bool{}
	for _, w := range h.perRepo[strings.ToLower(repo)] {
		if w.ended && !w.lingering(now) {
			continue
		}
		listed[w.key.Nonce] = true
		l := workerLine{By: "this server", Role: w.key.Role, Start: w.start, Key: w.key.Nonce}
		// Display only, under the hub's lock: memory (its wait checked
		// the key), never the database.
		if t, ok := s.Issued.Held(w.key.Nonce); ok && t.By != "" {
			l.By = t.By
		}
		switch h.agentsOf(w.key.Nonce) {
		case agentsSeparate:
			l.Users = "Its agents run as separate users."
		case agentsSame:
			l.Users = "Its agents run as the worker's own user."
		}
		agentLine(&l, w)
		out = append(out, l)
	}
	waitsNow := func(key string) bool { return h.waiting[key] != nil || listed[key] }
	out = append(out, leftLines(s, workerstate.AllLeft(h.left.In(strings.ToLower(repo), now, waitsNow), saved, read, waitsNow, agentTitle))...)
	for _, o := range h.outdatedIn(strings.ToLower(repo), now) {
		out = append(out, workerLine{By: cmpOr(o.by, "this server"), Role: o.role, Update: true, UpdateLine: o.line})
	}
	h.mu.Unlock()
	// Stable: the computers that left stay newest first.
	slices.SortStableFunc(out, func(a, b workerLine) int {
		return cmp.Or(strings.Compare(a.By, b.By), strings.Compare(a.Role, b.Role))
	})
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

// leftLines is the lines of the computers that left, newest first; none
// for a key this copy knows has ended (memory, never the database: h.mu
// is held).
func leftLines(s *Server, gone []workerstate.Stopped) []workerLine {
	now := s.Now()
	out := make([]workerLine, 0, len(gone))
	for _, g := range gone {
		l := workerLine{By: "this server", Role: g.Role, Name: g.Name, Start: g.Start, Left: true, At: g.At, Key: g.Key}
		if t, ok := s.Issued.Held(g.Key); ok {
			if !t.Live(now) {
				continue
			}
			l.By = cmpOr(t.By, l.By)
		}
		out = append(out, l)
	}
	return out
}

// Worker versions (trust design, section 9): a worker sends its version in
// every wait (?version=v1.4.2). One older than the server's previous minor
// release gets "upgrade" with the line to update it, instead of a start.
// A version that isn't vMAJOR.MINOR.PATCH, on either side (a dev build,
// "unknown"), is never answered upgrade: the check only nudges updates.

var releaseVersion = regexp.MustCompile(`^v(\d{1,6})\.(\d{1,6})\.(\d{1,6})$`)

// parseRelease reads vMAJOR.MINOR.PATCH.
func parseRelease(v string) (major, minor int, ok bool) {
	m := releaseVersion.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return 0, 0, false
	}
	major, _ = strconv.Atoi(m[1])
	minor, _ = strconv.Atoi(m[2])
	return major, minor, true
}

// workerTooOld reports whether a worker at worker is older than the oldest
// version a server at server supports: the server's minor release and the
// one before it. Anything that isn't a release version is not too old.
func workerTooOld(worker, server string) bool {
	wmaj, wmin, ok := parseRelease(worker)
	if !ok {
		return false
	}
	smaj, smin, ok := parseRelease(server)
	if !ok {
		return false
	}
	if wmaj != smaj {
		return wmaj < smaj
	}
	return wmin < smin-1
}

// outdatedMax bounds the workers remembered as outdated; outdatedFor is
// how long the Agents screen keeps showing one that stopped.
const (
	outdatedMax = 1000
	outdatedFor = 24 * time.Hour
)

// outdatedWorker is a worker told to update, shown on the Agents screen.
type outdatedWorker struct {
	repos    []string // lower-case
	by, role string
	line     string
	at       time.Time
}

// noteOutdated remembers key's worker as outdated (h.mu held).
func (h *workHub) noteOutdated(nonce string, o outdatedWorker, now time.Time) {
	if h.outdated == nil {
		h.outdated = map[string]outdatedWorker{}
	}
	if _, ok := h.outdated[nonce]; !ok && len(h.outdated) >= outdatedMax {
		oldest, first := "", true
		for k, v := range h.outdated {
			if now.Sub(v.at) > outdatedFor {
				delete(h.outdated, k)
			} else if first || v.at.Before(h.outdated[oldest].at) {
				oldest, first = k, false
			}
		}
		if len(h.outdated) >= outdatedMax {
			delete(h.outdated, oldest)
		}
	}
	h.outdated[nonce] = o
}

// updateLine is the one line that updates a worker's machine: the install
// line without a setup code, which installs the newest mergepace.
func (s *Server) updateLine(r *http.Request) string {
	line, err := s.installLine(r, "", false)
	if err != nil {
		return ""
	}
	return line
}

// outdatedIn lists the workers of repo told to update, newest first
// (display only; h.mu held by the caller).
func (h *workHub) outdatedIn(repo string, now time.Time) []outdatedWorker {
	var out []outdatedWorker
	for _, o := range h.outdated {
		if now.Sub(o.at) > outdatedFor {
			continue
		}
		for _, r := range o.repos {
			if r == repo {
				out = append(out, o)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at.After(out[j].at) })
	return out
}
