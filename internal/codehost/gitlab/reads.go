package gitlab

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

// This file is the readers for changes (GitLab's merge requests), their
// files, pipelines, approvals and notes. Every read fails closed: what
// can't be read is an error, never a guess. A repository ID is GitLab's
// numeric project ID, checked before it reaches an API path.

const (
	// maxFiles is the most files of one change Mergepace lists. A change
	// with more is reported as "too many to list" (codehost.Files).
	maxFiles = 3000
	// pageSize is what each list asks GitLab for: its largest page.
	pageSize = "100"
	// maxRuns is the most runs BranchRuns reads in one call.
	maxRuns = 100
)

// queuedStatuses are the pipeline statuses that mean "waiting to start".
var queuedStatuses = []string{"created", "waiting_for_resource", "preparing", "pending", "scheduled"}

var hexSHA = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

type mrUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Bot      *bool  `json:"bot"`
}

type mergeRequest struct {
	IID             int        `json:"iid"`
	Title           string     `json:"title"`
	State           string     `json:"state"`
	Draft           bool       `json:"draft"`
	WorkInProgress  bool       `json:"work_in_progress"`
	SourceBranch    string     `json:"source_branch"`
	TargetBranch    string     `json:"target_branch"`
	SHA             string     `json:"sha"`
	Author          mrUser     `json:"author"`
	Labels          []string   `json:"labels"`
	WebURL          string     `json:"web_url"`
	SourceProjectID int64      `json:"source_project_id"`
	TargetProjectID int64      `json:"target_project_id"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	ClosedAt        *time.Time `json:"closed_at"`
	MergedAt        *time.Time `json:"merged_at"`
	MergeCommitSHA  string     `json:"merge_commit_sha"`
	SquashSHA       string     `json:"squash_commit_sha"`
}

// mergeSHA is the commit the merge put at the tip of the target branch: the
// merge commit; without one (a fast-forward merge), the squashed commit, else
// the merge request's own last commit. "" when it isn't merged.
func (m mergeRequest) mergeSHA() string {
	if m.State != "merged" {
		return ""
	}
	return cmp.Or(m.MergeCommitSHA, m.SquashSHA, m.SHA)
}

func (m mergeRequest) change(a *Adapter) codehost.Change {
	state := codehost.ChangeClosed // anything it doesn't know is not open
	switch m.State {
	case "opened", "locked":
		state = codehost.ChangeOpen
	case "merged":
		state = codehost.ChangeMerged
	}
	web := m.WebURL
	if !strings.HasPrefix(web, a.base+"/") {
		web = "" // a link only ever to the configured server
	}
	c := codehost.Change{
		Number: m.IID, Ref: a.Info().Nouns.ChangeRef(m.IID), Title: m.Title,
		Head: m.SourceBranch, HeadSHA: m.SHA, Base: m.TargetBranch, MergeSHA: m.mergeSHA(),
		Draft: m.Draft || m.WorkInProgress, State: state, Labels: m.Labels, WebURL: web,
		Created: m.CreatedAt, Updated: m.UpdatedAt, AuthorLogin: m.Author.Username,
		// An author GitLab doesn't call a person is a bot, and a change
		// whose two projects aren't both given and equal is from a fork.
		AuthorIsBot: m.Author.Bot == nil || *m.Author.Bot,
		FromFork:    m.SourceProjectID <= 0 || m.TargetProjectID <= 0 || m.SourceProjectID != m.TargetProjectID,
	}
	if m.Author.ID > 0 {
		c.AuthorID = strconv.FormatInt(m.Author.ID, 10)
	}
	if m.ClosedAt != nil {
		c.Closed = *m.ClosedAt
	}
	if m.MergedAt != nil {
		c.Merged = *m.MergedAt
	}
	return c
}

// list reads every page of a list (GitLab's Link header), up to the
// client's cap. More says there was more than that.
func list[T any](ctx context.Context, a *Adapter, path string) (integration.Page[T], error) {
	h, err := a.auth(ctx)
	if err != nil {
		return integration.Page[T]{}, err
	}
	first := integration.Request{
		URL:    a.api + path,
		Header: h,
	}
	page, err := integration.Pages(ctx, a.http, first, func(r *integration.Response) ([]T, string, error) {
		var items []T
		if err := json.Unmarshal(r.Body, &items); err != nil {
			return nil, "", errBody
		}
		return items, integration.NextLink(r.Header), nil
	})
	return page, fail(err)
}

// errBody is an answer that isn't the list it should be.
var errBody = errors.New("GitLab answered with something Mergepace can't read: try again later")

func projectPath(repoID, rest string) (string, bool) {
	if !numeric(repoID) {
		return "", false
	}
	return "/projects/" + repoID + rest, true
}

func mrPath(repoID string, number int, rest string) (string, bool) {
	if number <= 0 {
		return "", false
	}
	return projectPath(repoID, "/merge_requests/"+strconv.Itoa(number)+rest)
}

func query(kv ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	return "?" + q.Encode()
}

// OpenChanges lists a repository's open merge requests.
func (a *Adapter) OpenChanges(ctx context.Context, repoID string) ([]codehost.Change, error) {
	p, ok := projectPath(repoID, "/merge_requests"+query("state", "opened", "per_page", pageSize))
	if !ok {
		return nil, codehost.ErrNotFound
	}
	page, err := list[mergeRequest](ctx, a, p)
	if err != nil {
		return nil, err
	}
	out := make([]codehost.Change, 0, len(page.Items))
	for _, m := range page.Items {
		if m.IID > 0 {
			out = append(out, m.change(a))
		}
	}
	return out, nil
}

// ChangeFiles lists the paths a merge request touches (both sides of a
// rename). Over maxFiles it lists none and says TooMany, so routing takes
// the change as touching everything.
func (a *Adapter) ChangeFiles(ctx context.Context, repoID string, number int) (codehost.Files, error) {
	p, ok := mrPath(repoID, number, "/diffs"+query("per_page", pageSize))
	if !ok {
		return codehost.Files{}, codehost.ErrNotFound
	}
	type diff struct {
		OldPath string `json:"old_path"`
		NewPath string `json:"new_path"`
	}
	page, err := list[diff](ctx, a, p)
	if err != nil {
		return codehost.Files{}, err
	}
	if page.More {
		return codehost.Files{TooMany: true}, nil
	}
	seen := map[string]bool{}
	var paths []string
	for _, d := range page.Items {
		for _, f := range []string{d.NewPath, d.OldPath} {
			if f != "" && !seen[f] {
				seen[f] = true
				paths = append(paths, f)
			}
		}
	}
	return codehost.Files{Paths: paths}, nil
}

type pipeline struct {
	ID        int64     `json:"id"`
	IID       int64     `json:"iid"`
	SHA       string    `json:"sha"`
	Ref       string    `json:"ref"`
	Status    string    `json:"status"`
	Source    string    `json:"source"`
	Name      string    `json:"name"` // the pipeline's own name (workflow:name); empty when it has none
	WebURL    string    `json:"web_url"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// runStatus maps a pipeline's status. One it doesn't know, or one that
// waits for a person ("manual"), never reads as passed: unknown is a
// finished, failed run.
func runStatus(s string) (codehost.RunStatus, codehost.RunResult) {
	switch s {
	case "created", "waiting_for_resource", "preparing", "pending", "scheduled", "manual":
		return codehost.RunQueued, ""
	case "running", "canceling":
		return codehost.RunRunning, ""
	case "success":
		return codehost.RunFinished, codehost.RunPassed
	case "canceled", "skipped":
		return codehost.RunFinished, codehost.RunCancelled
	}
	return codehost.RunFinished, codehost.RunFailed
}

// run turns a pipeline into a Run. Every pipeline of a project shares one
// name, so a pass ends the red stretch the failure before it began: names
// tell workflows apart, not runs.
func (p pipeline) run(a *Adapter) codehost.Run {
	status, result := runStatus(p.Status)
	r := codehost.Run{
		ID: strconv.FormatInt(p.ID, 10), Name: "Pipeline",
		SHA: p.SHA, Branch: p.Ref, Status: status, Result: result,
		Started: p.CreatedAt, Created: p.CreatedAt, Kind: codehost.KindCI, Event: p.Source, Attempt: 1, Updated: p.UpdatedAt,
	}
	if p.Name != "" {
		r.Name = p.Name
	}
	if status == codehost.RunFinished {
		r.Finished = p.UpdatedAt
	}
	if strings.HasPrefix(p.WebURL, a.base+"/") {
		r.WebURL = p.WebURL
	}
	return r
}

// BranchRuns lists the newest pipelines on a branch, newest first, at
// most n (and at most 100).
func (a *Adapter) BranchRuns(ctx context.Context, repoID, branch string, n int) ([]codehost.Run, error) {
	if n > maxRuns {
		n = maxRuns
	}
	p, ok := projectPath(repoID, "/pipelines"+query("ref", branch, "order_by", "id", "sort", "desc", "per_page", strconv.Itoa(max(n, 1))))
	if !ok || branch == "" {
		return nil, codehost.ErrNotFound
	}
	if n <= 0 {
		return nil, nil
	}
	var ps []pipeline
	if err := a.get(ctx, p, &ps); err != nil {
		return nil, fail(err)
	}
	out := make([]codehost.Run, 0, len(ps))
	for _, pl := range ps {
		if pl.ID > 0 && len(out) < n {
			out = append(out, pl.run(a))
		}
	}
	return out, nil
}

// QueuedRuns counts the pipelines waiting to start (up to the most one
// list reads).
func (a *Adapter) QueuedRuns(ctx context.Context, repoID string) (int, error) {
	total := 0
	for _, st := range queuedStatuses {
		p, ok := projectPath(repoID, "/pipelines"+query("status", st, "per_page", pageSize))
		if !ok {
			return 0, codehost.ErrNotFound
		}
		page, err := list[pipeline](ctx, a, p)
		if err != nil {
			return 0, err
		}
		total += len(page.Items)
	}
	return total, nil
}

// ChangeForCommit finds the merge request a commit belongs to: an open
// one whose head is that commit first, then any whose head it is or whose
// merge made it, then an open one, then the first GitLab names. ErrNotFound
// when none.
func (a *Adapter) ChangeForCommit(ctx context.Context, repoID, sha string) (codehost.Change, error) {
	if !hexSHA.MatchString(sha) {
		return codehost.Change{}, codehost.ErrNotFound
	}
	p, ok := projectPath(repoID, "/repository/commits/"+sha+"/merge_requests"+query("per_page", pageSize))
	if !ok {
		return codehost.Change{}, codehost.ErrNotFound
	}
	page, err := list[mergeRequest](ctx, a, p)
	if err != nil {
		return codehost.Change{}, err
	}
	best, bestScore := -1, -1
	for i, m := range page.Items {
		if m.IID <= 0 {
			continue
		}
		score := 0
		if m.State == "opened" {
			score++
		}
		if m.SHA != "" && strings.EqualFold(m.SHA, sha) || strings.EqualFold(m.mergeSHA(), sha) {
			score += 2
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return codehost.Change{}, codehost.ErrNotFound
	}
	return page.Items[best].change(a), nil
}

// Reviews reads who approved a merge request. GitLab says when each
// approved, not which commit: it was the newest one it had by then. Without a
// time, or a version that old, a Review has no SHA and counts for no head: an
// approval is never taken for a commit it may not be about.
func (a *Adapter) Reviews(ctx context.Context, repoID string, number int) ([]codehost.Review, error) {
	p, ok := mrPath(repoID, number, "/approvals")
	if !ok {
		return nil, codehost.ErrNotFound
	}
	var ap struct {
		ApprovedBy []struct {
			User mrUser    `json:"user"`
			At   time.Time `json:"approved_at"`
		} `json:"approved_by"`
	}
	if err := a.get(ctx, p, &ap); err != nil {
		return nil, fail(err)
	}
	if len(ap.ApprovedBy) == 0 {
		return nil, nil
	}
	headAt, err := a.heads(ctx, repoID, number)
	if err != nil {
		return nil, err
	}
	var out []codehost.Review
	for _, r := range ap.ApprovedBy {
		if r.User.ID > 0 {
			out = append(out, codehost.Review{AccountID: strconv.FormatInt(r.User.ID, 10), Login: r.User.Username, Verdict: codehost.Approve, SHA: headAt(r.At), At: r.At})
		}
	}
	return out, nil
}

// heads reads the versions of a merge request, one for each push, and gives
// which commit was its newest at a time: "" when that can't be told.
func (a *Adapter) heads(ctx context.Context, repoID string, number int) (func(at time.Time) string, error) {
	p, _ := mrPath(repoID, number, "/versions"+query("per_page", pageSize))
	page, err := list[struct {
		Head string    `json:"head_commit_sha"`
		At   time.Time `json:"created_at"`
	}](ctx, a, p)
	if err != nil {
		return nil, err
	}
	return func(at time.Time) string {
		sha, since := "", time.Time{}
		for _, v := range page.Items { // when there are more than are read, those are the oldest
			if !at.IsZero() && !v.At.IsZero() && !v.At.After(at) && v.At.After(since) {
				sha, since = v.Head, v.At
			}
		}
		return sha
	}, nil
}

var errTooManyNotes = errors.New("this merge request has more comments than Mergepace reads, so it can't see the newest ones")

type note struct {
	Body      string    `json:"body"`
	System    bool      `json:"system"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Author    mrUser    `json:"author"`
}

// notes reads everything written on a merge request, by people and by GitLab
// ("added 1 commit"), oldest first.
func (a *Adapter) notes(ctx context.Context, repoID string, number int) ([]note, error) {
	p, ok := mrPath(repoID, number, "/notes"+query("sort", "asc", "order_by", "created_at", "per_page", pageSize))
	if !ok {
		return nil, codehost.ErrNotFound
	}
	page, err := list[note](ctx, a, p)
	if err != nil {
		return nil, err
	}
	if page.More {
		return nil, errTooManyNotes
	}
	return page.Items, nil
}

// Notes reads a merge request's comments, oldest first. GitLab's own
// system notes are left out. A body is outside text.
func (a *Adapter) Notes(ctx context.Context, repoID string, number int) ([]codehost.Note, error) {
	notes, err := a.notes(ctx, repoID, number)
	if err != nil {
		return nil, err
	}
	var out []codehost.Note
	for _, n := range notes {
		if !n.System && n.Author.ID > 0 {
			out = append(out, codehost.Note{AccountID: strconv.FormatInt(n.Author.ID, 10), Login: n.Author.Username, Body: n.Body, At: n.CreatedAt,
				Unedited: !n.CreatedAt.IsZero() && n.UpdatedAt.Equal(n.CreatedAt)})
		}
	}
	return out, nil
}
