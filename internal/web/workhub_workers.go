package web

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/store"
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
}

// ComputerBook keeps the computers workers waited from (#1860):
// store.DB's SaveComputer and ComputersLeft.
type ComputerBook interface {
	SaveComputer(ctx context.Context, c store.WorkerComputer) error
	ComputersLeft(ctx context.Context, repo string, now time.Time) ([]store.WorkerComputer, error)
}

const (
	// computerSaveEvery is the least time between two saves of one
	// worker key's computer, so many workers don't write all the time.
	computerSaveEvery = time.Minute
	// computersWait bounds one save, and one read for the Agents page.
	computersWait = 2 * time.Second
)

// computerSaves is when each worker key's computer was last saved on this
// copy (at most waitersMax keys; the oldest goes first). Safe for use by
// several goroutines.
type computerSaves struct {
	once sync.Once
	last *listcache.LRU[string, time.Time]
}

// due says whether key's computer is to be saved at now, and notes it
// saved if so.
func (c *computerSaves) due(key string, now time.Time) bool {
	c.once.Do(func() { c.last = listcache.NewLRU[string, time.Time](waitersMax, waitersMax, nil) })
	if t, ok := c.last.Get(key); ok && now.Sub(t) < computerSaveEvery && !t.After(now) {
		return false
	}
	c.last.Put(key, now)
	return true
}

// computerOf is w's computer as it is saved once its wait ended at now
// (h.mu held): no key, no address, only the key's ID.
func computerOf(w *waiter, now time.Time) store.WorkerComputer {
	repos := make([]string, 0, len(w.repos))
	for r := range w.repos {
		repos = append(repos, r)
	}
	sort.Strings(repos)
	return store.WorkerComputer{KeyID: w.key.Nonce, Repos: repos, Role: w.key.Role, Machine: w.machine, Agent: w.agentName, Start: w.start, At: now}
}

// saveComputer saves c, a computer whose wait just ended, at most once
// every computerSaveEvery for its key. Never with the hub's lock held.
func (s *Server) saveComputer(ctx context.Context, c store.WorkerComputer) {
	if s.Computers == nil || c.KeyID == "" || !s.computerSaves.due(c.KeyID, c.At) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), computersWait)
	defer cancel()
	if err := s.Computers.SaveComputer(ctx, c); err != nil && !errors.Is(err, ErrNoDatabase) {
		// The next wait of a minute on saves it again.
		s.computerSaves.last.Delete(c.KeyID)
		s.warnOften("saving a worker's computer", err)
	}
}

// savedLeft is repo's computers that left as the database keeps them (on
// any server copy), and false when they can't be read: the page then
// lists this copy's only.
func (s *Server) savedLeft(ctx context.Context, repo string) ([]store.WorkerComputer, bool) {
	if s.Computers == nil || repo == "" {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(computersWait))
	defer cancel()
	got, err := s.Computers.ComputersLeft(ctx, repo, s.Now())
	if err != nil {
		if !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("reading the computers that left", "repo", repo, "err", err)
		}
		return nil, false
	}
	return got, true
}

// computersOf is repo's computers for the Agents page's Connections: those
// that wait now and those that left, on any server copy (savedLeft).
func (s *Server) computersOf(ctx context.Context, repo string) []workerLine {
	saved, _ := s.savedLeft(ctx, repo)
	return s.workersWith(repo, saved)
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
	return s.workersWith(repo, nil)
}

// workersWith is waitingWorkers with saved, the computers that left as the
// database keeps them, listed too: once each, with the later of the two
// times where this copy remembers one as well.
func (s *Server) workersWith(repo string, saved []store.WorkerComputer) []workerLine {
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
		l := workerLine{By: "this server", Role: w.key.Role, Start: w.start}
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
	out = append(out, s.leftLines(h.left.In(strings.ToLower(repo), now, waitsNow), saved, waitsNow)...)
	for _, o := range h.outdatedIn(strings.ToLower(repo), now) {
		out = append(out, workerLine{By: cmpOr(o.by, "this server"), Role: o.role, Update: true, UpdateLine: o.line})
	}
	h.mu.Unlock()
	// Stable: the computers that left stay newest first.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].By != out[j].By {
			return out[i].By < out[j].By
		}
		return out[i].Role < out[j].Role
	})
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

// leftLines is the lines of the computers that left: gone, those this
// copy remembers, and saved, those the database keeps, once for each key
// with the later time, skipping a key that waits here now (waitsNow). No
// line for a key this copy knows has ended (memory, never the database:
// h.mu is held).
func (s *Server) leftLines(gone []workerstate.Stopped, saved []store.WorkerComputer, waitsNow func(key string) bool) []workerLine {
	now := s.Now()
	byKey := map[string]workerstate.Stopped{}
	for _, g := range gone {
		byKey[g.Key] = g
	}
	for _, c := range saved {
		if g, ok := byKey[c.KeyID]; ok && !c.At.After(g.At) || waitsNow(c.KeyID) {
			continue
		}
		a := workerstate.Agent{Machine: c.Machine}
		if ag, ok := agentpkg.For(c.Agent); ok {
			a.Title = ag.Spec().Title
		}
		byKey[c.KeyID] = workerstate.Stopped{Key: c.KeyID, Role: c.Role, Name: a.Name(), Start: workerstate.Start(c.Start), At: c.At}
	}
	out := make([]workerLine, 0, len(byKey))
	for key, g := range byKey {
		l := workerLine{By: "this server", Role: g.Role, Name: g.Name, Start: g.Start, Left: true, At: g.At}
		if t, ok := s.Issued.Held(key); ok {
			if !t.Live(now) {
				continue
			}
			l.By = cmpOr(t.By, l.By)
		}
		out = append(out, l)
	}
	// Newest first, in a steady order.
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].Name < out[j].Name
	})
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
