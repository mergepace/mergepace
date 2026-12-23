package mergequeue

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// TrainCIEvent asks the workflow reader (the code host adapter's check of
// "does CI run on this?") whether CI runs on a push to a train branch: the
// first train's branch stands for every one, as CI must run on all of
// mergepace/train/**.
var TrainCIEvent = "push:" + TrainBranch(1)

// TrainFacts are the two facts a train reads before it builds anything
// (docs/design/launch, "Merge train when the code host has no queue"): CI
// runs on pushes to train branches, and the code host doesn't make pull
// requests be up to date before they merge. A fact nobody read is NotRead,
// and counts as "no": the train stays off.
type TrainFacts struct {
	// CI is Yes when the repository's CI runs on pushes to TrainPrefix.
	CI setupcheck.Check
	// UpToDate is Yes when the code host requires branches to be up to
	// date before merging (a train can't save runs then), No when it
	// doesn't.
	UpToDate setupcheck.Check
}

// TrainOff names why a train can't run; the empty value is "nothing stops
// it".
type TrainOff string

const (
	// TrainOffCI: CI doesn't run on train branches, or that isn't known.
	TrainOffCI TrainOff = "ci"
	// TrainOffUpToDate: the code host wants branches up to date, or that
	// isn't known.
	TrainOffUpToDate TrainOff = "up_to_date"
)

// Off says what keeps the train off now, or "" when nothing does. The
// up-to-date rule is named first: it is one switch to change on the host,
// while CI is a file to edit.
func (f TrainFacts) Off() TrainOff {
	switch {
	case f.UpToDate != setupcheck.No:
		return TrainOffUpToDate
	case f.CI != setupcheck.Yes:
		return TrainOffCI
	}
	return ""
}

// Allowed reports whether a train may be built: both facts say so.
func (f TrainFacts) Allowed() bool { return f.Off() == "" }

// UpToDateRead reads whether the code host makes pull requests be up to date
// with the default branch before merging (route.UpToDateReader's
// RequiresUpToDate, as the code host adapter answers it).
type UpToDateRead func(ctx context.Context, repo string) (required, known bool, err error)

const (
	// upToDateEvery is how long one answer is reused before it is read
	// again: the rule changes rarely, and the read is one or two calls.
	upToDateEvery = 10 * time.Minute
	// upToDateStale is how long an answer is trusted when a new read
	// fails; older, it counts as not read.
	upToDateStale = time.Hour
	// upToDateKept caps the repositories remembered.
	upToDateKept = 500
	// upToDateTimeout bounds one read.
	upToDateTimeout = 30 * time.Second
)

type upToDateAnswer struct {
	at, tried time.Time
	required  bool
	known     bool
	reading   bool
}

// UpToDate keeps each repository's answer for a while and reads again in the
// background only when it is older than 10 minutes, so no page view and no
// Setup round waits on the code host, and one repository is never read more
// than once in that time. Not saved in the database: the rule can change
// any minute, and a restart reads it once.
type UpToDate struct {
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu   sync.Mutex
	kept *listcache.LRU[string, upToDateAnswer]
}

func (u *UpToDate) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}

func groupOwner(repo string) string {
	owner, _, _ := strings.Cut(strings.ToLower(repo), "/")
	return owner
}

// Known is what was last read for repo: Yes when the host requires branches
// up to date, No when it doesn't, NotRead when nothing fresh is kept. It
// never reads.
func (u *UpToDate) Known(repo string) setupcheck.Check {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.kept == nil {
		return setupcheck.NotRead
	}
	a, ok := u.kept.Get(strings.ToLower(repo))
	if !ok || !a.known || u.now().Sub(a.at) >= upToDateStale {
		return setupcheck.NotRead
	}
	if a.required {
		return setupcheck.Yes
	}
	return setupcheck.No
}

// Ensure starts a read of repo in the background when the kept answer is
// older than 10 minutes (a failed attempt counts, so a refusal isn't asked
// again for 10 minutes) and none is running. It never waits.
func (u *UpToDate) Ensure(repo string, read UpToDateRead) {
	if read == nil {
		return
	}
	key := strings.ToLower(repo)
	now := u.now()
	u.mu.Lock()
	if u.kept == nil {
		u.kept = listcache.NewLRU[string, upToDateAnswer](upToDateKept, upToDateKept, groupOwner)
	}
	a, _ := u.kept.Get(key)
	if a.reading || (!a.tried.IsZero() && now.Sub(a.tried) < upToDateEvery) {
		u.mu.Unlock()
		return
	}
	a.reading, a.tried = true, now
	u.kept.Put(key, a)
	u.mu.Unlock()
	safe.Go("train facts: up to date", func() { u.fill(key, repo, read) })
}

// errReadPanicked is a read that panicked: kept as a failed attempt.
var errReadPanicked = errors.New("mergequeue: the read panicked")

func (u *UpToDate) fill(key, repo string, read UpToDateRead) {
	ctx, cancel := context.WithTimeout(context.Background(), upToDateTimeout)
	defer cancel()
	var required, known bool
	err := errReadPanicked
	// A read that panics ends as a failed one, so the next Ensure after
	// upToDateEvery reads again instead of finding it reading for ever.
	safe.Do("train facts: up to date", func() { required, known, err = read(ctx, repo) })
	u.mu.Lock()
	defer u.mu.Unlock()
	a, _ := u.kept.Get(key)
	a.reading = false
	if err == nil && known {
		a.at, a.required, a.known = u.now(), required, true
	}
	u.kept.Put(key, a)
}
