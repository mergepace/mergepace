package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// Issue is an open issue used as a task.
type Issue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	HTMLURL   string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"` // when the issue was written
	UpdatedAt time.Time `json:"updated_at"` // when it last changed (a comment, a label, an edit)
	Labels    []Label   `json:"labels"`
	// Assignees are the accounts the issue is assigned to, read in the
	// same call as the rest (an agent started by assigning it an issue
	// is one).
	Assignees []Assignee `json:"assignees"`
	// AuthorAssociation is how the issue's author is tied to the
	// repository: OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, NONE, …
	AuthorAssociation string `json:"author_association"`
	User              struct {
		Login string `json:"login"`
	} `json:"user"`
	PullRequest *struct {
		URL string `json:"url"`
	} `json:"pull_request"`
}

// Assignee is one account an issue is assigned to.
type Assignee struct {
	Login string `json:"login"`
}

// Label is one of an issue's or a pull request's labels.
type Label struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// OpenIssues lists open issues (not pull requests) carrying label, oldest
// first so tasks are handed out in the order they were written.
func (c *Client) OpenIssues(ctx context.Context, owner, name, label string) ([]Issue, error) {
	var out []Issue
	for page := 1; page <= 10; page++ {
		var batch []Issue
		path := repoPath(owner, name) + fmt.Sprintf("/issues?state=open&labels=%s&sort=created&direction=asc&per_page=100&page=%d",
			url.QueryEscape(label), page)
		if err := c.get(ctx, path, &batch); err != nil {
			return nil, err
		}
		for _, i := range batch {
			if i.PullRequest == nil {
				out = append(out, i)
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

// maxRecentLabelled caps RecentLabelled's n: one page of the list.
const maxRecentLabelled = 100

// RecentLabelled lists the n most recently updated open issues and pull
// requests carrying label (pull requests have PullRequest set), newest
// first, in one read: n is at least 1 and at most maxRecentLabelled.
func (c *Client) RecentLabelled(ctx context.Context, owner, name, label string, n int) ([]Issue, error) {
	n = min(max(n, 1), maxRecentLabelled)
	var out []Issue
	path := repoPath(owner, name) + fmt.Sprintf("/issues?state=open&labels=%s&sort=updated&direction=desc&per_page=%d&page=1",
		url.QueryEscape(label), n)
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return out[:min(len(out), n)], nil
}

// labelEventPages is how many pages of 100 events LabelAdders reads at most.
const labelEventPages = 3

// LabelAdders lists, from an issue's events, the accounts that added each
// label: label name in lower case → logins, in the order they added it.
// It reads at most labelEventPages pages of 100 events; labels added after
// that aren't listed, so the answer can only be stricter, never looser.
// Accounts GitHub no longer knows (no actor) are left out.
func (c *Client) LabelAdders(ctx context.Context, owner, name string, number int) (map[string][]string, error) {
	out := map[string][]string{}
	for page := 1; page <= labelEventPages; page++ {
		var batch []struct {
			Event string `json:"event"`
			Actor *struct {
				Login string `json:"login"`
			} `json:"actor"`
			Label *struct {
				Name string `json:"name"`
			} `json:"label"`
		}
		path := repoPath(owner, name) + fmt.Sprintf("/issues/%d/events?per_page=100&page=%d", number, page)
		if err := c.get(ctx, path, &batch); err != nil {
			return nil, err
		}
		for _, e := range batch {
			if e.Event != "labeled" || e.Label == nil || e.Actor == nil || e.Actor.Login == "" {
				continue
			}
			l := strings.ToLower(strings.TrimSpace(e.Label.Name))
			if !slices.Contains(out[l], e.Actor.Login) {
				out[l] = append(out[l], e.Actor.Login)
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

// IssueState returns "open" or "closed" for one issue or pull request (the
// issues endpoint answers for both; a pull request stays "open" until it is
// merged or closed). An issue that is missing (404), deleted (410), moved to
// another repository, or in a state other than those two is an error, so
// callers can tell "done" from "can't read it". A 404 or 410 also satisfies
// errors.Is(err, ErrNotFound): the issue isn't there, rather than a read
// that failed.
func (c *Client) IssueState(ctx context.Context, owner, name string, number int) (string, error) {
	var out struct {
		Number        int    `json:"number"`
		State         string `json:"state"`
		RepositoryURL string `json:"repository_url"`
	}
	path := repoPath(owner, name) + "/issues/" + strconv.Itoa(number)
	if err := c.get(ctx, path, &out); err != nil {
		return "", err
	}
	// A moved issue answers with a redirect to its new home, which the
	// client follows (redirect.go); its state there says nothing about this
	// repository.
	if out.Number != number || (out.RepositoryURL != "" &&
		!strings.HasSuffix(strings.ToLower(out.RepositoryURL), strings.ToLower(repoPath(owner, name)))) {
		return "", fmt.Errorf("github: %s: the issue was moved to another repository", path)
	}
	switch out.State {
	case "open", "closed":
		return out.State, nil
	}
	return "", fmt.Errorf("github: %s: unknown issue state %q", path, out.State)
}

// ReadyTask reads one issue again and reports whether it is still a task:
// an open issue (not a pull request) in this repository that carries label
// and not question, the label of an unanswered question, is assigned to
// no one and carries none of held, the labels that mean another agent has
// it (GitHub compares label names ignoring case; an empty question checks
// nothing). An issue
// that is missing (404), deleted (410) or moved to another repository isn't
// one; only a failure to read it is an error.
func (c *Client) ReadyTask(ctx context.Context, owner, name string, number int, label, question string, held []string) (bool, error) {
	var out struct {
		Number        int    `json:"number"`
		State         string `json:"state"`
		RepositoryURL string `json:"repository_url"`
		PullRequest   *struct {
			URL string `json:"url"`
		} `json:"pull_request"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Assignees []Assignee `json:"assignees"`
	}
	path := repoPath(owner, name) + "/issues/" + strconv.Itoa(number)
	if err := c.get(ctx, path, &out); err != nil {
		var ge *Error
		if errors.As(err, &ge) && (ge.Status == http.StatusNotFound || ge.Status == http.StatusGone) {
			return false, nil
		}
		return false, err
	}
	if out.Number != number || out.State != "open" || out.PullRequest != nil || (out.RepositoryURL != "" &&
		!strings.HasSuffix(strings.ToLower(out.RepositoryURL), strings.ToLower(repoPath(owner, name)))) {
		return false, nil
	}
	if len(out.Assignees) > 0 {
		return false, nil // assigned: someone, or another agent, has it
	}
	ready := false
	for _, l := range out.Labels {
		if question != "" && strings.EqualFold(l.Name, question) {
			return false, nil
		}
		for _, h := range held {
			if h != "" && strings.EqualFold(l.Name, h) {
				return false, nil
			}
		}
		if strings.EqualFold(l.Name, label) {
			ready = true
		}
	}
	return ready, nil
}

// OpenPulls lists all open pull requests, with the issues each one's
// description says it closes (Closes) or is part of (PartOf), the
// Mergepace tasks it says it fixes (Fixes) and the refs of any source it
// says it finishes (ClosingRefs).
//
// It reads at most openPullsPages pages of 100. When the last page is still
// full, the list may be cut: OpenPulls then returns the pull requests it
// read together with an error that errors.Is(err, ErrListCut) matches, so a
// cut list never reads as a complete one. A caller that can use a partial
// list keeps it (OpenChanges does, and logs that it was cut); one that
// decides from "no pull request for this branch" must check ErrListCut.
func (c *Client) OpenPulls(ctx context.Context, owner, name string) ([]PullRequest, error) {
	var out []PullRequest
	for page := 1; page <= openPullsPages; page++ {
		var batch []struct {
			PullRequest
			Body string `json:"body"`
		}
		path := repoPath(owner, name) + fmt.Sprintf("/pulls?state=open&per_page=100&page=%d", page)
		if err := c.get(ctx, path, &batch); err != nil {
			return nil, err
		}
		for _, b := range batch {
			p := b.PullRequest
			p.Closes = ClosedBy(b.Body)
			p.Fixes = FixedTasks(b.Body)
			p.PartOf = PartOf(b.Body)
			p.ClosingRefs = taskhelp.ClosingRefs(b.Body)
			p.FollowUps = FollowUps(b.Body)
			p.AfterText = AfterLines(b.Body)
			out = append(out, p)
		}
		if len(batch) < 100 {
			return out, nil
		}
	}
	return out, ErrListCut
}

// openPullsPages is how many pages of 100 OpenPulls reads.
const openPullsPages = 10

// ErrListCut is returned with a list that stopped at its page limit while
// the code host still had more: what came back is true but may be missing
// items. Match it with errors.Is.
var ErrListCut = errors.New("github: the list was cut at its page limit")

// closingRef finds "Fixes #12", "closes: #3", "Resolved #7": the issues a
// pull request says it finishes. References to other repositories
// ("acme/app#4") don't match.
var closingRef = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s+#(\d{1,9})\b`)

// maxCloses caps the issue numbers read from one description.
const maxCloses = 50

// ClosedBy is the issue numbers a pull request description says it closes
// ("Fixes #12"), in order, without repeats. A closing word right after a
// "not" ("does not fix #12", "cannot fix #12") or a "n't" ("doesn't fix #12",
// "won't close #12") doesn't count, and neither does one quoted or in code
// marks (quotedSpans): a description that quotes "Fixes #12" closes
// nothing (#1210).
func ClosedBy(body string) []int {
	return issueRefs(closingRef, body)
}

// partOfRef finds "Part of #12", "part of: #3": the issues a pull request
// says it does a part of, leaving them open. References to other
// repositories ("acme/app#4") don't match.
var partOfRef = regexp.MustCompile(`(?i)\bpart\s+of\s*:?\s+#(\d{1,9})\b`)

// PartOf is the issue numbers a pull request description says it is part
// of ("Part of #12"), in order, without repeats. As for ClosedBy, one right
// after a "not" or "n't" ("not part of #12", "isn't part of #12") doesn't
// count.
func PartOf(body string) []int {
	return issueRefs(partOfRef, body)
}

// issueRefs is the issue numbers re's first group finds in body (at most
// maxCloses matches), in order, without repeats, skipping a match right
// after a negation (negated).
func issueRefs(re *regexp.Regexp, body string) []int {
	var out []int
	seen := map[int]bool{}
	var q quotedSpans
	for _, m := range re.FindAllStringSubmatchIndex(body, maxCloses) {
		if negated(body, m[0]) || q.in(body, m[0]) {
			continue
		}
		n, err := strconv.Atoi(body[m[2]:m[3]])
		if err != nil || n <= 0 || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// fixingTask finds "Fixes mergepace:fix-main", "closes: mergepace:fix-main":
// the Mergepace tasks (which have no issue) a pull request says it
// finishes. A ref is "mergepace:" and a name of letters, digits and dashes.
var fixingTask = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s+["'\x60“‘]?(mergepace:[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?)`)

// FixedTasks is the Mergepace task refs a pull request description says it
// fixes ("Fixes mergepace:fix-main"), in lower case and order, without
// repeats. The ref must end there ("mergepace:fix-main2" or
// "mergepace:fix-main-x" is another ref), and, as for ClosedBy, a closing
// word right after "not" or "n't", or quoted, doesn't count.
func FixedTasks(body string) []string {
	var out []string
	var q quotedSpans
	for _, m := range fixingTask.FindAllStringSubmatchIndex(body, maxCloses) {
		if end := m[3]; end < len(body) && (isWordChar(body[end]) || body[end] == '-') {
			continue // a longer ref than the pattern takes
		}
		if negated(body, m[0]) || q.in(body, m[0]) {
			continue
		}
		ref := strings.ToLower(body[m[2]:m[3]])
		if !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// negatedWindow is how far back from a closing word negated looks: enough
// for "cannot" or "doesn't" and the spaces after it.
const negatedWindow = 32

// negated reports whether the text of body ahead of at (where a closing
// word starts) ends in a negation: the word "not" (or "cannot"), or a word
// ending in "n't" (also with a curly apostrophe), ignoring letter case and
// the spaces between. Only the last negatedWindow bytes are looked at, so a
// long description isn't copied for every match.
func negated(body string, at int) bool {
	from := max(0, at-negatedWindow)
	w := strings.TrimRight(body[from:at], " \t\r\n")
	ends := func(suffix string) bool {
		return len(w) >= len(suffix) && strings.EqualFold(w[len(w)-len(suffix):], suffix)
	}
	switch {
	case ends("n't"), ends("n\u2019t"), ends("cannot"):
		return true
	case ends("not"):
		start := from + len(w) - 3 // where "not" starts in body
		return start == 0 || !isWordChar(body[start-1])
	}
	return false
}

// quotedSpans is where a description quotes text (#1210), worked out from
// the body once, at the first match asked about: fenced code blocks (``` or
// ~~~), lines starting with ">", and, within one line, code marks (`...`,
// any number of backticks) and double quotes ("..." or “...”). A quote
// mark that isn't closed quotes nothing, except a code fence, which runs to
// the end as Markdown has it.
type quotedSpans struct {
	done  bool
	spans [][2]int // [start, end) in body, in order
}

// in reports whether the byte at of body is inside a quote.
func (q *quotedSpans) in(body string, at int) bool {
	if !q.done {
		q.spans, q.done = quoted(body), true
	}
	for _, s := range q.spans {
		if at < s[0] {
			return false
		}
		if at < s[1] {
			return true
		}
	}
	return false
}

// quoted lists the spans of body that quotedSpans describes.
func quoted(body string) [][2]int {
	var out [][2]int
	fence, fenceAt := "", 0
	for start := 0; start <= len(body); {
		end := strings.IndexByte(body[start:], '\n')
		if end < 0 {
			end = len(body)
		} else {
			end += start
		}
		line := body[start:end]
		trim := strings.TrimLeft(line, " ")
		indent := len(line) - len(trim)
		switch {
		case fence != "":
			if indent <= 3 && strings.HasPrefix(trim, fence) && strings.Trim(trim, fence[:1]+" \t\r") == "" {
				out, fence = append(out, [2]int{fenceAt, end}), ""
			}
		case indent <= 3 && (strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~")):
			c := trim[:1]
			fence, fenceAt = trim[:len(trim)-len(strings.TrimLeft(trim, c))], start
		case strings.HasPrefix(strings.TrimLeft(line, " \t"), ">"):
			out = append(out, [2]int{start, end})
		default:
			out = append(out, quotedInLine(line, start)...)
		}
		start = end + 1
	}
	if fence != "" {
		out = append(out, [2]int{fenceAt, len(body)})
	}
	return out
}

// quotedInLine lists the code marks and double quotes of line, which starts
// at off in the body.
func quotedInLine(line string, off int) [][2]int {
	var out [][2]int
	for i := 0; i < len(line); {
		switch {
		case line[i] == '`':
			n := len(line[i:]) - len(strings.TrimLeft(line[i:], "`"))
			if j := closingTicks(line, i+n, n); j >= 0 {
				out = append(out, [2]int{off + i, off + j + n})
				i = j + n
				continue
			}
			i += n
		case line[i] == '"':
			if j := strings.IndexByte(line[i+1:], '"'); j >= 0 {
				out = append(out, [2]int{off + i, off + i + 1 + j + 1})
				i += j + 2
				continue
			}
			i++
		case strings.HasPrefix(line[i:], "\u201c"):
			if j := strings.Index(line[i:], "\u201d"); j >= 0 {
				out = append(out, [2]int{off + i, off + i + j + len("\u201d")})
				i += j + len("\u201d")
				continue
			}
			i += len("\u201c")
		default:
			i++
		}
	}
	return out
}

// closingTicks is where in line, from from on, a run of exactly n
// backticks starts, or -1.
func closingTicks(line string, from, n int) int {
	for i := from; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		run := len(line[i:]) - len(strings.TrimLeft(line[i:], "`"))
		if run == n {
			return i
		}
		i += run
	}
	return -1
}

// isWordChar reports whether c is an ASCII letter, digit or underscore.
func isWordChar(c byte) bool {
	return c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')
}

// BranchRuns returns the most recent push runs on a branch, newest first.
// While the repository's workflow run events arrive (KeepRuns), they are
// read from the runs kept from them, with no call to GitHub.
func (c *Client) BranchRuns(ctx context.Context, owner, name, branch string, n int) ([]Run, error) {
	kind := "branch\n" + branch
	keep := func(r Run) bool { return r.HeadBranch == branch && r.Event == "push" }
	push, due := c.duePush(ctx, owner, name, branch)
	if out, ok := c.keptRunsWith(ctx, kind, owner, name, n, keep, push.sha); ok {
		if due {
			c.dropPush(ctx, owner, name, branch, push) // its run is kept
		}
		return out, nil
	}
	var batch struct {
		WorkflowRuns []Run `json:"workflow_runs"`
	}
	path := repoPath(owner, name) + fmt.Sprintf("/actions/runs?branch=%s&event=push&per_page=%d", url.QueryEscape(branch), n)
	err := c.get(ctx, path, &batch)
	if err == nil {
		c.fillFeed(ctx, kind, owner, name, batch.WorkflowRuns, nil)
		if due {
			// Read once for it: GitHub's answer is kept, with the run if
			// the push started one (a push may start none).
			c.dropPush(ctx, owner, name, branch, push)
		}
	}
	return batch.WorkflowRuns, err
}

// NotePush notes a push to owner/name's branch whose new head is sha, from
// a push event (#3885). Once EventsFresh has passed with no run kept for
// sha (its workflow run delivery may never have come), BranchRuns reads
// GitHub once instead of answering from the runs kept before the push.
// A newer push to the branch replaces the note. Only the head's SHA is
// kept, never text from the delivery. With a RunFeed that is a PushFeed
// (the database) the note is kept there too, so every server copy and a
// restart know of the push (#3895).
func (c *Client) NotePush(owner, name, branch, sha string) {
	if owner == "" || name == "" || branch == "" || sha == "" {
		return
	}
	key := fillKey("push\n"+branch, owner, name)
	now := c.now().Truncate(time.Microsecond) // as the database keeps it, so both notes compare
	c.feedMu.Lock()
	if c.pushes == nil {
		c.pushes = map[string]pushNote{}
	}
	makeRoom(c.pushes, key, func(p pushNote) time.Time { return p.at })
	c.pushes[key] = pushNote{sha: sha, at: now}
	feed, _ := c.feed.(PushFeed)
	c.feedMu.Unlock()
	if feed == nil {
		return
	}
	// Kept for every server copy and a restart too (#3895); the note in
	// memory stays as the fallback when it can't be.
	ctx, cancel := context.WithTimeout(context.Background(), c.feedWait())
	defer cancel()
	_ = feed.SavePush(ctx, owner+"/"+name, branch, sha, now)
}

// duePush is the push noted for owner/name's branch (NotePush), and
// whether it is EventsFresh old: the kept runs answer only when they hold
// a run for its head. Before then (the run may not be requested yet) its
// sha is empty and the kept runs answer as usual. The newer of this copy's
// note and the PushFeed's (another copy's, or one from before a restart)
// counts; when the PushFeed can't be read, this copy's note does.
func (c *Client) duePush(ctx context.Context, owner, name, branch string) (push pushNote, due bool) {
	key := fillKey("push\n"+branch, owner, name)
	c.feedMu.Lock()
	p, ok := c.pushes[key]
	feed, _ := c.feed.(PushFeed)
	c.feedMu.Unlock()
	if feed != nil {
		ctx, cancel := context.WithTimeout(ctx, c.feedWait())
		sha, at, err := feed.Push(ctx, owner+"/"+name, branch)
		cancel()
		if err == nil && sha != "" && (!ok || at.After(p.at)) {
			p, ok = pushNote{sha: sha, at: at}, true
		}
	}
	if !ok || c.now().Sub(p.at) < EventsFresh {
		return pushNote{}, false
	}
	return p, true
}

// dropPush forgets the push noted for owner/name's branch: this copy's
// note when it is no newer than push, and the PushFeed's unless a push of
// another head replaced it meanwhile.
func (c *Client) dropPush(ctx context.Context, owner, name, branch string, push pushNote) {
	key := fillKey("push\n"+branch, owner, name)
	c.feedMu.Lock()
	if p, ok := c.pushes[key]; ok && !p.at.After(push.at) {
		delete(c.pushes, key)
	}
	feed, _ := c.feed.(PushFeed)
	c.feedMu.Unlock()
	if feed != nil {
		ctx, cancel := context.WithTimeout(ctx, c.feedWait())
		defer cancel()
		_ = feed.DropPush(ctx, owner+"/"+name, branch, push.sha)
	}
}

// keptRuns answers a list of runs from the kept runs (KeepRuns): the
// newest n that keep, newest first, when feedRuns can answer kind. ok is
// false, and GitHub is read, when fewer than n match while the kept runs
// are at their cap (older ones may have been dropped), or when a run of
// the answer still going has shown nothing for EventsFresh: the delivery
// that it ended may be missing, and the answer would read as before it
// (fail closed: a failure is never missed for long).
func (c *Client) keptRuns(ctx context.Context, kind, owner, name string, n int, keep func(Run) bool) (out []Run, ok bool) {
	return c.keptRunsWith(ctx, kind, owner, name, n, keep, "")
}

// keptRunsWith is keptRuns that, with sha set, also needs a kept run that
// keeps for sha (a push's head, duePush): without one ok is false and
// GitHub is read, since its workflow run delivery may be missing (fail
// safe). A pull request's run on the same commit doesn't count.
func (c *Client) keptRunsWith(ctx context.Context, kind, owner, name string, n int, keep func(Run) bool, sha string) (out []Run, ok bool) {
	all, ok := c.feedRuns(ctx, kind, owner, name, false, 0)
	if !ok {
		return nil, false
	}
	if sha != "" && !slices.ContainsFunc(all, func(r Run) bool { return keep(r) && strings.EqualFold(r.HeadSHA, sha) }) {
		return nil, false
	}
	for _, r := range all {
		if len(out) < n && keep(r) {
			out = append(out, r)
		}
	}
	if (len(out) >= n || len(all) < FeedRunsKept) && c.runsLive(ctx, owner, name, out) {
		return out, true
	}
	return nil, false
}

// maxAfterText caps what AfterLines keeps of one description.
const maxAfterText = 2000

// afterStart matches a line that may be an "After: #N" or "Depends on: #N"
// line, as a cheap first look: route.ParseAfter decides which really are.
var afterStart = regexp.MustCompile(`(?i)^\s*(?:[-*+]\s*)?(?:\*\*)?(?:after|depends\s+on)\b`)

// AfterLines is the lines of a pull request description that start like an
// After line (see route.ParseAfter), joined by newlines and cut at
// maxAfterText bytes, so the description itself needn't be kept.
func AfterLines(body string) string {
	var keep []string
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if afterStart.MatchString(line) {
			keep = append(keep, line)
		}
	}
	out := strings.Join(keep, "\n")
	if len(out) > maxAfterText {
		out = out[:maxAfterText]
	}
	return out
}
