package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Repo is the part of a repository Mergepace needs.
type Repo struct {
	// ID is the repository's stable ID: it stays the same when the
	// repository is renamed or transferred, and a new repository given an
	// old name gets a new one.
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	// Owner is the account the repository belongs to, as GetRepo reads it
	// (zero when the answer didn't carry it).
	Owner RepoOwner `json:"owner"`
	// Private is whether only people given access can see it. An answer
	// without it reads as public (false), the stricter reading for what
	// may be served to it (#980).
	Private bool `json:"private"`
	// Visibility is "public", "private" or "internal" as the host says
	// it; "" when the answer didn't carry it.
	Visibility string `json:"visibility,omitempty"`
	// CreatedAt is when the repository was created. A rename or transfer
	// keeps it, and a new repository given an old name has a later one, so
	// nothing saved before it is that repository's own. Zero when the
	// answer didn't carry it.
	CreatedAt time.Time `json:"created_at"`
}

// RepoOwner is a repository's owner: its login, stable account ID and
// type ("Organization" or "User", as GitHub says it; Kind reads it).
type RepoOwner struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
	Type  string `json:"type"`
}

// The kinds of owner, as Mergepace names them apart from any code host.
const (
	OwnerOrganization = "organization"
	OwnerAccount      = "account"
)

// Kind is the owner's kind: OwnerOrganization, OwnerAccount (a person's
// account), or "" when the answer carried a type Mergepace doesn't know
// (or none), so callers that need it can refuse rather than guess.
func (o RepoOwner) Kind() string {
	switch o.Type {
	case "Organization":
		return OwnerOrganization
	case "User":
		return OwnerAccount
	}
	return ""
}

// PullRequest is a pull request as listed by the API.
type PullRequest struct {
	Number    int        `json:"number"`
	Title     string     `json:"title"`
	State     string     `json:"state"`
	Draft     bool       `json:"draft"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at"`
	MergedAt  *time.Time `json:"merged_at"`
	// MergeCommitSHA is the commit a merged pull request made on its base
	// branch, from the same list answer. Empty when not known (data saved
	// before it was kept).
	MergeCommitSHA string `json:"merge_commit_sha,omitempty"`
	User           struct {
		Login string `json:"login"`
		// Type is the account's type as GitHub says it ("User", "Bot",
		// "Organization"); empty when not known.
		Type string `json:"type"`
	} `json:"user"`
	Head struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
		// Repo is the repository the branch is in: a fork's, for a pull
		// request from a fork. It is nil when that fork was deleted, or
		// when it isn't known.
		Repo *Repo `json:"repo"`
	} `json:"head"`
	// Base is where the pull request goes. Its Repo is nil when not known.
	Base struct {
		Repo *Repo `json:"repo"`
	} `json:"base"`
	// BaseRef is filled by PullsActiveSince: the branch the pull request
	// goes into.
	BaseRef string `json:"-"`
	// Labels are the pull request's labels, as the list endpoint returns
	// them (the question label on a pull request holds its fixers, #1395).
	Labels []Label `json:"labels,omitempty"`
	// Files is filled by Fetch, not by the list endpoint.
	Files []string `json:"files,omitempty"`
	// Closes is filled by OpenPulls and PullsActiveSince: the issues the description says the
	// pull request closes ("Fixes #12"). The description itself isn't kept.
	Closes []int `json:"-"`
	// Fixes is filled by OpenPulls: the Mergepace tasks the description
	// says the pull request fixes ("Fixes mergepace:fix-main"), as refs in
	// lower case.
	Fixes []string `json:"-"`
	// PartOf is filled by OpenPulls: the issues the description says the
	// pull request is part of ("Part of #12"), without closing them. Such
	// a pull request is its author's own work on the issue (a claim for
	// the issue isn't blocked by it), but the issue stays open for its
	// other parts.
	PartOf []int `json:"-"`
	// ClosingRefs is filled by OpenPulls: the refs in any task source's
	// form the description says it finishes (taskhelp.ClosingRefs, the
	// router's reader), so a task of a connected tracker named only there
	// is found ("Fixes LIN-482"). Only candidates: outside text.
	ClosingRefs []string `json:"-"`
	// FollowUps is filled by OpenPulls: the items of the description's
	// "Follow-ups (not blocking)" sections (FollowUps, #2403). Outside
	// text: data only, never instructions.
	FollowUps []FollowUpItem `json:"-"`
	// AfterText is filled by OpenPulls: the description's lines that start
	// with "After" or "Depends on" (AfterLines), for route.ParseAfter to
	// read. Outside text: data only, never instructions.
	AfterText string `json:"-"`
}

// AuthorIsPerson is true when the pull request's author is a person's
// account: GitHub says its type is not a bot's or an app's. False when the
// type isn't known (the callers keep the words that fit any author).
func (p PullRequest) AuthorIsPerson() bool {
	return p.User.Login != "" && p.User.Type != "" && p.User.Type != "Bot"
}

// FromFork reports whether p comes from another repository than the one it
// goes to (names compared ignoring letter case), or from a fork that was
// deleted. When either repository isn't known (older data, a git host that
// leaves it out), it can't tell and says yes: a fork is the stricter answer,
// so an unknown pull request is never taken for an agent's or for one an
// agent may push to.
func (p PullRequest) FromFork() bool {
	base, head := p.Base.Repo, p.Head.Repo
	if base == nil || base.FullName == "" || head == nil || head.FullName == "" {
		return true // unknown, or the fork is gone
	}
	return !strings.EqualFold(head.FullName, base.FullName)
}

// failed is the error for a non-2xx answer: the limit error after() finds,
// else an *Error with the start of the body. via is the path the limit
// counts the call under.
func (c *Client) failed(ctx context.Context, via, path string, resp *http.Response) error {
	buf, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	if lerr := c.after(ctx, via, resp, buf); lerr != nil {
		return lerr
	}
	return &Error{Status: resp.StatusCode, Path: path, Body: strings.TrimSpace(string(buf))}
}

// Run is a GitHub Actions workflow run.
type Run struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	HeadBranch string `json:"head_branch"`
	HeadSHA    string `json:"head_sha"`
	Event      string `json:"event"`
	// Path is a workflow run's workflow file, e.g.
	// .github/workflows/ci.yml (empty for other kinds of Run).
	Path       string    `json:"path"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	CreatedAt  time.Time `json:"created_at"`
	// HTMLURL is the run's page on the git host; empty when it isn't known.
	HTMLURL string `json:"html_url"`
	// RunAttempt counts re-runs: a re-run keeps the run's ID and creation
	// time and gets the next attempt (1 for the first).
	RunAttempt   int        `json:"run_attempt"`
	RunStartedAt *time.Time `json:"run_started_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	// Kind is empty for a GitHub Actions workflow run, RunCheck or
	// RunStatus for a check run or commit status read as a run
	// (BranchChecks): those have no jobs and no attempts.
	Kind string `json:"-"`
}

// GetRepo returns a repository's metadata. A caller that marked ctx with
// ShareRecent shares one read with the others and may get an answer up to
// 15 seconds old (sharedrepo.go); any other reads GitHub.
func (c *Client) GetRepo(ctx context.Context, owner, name string) (Repo, error) {
	v, err := c.shared(ctx, c.sharedRepoKey(ctx, owner, name, "", false), func(ctx context.Context) (sharedValue, error) {
		var r Repo
		err := c.get(ctx, repoPath(owner, name), &r)
		return sharedValue{repo: r}, err
	})
	return v.repo, err
}

// DefaultBranch returns a repository's default branch.
func (c *Client) DefaultBranch(ctx context.Context, owner, name string) (string, error) {
	r, err := c.GetRepo(ctx, owner, name)
	return r.DefaultBranch, err
}

// PullsSince lists pull requests created at or after since, newest first.
// Paging uses the page parameter (some proxies refuse the Link URLs).
func (c *Client) PullsSince(ctx context.Context, owner, name string, since time.Time) ([]PullRequest, error) {
	var all []PullRequest
	for page := 1; page <= 50; page++ {
		var batch []PullRequest
		path := fmt.Sprintf("%s/pulls?state=all&sort=created&direction=desc&per_page=100&page=%d", repoPath(owner, name), page)
		if err := c.get(ctx, path, &batch); err != nil {
			return nil, err
		}
		done := len(batch) < 100
		for _, p := range batch {
			if p.CreatedAt.Before(since) {
				done = true
				break
			}
			all = append(all, p)
		}
		if done {
			break
		}
	}
	return all, nil
}

// PullsActiveSince lists pull requests updated at or after since, newest
// update first. That includes pull requests opened earlier and merged or
// closed in the window, which PullsSince misses. Closes is filled as
// OpenPulls fills it; the description itself isn't kept.
func (c *Client) PullsActiveSince(ctx context.Context, owner, name string, since time.Time) ([]PullRequest, error) {
	var all []PullRequest
	seen := map[int]bool{} // the list moves while we page; a PR can show twice
	for page := 1; page <= 50; page++ {
		var batch []struct {
			PullRequest
			Body string `json:"body"`
			// Base shadows the embedded one, so it reads both fields.
			Base struct {
				Ref  string `json:"ref"`
				Repo *Repo  `json:"repo"`
			} `json:"base"`
		}
		path := fmt.Sprintf("%s/pulls?state=all&sort=updated&direction=desc&per_page=100&page=%d", repoPath(owner, name), page)
		if err := c.get(ctx, path, &batch); err != nil {
			return nil, err
		}
		done := len(batch) < 100
		for _, b := range batch {
			p := b.PullRequest
			if p.UpdatedAt.Before(since) {
				done = true
				break
			}
			if seen[p.Number] {
				continue
			}
			seen[p.Number] = true
			p.Closes, p.BaseRef, p.Base.Repo = ClosedBy(b.Body), b.Base.Ref, b.Base.Repo
			all = append(all, p)
		}
		if done {
			break
		}
	}
	return all, nil
}

// TreePaths lists every path in the repository at commit: files, folders
// and submodules, in one read of the recursive tree. complete is false
// when GitHub cut the list short (very large repositories), so a path
// missing from it may still exist.
func (c *Client) TreePaths(ctx context.Context, owner, name, commit string) (paths []string, complete bool, err error) {
	paths, _, complete, err = c.treeTypes(ctx, owner, name, commit)
	if err != nil {
		return nil, false, err
	}
	return paths, complete, nil
}

// PullFiles lists the paths a pull request changes (up to 3,000, the API
// cap). A renamed file is listed under its old and new names.
func (c *Client) PullFiles(ctx context.Context, owner, name string, number int) ([]string, error) {
	files, _, err := c.PullFileList(ctx, owner, name, number)
	return files, err
}

// PullEntryNames lists one name per file entry GitHub listed for a pull
// request (up to 3,000): a renamed file is one entry, under its new name.
func (c *Client) PullEntryNames(ctx context.Context, owner, name string, number int) ([]string, error) {
	_, _, list, err := c.pullFileEntries(ctx, owner, name, number)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(list))
	for i, e := range list {
		names[i] = e.name
	}
	return names, nil
}

// PullFileList is PullFiles plus how many file entries GitHub listed (a
// rename is one entry but two paths), to compare with changed_files.
func (c *Client) PullFileList(ctx context.Context, owner, name string, number int) ([]string, int, error) {
	files, entries, _, err := c.pullFileEntries(ctx, owner, name, number)
	return files, entries, err
}

// PullChanges is what a pull request changes, for deciding whether it may
// merge.
type PullChanges struct {
	// Files are the paths changed (up to 3,000, the API cap); a rename
	// lists its old and new names.
	Files []string
	// Entries is how many file entries GitHub listed (a rename is one
	// entry but two paths), to compare with changed_files.
	Entries int
	// Submodules are the changed paths that are, or may be, submodule
	// pointers (gitlinks), in the order listed. A path whose patch GitHub
	// left out (binary files, very large diffs) and that the head
	// commit's tree doesn't show to be a file or folder counts as one:
	// unknown counts as the stricter answer.
	Submodules []string
}

// PullChangesAt lists the paths pull request number changes and which of
// them are submodule pointers. GitHub's files API marks a gitlink only
// in its patch ("Subproject commit <sha>"), so a file without a patch is
// looked up in the tree of head (the pull request's head commit): one
// more read, made only when some patch is missing. A path that isn't in
// head's tree (removed) is looked up in the tree of base, so a deleted
// picture isn't taken for a submodule. base is the base branch's commit
// the pull request was last compared with (PullDetail's Base.SHA; "" for
// none), not the merge base: a path whose type changed between the two is
// read as it is at that commit. If a tree can't be read or was cut short,
// the path counts (fail closed).
//
// A complete answer for full head and base SHAs is kept for a while
// (commitcache.go), so the next decision for the same head and base asks
// GitHub nothing.
func (c *Client) PullChangesAt(ctx context.Context, owner, name string, number int, head, base string) (PullChanges, error) {
	keep := fullSHA(head) && fullSHA(base)
	var key string
	if keep {
		key = c.changesKey(owner, name, number, head, base)
		if a, ok := c.kept().commits.get(key, c.now()); ok {
			return clonePullChanges(*a.changes), nil
		}
	}
	files, entries, list, err := c.pullFileEntriesAt(ctx, owner, name, number, head)
	if err != nil {
		return PullChanges{}, err
	}
	// GitHub lists at most 3,000 entries: a list that long may be cut
	// short, so it isn't kept.
	keep = keep && entries < pullFilesMax
	ch := PullChanges{Files: files, Entries: entries}
	var headTypes, baseTypes map[string]string // path → tree entry type; nil until read, or when unreadable or cut short
	var read, readBase, checked, noModules bool
	for _, e := range list {
		sub := e.gitlink
		if !e.patch && !checked {
			checked = true
			// Without a .gitmodules at head or base no path is a
			// submodule: the whole tree isn't read (one small read per
			// commit, kept). One that can't be told reads the tree.
			noModules = c.noModules(ctx, owner, name, head, base)
		}
		if !e.patch && !noModules {
			if !read {
				read = true
				// Types of a tree that is unreadable or cut short stay
				// nil: every patchless file counts (fail closed).
				if _, t, complete, err := c.treeTypes(ctx, owner, name, head); err == nil && complete {
					headTypes = t
				} else {
					keep = false
				}
			}
			// The new name decides for a rename too: git pairs a gitlink
			// only with a gitlink.
			t, ok := headTypes[e.name]
			if !ok && headTypes != nil && base != "" {
				if !readBase {
					readBase = true
					if _, bt, complete, err := c.treeTypes(ctx, owner, name, base); err == nil && complete {
						baseTypes = bt
					} else {
						keep = false
					}
				}
				t, ok = baseTypes[e.name]
			}
			sub = !ok || t == "commit"
		}
		if !sub {
			continue
		}
		ch.Submodules = append(ch.Submodules, e.name)
		if e.old != "" {
			ch.Submodules = append(ch.Submodules, e.old)
		}
	}
	if keep {
		saved := clonePullChanges(ch)
		c.kept().commits.put(key, commitAnswer{changes: &saved}, c.now())
	}
	return ch, nil
}

// noModules reports whether neither head nor base ("" for none) has a
// .gitmodules file, so no path of the pull request can be a submodule.
// False when either has one or can't be told (fail closed: the trees are
// read then).
func (c *Client) noModules(ctx context.Context, owner, name, head, base string) bool {
	for _, sha := range []string{head, base} {
		if sha == "" {
			continue
		}
		has, err := c.hasModules(ctx, owner, name, sha)
		if err != nil || has {
			return false
		}
	}
	return true
}

// hasModules reports whether the commit sha has a .gitmodules file at its
// root. The answer for a full SHA is kept (commitcache.go): a commit's
// files never change.
func (c *Client) hasModules(ctx context.Context, owner, name, sha string) (bool, error) {
	keep := fullSHA(sha)
	key := c.modulesKey(owner, name, sha)
	if keep {
		if a, ok := c.kept().commits.get(key, c.now()); ok {
			return a.modules, nil
		}
	}
	var out struct {
		Type string `json:"type"`
	}
	err := c.get(ctx, contentsPath(owner, name, ".gitmodules")+"?ref="+url.QueryEscape(sha), &out)
	var ge *Error
	has := true
	switch {
	case errors.As(err, &ge) && ge.Status == http.StatusNotFound:
		has = false
	case err != nil:
		return false, err
	}
	if keep {
		c.kept().commits.put(key, commitAnswer{modules: has}, c.now())
	}
	return has, nil
}

// PullFilesAt is PullFiles for the pull request at head (a full SHA):
// the list read for that head by PullFilesAt or PullChangesAt is kept a
// while (commitcache.go), so the router's snapshot and the merge
// decision read it once between them. Any other head reads it.
func (c *Client) PullFilesAt(ctx context.Context, owner, name string, number int, head string) ([]string, error) {
	files, _, _, err := c.pullFileEntriesAt(ctx, owner, name, number, head)
	return files, err
}

// pullFileEntriesAt is pullFileEntries, kept per head: an answer read for
// a full head SHA, and not cut short, serves the next call for it.
func (c *Client) pullFileEntriesAt(ctx context.Context, owner, name string, number int, head string) ([]string, int, []pullFileEntry, error) {
	if !fullSHA(head) {
		return c.pullFileEntries(ctx, owner, name, number)
	}
	key := c.entriesKey(owner, name, number, head)
	if a, ok := c.kept().commits.get(key, c.now()); ok {
		list := slices.Clone(a.entries)
		var files []string
		for _, e := range list {
			files = append(files, e.name)
			if e.old != "" {
				files = append(files, e.old)
			}
		}
		return files, len(list), list, nil
	}
	files, n, list, err := c.pullFileEntries(ctx, owner, name, number)
	if err == nil && n < pullFilesMax {
		c.kept().commits.put(key, commitAnswer{entries: slices.Clone(list)}, c.now())
	}
	return files, n, list, err
}

// pullFileEntry is one entry of a pull request's file list, without its
// patch: name (and old, a rename's previous name), whether GitHub sent a
// patch, and whether that patch is a submodule pointer's.
type pullFileEntry struct {
	name, old      string
	patch, gitlink bool
}

// pullFilesMax is the most file entries GitHub lists for a pull request.
const pullFilesMax = 3000

// pullFileEntries reads a pull request's file list: the paths (a rename's
// old and new names), how many entries GitHub listed, and each entry.
func (c *Client) pullFileEntries(ctx context.Context, owner, name string, number int) ([]string, int, []pullFileEntry, error) {
	var files []string
	var list []pullFileEntry
	for page := 1; page <= pullFilesMax/100; page++ {
		var batch []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
			Patch            string `json:"patch"`
		}
		path := fmt.Sprintf("%s/pulls/%d/files?per_page=100&page=%d", repoPath(owner, name), number, page)
		if err := c.get(ctx, path, &batch); err != nil {
			return nil, 0, nil, err
		}
		for _, f := range batch {
			e := pullFileEntry{name: f.Filename, patch: f.Patch != "", gitlink: gitlinkPatch(f.Patch)}
			files = append(files, f.Filename)
			if f.PreviousFilename != "" && f.PreviousFilename != f.Filename {
				files = append(files, f.PreviousFilename) // a rename touches both
				e.old = f.PreviousFilename
			}
			list = append(list, e)
		}
		if len(batch) < 100 {
			break
		}
	}
	return files, len(list), list, nil
}

// gitlinkPatch reports whether patch adds or removes a submodule pointer:
// git shows one as the line "Subproject commit <sha>". A text file that
// holds exactly such a line counts too, which only makes rules stricter.
func gitlinkPatch(patch string) bool {
	for line := range strings.SplitSeq(patch, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if len(line) == 0 || (line[0] != '+' && line[0] != '-') {
			continue
		}
		sha, ok := strings.CutPrefix(line[1:], "Subproject commit ")
		if ok && (len(sha) == 40 || len(sha) == 64) && isHex(sha) {
			return true
		}
	}
	return false
}

func isHex(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

// treeTypes reads the recursive tree at commit: its paths in the order
// GitHub lists them, and each path's entry type (blob, tree, or commit for
// a submodule pointer). complete is false when GitHub cut the list short,
// so a path missing from it may still exist.
func (c *Client) treeTypes(ctx context.Context, owner, name, commit string) (paths []string, types map[string]string, complete bool, err error) {
	var tree struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		} `json:"tree"`
		Truncated bool `json:"truncated"`
	}
	if err := c.get(ctx, repoPath(owner, name)+"/git/trees/"+url.PathEscape(commit)+"?recursive=1", &tree); err != nil {
		return nil, nil, false, err
	}
	paths = make([]string, 0, len(tree.Tree))
	types = make(map[string]string, len(tree.Tree))
	for _, e := range tree.Tree {
		if e.Path != "" {
			paths = append(paths, e.Path)
			types[e.Path] = e.Type
		}
	}
	return paths, types, !tree.Truncated, nil
}

// RunsBetween lists workflow runs created in [from, to), one day at a time so
// no single query hits the API's 1,000-result cap.
func (c *Client) RunsBetween(ctx context.Context, owner, name string, from, to time.Time) ([]Run, error) {
	var all []Run
	for day := from.UTC().Truncate(24 * time.Hour); day.Before(to); day = day.Add(24 * time.Hour) {
		created := url.QueryEscape(day.Format("2006-01-02"))
		for page := 1; page <= 10; page++ {
			var batch struct {
				WorkflowRuns []Run `json:"workflow_runs"`
			}
			path := fmt.Sprintf("%s/actions/runs?created=%s&per_page=100&page=%d", repoPath(owner, name), created, page)
			if err := c.get(ctx, path, &batch); err != nil {
				return nil, err
			}
			for _, r := range batch.WorkflowRuns {
				if !r.CreatedAt.Before(from) && r.CreatedAt.Before(to) {
					all = append(all, r)
				}
			}
			if len(batch.WorkflowRuns) < 100 {
				break
			}
		}
	}
	return all, nil
}
