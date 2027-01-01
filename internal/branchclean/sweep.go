package branchclean

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// Limits of one look at a repository, so a round stays small however many
// branches it has.
const (
	// ListMost is the most branches one look reads.
	ListMost = 1000
	// IssueReadsMost is the most issues one look reads.
	IssueReadsMost = 50
	// MergedReadsMost is the most "did its head merge" reads one look makes.
	MergedReadsMost = 20
	// DeleteMost is the most branches one look deletes.
	DeleteMost = 20
	// ShowMost is the most branches a Look lists.
	ShowMost = 100
)

// DefaultWait is the wait the setting has when it is turned on, and the one
// a look uses while it is off, to show what turning it on would delete.
const DefaultWait = 7 * 24 * time.Hour

// Host is what a look needs of the code host: the branch reads and
// codehost.Host's DeleteBranch.
type Host interface {
	codehost.BranchLister
	DeleteBranch(ctx context.Context, repoID, branch string) error
}

// Facts is what a look reads from Mergepace and the code host besides the
// branches.
type Reader interface {
	// DefaultBranch is the repository's default branch.
	DefaultBranch(ctx context.Context, repo string) (string, error)
	// OpenChanges lists the repository's open changes.
	OpenChanges(ctx context.Context, repo string) ([]codehost.Change, error)
	// IssueState is "open" or "closed" for issue n.
	IssueState(ctx context.Context, repo string, n int) (string, error)
	// Claimed says whether a claim is live on task (as "#12") or on
	// branch.
	Claimed(ctx context.Context, repo, task, branch string) (bool, error)
	// LastPush is when branch was last pushed to, as Mergepace heard it;
	// found false when it never heard.
	LastPush(ctx context.Context, repo, branch string) (at time.Time, found bool, err error)
}

// Store keeps what a look saw, so a restart or another server copy starts
// from it (*store.DB).
type Store interface {
	// SeenHead notes that branch's head is head at now and says since when
	// Mergepace has seen this head on it (now when it is new or moved),
	// and whether it moved since the last look. Branches not in keep are
	// forgotten by ForgetBranches.
	SeenHead(ctx context.Context, repo, branch, head string, now time.Time) (since time.Time, moved bool, err error)
	// ForgetBranches forgets repo's branches that aren't in keep.
	ForgetBranches(ctx context.Context, repo string, keep []string) error
	// SaveLook saves repo's latest look, in place of the one before.
	SaveLook(ctx context.Context, repo string, l Look) error
}

// Deleted is one branch a look deleted: enough to make it again.
type Deleted struct {
	Repo, Branch, Head string
	Task               int
	NeverMerged        Tri
	At                 time.Time
}

// Leftover is one branch a look found ready to delete.
type Leftover struct {
	Branch string `json:"branch"`
	Head   string `json:"head"`
	Task   int    `json:"task"`
	// NeverMerged is Yes when its head never merged: deleting it drops
	// commits that are nowhere else. Unread when it couldn't be told.
	NeverMerged Tri `json:"never_merged"`
	// Deleted is true when this look deleted it.
	Deleted bool `json:"deleted,omitempty"`
}

// Look is what one look at a repository found.
type Look struct {
	At time.Time `json:"at"`
	// On says whether the setting was on: only then was anything deleted.
	On   bool          `json:"on"`
	Wait time.Duration `json:"wait"`
	// Count is how many branches were ready to delete (or deleted);
	// Branches lists them, at most ShowMost.
	Count    int        `json:"count"`
	Branches []Leftover `json:"branches,omitempty"`
	// More is true when the look didn't read every branch (too many, or a
	// limit on reads): there may be more than Count.
	More bool `json:"more,omitempty"`
	// Deleted is how many this look deleted.
	Deleted int `json:"deleted,omitempty"`
	// NoHost is true when the repository's code host can't list or delete
	// branches (ErrNoHost): nothing was read, and nothing is ever deleted.
	NoHost bool `json:"no_host,omitempty"`
}

// Round is one look's inputs.
type Round struct {
	Repo, RepoID string
	// Pattern is the repository's branch name pattern (agents.branch_name).
	Pattern string
	// Wait is the setting in force: 0 when it is off (nothing is deleted,
	// and the look shows what DefaultWait would delete).
	Wait time.Duration
	Now  time.Time
}

// Sweeper looks at repositories' branches and deletes agents' leftovers.
type Sweeper struct {
	Host   Host
	Reader Reader
	Store  Store
	// Record records each delete in the history; it must not fail.
	Record func(Deleted)
}

// ErrNoHost: the repository's code host can't list or delete branches,
// so nothing is deleted.
var ErrNoHost = errors.New("this code host can't list or delete branches, so Mergepace can't delete leftover branches here")

// Look looks at r's repository once: reads its branches and the facts about
// each agent's branch, deletes at most DeleteMost of those Decide allows
// when the setting is on, and saves what it found. An error before the
// decisions deletes nothing; one on a branch keeps that branch.
func (s Sweeper) Look(ctx context.Context, r Round) (Look, error) {
	if s.Store == nil {
		return Look{}, ErrNoHost
	}
	if s.Host == nil || s.Reader == nil {
		look := Look{At: r.Now, On: r.Wait > 0, Wait: r.Wait, NoHost: true}
		return look, errors.Join(ErrNoHost, s.Store.SaveLook(ctx, r.Repo, look))
	}
	wait, on := r.Wait, r.Wait > 0
	if !on {
		wait = DefaultWait
	}
	look := Look{At: r.Now, On: on, Wait: wait}
	cands, more, err := s.candidates(ctx, r, wait)
	if err != nil {
		return Look{}, err
	}
	look.More = more
	merged := 0
	for _, c := range cands {
		if ctx.Err() != nil {
			return Look{}, ctx.Err()
		}
		l := Leftover{Branch: c.Branch.Name, Head: c.Branch.Head, Task: c.Task}
		if merged < MergedReadsMost {
			merged++
			if ok, err := s.Host.MergedAt(ctx, r.RepoID, c.Branch.Name, c.Branch.Head); err == nil {
				l.NeverMerged = TriOf(!ok)
			}
		}
		if on && look.Deleted < DeleteMost {
			if s.deleteOne(ctx, r, l) {
				l.Deleted = true
				look.Deleted++
			}
		}
		look.Count++
		if len(look.Branches) < ShowMost {
			look.Branches = append(look.Branches, l)
		}
	}
	if on && look.Deleted == DeleteMost && look.Count > look.Deleted {
		look.More = true
	}
	return look, s.Store.SaveLook(ctx, r.Repo, look)
}

// deleteOne reads l's head again and deletes it only when it hasn't moved;
// each delete is recorded. A failure keeps the branch.
func (s Sweeper) deleteOne(ctx context.Context, r Round, l Leftover) bool {
	head, err := s.Host.BranchHead(ctx, r.RepoID, l.Branch)
	if err != nil || head != l.Head {
		return false // gone, moved, or unread: a push in between keeps it
	}
	if err := s.Host.DeleteBranch(ctx, r.RepoID, l.Branch); err != nil {
		return false
	}
	if s.Record != nil {
		s.Record(Deleted{Repo: r.Repo, Branch: l.Branch, Head: l.Head, Task: l.Task, NeverMerged: l.NeverMerged, At: r.Now})
	}
	return true
}

// candidates reads r's branches and the facts about each agent's branch,
// and gives those Decide allows at wait, oldest task first. more is true
// when not every branch was read or decided.
func (s Sweeper) candidates(ctx context.Context, r Round, wait time.Duration) ([]Facts, bool, error) {
	branches, more, err := s.Host.Branches(ctx, r.RepoID, ListMost)
	if err != nil {
		return nil, false, fmt.Errorf("listing branches: %w", err)
	}
	def, err := s.Reader.DefaultBranch(ctx, r.Repo)
	if err != nil || def == "" {
		return nil, false, fmt.Errorf("reading the default branch: %w", errors.Join(err, errors.New("none")))
	}
	open, err := s.Reader.OpenChanges(ctx, r.Repo)
	if err != nil {
		return nil, false, fmt.Errorf("listing open pull requests: %w", err)
	}
	from, into := map[string]bool{}, map[string]bool{}
	for _, c := range open {
		from[c.Head], into[c.Base] = true, true
	}
	m := NewMatcher(r.Pattern)
	names := make([]string, 0, len(branches))
	issues := map[int]string{}
	reads := 0
	var out []Facts
	for _, b := range branches {
		names = append(names, b.Name)
		f := Facts{Branch: b, Default: b.Name == def, Task: m.Task(b.Name), From: TriOf(from[b.Name]), Into: TriOf(into[b.Name])}
		if f.Default || b.Protected || f.Task == 0 || f.From == Yes || f.Into == Yes {
			continue
		}
		f.LastPush = s.lastPush(ctx, r, b)
		if f.LastPush.IsZero() || r.Now.Sub(f.LastPush) < wait {
			continue // too new to need its issue read
		}
		state, ok := issues[f.Task]
		if !ok {
			if reads == IssueReadsMost {
				more = true
				continue
			}
			reads++
			state, _ = s.Reader.IssueState(ctx, r.Repo, f.Task) // unread: "" keeps it
			issues[f.Task] = state
		}
		f.Issue = state
		if claimed, err := s.Reader.Claimed(ctx, r.Repo, "#"+strconv.Itoa(f.Task), b.Name); err == nil {
			f.Claimed = TriOf(claimed)
		}
		if ok, _ := Decide(f, wait, r.Now); ok {
			out = append(out, f)
		}
	}
	if err := s.Store.ForgetBranches(ctx, r.Repo, names); err != nil {
		return nil, false, err
	}
	slices.SortStableFunc(out, func(a, b Facts) int { return a.Task - b.Task })
	return out, more, nil
}

// lastPush is when b was last pushed to, as Mergepace knows it: the later
// of the push it heard of and since when it has seen this head, so a head
// it sees for the first time (a missed push webhook, a first look, lost
// saved heads) waits the full wait from now. A head that moved without a
// push heard of counts as pushed now. Zero when neither can be read.
func (s Sweeper) lastPush(ctx context.Context, r Round, b codehost.Branch) time.Time {
	since, moved, err := s.Store.SeenHead(ctx, r.Repo, b.Name, b.Head, r.Now)
	if err != nil {
		return time.Time{}
	}
	at, found, err := s.Reader.LastPush(ctx, r.Repo, b.Name)
	switch {
	case err != nil:
		return time.Time{}
	case moved:
		return r.Now
	case found && at.After(since):
		return at
	}
	return since
}

// How often a repository's branches are looked at: while the setting is on,
// and while it is off (only to show what turning it on would delete).
const (
	LookEvery    = 6 * time.Hour
	LookEveryOff = 24 * time.Hour
)

// Next is when the look after one at last is due.
func Next(on bool, last time.Time) time.Time {
	if on {
		return last.Add(LookEvery)
	}
	return last.Add(LookEveryOff)
}
