package github

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
)

// PullReads is what the merge decision and an approval read of a pull request.
// The client is one; HostPulls is one for a repository on another host.
type PullReads interface {
	GetPull(ctx context.Context, owner, name string, number int) (PullDetail, error)
	PullChangesAt(ctx context.Context, owner, name string, number int, head, base string) (PullChanges, error)
	PullPatches(ctx context.Context, owner, name string, number int) (codehost.Patches, error)
	PullFileList(ctx context.Context, owner, name string, number int) ([]string, int, error)
	PullBaseChanges(ctx context.Context, owner, name string, number int) ([]time.Time, error)
	PullCommitPeople(ctx context.Context, owner, name string, number int) ([]CommitPerson, error)
	CommitAccounts(ctx context.Context, owner, name, sha string) (author, committer CommitPerson, err error)
	CommitCIFor(ctx context.Context, owner, name, sha, skip string, skipApp int64, base string, untrusted []string, trusted []config.TrustedStatus) (CI, error)
	OpenSecurityAlerts(ctx context.Context, owner, name string) (int, error)
	ChangeReviews(ctx context.Context, owner, name string, number int) ([]codehost.Review, error)
	ChangeNotes(ctx context.Context, owner, name string, number int) ([]codehost.Note, error)
	CompareCommits(ctx context.Context, owner, name, base, head string) (Compare, error)
	Permission(ctx context.Context, owner, name, login string) (string, int64, error)
	Approvers(ctx context.Context, owner, name string, skip ...string) ([]string, error)
	GetRepo(ctx context.Context, owner, name string) (Repo, error)
}

var (
	_ PullReads = (*Client)(nil)
	_ PullReads = (*HostPulls)(nil)
)

// HostRepo reads one repository of another code host (hostsource.Repo).
type HostRepo interface {
	About(ctx context.Context) (codehost.Repo, error)
	Change(ctx context.Context, number int) (codehost.ChangeDetail, error)
	Patches(ctx context.Context, number int) (codehost.Patches, error)
	Runs(ctx context.Context, number int, sha string) ([]codehost.Run, error)
	BaseChanges(ctx context.Context, number int) ([]time.Time, error)
	AheadOf(ctx context.Context, base, head string) (codehost.Ahead, error)
	Reviews(ctx context.Context, number int) ([]codehost.Review, error)
	Notes(ctx context.Context, number int) ([]codehost.Note, error)
	RoleOf(ctx context.Context, login string) (codehost.Role, error)
	Writers(ctx context.Context) ([]string, error)
	Makers(ctx context.Context, number int) ([]string, error)
}

// HostPulls reads the pull requests of a repository on another code host, in
// this client's types. Make one for each decision: it keeps the files it read.
//
// What the host doesn't tell never makes a merge easier: when not everyone who
// made the change can be told, no person's approval there counts
// (ErrTooManyCommits); security alerts it shows no list of are no answer (ErrNoAccess); and the lines of a file it
// left out count as more than any limit. It gives no account number: this
// client's hosts give the same numbers to other people.
type HostPulls struct {
	Repo HostRepo

	mu      sync.Mutex
	number  int // the change patches is of; 0 before the first read
	patches codehost.Patches
}

// NewHostPulls reads with repo when it is a HostRepo; with any other, every
// read is an error.
func NewHostPulls(repo any) *HostPulls {
	if r, ok := repo.(HostRepo); ok {
		return &HostPulls{Repo: r}
	}
	return &HostPulls{Repo: noRepo{}}
}

var errNoReads = errors.New("this repository's code host can't be read for that")

// noRepo is a HostRepo that can't be read.
type noRepo struct{}

func (noRepo) About(context.Context) (codehost.Repo, error) { return codehost.Repo{}, errNoReads }
func (noRepo) Change(context.Context, int) (codehost.ChangeDetail, error) {
	return codehost.ChangeDetail{}, errNoReads
}
func (noRepo) Patches(context.Context, int) (codehost.Patches, error) {
	return codehost.Patches{}, errNoReads
}
func (noRepo) Runs(context.Context, int, string) ([]codehost.Run, error) { return nil, errNoReads }
func (noRepo) BaseChanges(context.Context, int) ([]time.Time, error)     { return nil, errNoReads }
func (noRepo) Reviews(context.Context, int) ([]codehost.Review, error)   { return nil, errNoReads }
func (noRepo) Notes(context.Context, int) ([]codehost.Note, error)       { return nil, errNoReads }
func (noRepo) AheadOf(context.Context, string, string) (codehost.Ahead, error) {
	return codehost.Ahead{}, errNoReads
}
func (noRepo) RoleOf(context.Context, string) (codehost.Role, error) {
	return codehost.RoleNone, errNoReads
}
func (noRepo) Writers(context.Context) ([]string, error)     { return nil, errNoReads }
func (noRepo) Makers(context.Context, int) ([]string, error) { return nil, errNoReads }

// manyLines is the size of a change whose lines can't all be counted.
const manyLines = 1 << 30

// hostErr is err as this client's callers know it.
func hostErr(err error) error {
	if errors.Is(err, codehost.ErrNotFound) {
		return &Error{Status: http.StatusNotFound, Body: err.Error()}
	}
	return err
}

func (h *HostPulls) files(ctx context.Context, number int) (codehost.Patches, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.number == number && number > 0 {
		return h.patches, nil
	}
	p, err := h.Repo.Patches(ctx, number)
	if err != nil {
		return codehost.Patches{}, hostErr(err)
	}
	h.number, h.patches = number, p
	return p, nil
}

// GetPull reads the change and counts its files' lines.
func (h *HostPulls) GetPull(ctx context.Context, owner, name string, number int) (PullDetail, error) {
	d, err := h.Repo.Change(ctx, number)
	if err != nil {
		return PullDetail{}, hostErr(err)
	}
	p := PullDetail{Number: d.Number, State: "closed", Title: d.Title, Body: d.Body, Draft: d.Draft, Merged: d.State == codehost.ChangeMerged,
		MergedAt: d.Merged, MergeCommitSHA: d.MergeSHA, CreatedAt: d.Created, UpdatedAt: d.Updated}
	p.User.Login = d.AuthorLogin
	p.Head.Ref, p.Head.SHA, p.Base.Ref, p.Base.SHA = d.Head, d.HeadSHA, d.Base, d.BaseSHA
	p.Base.Repo = &Repo{FullName: owner + "/" + name}
	if !d.FromFork {
		p.Head.Repo = p.Base.Repo
	}
	if d.Conflicts != nil {
		merges := !*d.Conflicts
		p.Mergeable = &merges
	}
	for _, l := range d.Labels {
		p.Labels = append(p.Labels, struct {
			Name string `json:"name"`
		}{l})
	}
	if d.State != codehost.ChangeOpen {
		return p, nil
	}
	p.State = "open"
	files, err := h.files(ctx, number)
	if err != nil {
		return PullDetail{}, err
	}
	p.ChangedFiles = len(files.Files)
	if !files.Complete {
		p.ChangedFiles++ // more than are listed
	}
	for _, f := range files.Files {
		p.Additions += f.Additions
		p.Deletions += f.Deletions
		if f.Cut {
			p.Additions = manyLines
			break
		}
	}
	return p, nil
}

// PullChangesAt is the paths the change touches.
func (h *HostPulls) PullChangesAt(ctx context.Context, _, _ string, number int, _, _ string) (PullChanges, error) {
	files, err := h.files(ctx, number)
	if err != nil {
		return PullChanges{}, err
	}
	out := PullChanges{Entries: len(files.Files)}
	for _, f := range files.Files {
		for _, p := range []string{f.Path, f.Previous} {
			if p == "" || slices.Contains(out.Files, p) {
				continue
			}
			out.Files = append(out.Files, p)
			if f.Link {
				out.Submodules = append(out.Submodules, p)
			}
		}
	}
	return out, nil
}

// PullPatches is what the change's files add.
func (h *HostPulls) PullPatches(ctx context.Context, _, _ string, number int) (codehost.Patches, error) {
	return h.files(ctx, number)
}

// PullFileList is the change's paths and how many files it has.
func (h *HostPulls) PullFileList(ctx context.Context, owner, name string, number int) ([]string, int, error) {
	c, err := h.PullChangesAt(ctx, owner, name, number, "", "")
	return c.Files, c.Entries, err
}

// PullBaseChanges is when the change got another base branch.
func (h *HostPulls) PullBaseChanges(ctx context.Context, _, _ string, number int) ([]time.Time, error) {
	at, err := h.Repo.BaseChanges(ctx, number)
	return at, hostErr(err)
}

// PullCommitPeople is who opened the change, pushed to it or made its commits,
// by login there; ErrTooManyCommits with the ones known when some can't be told.
func (h *HostPulls) PullCommitPeople(ctx context.Context, _, _ string, number int) ([]CommitPerson, error) {
	made, err := h.Repo.Makers(ctx, number)
	if errors.Is(err, codehost.ErrMakersUnknown) {
		err = ErrTooManyCommits
	}
	people := make([]CommitPerson, 0, len(made))
	for _, login := range made {
		people = append(people, CommitPerson{Login: login})
	}
	return people, hostErr(err)
}

// CommitAccounts knows nobody: PullCommitPeople has the newest commit's too.
func (h *HostPulls) CommitAccounts(context.Context, string, string, string) (author, committer CommitPerson, err error) {
	return CommitPerson{}, CommitPerson{}, nil
}

// CommitCIFor sums up the runs of the change with commit sha: the one last read.
func (h *HostPulls) CommitCIFor(ctx context.Context, _, _, sha, _ string, _ int64, _ string, _ []string, _ []config.TrustedStatus) (CI, error) {
	h.mu.Lock()
	number := h.number
	h.mu.Unlock()
	runs, err := h.Repo.Runs(ctx, number, sha)
	if err != nil {
		return CI{}, hostErr(err)
	}
	return ciOf(runs), nil
}

// ciOf is runs as one answer: passing only when there is one and all passed.
func ciOf(runs []codehost.Run) CI {
	if len(runs) == 0 {
		return CI{State: ChecksNone}
	}
	var ci CI
	waits := false
	for _, r := range runs {
		switch {
		case r.Status != codehost.RunFinished:
			waits = true
			if r.Status == codehost.RunQueued && (ci.QueuedSince.IsZero() || r.Created.Before(ci.QueuedSince)) {
				ci.QueuedSince = r.Created
			}
		case r.Result == codehost.RunPassed:
		case r.Result == codehost.RunCancelled:
			if ci.StoppedSince.IsZero() || r.Finished.Before(ci.StoppedSince) {
				ci.StoppedSince = r.Finished
			}
		default:
			ci.Failed = append(ci.Failed, FailedCheck{Name: r.Name, URL: r.WebURL})
		}
	}
	switch {
	case len(ci.Failed) > 0:
		ci.State = ChecksFailing
	case waits:
		ci.State = ChecksPending
	case !ci.StoppedSince.IsZero() || slices.ContainsFunc(runs, func(r codehost.Run) bool { return r.Result == codehost.RunCancelled }):
		ci.State = ChecksStopped
	default:
		ci.State = ChecksPassing
	}
	return ci
}

// OpenSecurityAlerts asks the host, when it has a list of them.
func (h *HostPulls) OpenSecurityAlerts(ctx context.Context, _, _ string) (int, error) {
	r, ok := h.Repo.(interface {
		OpenAlerts(ctx context.Context) (int, error)
	})
	if !ok {
		return 0, ErrNoAccess
	}
	n, err := r.OpenAlerts(ctx)
	if errors.Is(err, codehost.ErrUnsupported) || errors.Is(err, codehost.ErrNotFound) {
		return 0, ErrNoAccess
	}
	return n, err
}

// noNumbers takes a read's answer and empties each one's account ID (id).
func noNumbers[T any](id func(*T) *string) func([]T, error) ([]T, error) {
	return func(list []T, err error) ([]T, error) {
		for i := range list {
			*id(&list[i]) = ""
		}
		return list, hostErr(err)
	}
}

var (
	reviewsThere = noNumbers(func(r *codehost.Review) *string { return &r.AccountID })
	notesThere   = noNumbers(func(n *codehost.Note) *string { return &n.AccountID })
)

// ChangeReviews is the reviews there, without account numbers.
func (h *HostPulls) ChangeReviews(ctx context.Context, _, _ string, number int) ([]codehost.Review, error) {
	return reviewsThere(h.Repo.Reviews(ctx, number))
}

// ChangeNotes is the comments there, without account numbers.
func (h *HostPulls) ChangeNotes(ctx context.Context, _, _ string, number int) ([]codehost.Note, error) {
	return notesThere(h.Repo.Notes(ctx, number))
}

// CompareCommits is what head has that base hasn't, without the patches.
func (h *HostPulls) CompareCommits(ctx context.Context, _, _, base, head string) (Compare, error) {
	a, err := h.Repo.AheadOf(ctx, base, head)
	if err != nil {
		return Compare{}, hostErr(err)
	}
	out := Compare{Status: "diverged", AheadBy: len(a.Commits), Commits: a.Commits, Files: a.Files, Added: a.Added, FilesComplete: a.Complete}
	if len(a.Commits) == 0 {
		out.Status = "behind"
	}
	return out, nil
}

// Permission is what the account with this login there may do.
func (h *HostPulls) Permission(ctx context.Context, _, _, login string) (string, int64, error) {
	role, err := h.Repo.RoleOf(ctx, login)
	if err != nil {
		return "", 0, hostErr(err)
	}
	return RoleWord(role), 0, nil
}

// RoleWord is role as this client names a permission.
func RoleWord(role codehost.Role) string {
	switch role {
	case codehost.RoleAdmin, codehost.RoleOwner:
		return "admin"
	case codehost.RoleMember:
		return "write"
	case codehost.RoleViewer:
		return "read"
	}
	return "none"
}

// Approvers is who can write there, at most MaxApprovers, without skip.
func (h *HostPulls) Approvers(ctx context.Context, _, _ string, skip ...string) ([]string, error) {
	all, err := h.Repo.Writers(ctx)
	if err != nil {
		return nil, hostErr(err)
	}
	all = slices.DeleteFunc(all, func(l string) bool {
		return slices.ContainsFunc(skip, func(s string) bool { return strings.EqualFold(s, l) })
	})
	return all[:min(len(all), MaxApprovers)], nil
}

// GetRepo is the repository, without its numbers.
func (h *HostPulls) GetRepo(ctx context.Context, owner, name string) (Repo, error) {
	r, err := h.Repo.About(ctx)
	if err != nil {
		return Repo{}, hostErr(err)
	}
	return Repo{FullName: owner + "/" + name, DefaultBranch: r.DefaultBranch, Private: r.Visibility == codehost.Private}, nil
}
