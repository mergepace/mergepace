package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/safe"
)

// The status issue (docs/design/ui, "When you're away") and the one file
// read it needs, for route.RepoFiles and route.StatusIssueWriter.

// NotAllowed says whether GitHub refused because Mergepace lacks a
// permission (route.WriteRefusal). A refusal for a rate limit is a
// *RateLimitError instead, never this.
func (e *Error) NotAllowed() bool { return e.Status == http.StatusForbidden }

// IssuesOff says whether GitHub refused because the repository has issues
// turned off (410 Gone on the issues endpoints).
func (e *Error) IssuesOff() bool {
	return e.Status == http.StatusGone && strings.Contains(e.Path, "/issues")
}

// DefaultHead gives owner/name's default branch and the commit at its
// head (two reads, both answered from the ETag cache when nothing moved).
func (c *Client) DefaultHead(ctx context.Context, owner, name string) (branch, head string, err error) {
	r, err := c.GetRepo(ctx, owner, name)
	if err != nil {
		return "", "", err
	}
	if r.DefaultBranch == "" {
		return "", "", fmt.Errorf("github: %s/%s has no default branch", owner, name)
	}
	head, err = c.BranchHead(ctx, owner, name, r.DefaultBranch)
	if err == nil && head == "" {
		err = fmt.Errorf("github: %s/%s: no head on %s", owner, name, r.DefaultBranch)
	}
	return r.DefaultBranch, head, err
}

// DefaultHeadSince is DefaultHead when the default branch was was at the last
// read: its name and was's head are read at the same time, so the answer
// takes one call's time, not two. When the default branch is another one now,
// its head is read after.
func (c *Client) DefaultHeadSince(ctx context.Context, owner, name, was string) (branch, head string, err error) {
	type answer struct {
		head string
		err  error
	}
	guess := make(chan answer, 1)
	gctx, cancel := context.WithCancel(ctx)
	defer cancel()
	safe.Go("default branch head", func() {
		a := answer{err: errors.New("github: reading the default branch's head ended early")}
		defer func() { guess <- a }()
		a.head, a.err = c.BranchHead(gctx, owner, name, was)
	})
	r, err := c.GetRepo(ctx, owner, name)
	if err != nil {
		return "", "", err
	}
	if r.DefaultBranch != was {
		return c.DefaultHead(ctx, owner, name)
	}
	a := <-guess
	if a.err == nil && a.head == "" {
		a.err = fmt.Errorf("github: %s/%s: no head on %s", owner, name, was)
	}
	return was, a.head, a.err
}

// maxFileBytes bounds ReadFile: the files Mergepace reads are small
// settings files.
const maxFileBytes = 256 << 10

// ReadFile reads path at ref through the contents API. A missing file is
// found false, not an error; a directory, a link or a file over 256 KB is
// an error.
func (c *Client) ReadFile(ctx context.Context, owner, name, ref, path string) ([]byte, bool, error) {
	var out contentsFile
	err := c.get(ctx, contentsPath(owner, name, path)+"?ref="+url.QueryEscape(ref), &out)
	var ge *Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	b, err := out.decode(owner, name, path)
	return b, err == nil, err
}

// FileRead is one answer of ReadFileIfChanged.
type FileRead struct {
	// NotModified: the file is the one the ETag asked about; no body.
	NotModified bool
	// Found is false when there is no such file (not an error).
	Found bool
	// Body is the file, when Found and not NotModified.
	Body []byte
	// ETag is the answer's ETag, "" when it gave none.
	ETag string
}

// ReadFileIfChanged reads path on the default branch, sending etag ("" for
// none) as If-None-Match: a file that hasn't changed answers 304
// (NotModified), which GitHub doesn't count against the limit. Other
// answers and errors are ReadFile's.
func (c *Client) ReadFileIfChanged(ctx context.Context, owner, name, path, etag string) (FileRead, error) {
	p := contentsPath(owner, name, path)
	if err := c.before(ctx, p); err != nil {
		return FileRead{}, err
	}
	req, err := c.newRequest(ctx, http.MethodGet, p, nil)
	if err != nil {
		return FileRead{}, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	release, err := c.acquire(ctx, p)
	if err != nil {
		return FileRead{}, err
	}
	defer release()
	resp, err := c.roundTrip(ctx, c.infoFor(p), req)
	if err != nil {
		return FileRead{}, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && etag != "":
		c.after(ctx, p, resp, nil)
		return FileRead{NotModified: true, Found: true, ETag: etag}, nil
	case resp.StatusCode == http.StatusNotFound:
		c.after(ctx, p, resp, nil)
		return FileRead{ETag: resp.Header.Get("ETag")}, nil
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		buf, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		if lerr := c.after(ctx, p, resp, buf); lerr != nil {
			return FileRead{}, lerr
		}
		return FileRead{}, &Error{Status: resp.StatusCode, Path: p, Body: strings.TrimSpace(string(buf))}
	}
	c.after(ctx, p, resp, nil)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return FileRead{}, err
	}
	var out contentsFile
	if err := json.Unmarshal(body, &out); err != nil {
		return FileRead{}, fmt.Errorf("github: %s in %s/%s came in a form Mergepace can't read", path, owner, name)
	}
	b, err := out.decode(owner, name, path)
	if err != nil {
		return FileRead{}, err
	}
	return FileRead{Found: true, Body: b, ETag: resp.Header.Get("ETag")}, nil
}

// contentsFile is the contents API's answer for one file.
type contentsFile struct {
	Type     string `json:"type"`
	Encoding string `json:"encoding"`
	Size     int    `json:"size"`
	Content  string `json:"content"`
}

func (f contentsFile) decode(owner, name, path string) ([]byte, error) {
	switch {
	case f.Type != "file":
		return nil, fmt.Errorf("github: %s in %s/%s is not a file", path, owner, name)
	case f.Size > maxFileBytes:
		return nil, fmt.Errorf("github: %s in %s/%s is larger than %d KB", path, owner, name, maxFileBytes>>10)
	case f.Encoding != "base64":
		return nil, fmt.Errorf("github: %s in %s/%s came in an unknown encoding", path, owner, name)
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
	if err != nil {
		return nil, fmt.Errorf("github: %s in %s/%s: %w", path, owner, name, err)
	}
	return b, nil
}

// IssueWriter keeps the status issue on GitHub (route.StatusIssueWriter).
// Author gives the login Mergepace's own issues are opened by (a GitHub
// App's is "<slug>[bot]"): only issues it opened are found, so nobody can
// hand Mergepace an issue to overwrite by giving it the same title. While
// Author gives "", nothing is found and nothing is opened (fail closed).
type IssueWriter struct {
	C      *Client
	Author func(ctx context.Context) string
}

// maxIssuePages bounds FindIssue, which is for the status issue: Mergepace
// opens one of those per repository, so it is found among a few pages.
// Flaky test issues can be many, so FindTitledIssue looks them up by title.
const maxIssuePages = 5

// errNoAuthor stops IssueWriter while it can't tell its own issues.
var errNoAuthor = errors.New("github: the app's own login isn't known yet")

// FindIssue finds the newest issue Author opened with exactly title, open
// or closed; number is 0 when there is none.
func (w IssueWriter) FindIssue(ctx context.Context, owner, name, title string) (int, bool, string, error) {
	author := w.author(ctx)
	if author == "" {
		return 0, false, "", errNoAuthor
	}
	for page := 1; page <= maxIssuePages; page++ {
		var batch []struct {
			Issue
			State string `json:"state"`
			User  struct {
				Login string `json:"login"`
			} `json:"user"`
		}
		path := fmt.Sprintf("%s/issues?state=all&creator=%s&sort=created&direction=desc&per_page=100&page=%d",
			repoPath(owner, name), url.QueryEscape(author), page)
		if err := w.C.get(ctx, path, &batch); err != nil {
			return 0, false, "", err
		}
		for _, i := range batch {
			if i.PullRequest == nil && i.Title == title && strings.EqualFold(i.User.Login, author) {
				return i.Number, i.State == "open", i.Body, nil
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	return 0, false, "", nil
}

// CreateIssue opens an issue with title and body.
func (w IssueWriter) CreateIssue(ctx context.Context, owner, name, title, body string) (int, error) {
	if w.author(ctx) == "" {
		return 0, errNoAuthor
	}
	var out struct {
		Number int `json:"number"`
	}
	err := w.C.send(ctx, http.MethodPost, repoPath(owner, name)+"/issues", map[string]string{"title": title, "body": body}, &out)
	if err == nil && out.Number == 0 {
		err = errors.New("github: the new issue has no number")
	}
	return out.Number, err
}

// EditIssue sets issue number's body and opens or closes it.
func (w IssueWriter) EditIssue(ctx context.Context, owner, name string, number int, body string, open bool) error {
	in := map[string]string{"body": body, "state": "closed"}
	if open {
		in["state"] = "open"
	} else {
		in["state_reason"] = "completed"
	}
	return w.C.send(ctx, http.MethodPatch, fmt.Sprintf("%s/issues/%d", repoPath(owner, name), number), in, nil)
}

// CloseIssue closes issue or pull request number (GitHub keeps both
// under issues), leaving its body as it is.
func (w IssueWriter) CloseIssue(ctx context.Context, owner, name string, number int) error {
	return w.setState(ctx, owner, name, number, "closed")
}

// ReopenIssue opens issue number again, leaving its body as it is.
func (w IssueWriter) ReopenIssue(ctx context.Context, owner, name string, number int) error {
	return w.setState(ctx, owner, name, number, "open")
}

// setState sets issue number's state, leaving its body as it is.
func (w IssueWriter) setState(ctx context.Context, owner, name string, number int, state string) error {
	return w.C.send(ctx, http.MethodPatch, fmt.Sprintf("%s/issues/%d", repoPath(owner, name), number), map[string]string{"state": state}, nil)
}

func (w IssueWriter) author(ctx context.Context) string {
	if w.Author == nil || w.C == nil {
		return ""
	}
	return strings.TrimSpace(w.Author(ctx))
}

// OpenIssue opens an issue with title, body and labels (route.FlakyIssues).
func (w IssueWriter) OpenIssue(ctx context.Context, owner, name, title, body string, labels []string) (int, error) {
	if w.author(ctx) == "" {
		return 0, errNoAuthor
	}
	in := map[string]any{"title": title, "body": body}
	if len(labels) > 0 {
		in["labels"] = labels
	}
	var out struct {
		Number int `json:"number"`
	}
	err := w.C.send(ctx, http.MethodPost, repoPath(owner, name)+"/issues", in, &out)
	if err == nil && out.Number == 0 {
		err = errors.New("github: the new issue has no number")
	}
	return out.Number, err
}

// AddComment adds a comment to issue number.
func (w IssueWriter) AddComment(ctx context.Context, owner, name string, number int, body string) error {
	if w.author(ctx) == "" {
		return errNoAuthor
	}
	return w.C.send(ctx, http.MethodPost, fmt.Sprintf("%s/issues/%d/comments", repoPath(owner, name), number), map[string]string{"body": body}, nil)
}

// ActiveSince says whether Author opened issue number, or wrote a comment
// on it, at or after since. The comments are listed with GitHub's own
// "since" filter, so one page of 100 is enough to answer.
func (w IssueWriter) ActiveSince(ctx context.Context, owner, name string, number int, since time.Time) (bool, error) {
	author := w.author(ctx)
	if author == "" {
		return false, errNoAuthor
	}
	var issue struct {
		CreatedAt time.Time `json:"created_at"`
		User      struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	if err := w.C.get(ctx, fmt.Sprintf("%s/issues/%d", repoPath(owner, name), number), &issue); err != nil {
		return false, err
	}
	if strings.EqualFold(issue.User.Login, author) && !issue.CreatedAt.Before(since) {
		return true, nil
	}
	var comments []Comment
	path := fmt.Sprintf("%s/issues/%d/comments?per_page=100&since=%s", repoPath(owner, name), number, url.QueryEscape(since.UTC().Format(time.RFC3339)))
	if err := w.C.get(ctx, path, &comments); err != nil {
		return false, err
	}
	for _, c := range comments {
		if strings.EqualFold(c.User.Login, author) && !c.CreatedAt.Before(since) {
			return true, nil
		}
	}
	return false, nil
}

// FindTitledIssue finds the newest issue Author opened with exactly title,
// open or closed, however many other issues Author opened since
// (route.FlakyIssues). It searches by title, and also reads the newest
// page of Author's issues, because a search finds a new issue a little
// late. Every candidate is checked for the exact title, the author and
// that it is not a pull request; number is 0 when there is none.
func (w IssueWriter) FindTitledIssue(ctx context.Context, owner, name, title string) (int, bool, error) {
	return w.findTitled(ctx, owner, name, title, func(Issue) bool { return true })
}

// findTitled is FindTitledIssue, taking only the candidates keep also
// accepts.
func (w IssueWriter) findTitled(ctx context.Context, owner, name, title string, keep func(Issue) bool) (int, bool, error) {
	author := w.author(ctx)
	if author == "" {
		return 0, false, errNoAuthor
	}
	type found struct {
		Issue
		State string `json:"state"`
	}
	pick := func(list []found) (int, bool, bool) {
		best, open := 0, false
		for _, i := range list {
			if i.PullRequest == nil && i.Title == title && strings.EqualFold(i.User.Login, author) && i.Number > best && keep(i.Issue) {
				best, open = i.Number, i.State == "open"
			}
		}
		return best, open, best != 0
	}
	var res struct {
		Items []found `json:"items"`
	}
	q := fmt.Sprintf("repo:%s/%s is:issue author:%s in:title %q", owner, name, author, title)
	if err := w.C.get(ctx, "/search/issues?per_page=30&q="+url.QueryEscape(q), &res); err != nil {
		return 0, false, err
	}
	if n, open, ok := pick(res.Items); ok {
		return n, open, nil
	}
	var recent []found
	path := fmt.Sprintf("%s/issues?state=all&creator=%s&sort=created&direction=desc&per_page=100", repoPath(owner, name), url.QueryEscape(author))
	if err := w.C.get(ctx, path, &recent); err != nil {
		return 0, false, err
	}
	n, open, _ := pick(recent)
	return n, open, nil
}

// The tasks Mergepace writes for a planner run as GitHub issues (tasks
// design, "Mergepace writes the planner's tasks"; #627): plannertask.Host,
// with repo as owner/name and refs as "#N".

// FindTask finds the issue Author opened in repo with exactly title and
// body, open or closed, as "#N"; "" when there is none. Only an issue with
// the very text is taken, so a task of another run with the same title is
// never taken for this one.
func (w IssueWriter) FindTask(ctx context.Context, repo, title, body string) (string, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	n, _, err := w.findTitled(ctx, owner, name, title, func(i Issue) bool { return i.Body == body })
	if err != nil || n == 0 {
		return "", err
	}
	return "#" + strconv.Itoa(n), nil
}

// OpenTask opens an issue in repo with title, body and labels, as "#N".
// GitHub drops the labels of an account that may not set them without
// saying so, so a label missing from its answer is an error that names
// it: the issue is open then, and isn't handed out without that label.
func (w IssueWriter) OpenTask(ctx context.Context, repo, title, body string, labels []string) (string, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	if w.author(ctx) == "" {
		return "", errNoAuthor
	}
	in := map[string]any{"title": title, "body": body, "labels": labels}
	var out Issue
	if err := w.C.send(ctx, http.MethodPost, repoPath(owner, name)+"/issues", in, &out); err != nil {
		return "", err
	}
	if out.Number == 0 {
		return "", errors.New("github: the new issue has no number")
	}
	ref := "#" + strconv.Itoa(out.Number)
	for _, l := range labels {
		if !slices.ContainsFunc(out.Labels, func(got Label) bool { return strings.EqualFold(got.Name, l) }) {
			return "", &LabelDroppedError{Ref: ref, Label: l}
		}
	}
	return ref, nil
}

// LabelDroppedError says GitHub opened the issue Ref without Label.
type LabelDroppedError struct{ Ref, Label string }

func (e *LabelDroppedError) Error() string {
	return "github: opened " + e.Ref + " without the label " + e.Label
}

// DroppedLabel is the label GitHub didn't add.
func (e *LabelDroppedError) DroppedLabel() string { return e.Label }

// HasTask says whether ref ("#N", mine) is an issue or pull request of
// repo. A ref of another form isn't mine, and costs no read.
func (w IssueWriter) HasTask(ctx context.Context, repo, ref string) (has, mine bool, err error) {
	n, ok := issueRef(ref)
	if !ok {
		return false, false, nil
	}
	owner, name, err := splitRepo(repo)
	if err != nil {
		return false, true, err
	}
	var out struct {
		Number int `json:"number"`
	}
	err = w.C.get(ctx, fmt.Sprintf("%s/issues/%d", repoPath(owner, name), n), &out)
	if errors.Is(err, ErrNotFound) {
		return false, true, nil
	}
	if err != nil {
		return false, true, err
	}
	return out.Number == n, true, nil
}

// issueRef reads "#N" as N.
func issueRef(ref string) (int, bool) {
	digits, ok := strings.CutPrefix(strings.TrimSpace(ref), "#")
	if !ok || digits == "" || len(digits) > 10 || strings.TrimLeft(digits, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	return n, err == nil && n > 0
}
