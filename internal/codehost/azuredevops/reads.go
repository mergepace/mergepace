package azuredevops

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// The limits that keep a read bounded. Anything that goes past one is an
// error, never a shorter list taken for the whole one.
const (
	pageSize  = 100  // items asked for in one call
	maxPages  = 50   // pages of open pull requests (5,000)
	maxFiles  = 3000 // most files listed for one pull request; more is "too many"
	maxNotes  = 5000 // most comments read for one pull request
	maxRuns   = 100  // most runs asked for on a branch
	maxQueued = 20   // pages of queued runs
)

// errTooBig is a list longer than Mergepace reads.
var errTooBig = errors.New("Azure DevOps lists more than Mergepace reads at once: close some pull requests or runs, or ask for a higher limit")

// errAnswer is an answer that doesn't make sense (no ID, another
// repository's pull request).
var errAnswer = errors.New("Azure DevOps answered with something Mergepace can't use: try again in a minute")

// repoURL is the address of a repository by its stable ID, under the
// organization. ErrNotFound for anything that isn't an ID, so it can't
// reach another path.
func (a *Adapter) repoURL(repoID string) (string, error) {
	if !guid.MatchString(repoID) {
		return "", codehost.ErrNotFound
	}
	return a.base + "/_apis/git/repositories/" + strings.ToLower(repoID), nil
}

// ts reads a time Azure DevOps wrote; zero when it didn't or wrote
// something else.
func ts(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func branchName(ref string) string { return strings.TrimPrefix(ref, "refs/heads/") }

type commitJSON struct {
	CommitID string `json:"commitId"`
}

type identityRef struct {
	ID          string `json:"id"`
	UniqueName  string `json:"uniqueName"`
	DisplayName string `json:"displayName"`
	IsContainer bool   `json:"isContainer"`
}

type prJSON struct {
	ID                    int         `json:"pullRequestId"`
	Title                 string      `json:"title"`
	Status                string      `json:"status"`
	IsDraft               bool        `json:"isDraft"`
	CreationDate          string      `json:"creationDate"`
	ClosedDate            string      `json:"closedDate"`
	SourceRefName         string      `json:"sourceRefName"`
	TargetRefName         string      `json:"targetRefName"`
	LastMergeSourceCommit *commitJSON `json:"lastMergeSourceCommit"`
	LastMergeCommit       *commitJSON `json:"lastMergeCommit"`
	CreatedBy             identityRef `json:"createdBy"`
	Labels                []struct {
		Name   string `json:"name"`
		Active *bool  `json:"active"`
	} `json:"labels"`
	ForkSource *struct{} `json:"forkSource"`
	Repository struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Project struct {
			Name string `json:"name"`
		} `json:"project"`
	} `json:"repository"`
	Reviewers []struct {
		identityRef
		Vote int `json:"vote"`
	} `json:"reviewers"`
}

// person says whether an account is a signed-in person: a stable ID and
// an email-style sign-in name. A build service, an app or anything that
// doesn't say is taken for a bot, the stricter reading.
func (i identityRef) person() bool {
	return guid.MatchString(i.ID) && !i.IsContainer && strings.Contains(i.UniqueName, "@") && !strings.ContainsAny(i.UniqueName, " \\")
}

// change maps a pull request of the repository with stable ID repoID.
func (a *Adapter) change(p prJSON, repoID string) (codehost.Change, error) {
	if p.ID <= 0 || (p.Repository.ID != "" && !strings.EqualFold(p.Repository.ID, repoID)) {
		return codehost.Change{}, errAnswer
	}
	state := codehost.ChangeOpen
	var closed, merged time.Time
	switch p.Status {
	case "active":
	case "completed":
		state, closed = codehost.ChangeMerged, ts(p.ClosedDate)
		merged = closed
	default: // abandoned, and anything it doesn't know: not open
		state, closed = codehost.ChangeClosed, ts(p.ClosedDate)
	}
	var head string
	if p.LastMergeSourceCommit != nil {
		head = strings.ToLower(p.LastMergeSourceCommit.CommitID)
	}
	var labels []string
	for _, l := range p.Labels {
		if l.Name != "" && (l.Active == nil || *l.Active) {
			labels = append(labels, l.Name)
		}
	}
	web := a.base + "/_git/" + url.PathEscape(p.Repository.ID) + "/pullrequest/" + strconv.Itoa(p.ID)
	if p.Repository.Name != "" && p.Repository.Project.Name != "" {
		web = a.base + "/" + url.PathEscape(p.Repository.Project.Name) + "/_git/" + url.PathEscape(p.Repository.Name) + "/pullrequest/" + strconv.Itoa(p.ID)
	}
	return codehost.Change{
		Number: p.ID, Ref: a.Info().Nouns.ChangeRef(p.ID), Title: p.Title,
		Head: branchName(p.SourceRefName), HeadSHA: head, Base: branchName(p.TargetRefName),
		AuthorID: strings.ToLower(p.CreatedBy.ID), AuthorLogin: p.CreatedBy.UniqueName, AuthorIsBot: !p.CreatedBy.person(),
		Draft: p.IsDraft, State: state, Labels: labels, WebURL: web,
		Created: ts(p.CreationDate), Updated: latest(ts(p.CreationDate), closed), Closed: closed, Merged: merged,
		FromFork: p.ForkSource != nil,
	}, nil
}

// latest is the later of two times (Azure DevOps lists no "updated" time
// for a pull request, so its last known change is the best answer).
func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// OpenChanges lists a repository's open pull requests, a page at a time.
func (a *Adapter) OpenChanges(ctx context.Context, repoID string) ([]codehost.Change, error) {
	base, err := a.repoURL(repoID)
	if err != nil {
		return nil, err
	}
	var out []codehost.Change
	for page := 0; page < maxPages; page++ {
		var list struct {
			Value []prJSON `json:"value"`
		}
		q := url.Values{"searchCriteria.status": {"active"}, "$top": {strconv.Itoa(pageSize)}, "$skip": {strconv.Itoa(page * pageSize)}}
		if err := a.get(ctx, base+"/pullrequests", q, &list); err != nil {
			return nil, fail(err)
		}
		for _, p := range list.Value {
			c, err := a.change(p, repoID)
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		if len(list.Value) < pageSize {
			return out, nil
		}
	}
	return nil, errTooBig
}

// ChangeFiles lists the paths a pull request's newest iteration touches
// (a renamed file counts under both names). A pull request over maxFiles
// files is Files{TooMany: true}: routing then treats it as touching
// everything.
func (a *Adapter) ChangeFiles(ctx context.Context, repoID string, number int) (codehost.Files, error) {
	base, err := a.repoURL(repoID)
	if err != nil {
		return codehost.Files{}, err
	}
	if number <= 0 {
		return codehost.Files{}, codehost.ErrNotFound
	}
	pr := base + "/pullRequests/" + strconv.Itoa(number)
	var its struct {
		Value []struct {
			ID int `json:"id"`
		} `json:"value"`
	}
	if err := a.get(ctx, pr+"/iterations", nil, &its); err != nil {
		return codehost.Files{}, fail(err)
	}
	last := 0
	for _, it := range its.Value {
		last = max(last, it.ID)
	}
	if last == 0 {
		return codehost.Files{}, nil // nothing pushed yet
	}
	seen := map[string]bool{}
	var paths []string
	add := func(p string) {
		if p = strings.TrimPrefix(p, "/"); p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for skip := 0; ; {
		var ch struct {
			Entries []struct {
				OriginalPath string `json:"originalPath"`
				Item         struct {
					Path     string `json:"path"`
					IsFolder bool   `json:"isFolder"`
				} `json:"item"`
			} `json:"changeEntries"`
			NextSkip int `json:"nextSkip"`
			NextTop  int `json:"nextTop"`
		}
		q := url.Values{"$top": {strconv.Itoa(pageSize)}, "$skip": {strconv.Itoa(skip)}}
		if err := a.get(ctx, pr+"/iterations/"+strconv.Itoa(last)+"/changes", q, &ch); err != nil {
			return codehost.Files{}, fail(err)
		}
		for _, e := range ch.Entries {
			if !e.Item.IsFolder {
				add(e.Item.Path)
				add(e.OriginalPath)
			}
		}
		if len(paths) > maxFiles {
			return codehost.Files{TooMany: true}, nil
		}
		if ch.NextTop == 0 && ch.NextSkip == 0 {
			break
		}
		if ch.NextSkip <= skip {
			return codehost.Files{}, errAnswer
		}
		skip = ch.NextSkip
	}
	slices.Sort(paths)
	return codehost.Files{Paths: paths}, nil
}

type buildJSON struct {
	ID            int    `json:"id"`
	BuildNumber   string `json:"buildNumber"`
	Status        string `json:"status"`
	Result        string `json:"result"`
	SourceVersion string `json:"sourceVersion"`
	SourceBranch  string `json:"sourceBranch"`
	QueueTime     string `json:"queueTime"`
	StartTime     string `json:"startTime"`
	FinishTime    string `json:"finishTime"`
	LastChanged   string `json:"lastChangedDate"`
	Reason        string `json:"reason"`
	Definition    struct {
		Name string `json:"name"`
	} `json:"definition"`
	Links struct {
		Web struct {
			Href string `json:"href"`
		} `json:"web"`
	} `json:"_links"`
}

// event is a run's reason. A run a push started is "push", the word the
// core looks for on the default branch; the others keep their own.
func event(reason string) string {
	if reason == "individualCI" || reason == "batchedCI" {
		return "push"
	}
	return reason
}

// run maps a pipeline run. Only "succeeded" is a pass: a run that
// finished with some tasks failed ("partiallySucceeded"), or ended any
// way Mergepace doesn't know, is a failure.
func (a *Adapter) run(b buildJSON) codehost.Run {
	r := codehost.Run{
		ID: strconv.Itoa(b.ID), Name: b.Definition.Name, SHA: strings.ToLower(b.SourceVersion),
		Branch: branchName(b.SourceBranch), Kind: codehost.KindCI, Event: event(b.Reason),
		Started: ts(b.StartTime), Created: ts(b.QueueTime), Finished: ts(b.FinishTime), Updated: ts(b.LastChanged),
	}
	if r.Name == "" {
		r.Name = b.BuildNumber
	}
	if w := b.Links.Web.Href; strings.HasPrefix(w, a.base+"/") {
		r.WebURL = w // a link only ever to the configured organization
	}
	switch b.Status {
	case "notStarted", "postponed":
		r.Status = codehost.RunQueued
	case "completed":
		r.Status = codehost.RunFinished
		switch b.Result {
		case "succeeded":
			r.Result = codehost.RunPassed
		case "canceled":
			r.Result = codehost.RunCancelled
		default:
			r.Result = codehost.RunFailed
		}
	default: // inProgress, cancelling, and anything unknown: not finished
		r.Status = codehost.RunRunning
	}
	return r
}

// builds reads a repository's pipeline runs; the project they live in is
// read from the repository first.
func (a *Adapter) builds(ctx context.Context, repoID string, q url.Values) ([]buildJSON, http.Header, error) {
	base, err := a.repoURL(repoID)
	if err != nil {
		return nil, nil, err
	}
	r, err := a.repo(ctx, base)
	if err != nil {
		return nil, nil, err
	}
	q.Set("repositoryId", strings.ToLower(r.ID))
	q.Set("repositoryType", "TfsGit")
	var list struct {
		Value []buildJSON `json:"value"`
	}
	h, err := a.call(ctx, http.MethodGet, a.base+"/"+url.PathEscape(strings.ToLower(r.Project.ID))+"/_apis/build/builds", q, nil, &list)
	if err != nil {
		return nil, nil, fail(err)
	}
	return list.Value, h, nil
}

// BranchRuns lists the newest pipeline runs on a branch, newest first.
func (a *Adapter) BranchRuns(ctx context.Context, repoID, branch string, n int) ([]codehost.Run, error) {
	if branch == "" || strings.HasPrefix(branch, "refs/") || strings.ContainsFunc(branch, isControl) {
		return nil, codehost.ErrNotFound
	}
	if n <= 0 {
		return nil, nil
	}
	list, _, err := a.builds(ctx, repoID, url.Values{
		"branchName": {"refs/heads/" + branch}, "$top": {strconv.Itoa(min(n, maxRuns))}, "queryOrder": {"queueTimeDescending"},
	})
	if err != nil {
		return nil, err
	}
	out := make([]codehost.Run, 0, len(list))
	for _, b := range list {
		if b.ID > 0 {
			out = append(out, a.run(b))
		}
	}
	return out, nil
}

// continuationHeader is where Azure DevOps puts the token for the next
// page of runs.
const continuationHeader = "X-Ms-Continuationtoken"

// QueuedRuns counts the repository's pipeline runs waiting to start.
func (a *Adapter) QueuedRuns(ctx context.Context, repoID string) (int, error) {
	total, token := 0, ""
	for page := 0; page < maxQueued; page++ {
		q := url.Values{"statusFilter": {"notStarted"}, "$top": {strconv.Itoa(pageSize)}}
		if token != "" {
			q.Set("continuationToken", token)
		}
		list, h, err := a.builds(ctx, repoID, q)
		if err != nil {
			return 0, err
		}
		for _, b := range list {
			if b.ID > 0 {
				total++
			}
		}
		if token = h.Get(continuationHeader); token == "" {
			return total, nil
		}
	}
	return 0, errTooBig
}

var hexSHA = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

// ChangeForCommit finds the pull request a commit belongs to: the one it
// is the head of, else the one it was merged as. ErrNotFound when none.
func (a *Adapter) ChangeForCommit(ctx context.Context, repoID, sha string) (codehost.Change, error) {
	base, err := a.repoURL(repoID)
	if err != nil {
		return codehost.Change{}, err
	}
	if !hexSHA.MatchString(sha) {
		return codehost.Change{}, codehost.ErrNotFound
	}
	sha = strings.ToLower(sha)
	type query struct {
		Items []string `json:"items"`
		Type  string   `json:"type"`
	}
	var res struct {
		Results []map[string][]prJSON `json:"results"`
	}
	body := struct {
		Queries []query `json:"queries"`
	}{[]query{{[]string{sha}, "lastMergeCommit"}, {[]string{sha}, "commit"}}}
	if _, err := a.call(ctx, http.MethodPost, base+"/pullrequestquery", nil, body, &res); err != nil {
		return codehost.Change{}, fail(err)
	}
	var best *codehost.Change
	for _, m := range res.Results {
		for key, list := range m {
			if !strings.EqualFold(key, sha) {
				continue
			}
			for _, p := range list {
				c, err := a.change(p, repoID)
				if err != nil {
					return codehost.Change{}, err
				}
				// Only a pull request whose head or merge commit is sha.
				merge := p.LastMergeCommit != nil && strings.EqualFold(p.LastMergeCommit.CommitID, sha)
				if c.HeadSHA != sha && !merge {
					continue
				}
				if best == nil || rank(c) < rank(*best) || rank(c) == rank(*best) && c.Number < best.Number {
					best = &c
				}
			}
		}
	}
	if best == nil {
		return codehost.Change{}, codehost.ErrNotFound
	}
	return *best, nil
}

// rank orders pull requests for one commit: open first.
func rank(c codehost.Change) int {
	if c.State == codehost.ChangeOpen {
		return 0
	}
	return 1
}

// Reviews lists the reviewers' votes on a pull request as reviews: 10
// (approved) and 5 (approved with suggestions) approve, -5 (waiting for
// the author) and -10 (rejected) ask for changes, no vote is no review.
// A group is no account and its votes are skipped.
//
// Azure DevOps keeps no commit with a vote, so SHA is empty: the vote is
// not known to be for the pull request's newest commit, and a review
// without a commit counts for none.
func (a *Adapter) Reviews(ctx context.Context, repoID string, number int) ([]codehost.Review, error) {
	base, err := a.repoURL(repoID)
	if err != nil {
		return nil, err
	}
	if number <= 0 {
		return nil, codehost.ErrNotFound
	}
	var p prJSON
	if err := a.get(ctx, base+"/pullRequests/"+strconv.Itoa(number), nil, &p); err != nil {
		return nil, fail(err)
	}
	if _, err := a.change(p, repoID); err != nil {
		return nil, err
	}
	var out []codehost.Review
	for _, r := range p.Reviewers {
		if r.IsContainer || !guid.MatchString(r.ID) || r.Vote == 0 {
			continue
		}
		v := codehost.RequestChanges
		if r.Vote > 0 {
			v = codehost.Approve
		}
		out = append(out, codehost.Review{AccountID: strings.ToLower(r.ID), Login: r.UniqueName, Verdict: v})
	}
	slices.SortFunc(out, func(x, y codehost.Review) int { return strings.Compare(x.AccountID, y.AccountID) })
	return out, nil
}

// Notes lists the comments people wrote on a pull request, oldest first.
// System comments (Azure DevOps's own lines about pushes and votes) and
// deleted ones are left out.
func (a *Adapter) Notes(ctx context.Context, repoID string, number int) ([]codehost.Note, error) {
	base, err := a.repoURL(repoID)
	if err != nil {
		return nil, err
	}
	if number <= 0 {
		return nil, codehost.ErrNotFound
	}
	var threads struct {
		Value []struct {
			IsDeleted bool `json:"isDeleted"`
			Comments  []struct {
				Content       string      `json:"content"`
				CommentType   string      `json:"commentType"`
				IsDeleted     bool        `json:"isDeleted"`
				PublishedDate string      `json:"publishedDate"`
				Changed       string      `json:"lastContentUpdatedDate"`
				Author        identityRef `json:"author"`
			} `json:"comments"`
		} `json:"value"`
	}
	if err := a.get(ctx, base+"/pullRequests/"+strconv.Itoa(number)+"/threads", nil, &threads); err != nil {
		return nil, fail(err)
	}
	var out []codehost.Note
	for _, t := range threads.Value {
		if t.IsDeleted {
			continue
		}
		for _, c := range t.Comments {
			if c.IsDeleted || (c.CommentType != "" && c.CommentType != "text") || !guid.MatchString(c.Author.ID) {
				continue
			}
			if len(out) >= maxNotes {
				return nil, errTooBig
			}
			at := ts(c.PublishedDate)
			out = append(out, codehost.Note{AccountID: strings.ToLower(c.Author.ID), Login: c.Author.UniqueName, Body: c.Content, At: at,
				Unedited: !at.IsZero() && ts(c.Changed).Equal(at)})
		}
	}
	slices.SortStableFunc(out, func(x, y codehost.Note) int { return x.At.Compare(y.At) })
	return out, nil
}
