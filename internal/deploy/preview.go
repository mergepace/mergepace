package deploy

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"
)

// A preview is a deploy of one pull request's commit that Try the app's run
// opens instead of starting the app itself (docs/design/kinds/tryit.md,
// "How it gets a running app"). It comes from the code host's deploy events
// (an adapter turns them into a Report) or from the signed webhook any
// deploy tool can call (Webhook). It is saved with its commit (PreviewStore),
// so a restart asks nobody again. Mergepace never opens the address: it is
// only given to the run with its start.

// PreviewState is where a commit's preview stands.
type PreviewState string

// The states.
const (
	// PreviewBuilding: a deploy of the commit started and hasn't finished.
	PreviewBuilding PreviewState = "building"
	// PreviewReady: a deploy of the commit finished, at URL.
	PreviewReady PreviewState = "ready"
	// PreviewFailed: the deploy of the commit failed or was stopped.
	PreviewFailed PreviewState = "failed"
)

// PreviewWait is how long Try the app's run waits for a preview that is
// still being made: after that it starts the app itself, as for one that
// failed (the same time deploy_missing gives a running deploy).
const PreviewWait = MissingAfter

// Report is one report of a deploy of a commit, from the code host or a
// deploy tool. Its text is outside text: Preview.From checks it.
type Report struct {
	Commit string
	State  PreviewState
	// URL is the deploy's address ("" while building or failed).
	URL string
	// Environment is the deploy's environment, when the sender names one.
	Environment string
}

// Preview is what is saved about one commit's preview.
type Preview struct {
	Repo   string
	Commit string
	State  PreviewState
	// URL is the https address of a ready preview, else "".
	URL         string
	Environment string
	// Source is who reported it: the code host adapter's or the deploy
	// tool's integration name.
	Source string
	// At is when this state was first reported.
	At time.Time
}

// PreviewStore keeps one Preview for each repository's commit (names and
// commits compare in any case).
type PreviewStore interface {
	// Preview is repo's saved preview of commit; found false when none.
	Preview(ctx context.Context, repo, commit string) (p Preview, found bool, err error)
	// SavePreview saves p as its commit's preview.
	SavePreview(ctx context.Context, p Preview) error
}

// maxCommit bounds a commit's name: a full SHA-1 or SHA-256 in hex.
const maxCommit = 64

// cleanCommit is c when it is a full commit in hex (40 or 64 characters),
// lower-cased, else "": only an exact commit counts, never a branch or a
// short one.
func cleanCommit(c string) string {
	c = strings.ToLower(strings.TrimSpace(c))
	if len(c) != 40 && len(c) != maxCommit {
		return ""
	}
	for _, r := range c {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return ""
		}
	}
	return c
}

// PreviewURL is u when it is an https address of at most 500 characters
// with a host and no user name or password in it, else "". A preview
// address over http, or one that carries a sign-in, never counts.
func PreviewURL(u string) string {
	u = CleanURL(u)
	if u == "" {
		return ""
	}
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "https" {
		return ""
	}
	return u
}

// From is the preview r reports for repo, from source, at now, and ok false
// when r counts for nothing: no exact commit, a state it doesn't know, or
// a finished deploy without a usable address (PreviewURL).
func From(repo, source string, r Report, now time.Time) (Preview, bool) {
	p := Preview{Repo: repo, Commit: cleanCommit(r.Commit), State: r.State, Environment: cleanName(r.Environment), Source: source, At: now}
	if p.Commit == "" {
		return Preview{}, false
	}
	switch r.State {
	case PreviewReady:
		if p.URL = PreviewURL(r.URL); p.URL == "" {
			return Preview{}, false
		}
	case PreviewBuilding, PreviewFailed:
	default:
		return Preview{}, false
	}
	return p, true
}

// Merge is the preview to save when next is reported for a commit whose
// saved preview is old (found false: none). A ready preview stays, so a
// later report from another environment or a copy sent again can't take the
// address away; a building one that was already building keeps its first
// time, so a deploy reporting progress doesn't wait longer each time. save
// is false when nothing changes.
func Merge(old Preview, found bool, next Preview) (p Preview, save bool) {
	switch {
	case !found:
		return next, true
	case old.State == PreviewReady:
		return old, false
	case old.State == next.State && next.State != PreviewReady:
		return old, false
	}
	return next, true
}

// Waits says whether Try the app's run for p's commit waits at now: a deploy
// of it is still being made, and was reported less than PreviewWait ago.
// A ready preview, a failed one and none at all start the run: with no
// address it starts the app itself.
func (p Preview) Waits(now time.Time) bool {
	return p.State == PreviewBuilding && now.Sub(p.At) < PreviewWait
}

// Ready is p's address when p is a ready preview of commit, else "": an
// older commit's preview is never used.
func (p Preview) Ready(commit string) string {
	if p.State != PreviewReady || p.Commit == "" || !strings.EqualFold(p.Commit, strings.TrimSpace(commit)) {
		return ""
	}
	return PreviewURL(p.URL)
}

// Note saves r for repo from source at now in st: it reads the commit's
// saved preview, merges r into it (Merge) and saves what changed. changed
// says whether anything was saved, so the caller wakes the dispatcher only
// then. A report that counts for nothing (From) saves nothing.
func Note(ctx context.Context, st PreviewStore, repo, source string, r Report, now time.Time) (changed bool, err error) {
	next, ok := From(repo, source, r, now)
	if !ok {
		return false, nil
	}
	old, found, err := st.Preview(ctx, repo, next.Commit)
	if err != nil {
		return false, err
	}
	p, save := Merge(old, found, next)
	if !save {
		return false, nil
	}
	return true, st.SavePreview(ctx, p)
}

// PreviewLister is a PreviewStore that reads several commits' previews in
// one read.
type PreviewLister interface {
	Previews(ctx context.Context, repo string, commits []string) (map[string]Preview, error)
}

// OfHeads are the saved previews of heads, by pull request: one read of st
// for all of them, nil when st can't read several at once, none is saved or
// the read fails (err). heads maps each pull request to its head commit.
func OfHeads(ctx context.Context, st PreviewStore, repo string, heads map[int]string) (map[int]Preview, error) {
	l, ok := st.(PreviewLister)
	if !ok || len(heads) == 0 {
		return nil, nil
	}
	commits := make([]string, 0, len(heads))
	for _, h := range heads {
		commits = append(commits, h)
	}
	slices.Sort(commits)
	saved, err := l.Previews(ctx, repo, commits)
	if err != nil {
		return nil, err
	}
	var out map[int]Preview
	for pr, head := range heads {
		if p, ok := saved[strings.ToLower(head)]; ok {
			if out == nil {
				out = map[int]Preview{}
			}
			out[pr] = p
		}
	}
	return out, nil
}

// ReadyOf is the address of st's ready preview of repo's commit, "" when
// there is none or it can't be read (err).
func ReadyOf(ctx context.Context, st PreviewStore, repo, commit string) (string, error) {
	if st == nil || commit == "" {
		return "", nil
	}
	p, found, err := st.Preview(ctx, repo, commit)
	if err != nil || !found {
		return "", err
	}
	return p.Ready(commit), nil
}
