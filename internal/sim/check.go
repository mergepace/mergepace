package sim

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// The no-stall checker (#3949). Every round, for every repository, it
// looks at what the simulation shows from outside and fails the run, with
// the timeline around the break, when work stands still for no reason:
//
//  1. Ready work waits: a task is ready, no agent runs and the dispatcher's
//     held reasons (the `held` lines of repo_status) say nothing, for more
//     than stallAfter.
//  2. A green, approved pull request isn't merged: its newest commit passed
//     CI and has an approval, and for more than stallAfter it stays open
//     while nothing says why (see excused).
//  3. A merge stop doesn't end: main has been green for BreakGreenFor
//     (mergerule: the stop's end) plus stallAfter, and Mergepace's own
//     can_merge answers still say merging is stopped.
//  4. Fixers wait on each other: for more than stallAfter nobody runs and
//     every hold is "waiting for another pull request's files" (#3847: two
//     pull requests that each need a fixer and each other's files).
//  5. Flaky tests count main as red (#4622): main is red only in tests that
//     failed and passed on a re-run of the same commit, and that the
//     quarantine list holds, and for more than flakyGrace the dispatcher
//     holds merges because main is broken (agents keep taking new work).
//
// stallAfter is 15 simulated minutes. The sim's own numbers: the clock moves
// a minute a round, the dispatcher runs every round and asks again a
// minute after a refused start, a reviewer takes 10 minutes ±25% (12.5 at
// most) and a CI run 10 minutes ±25% once it has a runner. Nothing in a
// healthy run waits for 15 minutes with nobody running and nothing held;
// anything that long is a stall, not the pace of the simulation.
const stallAfter = 15 * time.Minute

// flakyGrace is how long main may be red in only quarantined flaky tests
// while the dispatcher still holds for a broken main: a few rounds for the
// server to read the failed run and its tests.
const flakyGrace = 5 * time.Minute

// holdMainBroken is the hold code of a main that counts as red.
const holdMainBroken = string(dispatch.HoldMainBroken)

// timelineAround is how many rounds of a repository's timeline a failure
// shows before and after the break.
const timelineAround = 20

// roundLine is what one repository looked like at one round.
type roundLine struct {
	at       time.Time
	ready    int
	running  int
	held     []string // hold codes, or the first words of a reason with none
	approved []int    // green, approved, open pull requests
	mainRed  bool
	flakyRed bool // main is red only in quarantined flaky tests
	stopped  bool // the newest can_merge answer says merging is stopped
}

func (l roundLine) String() string {
	held := "none"
	if len(l.held) > 0 {
		held = strings.Join(l.held, ",")
	}
	main := "green"
	switch {
	case l.mainRed && l.flakyRed:
		main = "RED(flaky tests only)"
	case l.mainRed:
		main = "RED"
	}
	return fmt.Sprintf("%s ready=%d agents=%d held=%s approved+green=%v main=%s merge_stop=%v",
		l.at.Sub(simStart).Round(time.Minute), l.ready, l.running, held, l.approved, main, l.stopped)
}

// stallFound is one broken invariant, with the timeline around it.
type stallFound struct {
	repo, what string
	at         time.Time
	before     []roundLine
	after      []roundLine
}

func (f *stallFound) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s (at %s)\n", f.repo, f.what, f.at.Sub(simStart).Round(time.Minute))
	fmt.Fprintf(&b, "  the %d rounds before and after, one a minute (time since the start):\n", timelineAround)
	for _, l := range f.before {
		fmt.Fprintf(&b, "    %s\n", l)
	}
	b.WriteString("    ---- the break was seen here ----\n")
	for _, l := range f.after {
		fmt.Fprintf(&b, "    %s\n", l)
	}
	return b.String()
}

// repoWatch is the checker's memory of one repository.
type repoWatch struct {
	ring       []roundLine // the last timelineAround rounds
	idleSince  time.Time   // ready work, no agents, nothing held since
	waitSince  time.Time   // no agents, every hold a wait for files since
	flakySince time.Time   // main red in quarantined flaky tests only, and held as broken, since
	prSince    map[int]time.Time
	greenAt    time.Time // main has been green since (the start counts)
	wasRed     bool
	open       []*stallFound // still collecting their rounds after
	reported   map[string]bool
}

// stopAnswer is the newest can_merge answer in a repository.
type stopAnswer struct {
	at      time.Time
	stopped bool
}

// filesWait is the hold code the checker gives a dispatcher hold that says a
// fixer waits for another pull request's files (it has no code of its own).
const filesWait = "waiting_for_files"

// stopWords is what Mergepace's can_merge answer says while a stop after a
// bad merge holds (the default stop_after_break, until_green).
const stopWords = "main has been green for 30 minutes"

// checker watches every repository for the invariants above.
type checker struct {
	repos map[string]*repoWatch
	found []*stallFound
}

func newChecker() *checker { return &checker{repos: map[string]*repoWatch{}} }

// noteStop records, from a can_merge answer, whether merging is stopped
// in repo.
func (s *runState) noteStop(repo string, ans canMergeAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stops[strings.ToLower(repo)] = stopAnswer{at: s.clock.now(), stopped: strings.Contains(ans.Needs, stopWords)}
}

// checkRound looks at every repository once, after the round's dispatcher
// run.
func (s *runState) checkRound() {
	now := s.clock.now()
	for _, name := range s.repos {
		w := s.host.watch(name)
		w.hostLimited = w.hostLimited || s.budgetHeld(name)
		var held []string
		for _, h := range s.disp.Held(name) {
			w.heldPR = append(w.heldPR, prsNamed(h.Why)...)
			c := string(h.Code)
			if c == "" {
				c = heldCause(h.Why)
				if strings.HasPrefix(h.Why, "Waiting for ") && strings.Contains(h.Why, " holds files ") {
					c = filesWait
				}
			}
			held = append(held, c)
		}
		slices.Sort(held)
		s.mu.Lock()
		running := s.running[name]
		stop := s.stops[strings.ToLower(name)]
		s.mu.Unlock()
		s.chk.round(name, now, w, running, held, stop)
	}
}

func (c *checker) round(repo string, now time.Time, w watched, running int, held []string, stop stopAnswer) {
	rw := c.repos[repo]
	if rw == nil {
		rw = &repoWatch{prSince: map[int]time.Time{}, greenAt: simStart, reported: map[string]bool{}}
		c.repos[repo] = rw
	}
	line := roundLine{at: now, ready: w.ready, running: running, held: held, approved: w.approvedPR, mainRed: w.mainRed, flakyRed: w.flakyRed, stopped: stop.stopped}
	// Rounds after an earlier break.
	for _, f := range rw.open {
		if len(f.after) < timelineAround {
			f.after = append(f.after, line)
		}
	}
	rw.open = slices.DeleteFunc(rw.open, func(f *stallFound) bool { return len(f.after) >= timelineAround })
	fail := func(key, what string) {
		if rw.reported[key] {
			return
		}
		rw.reported[key] = true
		f := &stallFound{repo: repo, what: what, at: now, before: slices.Clone(rw.ring)}
		c.found = append(c.found, f)
		rw.open = append(rw.open, f)
	}

	// 1. Ready work waits with nobody running and nothing held.
	if w.ready > 0 && running == 0 && len(held) == 0 && !w.hostLimited {
		if rw.idleSince.IsZero() {
			rw.idleSince = now
		}
		if now.Sub(rw.idleSince) > stallAfter {
			fail("idle", fmt.Sprintf("ready work waited %s with 0 agents and no held reason", now.Sub(rw.idleSince).Round(time.Minute)))
		}
	} else {
		rw.idleSince = time.Time{}
		delete(rw.reported, "idle")
	}

	// 4. Nobody runs and everything held waits for another pull
	// request's files: the waits can end in a circle.
	if running == 0 && len(held) > 0 && !slices.ContainsFunc(held, func(c string) bool { return c != filesWait }) {
		if rw.waitSince.IsZero() {
			rw.waitSince = now
		}
		if now.Sub(rw.waitSince) > stallAfter {
			fail("files", fmt.Sprintf("fixers waited %s for each other's files with 0 agents running", now.Sub(rw.waitSince).Round(time.Minute)))
		}
	} else {
		rw.waitSince = time.Time{}
		delete(rw.reported, "files")
	}

	// 5. Main is red only in tests on the quarantine list, and Mergepace
	// still counts it as broken.
	if w.flakyRed && slices.Contains(held, holdMainBroken) {
		if rw.flakySince.IsZero() {
			rw.flakySince = now
		}
		if now.Sub(rw.flakySince) > flakyGrace {
			fail("flaky", fmt.Sprintf("main was red only in tests that failed and passed on a re-run, and Mergepace still held work for a broken main %s later", now.Sub(rw.flakySince).Round(time.Minute)))
		}
	} else {
		rw.flakySince = time.Time{}
		delete(rw.reported, "flaky")
	}

	// Main's green time, for 2 and 3.
	switch {
	case w.mainRed:
		rw.wasRed, rw.greenAt = true, time.Time{}
	case rw.wasRed:
		rw.wasRed, rw.greenAt = false, now
	}

	// 2. A green, approved pull request stays open with no reason.
	seen := map[int]bool{}
	for _, pr := range w.approvedPR {
		seen[pr] = true
		since, ok := rw.prSince[pr]
		if !ok {
			since = now
			rw.prSince[pr] = now
		}
		key := fmt.Sprintf("pr%d", pr)
		if now.Sub(since) > stallAfter && !excused(pr, w, stop) {
			fail(key, fmt.Sprintf("#%d is green and approved, and wasn't merged in %s, and nothing says why", pr, now.Sub(since).Round(time.Minute)))
		}
	}
	for pr := range rw.prSince {
		if !seen[pr] {
			delete(rw.prSince, pr)
		}
	}

	// 3. A stop that doesn't end after main is green again.
	if stop.stopped && !rw.greenAt.IsZero() && stop.at.Sub(rw.greenAt) > mergerule.BreakGreenFor+stallAfter {
		fail("stop", fmt.Sprintf("merging was still stopped %s after main turned green (it should end after %s)",
			stop.at.Sub(rw.greenAt).Round(time.Minute), mergerule.BreakGreenFor))
	}

	rw.ring = append(rw.ring, line)
	if len(rw.ring) > timelineAround {
		rw.ring = rw.ring[1:]
	}
}

// prNumber finds "#123" in a held line.
var prNumber = regexp.MustCompile(`#(\d+)`)

// prsNamed are the pull requests a held line names.
func prsNamed(why string) []int {
	var out []int
	for _, m := range prNumber.FindAllStringSubmatch(why, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// excused says whether something names why this green, approved pull
// request isn't merged: main is red, merging is stopped (while the stop may
// still last: invariant 3 holds it to its end), a held line of the
// dispatcher names this pull request, or the code host refused Mergepace's
// own calls (budget). A held line about another pull request, or about no
// pull request, excuses nothing (#1833).
func excused(pr int, w watched, stop stopAnswer) bool {
	return w.mainRed || w.hostLimited || stop.stopped || slices.Contains(w.heldPR, pr)
}

// stallError is returned by Run, with the report, when a check failed.
type stallError struct{ found []*stallFound }

func (e *stallError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the no-stall checks failed (%d): work stood still with nothing to say why. Read each timeline: the line before the marker is the last round that looked fine.\n", len(e.found))
	for _, f := range e.found {
		b.WriteString(f.String())
	}
	return b.String()
}
