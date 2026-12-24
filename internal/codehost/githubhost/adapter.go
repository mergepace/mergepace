package githubhost

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
)

// API is what the adapter reads and writes through (*github.Client). The
// client itself is unchanged: the adapter only wraps it (no behaviour
// change, docs/design/hosts build step 1).
type API interface {
	GetRepo(ctx context.Context, owner, name string) (github.Repo, error)
	OpenPulls(ctx context.Context, owner, name string) ([]github.PullRequest, error)
	PullFileList(ctx context.Context, owner, name string, number int) ([]string, int, error)
	GetPull(ctx context.Context, owner, name string, number int) (github.PullDetail, error)
	BranchRuns(ctx context.Context, owner, name, branch string, n int) ([]github.Run, error)
	PullsActiveSince(ctx context.Context, owner, name string, since time.Time) ([]github.PullRequest, error)
	RunsBetween(ctx context.Context, owner, name string, from, to time.Time) ([]github.Run, error)
	QueuedRuns(ctx context.Context, owner, name string) (int, error)
	PullsForCommit(ctx context.Context, owner, name, sha string) ([]int, error)
	Permission(ctx context.Context, owner, name, login string) (string, int64, error)
	PullReviews(ctx context.Context, owner, name string, number int) ([]github.Review, error)
	PullComments(ctx context.Context, owner, name string, number int) ([]github.Comment, error)
	MergePull(ctx context.Context, owner, name string, number int, sha, method string) error
	RevertPullRequest(ctx context.Context, owner, name string, number int, title, body string) (github.PullRequest, error)
	PutCheckRun(ctx context.Context, owner, name string, appID int64, run github.CheckRun) (oldStatus, oldConclusion string, err error)
	CreateCheckRun(ctx context.Context, owner, name string, run github.CheckRun) error
	CommitParents(ctx context.Context, owner, name, sha string) ([]string, error)
	CompareCommits(ctx context.Context, owner, name, base, head string) (github.Compare, error)
	CreateBranch(ctx context.Context, owner, name, branch, sha string) error
	MergeIntoBranch(ctx context.Context, owner, name, branch, head, message string) (string, error)
	CommitTree(ctx context.Context, owner, name, sha string) (string, error)
	DeleteBranch(ctx context.Context, owner, name, branch string) error
}

var _ API = (*github.Client)(nil)

// maxFiles is the most files GitHub lists for one pull request; a change
// that says it has more is "too many to list".
const maxFiles = 3000

// maxKnown bounds the ID → path memory.
const maxKnown = 10000

// Adapter is GitHub as a codehost.Host. Make one with NewAdapter.
type Adapter struct {
	api    API
	id     string
	base   string
	method string
	appID  int64 // the GitHub App that posts the check run; 0 for none set

	mu    sync.Mutex
	paths map[string]string // stable repository ID → "owner/name" as last read
}

var (
	_ codehost.Host          = (*Adapter)(nil)
	_ codehost.Windowed      = (*Adapter)(nil)
	_ codehost.PathLister    = (*Adapter)(nil)
	_ codehost.Reverter      = (*Adapter)(nil)
	_ codehost.CheckReporter = (*Adapter)(nil)
	_ codehost.CheckPrevious = (*Adapter)(nil)
	_ codehost.HeadMover     = (*Adapter)(nil)
)

// CheckName is the name of the merge check run, the one repositories require.
const CheckName = "Mergepace merge rules"

// maxSummary is the most characters GitHub keeps in a check run's summary.
const maxSummary = 65535

// WithApp sets the ID of the GitHub App that posts the check run, so a
// later report updates that App's check and no one else's. It returns a.
func (a *Adapter) WithApp(appID int64) *Adapter {
	a.appID = appID
	return a
}

// NewAdapter wraps api. id is the host's config ID, base its web address
// ("" for github.com), method the merge method Mergepace uses ("merge",
// "squash" or "rebase"; "" for "squash").
func NewAdapter(api API, id, base, method string) *Adapter {
	if base == "" {
		base = "https://github.com"
	}
	if method == "" {
		method = "squash"
	}
	return &Adapter{api: api, id: id, base: strings.TrimRight(base, "/"), method: method, paths: map[string]string{}}
}

// Name is the registered name.
func (*Adapter) Name() string { return "github" }

// Spec describes the adapter.
func (*Adapter) Spec() integration.Spec { return Host{}.Spec() }

// Info is GitHub's configuration and words.
func (a *Adapter) Info() codehost.Info {
	return codehost.Info{
		ID: a.id, Kind: "github", BaseURL: a.base, Title: "GitHub",
		BillingHint: "on GitHub-hosted runners check Settings → Billing (payments and the spending limit)",
		Nouns:       codehost.Nouns{Change: "pull request", ChangeShort: "PR", ChangePrefix: "#", Organization: "organization", CI: "tests"},
	}
}

// Caps are what GitHub can do.
func (*Adapter) Caps() codehost.Caps {
	return codehost.Caps{
		codehost.CapEvents: true, codehost.CapApprovals: true, codehost.CapMerge: true,
		codehost.CapCheck: true, codehost.CapRequire: true, codehost.CapWrite: true,
		codehost.CapStart: true, codehost.CapCIToken: true, codehost.CapNewFile: true,
		codehost.CapTrain: true,
	}
}

// split turns "owner/name" into its parts; false for anything else.
func split(path string) (owner, name string, ok bool) {
	owner, name, ok = strings.Cut(path, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	return owner, name, true
}

// known returns the path last read for a stable repository ID.
func (a *Adapter) known(id string) (owner, name string, err error) {
	a.mu.Lock()
	p, ok := a.paths[id]
	a.mu.Unlock()
	if !ok {
		return "", "", codehost.ErrNotFound
	}
	owner, name, _ = split(p)
	return owner, name, nil
}

func (a *Adapter) remember(id, path string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.paths[id]; !ok && len(a.paths) >= maxKnown {
		for k := range a.paths { // evict one at random: it is read again when needed
			delete(a.paths, k)
			break
		}
	}
	a.paths[id] = path // a renamed repository keeps its ID: the newest path wins
}

// fail maps GitHub's answers a caller must tell apart; everything else
// passes through. A repository it can't read looks the same as one that
// isn't there: a 404, or a 403 saying the connection isn't allowed in. Any
// other 403 (single sign-on, an address allow list) is a codehost.RefusedError
// with GitHub's message, so people are told what to ask for.
func fail(err error) error {
	var ge *github.Error
	if !errors.As(err, &ge) {
		return err
	}
	switch ge.Status {
	case http.StatusNotFound:
		return codehost.ErrNotFound
	case http.StatusForbidden:
		msg := ge.Message()
		if msg == "" {
			msg = "it gave no reason"
		}
		if strings.Contains(strings.ToLower(msg), "not accessible by integration") {
			return codehost.ErrNotFound
		}
		return &codehost.RefusedError{Message: msg}
	}
	return err
}

// Repo reads a repository by "owner/name".
func (a *Adapter) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	owner, name, ok := split(path)
	if !ok {
		return codehost.Repo{}, codehost.ErrNotFound
	}
	r, err := a.api.GetRepo(ctx, owner, name)
	if err != nil {
		return codehost.Repo{}, fail(err)
	}
	if r.ID == 0 {
		return codehost.Repo{}, codehost.ErrNotFound
	}
	id := strconv.FormatInt(r.ID, 10)
	full := r.FullName
	if full == "" {
		full = path
	}
	a.remember(id, full)
	vis := codehost.Public
	if r.Private {
		vis = codehost.Private
	}
	return codehost.Repo{
		ID: id, OwnerID: strconv.FormatInt(r.Owner.ID, 10), Path: full,
		DefaultBranch: r.DefaultBranch, Visibility: vis, WebURL: a.base + "/" + full,
	}, nil
}

// Owner reads an owner by login from a repository it has read; GitHub's
// owners are known through their repositories here.
func (a *Adapter) Owner(ctx context.Context, path string) (codehost.Owner, error) {
	a.mu.Lock()
	var full string
	for _, p := range a.paths {
		if o, _, _ := strings.Cut(p, "/"); strings.EqualFold(o, path) {
			full = p
			break
		}
	}
	a.mu.Unlock()
	if full == "" {
		return codehost.Owner{}, codehost.ErrNotFound
	}
	owner, name, _ := split(full)
	r, err := a.api.GetRepo(ctx, owner, name)
	if err != nil {
		return codehost.Owner{}, fail(err)
	}
	kind := codehost.OwnerPerson
	if r.Owner.Kind() == github.OwnerOrganization {
		kind = codehost.OwnerGroup
	}
	return codehost.Owner{ID: strconv.FormatInt(r.Owner.ID, 10), Path: r.Owner.Login, Kind: kind}, nil
}

func (a *Adapter) change(p github.PullRequest) codehost.Change {
	c := ChangeOf(p)
	if p.Base.Repo != nil {
		c.WebURL = a.base + "/" + p.Base.Repo.FullName + "/pull/" + strconv.Itoa(p.Number)
	}
	return c
}

// ChangeOf converts a pull request to a codehost.Change, with no web link
// (that needs the host's address: Adapter.change adds it). Callers that
// still hold a pull request use it to call code that takes a Change.
func ChangeOf(p github.PullRequest) codehost.Change {
	st := codehost.ChangeOpen
	switch {
	case p.MergedAt != nil:
		st = codehost.ChangeMerged
	case p.State == "closed":
		st = codehost.ChangeClosed
	}
	c := codehost.Change{
		Number: p.Number, Ref: "#" + strconv.Itoa(p.Number), Title: p.Title,
		Head: p.Head.Ref, HeadSHA: p.Head.SHA, Draft: p.Draft, State: st,
		AuthorID: p.User.Login, AuthorLogin: p.User.Login, AuthorIsBot: !p.AuthorIsPerson(),
		FromFork: p.FromFork(), Created: p.CreatedAt, Updated: p.UpdatedAt,
	}
	if p.ClosedAt != nil {
		c.Closed = *p.ClosedAt
	}
	if p.MergedAt != nil {
		c.Merged = *p.MergedAt
		// For an open pull request GitHub gives a trial merge commit: not
		// a commit on the base branch, so it is kept only once merged.
		c.MergeSHA = p.MergeCommitSHA
	}
	for _, l := range p.Labels {
		c.Labels = append(c.Labels, l.Name)
	}
	return c
}

// OpenChanges lists the open pull requests.
func (a *Adapter) OpenChanges(ctx context.Context, repoID string) ([]codehost.Change, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return nil, err
	}
	ps, err := a.api.OpenPulls(ctx, owner, name)
	if err != nil {
		return nil, fail(err)
	}
	out := make([]codehost.Change, 0, len(ps))
	for _, p := range ps {
		c := a.change(p)
		if c.WebURL == "" {
			c.WebURL = a.base + "/" + owner + "/" + name + "/pull/" + strconv.Itoa(p.Number)
		}
		out = append(out, c)
	}
	return out, nil
}

// ChangeFiles lists the paths a pull request changes. A pull request with
// more files than GitHub lists, or whose listing came up short, is "too
// many to list": routing then treats it as touching everything.
func (a *Adapter) ChangeFiles(ctx context.Context, repoID string, number int) (codehost.Files, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return codehost.Files{}, err
	}
	files, entries, err := a.api.PullFileList(ctx, owner, name, number)
	if err != nil {
		return codehost.Files{}, fail(err)
	}
	d, err := a.api.GetPull(ctx, owner, name, number)
	if err != nil {
		return codehost.Files{}, fail(err)
	}
	if d.ChangedFiles > maxFiles || entries < d.ChangedFiles {
		return codehost.Files{TooMany: true}, nil
	}
	return codehost.Files{Paths: files}, nil
}

// ChangedPaths lists the paths a pull request changes from the one files read,
// without ChangeFiles' second read of the pull request: history replay reads
// every pull request's files, and the extra read would double its calls.
func (a *Adapter) ChangedPaths(ctx context.Context, repoID string, number int) ([]string, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return nil, err
	}
	files, _, err := a.api.PullFileList(ctx, owner, name, number)
	if err != nil {
		return nil, fail(err)
	}
	return files, nil
}

// BranchRuns lists the newest Actions runs on a branch.
func (a *Adapter) BranchRuns(ctx context.Context, repoID, branch string, n int) ([]codehost.Run, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return nil, err
	}
	rs, err := a.api.BranchRuns(ctx, owner, name, branch, n)
	if err != nil {
		return nil, fail(err)
	}
	out := make([]codehost.Run, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Neutral())
	}
	return out, nil
}

// ChangesBetween lists the pull requests open at some point in [from, to),
// from the one listing replay reads today (no extra reads).
func (a *Adapter) ChangesBetween(ctx context.Context, repoID string, from, to time.Time) ([]codehost.Change, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return nil, err
	}
	ps, err := a.api.PullsActiveSince(ctx, owner, name, from)
	if err != nil {
		return nil, fail(err)
	}
	out := make([]codehost.Change, 0, len(ps))
	for _, p := range ps {
		if !p.CreatedAt.Before(to) || (p.ClosedAt != nil && p.ClosedAt.Before(from)) {
			continue
		}
		c := a.change(p)
		c.Base = p.BaseRef
		if c.WebURL == "" {
			c.WebURL = a.base + "/" + owner + "/" + name + "/pull/" + strconv.Itoa(p.Number)
		}
		out = append(out, c)
	}
	return out, nil
}

// RunsBetween lists the workflow runs created in [from, to), from the same
// reads replay makes today. GitHub lists them for the whole repository, so a
// branch is a filter on what came back, not another read.
func (a *Adapter) RunsBetween(ctx context.Context, repoID, branch string, from, to time.Time) ([]codehost.Run, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return nil, err
	}
	rs, err := a.api.RunsBetween(ctx, owner, name, from, to)
	if err != nil {
		return nil, fail(err)
	}
	out := make([]codehost.Run, 0, len(rs))
	for _, r := range rs {
		if branch == "" || r.HeadBranch == branch {
			out = append(out, r.Neutral())
		}
	}
	return out, nil
}

// QueuedRuns counts the runs waiting to start.
func (a *Adapter) QueuedRuns(ctx context.Context, repoID string) (int, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return 0, err
	}
	n, err := a.api.QueuedRuns(ctx, owner, name)
	return n, fail(err)
}

// ChangeForCommit finds the open pull request whose head is sha.
func (a *Adapter) ChangeForCommit(ctx context.Context, repoID, sha string) (codehost.Change, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return codehost.Change{}, err
	}
	nums, err := a.api.PullsForCommit(ctx, owner, name, sha)
	if err != nil {
		return codehost.Change{}, fail(err)
	}
	if len(nums) == 0 {
		return codehost.Change{}, codehost.ErrNotFound
	}
	changes, err := a.OpenChanges(ctx, repoID)
	if err != nil {
		return codehost.Change{}, err
	}
	for _, c := range changes {
		if c.Number == nums[0] {
			return c, nil
		}
	}
	return codehost.Change{}, codehost.ErrNotFound
}

// Role maps GitHub's permission to a role. An answer it doesn't know, or
// can't read, is no access.
func (a *Adapter) Role(ctx context.Context, repoID, login string) (codehost.Role, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return codehost.RoleNone, nil
	}
	p, _, err := a.api.Permission(ctx, owner, name, login)
	if err != nil {
		return codehost.RoleNone, err
	}
	switch p {
	case "admin":
		return codehost.RoleAdmin, nil
	case "maintain", "write":
		return codehost.RoleMember, nil
	case "triage", "read":
		return codehost.RoleViewer, nil
	}
	return codehost.RoleNone, nil
}

// Reviews lists a pull request's reviews, oldest first.
func (a *Adapter) Reviews(ctx context.Context, repoID string, number int) ([]codehost.Review, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return nil, err
	}
	rs, err := a.api.PullReviews(ctx, owner, name, number)
	if err != nil {
		return nil, fail(err)
	}
	out := make([]codehost.Review, 0, len(rs))
	for _, r := range rs {
		v := codehost.Comment
		switch r.State {
		case "APPROVED":
			v = codehost.Approve
		case "CHANGES_REQUESTED":
			v = codehost.RequestChanges
		}
		out = append(out, codehost.Review{AccountID: accountID(r.User.ID, r.User.Login), Verdict: v, SHA: r.CommitID, At: r.SubmittedAt})
	}
	return out, nil
}

// accountID is the stable account ID, or the login when GitHub didn't send
// one (the account then can't be kept across a rename).
func accountID(id int64, login string) string {
	if id != 0 {
		return strconv.FormatInt(id, 10)
	}
	return login
}

// Notes lists a pull request's conversation comments, oldest first.
func (a *Adapter) Notes(ctx context.Context, repoID string, number int) ([]codehost.Note, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return nil, err
	}
	cs, err := a.api.PullComments(ctx, owner, name, number)
	if err != nil {
		return nil, fail(err)
	}
	out := make([]codehost.Note, 0, len(cs))
	for _, c := range cs {
		at := c.CreatedAt
		if c.UpdatedAt.After(at) {
			at = c.UpdatedAt // an edited note counts from its edit
		}
		out = append(out, codehost.Note{AccountID: accountID(c.User.ID, c.User.Login), Body: c.Body, At: at})
	}
	return out, nil
}

// Merge merges the pull request only while its head is still sha.
func (a *Adapter) Merge(ctx context.Context, repoID string, number int, sha string) error {
	owner, name, err := a.known(repoID)
	if err != nil {
		return err
	}
	err = a.api.MergePull(ctx, owner, name, number, sha, a.method)
	var ge *github.Error
	if errors.As(err, &ge) && ge.Status == http.StatusConflict {
		return codehost.ErrStale
	}
	return fail(err)
}

// RevertChange opens a pull request that reverts merged pull request number,
// through GitHub's own revert.
func (a *Adapter) RevertChange(ctx context.Context, repoID string, number int, title, body string) (codehost.Change, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return codehost.Change{}, err
	}
	p, err := a.api.RevertPullRequest(ctx, owner, name, number, title, body)
	if err != nil {
		return codehost.Change{}, fail(err)
	}
	c := a.change(p)
	c.Base = p.BaseRef
	return c, nil
}

// ReportCheck puts the merge check run on commit sha: one per commit, the
// one this App already made there is updated. An unknown state counts as a
// failure.
func (a *Adapter) ReportCheck(ctx context.Context, repoID, sha string, c codehost.Check) error {
	_, err := a.ReportCheckPrevious(ctx, repoID, sha, c)
	return err
}

// ReportCheckPrevious is ReportCheck that also says what the check on sha
// said before, when it was read (not with Check.Fresh, which writes one new
// run: GitHub shows the newest run of a name).
func (a *Adapter) ReportCheckPrevious(ctx context.Context, repoID, sha string, c codehost.Check) (codehost.CheckState, error) {
	owner, name, err := a.known(repoID)
	if err != nil {
		return "", err
	}
	c = c.Valid()
	run := github.CheckRun{Name: CheckName, HeadSHA: sha, DetailsURL: c.URL}
	switch c.State {
	case codehost.CheckPending:
		run.Status = "in_progress"
	case codehost.CheckPass:
		run.Status, run.Conclusion = "completed", "success"
	case codehost.CheckNeutral:
		run.Status, run.Conclusion = "completed", "neutral"
	default:
		run.Status, run.Conclusion = "completed", "failure"
	}
	run.Output.Title = c.Title
	run.Output.Summary = c.Summary
	if r := []rune(c.Summary); len(r) > maxSummary {
		run.Output.Summary = string(r[:maxSummary])
	}
	if c.Fresh {
		if err := a.api.CreateCheckRun(ctx, owner, name, run); err != nil {
			return "", failCheck(err)
		}
		return "", nil
	}
	oldStatus, oldConclusion, err := a.api.PutCheckRun(ctx, owner, name, a.appID, run)
	if err != nil {
		return "", failCheck(err)
	}
	switch {
	case oldConclusion == "success":
		return codehost.CheckPass, nil
	case oldConclusion == "neutral":
		return codehost.CheckNeutral, nil
	case oldConclusion != "":
		return codehost.CheckFail, nil
	case oldStatus != "":
		return codehost.CheckPending, nil
	}
	return "", nil
}

// failCheck maps a refused check the way the core reads it: a repository that
// isn't there (404) is codehost.ErrNotFound; a 403 that isn't a rate limit
// (the App lacks the Checks permission, "not accessible by integration"
// included) is a codehost.RefusedError, never "not found", so Mergepace stops
// posting there; a rate limit and everything else pass through to be tried
// again.
func failCheck(err error) error {
	var ge *github.Error
	if !errors.As(err, &ge) {
		return err
	}
	switch ge.Status {
	case http.StatusNotFound:
		return codehost.ErrNotFound
	case http.StatusForbidden:
		b := strings.ToLower(ge.Body)
		if strings.Contains(b, "rate limit") || strings.Contains(b, "abuse") || strings.Contains(b, "secondary") {
			return err
		}
		msg := ge.Message()
		if msg == "" {
			msg = "it gave no reason"
		}
		return &codehost.RefusedError{Message: msg}
	}
	return err
}

// ReadHeadMove reads how a pull request's head moved from approved to head
// (#5061): each commit's parents from head back along first parents while
// they are merge commits, then, only when that walk reaches approved,
// whether the base branch contains each merged-in parent (a compare of
// the parent with the branch: GitHub says "ahead" or "identical" when it
// does) and both heads' own changes (a compare of each with the base
// branch, which starts from their merge base). It stops reading as soon as
// the answer can't be a carry; what it didn't read is left out, and a
// status it doesn't know leaves a parent unread.
func (a *Adapter) ReadHeadMove(ctx context.Context, repoID, approved, head, base string) (codehost.HeadMove, error) {
	m := codehost.HeadMove{Approved: approved, Head: head, Base: base}
	owner, name, err := a.known(repoID)
	if err != nil {
		return m, err
	}
	for sha := head; len(m.Links) < codehost.MaxMoveLinks; {
		parents, err := a.api.CommitParents(ctx, owner, name, sha)
		if err != nil {
			return m, fail(err)
		}
		m.Links = append(m.Links, codehost.CommitLink{SHA: sha, Parents: parents})
		if len(parents) < 2 {
			return m, nil
		}
		if parents[0] == approved {
			m.LinksComplete = true
			break
		}
		sha = parents[0]
	}
	if !m.LinksComplete {
		return m, nil
	}
	m.OnBase = map[string]bool{}
	for _, l := range m.Links {
		for _, p := range l.Parents[1:] {
			if _, done := m.OnBase[p]; done {
				continue
			}
			c, err := a.api.CompareCommits(ctx, owner, name, p, base)
			if err != nil {
				return m, fail(err)
			}
			switch c.Status {
			case "ahead", "identical":
				m.OnBase[p] = true
			case "behind", "diverged":
				m.OnBase[p] = false
				return m, nil
			default:
				return m, nil
			}
		}
	}
	for _, d := range []struct {
		sha string
		out *codehost.OwnDiff
	}{{approved, &m.ApprovedDiff}, {head, &m.HeadDiff}} {
		c, err := a.api.CompareCommits(ctx, owner, name, base, d.sha)
		if err != nil {
			return m, fail(err)
		}
		*d.out = codehost.OwnDiff{MergeBase: c.MergeBase, Files: c.Patches, Complete: c.FilesComplete}
	}
	return m, nil
}
