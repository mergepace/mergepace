package events

import (
	"context"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/match"
	"sort"
	"strings"
	"time"
)

// PathList is a claim's paths (Event.Paths), one per line, so an Event
// stays comparable. Empty: not known.
type PathList string

// Paths kept on a claim_granted event (Event.Paths).
const (
	// MaxClaimPaths is the most paths a claim event keeps; a claim with
	// more keeps AllPaths.
	MaxClaimPaths = 200
	// maxClaimPath is the longest path kept; a claim with a longer one
	// keeps AllPaths.
	maxClaimPath = 300
	// AllPaths is the pattern kept for a claim whose paths can't all be
	// kept: it covers every file.
	AllPaths = PathList("**")
)

// ClaimPaths is the PathList a claim_granted event keeps for a claim on
// paths: those paths, or AllPaths when there are none, more than
// MaxClaimPaths, or one too long or odd to keep (fail closed: what isn't
// kept counts as covering everything).
func ClaimPaths(paths []string) PathList {
	if len(paths) == 0 || len(paths) > MaxClaimPaths {
		return AllPaths
	}
	for _, p := range paths {
		if p == "" || len(p) > maxClaimPath || clean(p, maxClaimPath) != p || strings.ContainsAny(p, "\r\n") {
			return AllPaths
		}
	}
	return PathList(strings.Join(paths, "\n"))
}

// List is the paths one by one; nil when not known.
func (p PathList) List() []string {
	if p == "" {
		return nil
	}
	return strings.Split(string(p), "\n")
}

// Covers says whether a claim on paths (Event.Paths, or a lease's) covers
// file, as claims clash (lease.Overlap): the same file, a folder that holds
// it ("web" or "web/" holds "web/app.go"), or a pattern matching it
// (internal/match). No paths cover everything (unknown, fail closed).
// It reads file as a file, where lease.Overlap guesses that a path with no
// extension is a folder: a claim Covers finds always clashes with one on
// file (lease.Overlap), and the two agree on every file with an extension
// (TestCoversAgreesWithOverlap). events doesn't import lease, which brings
// launchers and more with it.
func Covers(paths []string, file string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, p := range paths {
		p = strings.TrimSuffix(strings.TrimSpace(p), "/")
		if p == "" {
			continue
		}
		if p == file || strings.HasPrefix(file, p+"/") || match.Glob(p, file) || match.Glob(p+"/**", file) {
			return true
		}
	}
	return false
}

// CoversAny says whether a claim on paths covers at least one of files
// (Covers).
func CoversAny(paths, files []string) bool {
	for _, f := range files {
		if Covers(paths, f) {
			return true
		}
	}
	return false
}

// claimEnds are the kinds that end a claim.
var claimEnds = map[string]bool{ClaimReleased: true, ClaimExpired: true, ClaimDone: true}

// ClaimEndKinds are the kinds that end a claim: claim_released,
// claim_expired and claim_done.
func ClaimEndKinds() []string { return []string{ClaimReleased, ClaimExpired, ClaimDone} }

// ActiveClaims are the claim_granted events of list (any order) that were
// active at some time from from to to: granted at or before to, and not
// ended (an end event of the same agent and task at or after the grant)
// before from. A claim whose end isn't in list counts as active.
//
// The end events are indexed by task and agent (lowercased) once, each
// key's times sorted, so a grant finds its first end with a binary search
// rather than reading every event. Agents are matched as before
// (strings.EqualFold); two names lowercase can't tell apart that
// EqualFold would match only leave a claim active (stricter).
func ActiveClaims(list []Event, from, to time.Time) []Event {
	type key struct{ task, agent string }
	keyOf := func(e Event) key { return key{e.Task, strings.ToLower(strings.TrimSpace(e.Agent))} }
	ends := map[key][]Event{}
	for _, e := range list {
		if claimEnds[e.Kind] && e.At.Before(from) {
			ends[keyOf(e)] = append(ends[keyOf(e)], e)
		}
	}
	for _, l := range ends {
		sort.Slice(l, func(i, j int) bool { return l[i].At.Before(l[j].At) })
	}
	var out []Event
	for _, g := range list {
		if g.Kind != ClaimGranted || g.At.After(to) {
			continue
		}
		l := ends[keyOf(g)]
		ended := false
		for i := sort.Search(len(l), func(i int) bool { return !l[i].At.Before(g.At) }); i < len(l); i++ {
			if strings.EqualFold(strings.TrimSpace(l[i].Agent), strings.TrimSpace(g.Agent)) {
				ended = true
				break
			}
		}
		if !ended {
			out = append(out, g)
		}
	}
	return out
}

// ClaimReader reads the saved claims every server copy wrote (#1634).
type ClaimReader interface {
	// ClaimsActive returns repo's claim_granted events, with their Paths,
	// that were active at some time from from to to (as ActiveClaims:
	// granted at or before to and since ClaimLookBack before from, and
	// not ended before from) and that keep says to keep, newest first. It
	// stops once it has limit of them. It reads them in pages, so the
	// claims keep leaves out don't count toward limit; once it has read
	// more than scan claims without finishing, it is ErrTooManyClaims.
	ClaimsActive(ctx context.Context, repo string, from, to time.Time, keep func(Event) bool, limit, scan int) ([]Event, error)
}

// ClaimLookBack is how long before a window a claim may have been granted
// and still be read by ClaimsOn: claims held longer are rare, and the ones
// held now are read from the claims themselves.
const ClaimLookBack = 30 * 24 * time.Hour

// MaxClaimsRead is the most claims on a pull request's files ClaimsOn
// takes for one window; with more, it can't tell (ErrTooManyClaims).
const MaxClaimsRead = 1000

// MaxClaimsScanned is the most claims of a repository ClaimsOn reads for
// one window, on any files, to find those on a pull request's files; with
// more, it can't tell (ErrTooManyClaims).
const MaxClaimsScanned = 50000

// ErrTooManyClaims: there were too many claims in the window
// (MaxClaimsRead on the files, or MaxClaimsScanned in all) to read them
// all, so who held them is unknown, never "nobody".
var ErrTooManyClaims = errors.New("too many claims to read")

// ErrClaimHistory: the saved claims can't be read (no database, or a read
// that failed), so who held them is unknown, never "nobody".
var ErrClaimHistory = errors.New("claim history not available")

// ErrNoSavedClaims is ErrClaimHistory when no saved claims are read at all
// (UseClaims was never called: the server runs without a database), so
// trying again can't help.
var ErrNoSavedClaims = fmt.Errorf("%w: no database to read them from", ErrClaimHistory)

// UseClaims makes ClaimsOn read the saved claims from r. Call it once the
// database is open.
func (l *Log) UseClaims(r ClaimReader) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.claims = r
	l.mu.Unlock()
}

// ClaimsOn returns repo's saved claims (UseClaims) that were active at some
// time from from to to and cover at least one of files (CoversAny), newest
// first. A claim saved without paths (before they were kept) covers every
// file. Without a reader it is ErrNoSavedClaims, on a failed read
// ErrClaimHistory (both are ErrClaimHistory to errors.Is); with
// more than MaxClaimsRead such claims, or more than MaxClaimsScanned
// claims in the window in all, it is ErrTooManyClaims: unknown, never
// "none".
func (l *Log) ClaimsOn(ctx context.Context, repo string, files []string, from, to time.Time) ([]Event, error) {
	if l == nil {
		return nil, ErrClaimHistory
	}
	l.mu.Lock()
	r := l.claims
	l.mu.Unlock()
	if r == nil {
		return nil, ErrNoSavedClaims
	}
	on := func(e Event) bool { return e.Kind == ClaimGranted && CoversAny(e.Paths.List(), files) }
	list, err := r.ClaimsActive(ctx, repo, from, to, on, MaxClaimsRead+1, MaxClaimsScanned)
	if errors.Is(err, ErrTooManyClaims) {
		return nil, fmt.Errorf("%w: more than %d claims from %s", ErrTooManyClaims, MaxClaimsScanned, from.UTC().Format(time.RFC3339))
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrClaimHistory, err)
	}
	if len(list) > MaxClaimsRead {
		return nil, fmt.Errorf("%w: more than %d claims on these files from %s", ErrTooManyClaims, MaxClaimsRead, from.UTC().Format(time.RFC3339))
	}
	var out []Event
	for _, e := range list {
		if on(e) {
			out = append(out, e)
		}
	}
	return out, nil
}

// ClaimedBy tells whether the saved claims (UseClaims) hold a claim
// granted to agent (its full name, the start ID included) that was active
// at some time from from to to. Without a reader, or on a failed or too
// large read, it is the error of ClaimsOn: unknown, never "no".
func (l *Log) ClaimedBy(ctx context.Context, repo, agent string, from, to time.Time) (bool, error) {
	if l == nil {
		return false, ErrClaimHistory
	}
	l.mu.Lock()
	r := l.claims
	l.mu.Unlock()
	if r == nil {
		return false, ErrNoSavedClaims
	}
	list, err := r.ClaimsActive(ctx, repo, from, to, func(e Event) bool {
		return e.Kind == ClaimGranted && strings.EqualFold(e.Agent, agent)
	}, 1, MaxClaimsScanned)
	if err != nil {
		if errors.Is(err, ErrTooManyClaims) {
			return false, err
		}
		return false, fmt.Errorf("%w: %v", ErrClaimHistory, err)
	}
	return len(list) > 0, nil
}

// Limits on what is held in memory.
const (
	KeepPerRepo = 200 // newest events kept per repository for pages
	// KeepLongerPerRepo: newest events of the kinds kept longer, per
	// repository, apart from KeepPerRepo. Events younger than
	// KeepLongerFor stay beyond it, up to KeepLongerMost.
	KeepLongerPerRepo = 200
	// KeepLongerFor is how long an event of the kinds kept longer stays
	// however many come after it (up to KeepLongerMost): a reviewer
	// start's run lasts 3 hours at most, so a hand-out, and what ends it,
	// is never dropped while it can still matter.
	KeepLongerFor = 3 * time.Hour
	// KeepLongerMost bounds the kinds kept longer per repository, young
	// or not. The CI hold's events, task_closed events, hand-offs' pull
	// requests opened and launcher fixes are kept apart from it, so a
	// repository's kept-longer list (Log.KeptLonger) can hold up to
	// KeepLongerMost + KeepCIHoldMost + KeepClosedMost + KeepHandoffMost +
	// KeepLauncherFixesMost events.
	KeepLongerMost = 1000
	// KeepCIHoldFor is how long the CI hold's events (ciHoldKinds) stay:
	// as long as a hold lasts (stuck.CIHoldFor). They are rare; at most
	// KeepCIHoldMost of them are kept per repository, apart from
	// KeepLongerMost.
	KeepCIHoldFor  = 6 * time.Hour
	KeepCIHoldMost = 100
	// KeepClosedFor is how long task_closed events stay, apart from the
	// other kinds kept longer: longer than a docs task lives (a day), so
	// a closed one never comes back. At most KeepClosedMost per
	// repository.
	KeepClosedFor  = 25 * time.Hour
	KeepClosedMost = 200
	// KeepHandoffFor is how long a hand-off's pull request opened event
	// (HandoffPROpened) stays, apart from the other kinds kept longer: as
	// long as the pull request can be open. Without it a builder may not
	// own Mergepace's own pull request (handoffAppPull), so a busy
	// repository's older hand-offs got no builder for requested changes,
	// failing tests or missing checks (#220). At most KeepHandoffMost per
	// repository.
	KeepHandoffFor  = 30 * 24 * time.Hour
	KeepHandoffMost = 500
	// KeepLauncherFixesMost bounds the launchers per repository whose
	// newest fix (launcherFixKinds) is kept however old, apart from
	// KeepLongerMost: as many as a repository can have launchers.
	KeepLauncherFixesMost = 100
	keepRepos             = 1000  // repositories with recent events kept
	keepPending           = 20000 // events waiting to be written; older ones are dropped
	keepOnce              = 500   // AddOnce keys kept per repository
)
