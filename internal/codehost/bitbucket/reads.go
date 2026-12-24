package bitbucket

import (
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

// pageLen is how many items one page asks for (Bitbucket's most is 100,
// and 500 for a diffstat).
const (
	pageLen     = 50
	diffPageLen = 500
	// maxRuns is the most runs BranchRuns asks for.
	maxRuns = 100
)

// pipelinesFile is where Bitbucket Pipelines are defined.
const pipelinesFile = "bitbucket-pipelines.yml"

// commitHash is a full or shortened commit hash.
var commitHash = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

// repoURL is the API address of a repository read before (by Repo), with
// more segments after it. Both halves are UUIDs, which Bitbucket takes
// wherever it takes a name. A repository not read before, or an ID that
// isn't a UUID, is ErrNotFound.
func (a *Adapter) repoURL(repoID string, more ...string) (string, error) {
	ws, ok := a.known(repoID)
	if !ok || !uuid.MatchString(repoID) {
		return "", codehost.ErrNotFound
	}
	return a.url(append([]string{"repositories", ws, repoID}, more...)...), nil
}

// withQuery adds a query to an address.
func withQuery(u string, q url.Values) string { return u + "?" + q.Encode() }

// list reads a paged list (Bitbucket's "values" and "next"). More is true
// when the list was longer than Mergepace reads.
func list[T any](ctx context.Context, a *Adapter, u string) (integration.Page[T], error) {
	return listUntil[T](ctx, a, u, nil)
}

// listUntil is list that asks for no further page once last says the page
// just read (never an empty one) is the last it needs.
func listUntil[T any](ctx context.Context, a *Adapter, u string, last func([]T) bool) (integration.Page[T], error) {
	first, err := a.request(ctx, u)
	if err != nil {
		return integration.Page[T]{}, err
	}
	page, err := integration.Pages(ctx, a.client, first, func(resp *integration.Response) ([]T, string, error) {
		var body struct {
			Values []T    `json:"values"`
			Next   string `json:"next"`
		}
		if err := json.Unmarshal(resp.Body, &body); err != nil {
			return nil, "", errUnreadable
		}
		if last != nil && len(body.Values) > 0 && last(body.Values) {
			body.Next = ""
		}
		return body.Values, body.Next, nil
	})
	return page, fail(err)
}

type userJSON struct {
	UUID     string `json:"uuid"`
	Type     string `json:"type"`
	Nickname string `json:"nickname"`
	Username string `json:"username"`
}

// id is the account's ID everywhere the adapter names a person: its UUID,
// the one a sign-in gives (Identity.ID) and Role takes. An answer without
// a valid UUID names nobody ("").
func (u userJSON) id() string {
	if uuid.MatchString(u.UUID) {
		return u.UUID
	}
	return ""
}

// login is the name shown for the account, the one a sign-in gives
// (Identity.Login): its nickname, or its username when it has none. When
// neither is usable it is the UUID, so a person is never shown as nobody.
// It is for display only: matching a person is by id.
func (u userJSON) login() string {
	if n := text(u.Nickname); n != "" {
		return n
	}
	if n := text(u.Username); n != "" {
		return n
	}
	return u.id()
}

type branchJSON struct {
	Branch struct {
		Name string `json:"name"`
	} `json:"branch"`
	Commit     struct{ Hash string } `json:"commit"`
	Repository *struct {
		UUID string `json:"uuid"`
	} `json:"repository"`
}

type prJSON struct {
	ID          int        `json:"id"`
	Title       string     `json:"title"`
	State       string     `json:"state"`
	Draft       bool       `json:"draft"`
	Author      userJSON   `json:"author"`
	Source      branchJSON `json:"source"`
	Destination branchJSON `json:"destination"`
	CreatedOn   string     `json:"created_on"`
	UpdatedOn   string     `json:"updated_on"`
	Links       struct {
		HTML struct {
			Href string `json:"href"`
		} `json:"html"`
	} `json:"links"`
}

// when reads a time Bitbucket wrote; zero when it isn't one.
func when(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// change turns a pull request into a Change; false for one without a
// number.
func (a *Adapter) change(p prJSON) (codehost.Change, bool) {
	if p.ID <= 0 {
		return codehost.Change{}, false
	}
	state := codehost.ChangeClosed // a state it doesn't know isn't open
	switch p.State {
	case "OPEN":
		state = codehost.ChangeOpen
	case "MERGED":
		state = codehost.ChangeMerged
	}
	web := p.Links.HTML.Href
	if !strings.HasPrefix(web, a.web+"/") {
		web = "" // a link only ever to the configured site
	}
	// A change from a fork, a deleted fork, or one whose repositories
	// aren't told is never taken for the repository's own.
	src, dst := p.Source.Repository, p.Destination.Repository
	fork := src == nil || dst == nil || !uuid.MatchString(src.UUID) || !strings.EqualFold(src.UUID, dst.UUID)
	return codehost.Change{
		Number: p.ID, Ref: a.Info().Nouns.ChangeRef(p.ID), Title: p.Title,
		Head: p.Source.Branch.Name, HeadSHA: p.Source.Commit.Hash, Base: p.Destination.Branch.Name,
		AuthorID: p.Author.id(), AuthorLogin: p.Author.login(),
		AuthorIsBot: p.Author.Type != "user", // an app user, or an account it doesn't know
		Draft:       p.Draft, State: state, WebURL: web, FromFork: fork,
		Created: when(p.CreatedOn), Updated: when(p.UpdatedOn),
	}, true
}

// OpenChanges lists a repository's open pull requests. It fails closed:
// when there are more than Mergepace reads, it is an error, never a
// shorter list.
func (a *Adapter) OpenChanges(ctx context.Context, repoID string) ([]codehost.Change, error) {
	u, err := a.repoURL(repoID, "pullrequests")
	if err != nil {
		return nil, err
	}
	q := url.Values{"state": {"OPEN"}, "pagelen": {strconv.Itoa(pageLen)}}
	page, err := list[prJSON](ctx, a, withQuery(u, q))
	if err != nil {
		return nil, err
	}
	if page.More {
		return nil, errTooMany
	}
	var out []codehost.Change
	for _, p := range page.Items {
		if c, ok := a.change(p); ok && c.State == codehost.ChangeOpen {
			out = append(out, c)
		}
	}
	return out, nil
}

type diffstatJSON struct {
	Old *struct{ Path string } `json:"old"`
	New *struct{ Path string } `json:"new"`
}

// follow makes read's call to u, and once more where Bitbucket sends it:
// a pull request's diffstat answers with a redirect to the diffstat of its
// two commits. It goes only to a repository's address on the configured
// API, so the token never leaves it; any other redirect is the error it was.
func (a *Adapter) follow(u string, read func(u string) error) error {
	err := read(u)
	var ie *integration.Error
	if !errors.As(err, &ie) || !strings.HasPrefix(ie.Location, a.api+"/repositories/") || strings.Contains(ie.Location, "/../") {
		return err
	}
	return read(ie.Location)
}

// ChangeFiles lists the paths a pull request touches (its diffstat: a
// rename counts for both paths). More than Mergepace reads is reported as
// Files.TooMany, so routing treats the change as touching everything.
func (a *Adapter) ChangeFiles(ctx context.Context, repoID string, number int) (codehost.Files, error) {
	if number <= 0 {
		return codehost.Files{}, codehost.ErrNotFound
	}
	u, err := a.repoURL(repoID, "pullrequests", strconv.Itoa(number), "diffstat")
	if err != nil {
		return codehost.Files{}, err
	}
	var page integration.Page[diffstatJSON]
	err = a.follow(withQuery(u, url.Values{"pagelen": {strconv.Itoa(diffPageLen)}}), func(u string) error {
		page, err = list[diffstatJSON](ctx, a, u)
		return err
	})
	if err != nil {
		return codehost.Files{}, err
	}
	paths := diffPaths(page.Items)
	return codehost.Files{Paths: paths, TooMany: page.More}, nil
}

// diffPaths is the paths of a diffstat, once each: a rename counts for
// both its old and new path.
func diffPaths(items []diffstatJSON) []string {
	seen := map[string]bool{}
	var paths []string
	add := func(p *struct{ Path string }) {
		if p != nil && p.Path != "" && !seen[p.Path] {
			seen[p.Path] = true
			paths = append(paths, p.Path)
		}
	}
	for _, d := range items {
		add(d.Old)
		add(d.New)
	}
	return paths
}

type pipelineJSON struct {
	UUID        string `json:"uuid"`
	CreatedOn   string `json:"created_on"`
	CompletedOn string `json:"completed_on"`
	State       struct {
		Name   string `json:"name"`
		Result *struct {
			Name string `json:"name"`
		} `json:"result"`
	} `json:"state"`
	Target struct {
		RefName string `json:"ref_name"`
		Commit  struct {
			Hash string `json:"hash"`
		} `json:"commit"`
	} `json:"target"`
	Trigger struct {
		Name string `json:"name"`
	} `json:"trigger"`
}

// run turns a pipeline into a Run. Every pipeline of a repository shares
// one name: names tell workflows apart, not runs.
func (p pipelineJSON) run() codehost.Run {
	r := codehost.Run{
		ID: p.UUID, Name: "Pipeline", SHA: p.Target.Commit.Hash, Branch: p.Target.RefName,
		Kind: codehost.KindCI, Event: strings.ToLower(p.Trigger.Name), WorkflowPath: pipelinesFile, Attempt: 1,
		Started: when(p.CreatedOn), Created: when(p.CreatedOn), Finished: when(p.CompletedOn),
	}
	r.Updated = r.Started
	if !r.Finished.IsZero() {
		r.Updated = r.Finished
	}
	switch p.State.Name {
	case "PENDING":
		r.Status = codehost.RunQueued
	case "COMPLETED":
		r.Status = codehost.RunFinished
		// A result it doesn't know is not a pass.
		r.Result = codehost.RunFailed
		if p.State.Result != nil {
			switch p.State.Result.Name {
			case "SUCCESSFUL":
				r.Result = codehost.RunPassed
			case "STOPPED":
				r.Result = codehost.RunCancelled
			}
		}
	default: // IN_PROGRESS, and a state it doesn't know: not finished
		r.Status = codehost.RunRunning
	}
	return r
}

// Bitbucket takes no "q" on its pipelines list: it ignores one and answers
// with every pipeline. The list is filtered with plain parameters
// (target.ref_name, target.commit.hash, status) and sorted.

// BranchRuns lists the newest n pipelines on a branch (at most 100),
// newest first.
func (a *Adapter) BranchRuns(ctx context.Context, repoID, branch string, n int) ([]codehost.Run, error) {
	u, err := a.repoURL(repoID, "pipelines")
	if err != nil {
		return nil, err
	}
	if branch == "" || n <= 0 {
		return nil, nil
	}
	n = min(n, maxRuns)
	q := url.Values{"sort": {"-created_on"}, "pagelen": {strconv.Itoa(n)}, "target.ref_name": {branch}}
	first, err := a.request(ctx, withQuery(u, q))
	if err != nil {
		return nil, err
	}
	var body struct {
		Values []pipelineJSON `json:"values"`
	}
	if _, err := a.client.JSON(ctx, first, nil, &body); err != nil {
		return nil, fail(err)
	}
	var out []codehost.Run
	for _, p := range body.Values {
		// The filter is sent and checked again: another branch's run
		// never counts.
		if p.Target.RefName != branch || p.UUID == "" {
			continue
		}
		out = append(out, p.run())
		if len(out) == n {
			break
		}
	}
	return out, nil
}

// QueuedRuns counts the pipelines waiting to start. A queue longer than
// Mergepace reads is counted up to what it read.
func (a *Adapter) QueuedRuns(ctx context.Context, repoID string) (int, error) {
	u, err := a.repoURL(repoID, "pipelines")
	if err != nil {
		return 0, err
	}
	q := url.Values{"pagelen": {strconv.Itoa(pageLen)}, "status": {"PENDING"}}
	page, err := list[pipelineJSON](ctx, a, withQuery(u, q))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range page.Items {
		if p.State.Name == "PENDING" {
			n++
		}
	}
	return n, nil
}

// ChangeForCommit finds the pull request a commit belongs to: an open one
// first, else the one updated last. ErrNotFound when there is none.
func (a *Adapter) ChangeForCommit(ctx context.Context, repoID, sha string) (codehost.Change, error) {
	if !commitHash.MatchString(sha) {
		return codehost.Change{}, codehost.ErrNotFound
	}
	u, err := a.repoURL(repoID, "commit", sha, "pullrequests")
	if err != nil {
		return codehost.Change{}, err
	}
	page, err := list[prJSON](ctx, a, withQuery(u, url.Values{"pagelen": {strconv.Itoa(pageLen)}}))
	if err != nil {
		return codehost.Change{}, err
	}
	var best codehost.Change
	var found bool
	for _, p := range page.Items {
		c, ok := a.change(p)
		if !ok {
			continue
		}
		better := !found ||
			c.State == codehost.ChangeOpen && best.State != codehost.ChangeOpen ||
			c.State == best.State && c.Updated.After(best.Updated)
		if better {
			best, found = c, true
		}
	}
	if !found {
		return codehost.Change{}, codehost.ErrNotFound
	}
	return best, nil
}

type participantJSON struct {
	User          userJSON `json:"user"`
	Role          string   `json:"role"`
	Approved      bool     `json:"approved"`
	State         string   `json:"state"`
	ParticipateOn string   `json:"participated_on"`
}

// Reviews lists the reviewers' verdicts on a pull request: an approval, or
// a request for changes. Bitbucket doesn't tie an approval to a commit, so
// one counts for the head only when it was given after Bitbucket first saw
// the head (its earliest pipeline); an earlier one, or one when that time
// isn't known, has no commit (SHA ""), the stricter reading. The commit's
// own date is never used: its author sets it.
func (a *Adapter) Reviews(ctx context.Context, repoID string, number int) ([]codehost.Review, error) {
	if number <= 0 {
		return nil, codehost.ErrNotFound
	}
	u, err := a.repoURL(repoID, "pullrequests", strconv.Itoa(number))
	if err != nil {
		return nil, err
	}
	var pr struct {
		Source       branchJSON        `json:"source"`
		Participants []participantJSON `json:"participants"`
	}
	if err := a.get(ctx, u, &pr); err != nil {
		return nil, err
	}
	var out []codehost.Review
	var head string
	var made time.Time
	for _, p := range pr.Participants {
		var v codehost.Verdict
		switch {
		case p.State == "changes_requested":
			v = codehost.RequestChanges
		case p.Approved || p.State == "approved":
			v = codehost.Approve
		default:
			continue
		}
		if p.User.id() == "" {
			continue
		}
		if v == codehost.Approve && head == "" {
			if head, err = a.commit(ctx, repoID, pr.Source.Commit.Hash); err != nil {
				return nil, err
			}
			if made, err = a.pushed(ctx, repoID, head, pr.Source.Branch.Name); err != nil {
				return nil, err
			}
		}
		at := when(p.ParticipateOn)
		r := codehost.Review{AccountID: p.User.id(), Login: p.User.login(), Verdict: v, At: at}
		if v == codehost.Approve && !at.IsZero() && !made.IsZero() && !at.Before(made) {
			r.SHA = head
		}
		out = append(out, r)
	}
	return out, nil
}

// commit reads a commit's full hash. Its date is never used: the commit's
// author writes it.
func (a *Adapter) commit(ctx context.Context, repoID, hash string) (string, error) {
	if !commitHash.MatchString(hash) {
		return "", codehost.ErrNotFound
	}
	u, err := a.repoURL(repoID, "commit", hash)
	if err != nil {
		return "", err
	}
	var c struct {
		Hash string `json:"hash"`
	}
	if err := a.get(ctx, u, &c); err != nil {
		return "", err
	}
	if !commitHash.MatchString(c.Hash) {
		return "", errUnreadable
	}
	return c.Hash, nil
}

// pushed is when Bitbucket first saw the head commit on the pull request's
// branch: the creation time of the earliest pipeline for that commit on
// that branch, a time its author can't set. Zero when there is none, and
// then no approval counts for the commit.
func (a *Adapter) pushed(ctx context.Context, repoID, hash, branch string) (time.Time, error) {
	u, err := a.repoURL(repoID, "pipelines")
	if err != nil {
		return time.Time{}, err
	}
	q := url.Values{"pagelen": {strconv.Itoa(pageLen)}, "sort": {"created_on"},
		"target.commit.hash": {hash}}
	page, err := list[pipelineJSON](ctx, a, withQuery(u, q))
	if err != nil {
		return time.Time{}, err
	}
	var first time.Time
	for _, p := range page.Items {
		t := when(p.CreatedOn)
		if p.Target.RefName != branch || !strings.EqualFold(p.Target.Commit.Hash, hash) || t.IsZero() {
			continue
		}
		if first.IsZero() || t.Before(first) {
			first = t
		}
	}
	return first, nil // sorted oldest first, so a longer list changes nothing
}

// Notes lists a pull request's comments, oldest first, without the deleted
// ones. They decide verdicts, so a list longer than Mergepace reads is an
// error, never a shorter list.
func (a *Adapter) Notes(ctx context.Context, repoID string, number int) ([]codehost.Note, error) {
	if number <= 0 {
		return nil, codehost.ErrNotFound
	}
	u, err := a.repoURL(repoID, "pullrequests", strconv.Itoa(number), "comments")
	if err != nil {
		return nil, err
	}
	type comment struct {
		Deleted bool `json:"deleted"`
		Content struct {
			Raw string `json:"raw"`
		} `json:"content"`
		User      userJSON `json:"user"`
		CreatedOn string   `json:"created_on"`
		UpdatedOn string   `json:"updated_on"`
	}
	page, err := list[comment](ctx, a, withQuery(u, url.Values{"pagelen": {"100"}, "sort": {"created_on"}}))
	if err != nil {
		return nil, err
	}
	if page.More {
		return nil, errTooMany
	}
	var out []codehost.Note
	for _, c := range page.Items {
		if c.Deleted || c.User.id() == "" {
			continue
		}
		at := when(c.CreatedOn)
		out = append(out, codehost.Note{AccountID: c.User.id(), Login: c.User.login(), Body: c.Content.Raw, At: at,
			Unedited: !at.IsZero() && when(c.UpdatedOn).Equal(at)})
	}
	return out, nil
}
