package savework

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The saved branches (design section 1; #1471). Mergepace names one for each
// claim while save_work is on, and deletes it when the task's pull request
// merges, when its issue closes, or KeepBranch after its last push. The name
// says which task it is for, so nothing else needs to be kept: which saved
// branches there are is read from the saved pushes (Pushes), where naming
// one puts it too.

// BranchPrefix starts every saved branch.
const BranchPrefix = "mergepace/saved/"

// KeepBranch is how long a saved branch is kept after its last push.
const KeepBranch = 7 * 24 * time.Hour

// forgetAfter is when Mergepace stops trying to delete a branch the host
// won't delete (the app was removed, say) and forgets it.
const forgetAfter = 2 * KeepBranch

const (
	// refMax bounds the task's own name in a branch.
	refMax = 60
	// listMost is the most branches one Clean, or one Sweep, reads, and
	// deleteMost the most it deletes.
	listMost, deleteMost = 1000, 100
)

var (
	issueRef = regexp.MustCompile(`^#[1-9][0-9]*$`)
	notName  = regexp.MustCompile(`[^a-z0-9]+`)
	namedRe  = regexp.MustCompile(`^mergepace/saved/[a-z0-9-]{1,90}/[0-9]{8}-[0-9a-f]{12}$`)
)

// BranchFor is the saved branch of the claim id on task, granted at granted:
// mergepace/saved/issue-12/20261227-0f3c…. The claim's ID gives it back or
// renews it, so only a part of its hash is in the name, which anyone may
// read on a public repository. "" without a task or a claim.
func BranchFor(task, id string, granted time.Time) string {
	if task == "" || id == "" {
		return ""
	}
	return taskPrefix(task) + granted.UTC().Format("20060102") + "-" + shortHash(id, 12)
}

// taskPrefix starts every saved branch of task: an issue's number, or any
// other ref's own words and a part of its hash, so two tasks never share one.
func taskPrefix(task string) string {
	if issueRef.MatchString(task) {
		return BranchPrefix + "issue-" + task[1:] + "/"
	}
	task = strings.ToLower(task)
	words := strings.Trim(notName.ReplaceAllString(task, "-"), "-")
	if len(words) > refMax {
		words = strings.Trim(words[:refMax], "-")
	}
	return BranchPrefix + strings.TrimPrefix(words+"-", "-") + shortHash(task, 12) + "/"
}

func shortHash(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}

// Named reports whether b is a branch BranchFor names. Mergepace deletes no
// other, and keeps these out of everything it does with pull requests.
func Named(b string) bool { return namedRe.MatchString(b) }

// IsFor reports whether b is the saved branch Mergepace named for the claim
// id on task (BranchFor), whatever day it was granted on. The claim's ID is
// known only to its run, so nobody can make up another branch that passes.
func IsFor(b, task, id string) bool {
	return task != "" && id != "" && Named(b) && strings.HasPrefix(b, taskPrefix(task)) && strings.HasSuffix(b, "-"+shortHash(id, 12))
}

// Push is a saved branch and when it was last pushed to, or named.
type Push struct {
	Repo, Branch string
	At           time.Time
}

// Pushes is where the saved branches are remembered (the saved branch
// pushes, store.DB).
type Pushes interface {
	SaveBranchPush(ctx context.Context, repo, branch string, at time.Time) error
	DropBranchPush(ctx context.Context, repo, branch string) error
	// PushesUnder lists the branches that start with prefix and were last
	// pushed before before, the oldest first, at most most: of repo, or of
	// every repository when repo is "".
	PushesUnder(ctx context.Context, repo, prefix string, before time.Time, most int) ([]Push, error)
}

// Cleaner deletes saved branches.
type Cleaner struct {
	Pushes Pushes
	// Delete deletes repo's branch on its code host; one that is already
	// gone is no error.
	Delete func(ctx context.Context, repo, branch string) error
}

// Name names the saved branch of a claim, and remembers it at now before
// anything can be pushed to it, so it is deleted later even if its pushes
// are never heard of. An error: it isn't remembered, so it isn't to be used.
func (c Cleaner) Name(ctx context.Context, repo, task, id string, granted, now time.Time) (string, error) {
	b := BranchFor(task, id, granted)
	if b == "" {
		return "", errors.New("a saved branch needs a task and a claim")
	}
	if err := c.Pushes.SaveBranchPush(ctx, repo, b, now); err != nil {
		return "", err
	}
	return b, nil
}

// SavedFor lists the saved branches of repo's task, the newest first, without
// except (the one just named for its next claim): where its earlier runs'
// edits are. One may have been named and never pushed to.
func SavedFor(ctx context.Context, p Pushes, repo, task, except string, now time.Time) ([]string, error) {
	if task == "" {
		return nil, nil
	}
	found, err := p.PushesUnder(ctx, repo, taskPrefix(task), now.Add(time.Second), listMost)
	if err != nil {
		return nil, err
	}
	var out []string
	for i := len(found) - 1; i >= 0; i-- { // the oldest is first
		if b := found[i].Branch; b != except && Named(b) {
			out = append(out, b)
		}
	}
	return out, nil
}

// Clean deletes repo's saved branches of tasks, which ended before now: the
// task's pull request merged or its issue closed. One the host doesn't
// delete stays remembered, and Sweep tries it again.
func (c Cleaner) Clean(ctx context.Context, repo string, tasks []string, now time.Time) error {
	var errs []error
	for _, t := range tasks {
		if t == "" {
			continue
		}
		// Just after now: the branch may have been named this very moment.
		found, err := c.Pushes.PushesUnder(ctx, repo, taskPrefix(t), now.Add(time.Second), listMost)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		_, err = c.deleteAll(ctx, found, time.Time{})
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Sweep deletes every repository's saved branches last pushed to KeepBranch
// or more before now: more says it stopped before the last one. A
// repository's first failure leaves its others for the next sweep.
func (c Cleaner) Sweep(ctx context.Context, now time.Time) (more bool, err error) {
	found, err := c.Pushes.PushesUnder(ctx, "", BranchPrefix, now.Add(-KeepBranch), listMost)
	if err != nil {
		return false, err
	}
	return c.deleteAll(ctx, found, now.Add(-forgetAfter))
}

// deleteAll deletes found on their hosts, at most deleteMost (more: it
// stopped there), and forgets each one deleted. One the host doesn't delete
// is forgotten only if it was last pushed to before forget.
func (c Cleaner) deleteAll(ctx context.Context, found []Push, forget time.Time) (more bool, err error) {
	var errs []error
	failed := map[string]bool{}
	deleted := 0
	for _, p := range found {
		switch {
		case ctx.Err() != nil:
			return false, errors.Join(append(errs, ctx.Err())...)
		case !Named(p.Branch): // a person's branch: only forgotten
		case failed[p.Repo]:
			continue
		case deleted == deleteMost:
			return true, errors.Join(errs...)
		default:
			deleted++
			if err := c.Delete(ctx, p.Repo, p.Branch); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", p.Repo, err))
				if !p.At.Before(forget) {
					failed[p.Repo] = true
					continue
				}
			}
		}
		if err := c.Pushes.DropBranchPush(ctx, p.Repo, p.Branch); err != nil {
			errs = append(errs, err)
		}
	}
	return false, errors.Join(errs...)
}
