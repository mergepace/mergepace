package gitlab

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// This file is what a merge decision reads of one merge request.

var _ codehost.ChangeReader = (*Adapter)(nil)

// linkMode is git's mode of a submodule pointer.
const linkMode = "160000"

// sourceExternal is a pipeline made only of statuses someone posted.
const sourceExternal = "external"

var errManyMembers = errors.New("this project has more members than Mergepace reads, so it can't tell who may approve")

// ChangeDetail reads one merge request.
func (a *Adapter) ChangeDetail(ctx context.Context, repoID string, number int) (codehost.ChangeDetail, error) {
	p, ok := mrPath(repoID, number, "")
	if !ok {
		return codehost.ChangeDetail{}, codehost.ErrNotFound
	}
	var m struct {
		mergeRequest
		Description  string `json:"description"`
		HasConflicts *bool  `json:"has_conflicts"`
		MergeStatus  string `json:"merge_status"`
		DiffRefs     *struct {
			HeadSHA  string `json:"head_sha"`
			StartSHA string `json:"start_sha"`
		} `json:"diff_refs"`
	}
	if err := a.get(ctx, p, &m); err != nil {
		return codehost.ChangeDetail{}, fail(err)
	}
	d := codehost.ChangeDetail{Change: m.change(a), Body: m.Description}
	if m.IID != number {
		return codehost.ChangeDetail{}, codehost.ErrNotFound
	}
	// GitLab compares a push in the background, and lists the files of the
	// commit before it until then.
	if d.State == codehost.ChangeOpen && (m.SHA == "" || m.DiffRefs == nil || m.DiffRefs.HeadSHA != m.SHA) {
		return codehost.ChangeDetail{}, codehost.ErrStale
	}
	if m.DiffRefs != nil {
		d.BaseSHA = m.DiffRefs.StartSHA
	}
	// Until GitLab has checked for conflicts it says there are none.
	if m.MergeStatus == "can_be_merged" || m.MergeStatus == "cannot_be_merged" {
		d.Conflicts = m.HasConflicts
	}
	return d, nil
}

// ChangePatches reads a merge request's diffs.
func (a *Adapter) ChangePatches(ctx context.Context, repoID string, number int) (codehost.Patches, error) {
	p, ok := mrPath(repoID, number, "/diffs"+query("per_page", pageSize))
	if !ok {
		return codehost.Patches{}, codehost.ErrNotFound
	}
	page, err := list[changedFile](ctx, a, p)
	if err != nil {
		return codehost.Patches{}, err
	}
	out := codehost.Patches{Complete: !page.More, Files: make([]codehost.FilePatch, 0, len(page.Items))}
	for _, d := range page.Items {
		out.Files = append(out.Files, d.patch())
	}
	return out, nil
}

// changedFile is one file of a merge request's diffs.
type changedFile struct {
	OldPath     string `json:"old_path"`
	NewPath     string `json:"new_path"`
	AMode       string `json:"a_mode"`
	BMode       string `json:"b_mode"`
	NewFile     bool   `json:"new_file"`
	RenamedFile bool   `json:"renamed_file"`
	DeletedFile bool   `json:"deleted_file"`
	Diff        string `json:"diff"`
	Collapsed   bool   `json:"collapsed"`
	TooLarge    bool   `json:"too_large"`
}

func (d changedFile) patch() codehost.FilePatch {
	f := codehost.FilePatch{Path: cmp.Or(d.NewPath, d.OldPath), Link: d.AMode == linkMode || d.BMode == linkMode}
	if d.OldPath != f.Path {
		f.Previous = d.OldPath
	}
	switch {
	case d.Collapsed || d.TooLarge:
		f.Cut = true
	case strings.HasPrefix(d.Diff, "Binary files "):
		// no lines
	case d.Diff == "":
		// Nothing to show for a file that is empty, or only got another name
		// or mode. Any other was left out.
		f.Cut = !d.NewFile && !d.DeletedFile && !d.RenamedFile && d.AMode == d.BMode
	default:
		f.Added, f.Deletions, f.Cut = codehost.AddedLines(d.Diff)
		f.Additions = len(f.Added)
	}
	return f
}

// ChangeRuns are the newest pipelines of a merge request on sha, one of each
// branch and source. A project can have GitLab test the merged result instead:
// such a pipeline is on a commit of its own that merges sha into the target. A
// fork's own pipelines say nothing: its owner runs them. Nor does one that failed
// before it had a job (a mistake in its file, an account not verified yet), once a
// newer one has jobs. One that failed with a job always counts: a newer one can be
// started by hand with other settings, so it doesn't show that the job passes.
func (a *Adapter) ChangeRuns(ctx context.Context, repoID string, number int, sha string) ([]codehost.Run, error) {
	p, ok := mrPath(repoID, number, "/pipelines"+query("per_page", pageSize))
	if !ok || !fullSHA(sha) {
		return nil, codehost.ErrNotFound
	}
	page, err := list[struct {
		pipeline
		ProjectID int64 `json:"project_id"`
	}](ctx, a, p)
	if err != nil {
		return nil, err
	}
	merged := func(ref string) bool {
		at := "refs/merge-requests/" + strconv.Itoa(number)
		return ref == at+"/merge" || ref == at+"/train"
	}
	type kind struct{ ref, source string }
	newest := map[kind]pipeline{}
	var order []kind
	for _, pl := range page.Items {
		if pl.SHA != sha && !merged(pl.Ref) || strconv.FormatInt(pl.ProjectID, 10) != repoID {
			continue
		}
		k := kind{pl.Ref, pl.Source}
		old, seen := newest[k]
		if !seen {
			order = append(order, k)
		}
		if pl.ID > old.ID {
			newest[k] = pl.pipeline
		}
	}
	var out []codehost.Run
	var empty []int64 // of each in out: its ID when it failed without a job, else 0
	var ran int64     // the newest with a job
	for _, k := range order {
		if pl := newest[k]; pl.SHA != sha {
			parents, err := a.commitParents(ctx, repoID, pl.SHA)
			if err != nil {
				return nil, err
			}
			if len(parents) != 2 || parents[1] != sha {
				continue // it tested an older commit of the change
			}
		}
		r, tests, jobs := newest[k].run(a), true, k.source != sourceExternal
		if r.Result != codehost.RunPassed {
			var err error
			if tests, jobs, err = a.withoutOwn(ctx, repoID, newest[k], &r); err != nil {
				return nil, err
			}
		}
		id := newest[k].ID
		if jobs {
			ran = max(ran, id)
		}
		if jobs || r.Result != codehost.RunFailed || k.source == sourceExternal {
			id = 0
		}
		if tests && (k.source != sourceExternal || r.Result != codehost.RunPassed) {
			out, empty = append(out, r), append(empty, id)
		}
	}
	kept := out[:0]
	for i, r := range out {
		if empty[i] == 0 || empty[i] > ran {
			kept = append(kept, r)
		}
	}
	return kept, nil
}

// withoutOwn makes r, pipeline pl's run, what pl says without Mergepace's own
// status: GitLab puts one posted on a commit in the commit's pipeline, which then
// waits or fails with it. tests is false when nothing else is in it, jobs when it
// has no job of the project's.
func (a *Adapter) withoutOwn(ctx context.Context, repoID string, pl pipeline, r *codehost.Run) (tests, jobs bool, err error) {
	p, ok := projectPath(repoID, "/repository/commits/"+pl.SHA+"/statuses"+query("pipeline_id", strconv.FormatInt(pl.ID, 10), "per_page", pageSize))
	if !ok || !fullSHA(pl.SHA) {
		return false, false, codehost.ErrNotFound
	}
	type status struct {
		Name         string `json:"name"`
		Status       string `json:"status"`
		TargetURL    string `json:"target_url"`
		AllowFailure bool   `json:"allow_failure"`
	}
	page, err := list[status](ctx, a, p)
	if err != nil || page.More {
		return true, true, err
	}
	// A job of the project's own with that name has its page on GitLab.
	rest := slices.DeleteFunc(slices.Clone(page.Items), func(s status) bool {
		return s.Name == checkName && !strings.HasPrefix(s.TargetURL, a.base+"/")
	})
	jobs = len(rest) > 0 && pl.Source != sourceExternal
	if len(rest) == len(page.Items) {
		return true, jobs, nil
	}
	if len(rest) == 0 {
		return pl.Source != sourceExternal, false, nil // a pipeline of the project's with no job: as it is
	}
	r.Status, r.Result, r.Failure = codehost.RunFinished, codehost.RunPassed, ""
	for _, s := range rest {
		at, result := runStatus(s.Status)
		switch {
		case s.AllowFailure && (s.Status == "manual" || result == codehost.RunFailed), s.Status == "skipped", result == codehost.RunPassed:
		case result == codehost.RunFailed:
			r.Status, r.Result = at, result
			return true, jobs, nil
		case at != codehost.RunFinished:
			r.Status, r.Result = at, ""
		case r.Status == codehost.RunFinished:
			r.Result = result
		}
	}
	return true, jobs, nil
}

// BaseChanges reads the notes GitLab leaves when a merge request gets another
// target branch.
func (a *Adapter) BaseChanges(ctx context.Context, repoID string, number int) ([]time.Time, error) {
	notes, err := a.notes(ctx, repoID, number)
	if err != nil {
		return nil, err
	}
	var out []time.Time
	for _, n := range notes {
		if n.System && strings.HasPrefix(n.Body, "changed target branch") {
			out = append(out, n.CreatedAt)
		}
	}
	return out, nil
}

// AheadOf compares head with its merge base with base.
func (a *Adapter) AheadOf(ctx context.Context, repoID, base, head string) (codehost.Ahead, error) {
	p, ok := projectPath(repoID, "/repository/compare"+query("from", base, "to", head))
	if !ok || base == "" || head == "" {
		return codehost.Ahead{}, codehost.ErrNotFound
	}
	var b struct {
		Commits []struct {
			ID string `json:"id"`
		} `json:"commits"`
		Diffs          []changedFile `json:"diffs"`
		CompareTimeout bool          `json:"compare_timeout"`
	}
	if err := a.get(ctx, p, &b); err != nil {
		return codehost.Ahead{}, fail(err)
	}
	out := codehost.Ahead{Complete: !b.CompareTimeout && len(b.Diffs) < compareFilesMax}
	for _, c := range b.Commits {
		out.Commits = append(out.Commits, c.ID)
	}
	for _, d := range b.Diffs {
		f := d.patch()
		out.Files = append(out.Files, f.Path)
		if f.Previous != "" {
			out.Files = append(out.Files, f.Previous)
		} else if d.NewFile && !f.Link && !f.Cut {
			out.Added = append(out.Added, f.Path)
		}
	}
	return out, nil
}

// botLogin is how GitLab names the account of a project's or group's token.
var botLogin = regexp.MustCompile(`^(project|group)_[0-9]+_bot`)

// Writers lists the active members who can push.
func (a *Adapter) Writers(ctx context.Context, repoID string) ([]string, error) {
	p, ok := projectPath(repoID, "/members/all"+query("per_page", pageSize))
	if !ok {
		return nil, codehost.ErrNotFound
	}
	page, err := list[struct {
		member
		Username string `json:"username"`
	}](ctx, a, p)
	if err != nil {
		return nil, err
	}
	if page.More {
		return nil, errManyMembers
	}
	var out []string
	var ids []int64
	for _, m := range page.Items {
		if m.AccessLevel != nil && repoRole(*m.AccessLevel) != codehost.RoleNone && repoRole(*m.AccessLevel) != codehost.RoleViewer &&
			m.Username != "" && (m.State == "" || m.State == "active") && !botLogin.MatchString(m.Username) {
			out, ids = append(out, m.Username), append(ids, m.ID)
		}
	}
	return a.people(ctx, out, ids)
}

// botReadsMax is how many accounts people asks about.
const botReadsMax = 10

// people leaves out of logins, whose account IDs are ids, those GitLab calls a
// bot: a service account has a name like anyone's (GitLab Duo's reviewer is one
// in every group that has Duo), and a member list doesn't say. One that can't be
// read, or past the first botReadsMax, stays a person: that only asks for more
// approval.
func (a *Adapter) people(ctx context.Context, logins []string, ids []int64) ([]string, error) {
	bots := make([]bool, len(logins))
	var wg sync.WaitGroup
	for i, id := range ids[:min(len(ids), botReadsMax)] {
		wg.Go(func() {
			var u struct {
				ID  int64 `json:"id"`
				Bot bool  `json:"bot"`
			}
			err := a.get(ctx, "/users/"+strconv.FormatInt(id, 10), &u)
			bots[i] = err == nil && u.ID == id && u.Bot
		})
	}
	wg.Wait()
	var out []string
	for i, l := range logins {
		if !bots[i] {
			out = append(out, l)
		}
	}
	return out, ctx.Err()
}
