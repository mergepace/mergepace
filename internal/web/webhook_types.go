package web

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
)

// kickAfter runs the dispatcher for repo after wait: when the burst of
// changes a delivery started settles (route.Router.Changed), and has the
// open pages look again. In requests mode the follow-up is saved, due after
// wait (addHookWork).
func (s *Server) kickAfter(ctx context.Context, repo string, wait time.Duration) {
	if wait <= 0 {
		s.Launch.kickIfLaunchers(repo)
		return
	}
	s.addHookWork(ctx, hookWork{Repo: repo, Key: "kick|" + strings.ToLower(repo), Kind: "kick", Facts: &kickFacts{}, Wait: wait})
}

// kickFacts is a dispatcher follow-up (kickAfter): it reads nothing but
// its repository.
type kickFacts struct{}

// run also has the pages read again: what they read within the burst was
// made on the router's last view, and nothing else tells them that the burst
// has settled. With someone looking, the fresh view is read first (the same
// read as the dispatcher's, when it runs), so the pages' next read has it.
func (*kickFacts) run(ctx context.Context, s *Server, repo string) {
	s.Launch.kickIfLaunchers(repo)
	if s.Router != nil && s.changes.has(repo) {
		if _, err := s.Router.OpenPulls(route.Dispatch(ctx), repo); err != nil {
			s.Log.Info("webhook: the open pages show the last view a little longer", "repo", repo, "err", err)
		}
	}
	pagesStale(s, repo)
}

// taskListLag is how long after an issue's delivery the task list is read
// again for the open pages: the git host's list can lag a few seconds
// behind its own events, and a list read too early is trusted for a while.
const taskListLag = 5 * time.Second

// tasksAfter has repo's task list and Today's cards read again once the git
// host's list has caught up, the open pages told (#677) and the dispatcher
// run (#1685). A burst of deliveries makes few reads: the cards wait
// liveCoalesce between two, and the dispatcher's kicks close together are
// one run (dispatch.Runner.Kick).
func tasksAfter(ctx context.Context, s *Server, repo string) {
	s.addHookWork(ctx, hookWork{Repo: repo, Key: "tasks|" + strings.ToLower(repo), Kind: "tasks", Facts: &tasksFacts{}, Wait: taskListLag})
}

// tasksFacts is that follow-up: it reads nothing but its repository.
type tasksFacts struct{}

// run drops the cached task list, then runs the dispatcher for repo when it
// has launchers (#1685): an issues delivery kicks nothing itself
// (kicksDispatcher), since a run at the delivery could read a list that
// doesn't show the task yet. A task another event's run already started
// counts as working there, so no second agent starts for it.
func (*tasksFacts) run(_ context.Context, s *Server, repo string) {
	if s.Router == nil {
		return
	}
	s.Router.Changed(repo, route.Change{Tasks: true})
	s.Launch.kickIfLaunchers(repo)
	cardsAgain(s, s.changes.notify, repo)
}

// changesTasks reports whether an issues delivery can change the task lists
// pages show, with label the task label: the issue has it, or it was just
// set or removed, or the issue closed, opened again or went away (a task
// may wait for it).
func changesTasks(p *webhookPayload, label string) bool {
	is := func(l webhookLabel) bool { return strings.EqualFold(l.Name, label) }
	switch p.Action {
	case "closed", "reopened", "deleted", "transferred":
		return true
	}
	return p.Label != nil && is(*p.Label) || p.Issue != nil && slices.ContainsFunc(p.Issue.Labels, is)
}

// afterFunc is time.AfterFunc; tests swap it to run the follow-up at once.
var afterFunc = func(d time.Duration, f func()) { time.AfterFunc(d, f) }

// createsContent says whether event and action report a content-creating
// request: those count against GitHub's secondary limits on content
// creation, per account (AccountWritesHeld).
func createsContent(event, action string) bool {
	switch event {
	case "pull_request", "issues":
		return action == "opened"
	case "issue_comment", "pull_request_review_comment", "commit_comment":
		return action == "created"
	case "pull_request_review":
		return action == "submitted"
	}
	return false
}

// countedMax bounds the delivery IDs kept to count each delivery once: an
// hour of content-creating deliveries at GitHub's limits on new content
// for many accounts, a few hundred kilobytes.
const countedMax = 4096

// deliveries is the IDs of the webhook deliveries counted toward their
// accounts' writes, so a redelivery (by hand, or GitHub's own retry)
// isn't counted again. At most countedMax: the oldest goes first.
type deliveries struct {
	mu    sync.Mutex
	seen  map[string]bool
	order []string // a ring of the IDs in seen, oldest at next
	next  int
}

// first reports whether id wasn't counted yet, and notes it. A delivery
// without an ID counts each time.
func (d *deliveries) first(id string) bool {
	if id == "" {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seen[id] {
		return false
	}
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	if len(d.order) < countedMax {
		d.order = append(d.order, id)
	} else {
		delete(d.seen, d.order[d.next])
		d.order[d.next] = id
		d.next = (d.next + 1) % countedMax
	}
	d.seen[id] = true
	return true
}

// kicksDispatcher reports whether a delivery changes what the dispatcher
// sees (docs/design/launch/README.md: it "runs on every relevant event"): a
// pull request opened, reopened, made ready, pushed to or closed (merged or
// not), a review submitted, a check suite or workflow run completed, or a
// push to the default branch. A check run completed doesn't kick on its own:
// it comes once per CI job, and the suite and run completions cover it.
// An issues delivery about a task runs it a little later, once the task
// list was read again (tasksAfter).
func kicksDispatcher(event, action, ref, defaultBranch string) bool {
	switch event {
	case "pull_request":
		return action == "opened" || action == "synchronize" || action == "closed" ||
			action == "reopened" || action == "ready_for_review"
	case "pull_request_review":
		return action == "submitted"
	case "check_suite", "workflow_run":
		return action == "completed"
	case "push":
		return defaultBranch != "" && ref == "refs/heads/"+defaultBranch
	}
	return false
}

// closingRefs is the "#12" refs of text's closing refs (route.ClosingRefs:
// "Fixes #12", "closes: #3", "Done #7"): the issues the pull request says
// it closes. References to other repositories ("acme/app#4") are skipped.
func closingRefs(text string) []string {
	var out []string
	for _, ref := range route.ClosingRefs(text) {
		if strings.HasPrefix(ref, "#") {
			out = append(out, ref)
		}
	}
	return out
}

type repoRef struct {
	FullName string `json:"full_name"`
	// ID is the repository's ID: as the delivery says it, used only to
	// drop kept IDs (forgetRepoIDs); once confirmed (hookConfirmed), as
	// the code host read it.
	ID int64 `json:"id"`
}

// webhookIssue is the issue in a webhook payload.
type webhookIssue struct {
	Number      int       `json:"number"`
	State       string    `json:"state"`        // "open" or "closed"
	PullRequest *struct{} `json:"pull_request"` // set when the issue is a pull request
	StateReason string    `json:"state_reason"` // "completed", "not_planned"…
	// Body is read only for its "Caused by: #N" numbers and hashed for
	// the text a person approved (taskedits.go), and never kept.
	Body   string         `json:"body"`
	Labels []webhookLabel `json:"labels"`
	// UpdatedAt is when the issue last changed: a state-changing delivery
	// acts only while it is recent (#1648).
	UpdatedAt json.RawMessage `json:"updated_at"`
	// AuthorAssociation is how GitHub says the issue's author is tied to
	// the repository ("OWNER", "COLLABORATOR", "NONE"…): what tells an
	// outside issue for triage (outsideAuthor).
	AuthorAssociation string `json:"author_association"`
}

// freedOnHost reports whether an issues delivery takes away what made a
// task held on the git host (route: an assignee, or one of agents.labels)
// from an open issue that still carries the task label: unassigned, or
// unlabeled with one of cfg's agents labels. Whether someone else still
// has it is up to the next read.
func freedOnHost(p *webhookPayload, cfg config.Config) bool {
	is := p.Issue
	if is == nil || is.State != "open" {
		return false
	}
	same := func(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }
	switch {
	case p.Action == "unassigned":
	case p.Action == "unlabeled" && p.Label != nil:
		if !slices.ContainsFunc(cfg.Agents.Labels, func(l string) bool { return same(l, p.Label.Name) }) {
			return false
		}
	default:
		return false
	}
	return slices.ContainsFunc(is.Labels, func(l webhookLabel) bool { return same(l.Name, cfg.Tasks.Label) })
}

// webhookLabel is the label an issues labeled / unlabeled event is about.
type webhookLabel struct {
	Name string `json:"name"`
}

// checkEvent is the part of check_run, check_suite and workflow_run events
// the merge rules check needs.
type checkEvent struct {
	ID         int64  `json:"id"`
	HeadSHA    string `json:"head_sha"`
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
	// HeadBranch, Event and CreatedAt are set on workflow runs: the branch
	// and what started the run ("push", "pull_request"…).
	HeadBranch string    `json:"head_branch"`
	Event      string    `json:"event"`
	CreatedAt  time.Time `json:"created_at"`
	// StartedAt is set on check runs: it orders re-runs of one check.
	StartedAt  time.Time `json:"started_at"`
	RunAttempt int       `json:"run_attempt"`
	// RunStartedAt and UpdatedAt are set on workflow runs: when this
	// attempt started and when it last changed (it ended, once completed).
	RunStartedAt time.Time `json:"run_started_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	App          *struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
	} `json:"app"`
	// CheckSuite is set on check runs: the suite they belong to (its
	// branch, commit and pull requests).
	CheckSuite   *checkEvent `json:"check_suite"`
	PullRequests []struct {
		Number int `json:"number"`
		// URL and Base.Repo.URL are set by the git host: a pull request
		// listed on a run may belong to another repository (a fork's). The
		// host sends only id, url and name for base.repo, no full_name.
		URL  string `json:"url"`
		Base struct {
			Repo struct {
				URL string `json:"url"`
			} `json:"repo"`
		} `json:"base"`
		// Head is the pull request's branch: a pull request from the
		// default branch (main into release) lists main's own commits.
		Head struct {
			Ref  string `json:"ref"`
			Repo struct {
				URL string `json:"url"`
			} `json:"repo"`
		} `json:"head"`
	} `json:"pull_requests"`
	// HeadRepository is set on workflow runs: the repository the run's
	// commit came from (a fork's, for a fork's pull request).
	HeadRepository *struct {
		FullName string `json:"full_name"`
	} `json:"head_repository"`
}

// prNumbers are the numbers of the pull requests a run lists that belong to
// repo. One whose base repository (or, failing that, own URL) names another
// repository is skipped; one that names none is taken as this repository's.
func (c *checkEvent) prNumbers(repo string) []int {
	var nums []int
	for _, p := range c.PullRequests {
		n := repoFromAPIURL(p.Base.Repo.URL)
		if n == "" {
			n = repoFromAPIURL(p.URL)
		}
		if n != "" && !strings.EqualFold(n, repo) {
			continue
		}
		nums = append(nums, p.Number)
	}
	return nums
}

// listsOtherBranch says whether the run lists a pull request whose head
// isn't repo's default branch: its commit is then a pull request's, not
// main's. A pull request from the default branch itself (main into
// release) doesn't count, nor does it when its head can't be told (fail
// closed: it counts).
func (c *checkEvent) listsOtherBranch(repo, defaultBranch string) bool {
	for _, p := range c.PullRequests {
		if p.Head.Ref != defaultBranch {
			return true
		}
		if n := repoFromAPIURL(p.Head.Repo.URL); n != "" && !strings.EqualFold(n, repo) {
			return true // a fork's branch called main
		}
	}
	return false
}

// repoFromAPIURL is the owner/name in a git host API URL such as
// https://api.github.com/repos/<owner>/<name> or
// https://host/api/v3/repos/<owner>/<name>/pulls/<n>, or "" if it has none.
func repoFromAPIURL(u string) string {
	// Work from the end of the path, so a host path that holds "/repos/" or a
	// repository called "repos" or "pulls" is not misread.
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	segs := strings.Split(strings.Trim(u, "/"), "/")
	n := len(segs)
	// .../repos/<owner>/<name>/pulls/<n>
	if n >= 6 && segs[n-2] == "pulls" && segs[n-5] == "repos" {
		return pair(segs[n-4], segs[n-3])
	}
	// .../repos/<owner>/<name>
	if n >= 4 && segs[n-3] == "repos" {
		return pair(segs[n-2], segs[n-1])
	}
	return ""
}

func pair(owner, name string) string {
	if owner == "" || name == "" {
		return ""
	}
	return owner + "/" + name
}

// repoChanges is a repository renamed or transferred delivery's
// "changes": its name, or its owner, before.
type repoChanges struct {
	// Body is set on an issues edited delivery that changed the text: what
	// it said before.
	Body *struct {
		From string `json:"from"`
	} `json:"body"`
	Repository *struct {
		Name *struct {
			From string `json:"from"`
		} `json:"name"`
	} `json:"repository"`
	// Login is, on organization renamed, its login before.
	Login *struct {
		From string `json:"from"`
	} `json:"login"`
	Owner *struct {
		From *struct {
			User *struct {
				Login string `json:"login"`
				ID    int64  `json:"id"`
			} `json:"user"`
			Organization *struct {
				Login string `json:"login"`
				ID    int64  `json:"id"`
			} `json:"organization"`
		} `json:"from"`
	} `json:"owner"`
}

// oldName is what repo was called before the rename or transfer c
// describes, or "" when c doesn't say.
func (c *repoChanges) oldName(repo *webhookRepo) string {
	if c == nil || repo == nil {
		return ""
	}
	owner, name, ok := strings.Cut(repo.FullName, "/")
	if !ok {
		return ""
	}
	if c.Repository != nil && c.Repository.Name != nil && c.Repository.Name.From != "" {
		name = c.Repository.Name.From
	}
	if c.Owner != nil && c.Owner.From != nil {
		switch {
		case c.Owner.From.Organization != nil && c.Owner.From.Organization.Login != "":
			owner = c.Owner.From.Organization.Login
		case c.Owner.From.User != nil && c.Owner.From.User.Login != "":
			owner = c.Owner.From.User.Login
		}
	}
	old := owner + "/" + name
	if !validRepo(old) || strings.EqualFold(old, repo.FullName) {
		return ""
	}
	return old
}

// oldOwnerID is the account ID of the owner a transfer c describes moved
// the repository from, or "" when c doesn't say.
func (c *repoChanges) oldOwnerID() string {
	if c == nil || c.Owner == nil || c.Owner.From == nil {
		return ""
	}
	var id int64
	switch {
	case c.Owner.From.Organization != nil:
		id = c.Owner.From.Organization.ID
	case c.Owner.From.User != nil:
		id = c.Owner.From.User.ID
	}
	if id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

// webhookRepo is a delivery's repository.
type webhookRepo struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	// PushedAt is, on push events, when the push was made (Unix seconds);
	// other events send a time in words, which pushTime ignores.
	PushedAt json.RawMessage `json:"pushed_at"`
	// Private is whether the repository is private, as the delivery says
	// it (nil: it doesn't). Saved for what pages say only (#1756).
	Private *bool `json:"private"`
	// Owner is the account the repository belongs to (#2052).
	Owner *struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
		Type  string `json:"type"` // Organization or User
	} `json:"owner"`
}

// repoOwnerID is the account ID of r's owner as the delivery names it, or
// 0 when it names none or an owner whose login isn't the first part of
// r's name.
func repoOwnerID(r *webhookRepo) int64 {
	if r == nil || r.Owner == nil || r.Owner.ID <= 0 {
		return 0
	}
	if owner, _, _ := strings.Cut(r.FullName, "/"); owner == "" || !strings.EqualFold(owner, r.Owner.Login) {
		return 0
	}
	return r.Owner.ID
}

// noteBranchPush saves a push to a branch other than the default one
// (BranchPushes, #4220), or forgets a deleted branch, so a task's
// suggested branch that a run left behind is passed over (taskBranch).
// The time is the push's own (pushTime), so a delivery sent again later
// doesn't make an old push look new. Not saved, the branch is
// suggested as is and the agent's role text covers a refused push.
func (s *Server) noteBranchPush(ctx context.Context, repo string, p *webhookPayload) {
	branch, ok := strings.CutPrefix(p.Ref, "refs/heads/")
	if s.BranchPushes == nil || !ok || branch == "" || p.Repository == nil || branch == p.Repository.DefaultBranch {
		return
	}
	var err error
	if p.Deleted {
		err = s.BranchPushes.DropBranchPush(ctx, repo, branch)
	} else {
		err = s.BranchPushes.SaveBranchPush(ctx, repo, branch, pushTime(p.Repository, s.Now()))
	}
	if err != nil {
		s.Log.Warn("webhook: couldn't save a branch push", "repo", repo, "err", err)
	}
	if !p.Deleted {
		s.noteSavedStop(ctx, repo, branch, p)
	}
}

// pushTime is when a push was made: the payload's pushed_at when it says
// (never later than now), else now. A push delivered late or again then
// counts as old, so it can't set the tree cache's head back.
func pushTime(r *webhookRepo, now time.Time) time.Time {
	if r == nil {
		return now
	}
	var secs int64
	if err := json.Unmarshal(r.PushedAt, &secs); err != nil || secs <= 0 {
		return now
	}
	if at := time.Unix(secs, 0); at.Before(now) {
		return at
	}
	return now
}

// deliveryRepo is the repository a delivery's body names, or "" (none,
// or the body isn't JSON).
func deliveryRepo(body []byte) string {
	var p struct {
		Repository *webhookRepo `json:"repository"`
	}
	if json.Unmarshal(body, &p) != nil {
		return ""
	}
	return repoName(p.Repository)
}

func repoName(r *webhookRepo) string {
	if r == nil {
		return ""
	}
	return r.FullName
}

func prNumber(pr *webhookPR) int {
	if pr == nil || pr.State == "closed" {
		return 0
	}
	return pr.Number
}

// webhookPR is the pull request in a webhook payload.
type webhookPR struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Title  string `json:"title"`
	User   struct {
		Login string `json:"login"`
	} `json:"user"`
	Body   string `json:"body"`
	Merged bool   `json:"merged"`
	// UpdatedAt is when it last changed: when a label was put on or taken
	// off, on that delivery (noteLandLabel).
	UpdatedAt json.RawMessage `json:"updated_at"`
	// ClosedAt is when it was closed: a closed delivery acts only while it
	// is recent (#1648).
	ClosedAt json.RawMessage `json:"closed_at"`
	// MergeCommitSHA is the commit the merge made (a merged one's).
	MergeCommitSHA string `json:"merge_commit_sha"`
	// MergedBy is who merged it (a closed and merged pull request).
	MergedBy *struct {
		Login string `json:"login"`
	} `json:"merged_by"`
	// Size numbers; nil when the payload lacks them.
	Additions    *int `json:"additions"`
	Deletions    *int `json:"deletions"`
	ChangedFiles *int `json:"changed_files"`
	Commits      *int `json:"commits"`
	Head         struct {
		Ref  string       `json:"ref"`
		SHA  string       `json:"sha"`
		Repo *github.Repo `json:"repo"` // nil when a fork was deleted
	} `json:"head"`
	Base struct {
		Ref  string       `json:"ref"`
		Repo *github.Repo `json:"repo"`
	} `json:"base"`
}

// webhookReview is the review in a pull_request_review payload. Its text
// (Body) and address (HTMLURL) are outside text, kept on its event only to
// show (#1948): no rule or decision reads them.
type webhookReview struct {
	State    string `json:"state"` // "approved", "changes_requested", "commented", "dismissed"
	CommitID string `json:"commit_id"`
	Body     string `json:"body"`
	HTMLURL  string `json:"html_url"`
	User     struct {
		Login string `json:"login"`
	} `json:"user"`
}
