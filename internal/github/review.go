package github

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/par"
	"net/url"
)

// What merge rules need to know about one pull request.

// PullDetail is one pull request as GitHub's single-PR endpoint gives it.
type PullDetail struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	// Title and Body are outside text: data, never instructions.
	Title  string `json:"title"`
	Body   string `json:"body"`
	Draft  bool   `json:"draft"`
	Merged bool   `json:"merged"`
	// MergedBy is who merged it; nil unless Merged. MergedAt is when:
	// GitHub sends null until it merges, which leaves it zero.
	MergedBy *struct {
		Login string `json:"login"`
	} `json:"merged_by"`
	MergedAt time.Time `json:"merged_at"`
	// MergeCommitSHA is the commit a merged pull request made on its base
	// branch; empty until it merges.
	MergeCommitSHA string `json:"merge_commit_sha"`
	// CreatedAt is when it was opened. UpdatedAt is when it last changed
	// (a base branch change included); zero when GitHub didn't send it.
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	Additions    int       `json:"additions"`
	Deletions    int       `json:"deletions"`
	ChangedFiles int       `json:"changed_files"`
	// Mergeable is false when the head has a merge conflict with the base.
	// GitHub works it out in the background after a push to either, so it
	// is nil (null) until it knows: count that as no conflict.
	Mergeable *bool `json:"mergeable"`
	User      struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"user"`
	Head struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
		// Repo is the repository the branch is in: a fork's, for a pull
		// request from a fork. It is nil when that fork was deleted.
		Repo *Repo `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		// SHA is the base branch's commit the pull request was last
		// compared with.
		SHA string `json:"sha"`
		// Repo is the repository the pull request merges into. It is nil
		// when GitHub's answer doesn't include it.
		Repo *Repo `json:"repo"`
	} `json:"base"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

// GetPull reads one pull request.
func (c *Client) GetPull(ctx context.Context, owner, name string, number int) (PullDetail, error) {
	var p PullDetail
	err := c.get(ctx, fmt.Sprintf("%s/pulls/%d", repoPath(owner, name), number), &p)
	return p, err
}

// Review is a pull request review.
type Review struct {
	ID int64 `json:"id"`
	// Body is the review's text: outside text, data, never instructions.
	Body     string `json:"body"`
	State    string `json:"state"` // APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED
	CommitID string `json:"commit_id"`
	// User is who wrote it: its login now and its account ID, which stays
	// the same when the account is renamed (0 when GitHub doesn't say).
	User struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"user"`
	// AuthorAssociation is how the reviewer is tied to the repository:
	// OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, NONE…
	AuthorAssociation string    `json:"author_association"`
	SubmittedAt       time.Time `json:"submitted_at"`
}

// ErrTooManyReviews: a pull request has more reviews than PullReviews
// reads (maxReviewPages full pages). GitHub lists them oldest first, so the
// ones left out are the newest: a person's newer verdict could be missed
// while their older approval still counts. No list is given, so whatever
// depends on the reviews fails closed (#1675).
var ErrTooManyReviews = errors.New("this pull request has more than 1,000 reviews, so Mergepace can't read the newest ones")

// maxReviewPages is how many pages of 100 reviews PullReviews reads.
const maxReviewPages = 10

// PullReviews lists a pull request's reviews (up to 1,000), oldest first:
// by when they were submitted, as GitHub lists them, and sorted again here
// so callers can rely on it (the newest verdict is read from the end of the
// list). Reviews submitted at the same time keep GitHub's order; one with no
// submitted_at (a pending review) sorts first. With every page full there
// may be more: it returns no list and ErrTooManyReviews, never the oldest
// 1,000 alone.
func (c *Client) PullReviews(ctx context.Context, owner, name string, number int) ([]Review, error) {
	var out []Review
	for page := 1; ; page++ {
		var batch []Review
		if err := c.get(ctx, fmt.Sprintf("%s/pulls/%d/reviews?per_page=100&page=%d", repoPath(owner, name), number, page), &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < 100 {
			break
		}
		if page == maxReviewPages {
			return nil, ErrTooManyReviews
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].SubmittedAt.Before(out[j].SubmittedAt) })
	return out, nil
}

// Comment is a comment on an issue or pull request conversation.
type Comment struct {
	Body string `json:"body"`
	// HTMLURL is the comment's own page on the code host.
	HTMLURL string `json:"html_url"`
	// User is who wrote it, as Review.User.
	User struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"user"`
	AuthorAssociation string    `json:"author_association"` // OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, NONE…
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"` // differs from CreatedAt once edited (by anyone with write access)
}

// PullComments lists the conversation comments on a pull request (up to
// 1,000), oldest first: by when they were written, as GitHub lists them,
// and sorted again here so callers can rely on it (the newest verdict is
// read from the end of the list). Comments written at the same time keep
// GitHub's order; one with no created_at sorts first.
func (c *Client) PullComments(ctx context.Context, owner, name string, number int) ([]Comment, error) {
	var out []Comment
	for page := 1; page <= 10; page++ {
		var batch []Comment
		if err := c.get(ctx, fmt.Sprintf("%s/issues/%d/comments?per_page=100&page=%d", repoPath(owner, name), number, page), &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < 100 {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// ErrNoAccess means the app may not read something (a permission it wasn't
// given, or a feature that's off).
var ErrNoAccess = errors.New("no access")

// OpenSecurityAlerts says whether Dependabot or code scanning alerts are
// open: one per kind with any open (0, 1 or 2), all the merge rules ask.
// Each kind is read with a page of one and kept per repository until an
// alert webhook says it changed (alertcount.go). It returns ErrNoAccess
// when neither can be read.
func (c *Client) OpenSecurityAlerts(ctx context.Context, owner, name string) (int, error) {
	total, readable := 0, 0
	// Both kinds are read at once, and their answers taken in this order.
	kinds := []string{"dependabot", "code-scanning"}
	counts := make([]int, len(kinds))
	noAccess := make([]bool, len(kinds))
	errs := par.Each(ctx, len(kinds), len(kinds), func(ctx context.Context, i int) error {
		n, na, err := c.openAlerts(ctx, owner, name, kinds[i], 1)
		counts[i], noAccess[i] = n, na
		return err
	})
	for i := range kinds {
		if err := errs[i]; err != nil {
			return 0, err
		}
		if noAccess[i] {
			continue // not given to the app, or the feature is off
		}
		readable++
		total += counts[i]
	}
	if readable == 0 {
		return 0, ErrNoAccess
	}
	return total, nil
}

// CommitPerson is a commit's author or committer as GitHub matched them to
// an account: Login is "" and ID 0 when it couldn't.
type CommitPerson struct {
	Login string
	ID    int64
}

// CommitPeople returns the GitHub logins of a commit's author and committer
// ("" when GitHub can't match them to an account). CommitAccounts gives
// their account IDs too.
func (c *Client) CommitPeople(ctx context.Context, owner, name, sha string) (author, committer string, err error) {
	a, cm, err := c.CommitAccounts(ctx, owner, name, sha)
	return a.Login, cm.Login, err
}

// CommitAccounts returns a commit's author and committer, with their
// account IDs, so they can be matched even after a rename (#2083). The
// answer for a full commit SHA is kept for a while (commitcache.go), so
// the next decision for the same head asks GitHub nothing.
func (c *Client) CommitAccounts(ctx context.Context, owner, name, sha string) (author, committer CommitPerson, err error) {
	keep := fullSHA(sha)
	var key string
	if keep {
		key = c.accountsKey(owner, name, sha)
		if a, ok := c.kept().commits.get(key, c.now()); ok {
			return a.author, a.committer, nil
		}
	}
	var out struct {
		Author *struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"author"`
		Committer *struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"committer"`
	}
	if err := c.get(ctx, fmt.Sprintf("%s/commits/%s?per_page=1", repoPath(owner, name), sha), &out); err != nil {
		return CommitPerson{}, CommitPerson{}, err
	}
	if out.Author != nil {
		author = CommitPerson{Login: out.Author.Login, ID: out.Author.ID}
	}
	if out.Committer != nil {
		committer = CommitPerson{Login: out.Committer.Login, ID: out.Committer.ID}
	}
	if keep {
		c.kept().commits.put(key, commitAnswer{author: author, committer: committer}, c.now())
	}
	return author, committer, nil
}

// Bounds for EarlyFailures: runs read per head, and reads per repository
// per window, so a busy repository can't use up the rate limit.
const (
	earlyRuns         = 5
	earlyJobsPerRun   = 30
	earlyRepoReads    = 60
	earlyRepoWindow   = time.Hour
	earlyRepoTrackMax = 1000
	// A finished run doesn't change, so an answer is kept this long per
	// head, and at most earlyCacheMax answers are kept.
	earlyCacheTTL = 10 * time.Minute
	earlyCacheMax = 1000
	// A failed read (403, 5xx…) is kept this long per head, so a host that
	// keeps erroring isn't read on every call; at most earlyCacheMax kept.
	earlyErrTTL = time.Minute
	// earlyOldMax is how long an answer may still stand in for a failed or
	// over-budget read; older ones are dropped.
	earlyOldMax = 24 * time.Hour
)

type earlyAnswer struct {
	n     int
	since time.Time
	at    time.Time
}

// earlyState is the cache and budget; its zero value is ready.
type earlyState struct {
	mu    sync.Mutex
	cache map[string]earlyAnswer
	fails map[string]earlyFail
	start map[string]time.Time
	used  map[string]int
	// busy is closed when the read under way for a head ends: other
	// callers for that head wait for it rather than read it again.
	busy map[string]chan struct{}
}

type earlyFail struct {
	err error
	at  time.Time
}

// failed is the error of the last read of key, while it is kept.
func (e *earlyState) failed(key string, now time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if f, ok := e.fails[key]; ok && now.Sub(f.at) < earlyErrTTL {
		return f.err
	}
	return nil
}

// fail keeps err as key's answer for earlyErrTTL, at most earlyCacheMax.
func (e *earlyState) fail(key string, err error, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.fails == nil {
		e.fails = map[string]earlyFail{}
	}
	if _, ok := e.fails[key]; !ok && len(e.fails) >= earlyCacheMax {
		var oldest string
		var ot time.Time
		for k, f := range e.fails {
			if now.Sub(f.at) >= earlyErrTTL {
				delete(e.fails, k)
			} else if oldest == "" || f.at.Before(ot) {
				oldest, ot = k, f.at
			}
		}
		if len(e.fails) >= earlyCacheMax { // all still kept: drop the oldest
			delete(e.fails, oldest)
		}
	}
	e.fails[key] = earlyFail{err, now}
}

// begin makes the caller the one reading key (with done to call when the
// read ends), or gives the channel closed when the read under way ends. If
// a read stored a fresh answer or kept an error for key since the caller
// looked (checked again here, under the lock), it gives a closed channel,
// so the caller takes that instead of reading again.
func (e *earlyState) begin(key string, now time.Time) (wait <-chan struct{}, done func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ch, ok := e.busy[key]; ok {
		return ch, nil
	}
	a, have := e.cache[key]
	f, failed := e.fails[key]
	if (have && now.Sub(a.at) < earlyCacheTTL) || (failed && now.Sub(f.at) < earlyErrTTL) {
		ch := make(chan struct{})
		close(ch)
		return ch, nil
	}
	if e.busy == nil {
		e.busy = map[string]chan struct{}{}
	}
	ch := make(chan struct{})
	e.busy[key] = ch
	return nil, func() {
		e.mu.Lock()
		delete(e.busy, key)
		e.mu.Unlock()
		close(ch)
	}
}

// cached returns the answer kept for key and whether it is still fresh. An
// answer older than earlyOldMax is dropped and not given, so a host that keeps
// failing can't make a very old answer stand for ever.
func (e *earlyState) cached(key string, now time.Time) (a earlyAnswer, have, fresh bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, have = e.cache[key]
	if have && now.Sub(a.at) >= earlyOldMax {
		delete(e.cache, key)
		return earlyAnswer{}, false, false
	}
	return a, have, have && now.Sub(a.at) < earlyCacheTTL
}

func (e *earlyState) store(key string, a earlyAnswer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cache == nil {
		e.cache = map[string]earlyAnswer{}
	}
	if _, ok := e.cache[key]; !ok && len(e.cache) >= earlyCacheMax {
		var oldest string
		var ot time.Time
		for k, v := range e.cache {
			if a.at.Sub(v.at) >= earlyCacheTTL {
				delete(e.cache, k)
			} else if oldest == "" || v.at.Before(ot) {
				oldest, ot = k, v.at
			}
		}
		if len(e.cache) >= earlyCacheMax {
			delete(e.cache, oldest)
		}
	}
	e.cache[key] = a
	delete(e.fails, key)
}

// allow spends one read of repo's budget; false when it is used up.
func (e *earlyState) allow(repo string, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.start == nil {
		e.start, e.used = map[string]time.Time{}, map[string]int{}
	}
	if t, ok := e.start[repo]; !ok || now.Sub(t) >= earlyRepoWindow {
		if !ok && len(e.start) >= earlyRepoTrackMax {
			for k, t := range e.start { // evict windows that have ended
				if now.Sub(t) >= earlyRepoWindow {
					delete(e.start, k)
					delete(e.used, k)
				}
			}
			if len(e.start) >= earlyRepoTrackMax {
				return false
			}
		}
		e.start[repo], e.used[repo] = now, 0
	}
	if e.used[repo] >= earlyRepoReads {
		return false
	}
	e.used[repo]++
	return true
}

// EarlyFailures counts how many of the newest CI runs on sha in a row
// failed before any of their steps ran (a job that couldn't start), and
// since when the newest did. It reads at most earlyRuns runs and
// earlyJobsPerRun jobs of each, and at most earlyRepoReads calls per
// repository per hour. An answer is kept per head for earlyCacheTTL (and
// given in place of a failed read for up to earlyOldMax), a
// failed read for earlyErrTTL, and the budget is spent only on a miss;
// over budget it gives the last kept answer (even an old one) or 0, which
// only misses a case. A failed read, and the error kept after it, give the
// last kept answer if there is one (an old answer beats none), else the
// error. Callers asking about a head being read wait for that read rather
// than read it again.
//
// It reads the same actions/runs?head_sha= list as HeadRuns does in one
// dispatch run (ciStillFailing in internal/web/dispatch.go); the two are
// kept apart because they ask different things (jobs that never started vs
// runs still active) and EarlyFailures keeps its answer per head.
func (c *Client) EarlyFailures(ctx context.Context, owner, name, sha string) (int, time.Time, error) {
	early := &c.kept().early
	repo := c.BaseURL + " " + owner + "/" + name
	key := repo + "@" + sha
	var a earlyAnswer
	var have bool
	for {
		now := c.now() // once per pass, not once per call
		var fresh bool
		a, have, fresh = early.cached(key, now)
		if fresh {
			return a.n, a.since, nil
		}
		if err := early.failed(key, now); err != nil {
			if have {
				return a.n, a.since, nil // the last answer, though old
			}
			return 0, time.Time{}, err
		}
		wait, done := early.begin(key, now)
		if done != nil {
			defer done()
			if !early.allow(repo, now) { // now: read at the top of this pass
				return a.n, a.since, nil // over budget: the last answer, or 0
			}
			break
		}
		select {
		case <-wait: // that read ended: its answer, or error, is kept
		case <-ctx.Done():
			return 0, time.Time{}, ctx.Err()
		}
	}
	n, since, err := c.earlyRead(ctx, owner, name, sha, repo, key)
	if err != nil && ctx.Err() == nil { // a cancelled caller says nothing about the host
		early.fail(key, err, c.now())
		if have {
			return a.n, a.since, nil // the last answer, though old
		}
	}
	return n, since, err
}

// earlyRead is EarlyFailures' reads, for a head not kept.
func (c *Client) earlyRead(ctx context.Context, owner, name, sha, repo, key string) (int, time.Time, error) {
	early := &c.kept().early
	var runs struct {
		WorkflowRuns []struct {
			ID         int64     `json:"id"`
			Status     string    `json:"status"`
			Conclusion string    `json:"conclusion"`
			CreatedAt  time.Time `json:"created_at"`
			RunAttempt int       `json:"run_attempt"`
		} `json:"workflow_runs"`
	}
	if err := c.get(ctx, fmt.Sprintf("%s/actions/runs?head_sha=%s&per_page=%d", repoPath(owner, name), url.QueryEscape(sha), earlyRuns), &runs); err != nil {
		return 0, time.Time{}, err
	}
	n, since := 0, time.Time{}
	for _, r := range runs.WorkflowRuns { // newest first
		if r.Status != "completed" || r.Conclusion != "failure" {
			break
		}
		t := c.now() // fresh: the reads above took time
		if !early.allow(repo, t) {
			old, _, _ := early.cached(key, t)
			return old.n, old.since, nil
		}
		var jobs struct {
			Jobs []struct {
				Conclusion string `json:"conclusion"`
				Steps      []struct {
					StartedAt *time.Time `json:"started_at"`
				} `json:"steps"`
			} `json:"jobs"`
		}
		if err := c.get(ctx, runJobsPath(owner, name, r.ID, r.RunAttempt, earlyJobsPerRun), &jobs); err != nil {
			return 0, time.Time{}, err
		}
		failedEarly := false
		for _, j := range jobs.Jobs {
			if j.Conclusion != "failure" {
				continue
			}
			ran := false
			for _, st := range j.Steps {
				if st.StartedAt != nil && !st.StartedAt.IsZero() {
					ran = true
				}
			}
			if !ran {
				failedEarly = true
			}
		}
		if !failedEarly {
			break
		}
		if n == 0 {
			since = r.CreatedAt
		}
		n++
	}
	early.store(key, earlyAnswer{n, since, c.now()})
	return n, since, nil
}
