// Package deploy keeps the deploy fact: whether a repository's default
// branch's newest commit is deployed, with the environment's address when
// the code host gives one, and when that calls for the deploy_missing alert
// (docs/design/launch, "A ready-made team", part 3, "Deploy fact").
//
// It decides from facts only: the default branch's newest commit, when its
// CI passed, and the deploys the code host reports (its deployments, or
// the runs of the CI workflow a repository names in deploy.workflow). It
// is read-only: nothing is written to the repository. Nothing here names a
// code host: the caller's Host reads them.
//
// A Fact is saved (Store), so it survives a restart and is the same on
// every server copy; pages read the saved fact, never the code host.
package deploy

import (
	"context"
	"net/url"
	"strings"
	"time"
)

// Limits from the design, and how long a commit is watched.
const (
	// MissingAfter: deploy_missing comes this long after the newest
	// commit's CI passed, when it still isn't deployed.
	MissingAfter = 60 * time.Minute
	// ApartAfter replaces MissingAfter where deploys start apart from the
	// push (Starter) and none went by yet: long enough for one a day.
	ApartAfter = 24 * time.Hour
	// NormallyWithin: a deploy "normally follows" when one was seen this
	// recently; otherwise no alert, so a repository that doesn't deploy
	// from its default branch is never told.
	NormallyWithin = 7 * 24 * time.Hour
	// WatchFor: how long after a commit became the newest its CI and
	// deploys are read again (longer for deploys when CI passed late:
	// Watched); after that only a new commit is read.
	WatchFor = 24 * time.Hour
	// MaxDeploys is the most deploys a Host returns per read.
	MaxDeploys = 30
)

// Seen is one deploy the code host reports for the default branch.
type Seen struct {
	// Commit is the full commit the deploy is of.
	Commit string
	// At is when it was made (started).
	At time.Time
	// Done: it finished; OK: it succeeded (only when Done).
	Done, OK bool
	// Environment is the environment's name and URL its address, both ""
	// when the code host gives none. Outside text: Apply bounds and checks
	// them.
	Environment, URL string
}

// Host reads what the deploy fact needs from a code host.
type Host interface {
	// Deploys lists the newest deploys of branch (at most MaxDeploys),
	// newest first: the code host's deployments, or, when workflow is set,
	// that CI workflow's runs. head is the branch's newest commit, so a
	// host reads a deploy's result only for it.
	Deploys(ctx context.Context, repo, branch, head, workflow string) ([]Seen, error)
	// CIPassed is when commit's CI finished passing; zero while it runs,
	// when it failed, or when there is none. Deploys don't count as CI:
	// the deploy workflow's own runs (workflow, when set), or else the
	// jobs that made a deployment of commit, so a deploy that fails or
	// waits for an approval still starts the clock.
	CIPassed(ctx context.Context, repo, commit, workflow string) (time.Time, error)
}

// Starter is a Host that can tell how deploys start.
type Starter interface {
	// StartedApart says whether the newest deploys of branch were all
	// started by a timer or a person, not by the push of their commit.
	// False when one was, when there is none, or when it can't tell.
	StartedApart(ctx context.Context, repo, branch, workflow string) (bool, error)
}

// Fact is what Mergepace knows about a repository's deploys.
type Fact struct {
	Repo   string
	Branch string
	// Commit is the default branch's newest commit, as last read.
	Commit string
	// Workflow is deploy.workflow at Commit ("" for the code host's
	// deployments).
	Workflow string
	// First is when Commit was first read as the newest.
	First time.Time
	// CIPassed is when Commit's CI passed (zero: not yet, or never).
	CIPassed time.Time
	// Deployed: Commit is deployed, at DeployedAt, to Environment, whose
	// address is URL ("" when not given).
	Deployed    bool
	DeployedAt  time.Time
	Environment string
	URL         string
	// LastDeploy is when a deploy of the default branch was last seen
	// (any commit); zero when none was.
	LastDeploy time.Time
	// Checked is when the code host was last read.
	Checked time.Time
	// Alerted: deploy_missing was given for Commit.
	Alerted bool
	// Held: a deploy of Commit is running, or the next one hasn't come yet,
	// so deploy_missing waits. Check sets it from what it just read; it
	// isn't saved, as it is only true at that moment.
	Held bool
}

// Store keeps one Fact per repository (names compare in any case).
type Store interface {
	// DeployFact is repo's saved fact; found false when there is none.
	DeployFact(ctx context.Context, repo string) (f Fact, found bool, err error)
	// SaveDeployFact saves f as its repository's fact.
	SaveDeployFact(ctx context.Context, f Fact) error
}

// Moved is f for branch's newest commit, head, with deploy.workflow
// workflow, read at now: the same fact when nothing changed, else a fresh
// one for head that keeps only when a deploy was last seen.
func Moved(f Fact, repo, branch, head, workflow string, now time.Time) Fact {
	if strings.EqualFold(f.Commit, head) && f.Branch == branch && f.Workflow == workflow && f.Commit != "" {
		return f
	}
	last := f.LastDeploy
	if f.Workflow != workflow || f.Branch != branch {
		last = time.Time{} // seen some other way: no evidence any more
	}
	return Fact{Repo: repo, Branch: branch, Commit: head, Workflow: workflow, First: now, LastDeploy: last}
}

// Watched says whether f's commit is still read at now: for WatchFor
// after it became the newest, and in any case until MissingAfter past
// ApartAfter after its CI passed, so a commit whose CI passed late in the
// window still has its deploys read before deploy_missing is decided.
func (f Fact) Watched(now time.Time) bool {
	if f.Commit == "" {
		return false
	}
	if now.Sub(f.First) <= WatchFor {
		return true
	}
	return !f.CIPassed.IsZero() && now.Sub(f.CIPassed) <= ApartAfter+MissingAfter
}

// Due says what to read for f at now, only while f's commit is Watched:
// its CI (until it passed, within WatchFor) and its deploys (until it is
// deployed). Where no deploy was seen yet, deploys are read on the first
// check, while CI hasn't passed and until MissingAfter after it passed:
// the newest commit's own deploy usually shows up then, and a repository
// that never deploys isn't read for the whole day.
func (f Fact) Due(now time.Time) (ci, deploys bool) {
	if !f.Watched(now) {
		return false, false
	}
	ci = f.CIPassed.IsZero() && now.Sub(f.First) <= WatchFor
	if f.Deployed {
		return ci, false
	}
	deploys = f.Checked.IsZero() || !f.LastDeploy.IsZero() ||
		f.CIPassed.IsZero() || now.Sub(f.CIPassed) <= MissingAfter
	return ci, deploys
}

// Apply is f after reading seen, the deploys of its branch, newest first.
func Apply(f Fact, seen []Seen) Fact {
	for _, s := range seen {
		if s.At.After(f.LastDeploy) {
			f.LastDeploy = s.At
		}
	}
	if f.Deployed {
		return f
	}
	for _, s := range seen {
		if !s.Done || !s.OK || !strings.EqualFold(s.Commit, f.Commit) {
			continue
		}
		f.Deployed, f.DeployedAt = true, s.At
		f.Environment, f.URL = cleanName(s.Environment), CleanURL(s.URL)
		break
	}
	return f
}

// Missing says whether f calls for deploy_missing at now: its commit isn't
// deployed MissingAfter after its CI passed, a deploy was seen within
// NormallyWithin, it wasn't given yet, nothing holds it back (Held), and its
// commit is still Watched (so its deploys were read just now, not a stale
// "not deployed").
func (f Fact) Missing(now time.Time) bool {
	return f.Watched(now) && !f.Deployed && !f.Alerted && !f.Held && !f.CIPassed.IsZero() &&
		now.Sub(f.CIPassed) >= MissingAfter && f.Follows(now)
}

// Follows says whether a deploy still normally follows a commit at now: one
// was seen within NormallyWithin.
func (f Fact) Follows(now time.Time) bool {
	return !f.LastDeploy.IsZero() && now.Sub(f.LastDeploy) <= NormallyWithin
}

// running says whether a deploy of f's commit is running at now, and wentBy
// whether one came and didn't bring it: it failed, or it was of another
// commit and started after f's CI passed. seen is newest first; only the
// newest deploy of the commit counts in each environment, and one that has
// run for MissingAfter isn't waited for any longer.
func (f Fact) running(seen []Seen, now time.Time) (running, wentBy bool) {
	read := map[string]bool{}
	for _, s := range seen {
		switch {
		case !strings.EqualFold(s.Commit, f.Commit):
			wentBy = wentBy || s.At.After(f.CIPassed)
		case read[s.Environment]:
		default:
			read[s.Environment] = true
			if !s.Done && now.Sub(s.At) < MissingAfter {
				running = true
			} else if !s.OK {
				wentBy = true
			}
		}
	}
	return running, wentBy
}

// held says whether deploy_missing, due for f at now, waits (Fact.Held).
// How deploys start is asked only when nothing else decides.
func held(ctx context.Context, h Host, f Fact, seen []Seen, now time.Time) (bool, error) {
	if !f.Missing(now) {
		return false, nil
	}
	running, wentBy := f.running(seen, now)
	if running {
		return true, nil
	}
	st, ok := h.(Starter)
	if !ok || wentBy || now.Sub(f.CIPassed) >= ApartAfter {
		return false, nil
	}
	return st.StartedApart(ctx, f.Repo, f.Branch, f.Workflow)
}

// Check reads what f needs at now from h (Due) and returns the fact after
// it, with Checked set when anything was read.
func Check(ctx context.Context, h Host, f Fact, now time.Time) (Fact, error) {
	ci, deploys := f.Due(now)
	if !ci && !deploys {
		return f, nil
	}
	if ci {
		at, err := h.CIPassed(ctx, f.Repo, f.Commit, f.Workflow)
		if err != nil {
			return f, err
		}
		f.CIPassed = at
	}
	if deploys {
		seen, err := h.Deploys(ctx, f.Repo, f.Branch, f.Commit, f.Workflow)
		if err != nil {
			return f, err
		}
		if len(seen) > MaxDeploys {
			seen = seen[:MaxDeploys]
		}
		f = Apply(f, seen)
		f.Held = false
		if f.Held, err = held(ctx, h, f, seen, now); err != nil {
			return f, err
		}
	}
	f.Checked = now
	return f, nil
}

// maxURL bounds an environment's address.
const maxURL = 500

// CleanURL is u when it is an http or https address of at most 500
// characters with a host, else "": the code host's text is outside text,
// shown only as a link.
func CleanURL(u string) string {
	u = strings.TrimSpace(u)
	if u == "" || len(u) > maxURL || strings.ContainsAny(u, " \t\r\n") {
		return ""
	}
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "https" && p.Scheme != "http") || p.Host == "" || p.User != nil {
		return ""
	}
	return p.String()
}

// cleanName keeps an environment's name on one line and short.
func cleanName(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 100 {
		s = string(r[:99]) + "…"
	}
	return s
}

// Result is one CI result on a commit, as a Host reads it for CIPassed.
type Result struct {
	// Done: it finished; OK: it passed (success, neutral or skipped).
	Done, OK bool
	// At is when it finished (or last changed).
	At time.Time
}

// PassedAt is when CI passed on a commit with results: the newest finish,
// once at least one result finished, every one finished and none failed;
// zero otherwise (still running, failed, or no CI). A Host leaves out
// results waiting for a person (an environment's approval): they aren't
// CI still to come.
func PassedAt(results []Result) time.Time {
	var at time.Time
	for _, r := range results {
		if !r.Done || !r.OK {
			return time.Time{}
		}
		if r.At.After(at) {
			at = r.At
		}
	}
	if len(results) > 0 && at.IsZero() {
		return time.Time{} // passed, but when isn't known: no clock to start
	}
	return at
}
