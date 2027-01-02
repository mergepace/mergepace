package route

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/attachments"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
	"github.com/mergepace/mergepace/internal/taskform"
)

// IssueList is the optional part of a Source that lists open issues, with
// label when it isn't "". Issues are a task source, not part of a code host:
// a repository whose host has none gets its tasks from a connected tracker
// or the built-in list.
type IssueList interface {
	OpenIssues(ctx context.Context, owner, name, label string) ([]github.Issue, error)
}

// errNoIssueList is openIssues' error for a Source with no IssueList.
var errNoIssueList = errors.New("this code host has no list of issues")

// openIssue is one open issue as the router's own reads use it: which
// numbers are open, and what a task's text says.
type openIssue struct {
	Number      int
	Pull        bool // a pull request, which the list has too
	Labeled     bool
	Title, Body string
	Created     time.Time
}

// openIssues is every open issue of a repository, pull requests included.
func (r *Router) openIssues(ctx context.Context, owner, name string) ([]openIssue, error) {
	list, ok := r.SrcOf(owner + "/" + name).(IssueList)
	if !ok {
		return nil, errNoIssueList
	}
	issues, err := list.OpenIssues(ctx, owner, name, "")
	if err != nil {
		return nil, err
	}
	out := make([]openIssue, len(issues))
	for i, is := range issues {
		out[i] = openIssue{Number: is.Number, Pull: is.PullRequest != nil, Labeled: len(is.Labels) > 0, Title: is.Title, Body: is.Body, Created: is.CreatedAt}
	}
	return out, nil
}

// issueGone reports whether err says an issue isn't there, rather than that
// it couldn't be read.
func issueGone(err error) bool { return errors.Is(err, github.ErrNotFound) }

// GitHubIssues is the task source for open GitHub issues that carry the
// task label. Its refs are "#" + the issue number; GitHub closes the issue
// itself when the pull request that fixes it merges, so Done does nothing.
// The router keeps the read cache, Invalidate and the issues a webhook took
// away (DropTask, RestoreTask) for it.
type GitHubIssues struct {
	Src IssueList
	// Label gives the task label for a repository.
	Label func(repo string) string
	// Urgent, when set, gives the urgent label for a repository: a task
	// issue that also carries it gets UrgentPriority. Empty means none.
	Urgent func(repo string) string
	// Held, when set, gives the labels that mean another agent has an
	// issue (config Agents.Labels): a task carrying one, or assigned to
	// anyone, counts as taken (Task.HeldBy). Assignees count either way.
	Held func(repo string) []string
	// Writers keeps who has write access across reads; nil uses one shared
	// by every GitHubIssues (the router makes a new GitHubIssues for each
	// read, so the answers must live outside it).
	Writers *WriterCache
	// Approvals, when set, is the saved approval of tasks' text
	// (TaskTextStore; the router sets its own): a task label an app's
	// account ("…[bot]", e.g. Mergepace's own, through Add the task label
	// on a triage note) added counts only as appApproved says. nil, or a
	// store that can't be read, trusts no such label (fail closed).
	Approvals TaskTextStore
	// Planner, when set, is the saved tasks Mergepace wrote for planner
	// starts (PlannerTaskStore; the router sets its own), and Self gives
	// Mergepace's own account on the host ("…[bot]", "" when it isn't
	// known): an issue that account opened and labelled counts as
	// plannerCounts says (plannertasks.go). Either nil, Self "" or a
	// store that can't be read trusts no such issue (fail closed).
	Planner PlannerTaskStore
	Self    func(ctx context.Context) string
}

// githubRefDigits is the issue number in a "#12" ref: no leading zero, at
// most 9 digits.
const githubRefDigits = taskhelp.RefDigits

// GitHubRefPattern is the form of ref the GitHub source owns ("#12"), as a
// regular expression for the whole ref (task sources register it).
const GitHubRefPattern = `#` + githubRefDigits

const (
	// writerCacheFor is how long an answer about a login's write access
	// is kept, like the web package's write checks.
	writerCacheFor = 5 * time.Minute
	// writerCacheMax bounds the answers kept; at the cap, the least recently
	// used answer of the organization with the most goes (#3508).
	writerCacheMax = 5000
)

// WriterCache keeps, for a few minutes and within a bound, the answers to
// "does this login have write access to this repository" that GitHubIssues
// asks on each read, so a repository with many outsider issues doesn't
// spend a call per account on every read. Only answers that were read are
// kept (a failed read is asked again). Safe for concurrent use.
type WriterCache struct {
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu sync.Mutex
	m  *listcache.LRU[writerKey, writerAns]
}

type writerKey struct {
	// host is the host asked (hostOf), so hosts and tests never share
	// answers while every Source value for one host does (#3848).
	host               any
	owner, name, login string
}

type writerAns struct {
	writer bool
	at     time.Time
}

var sharedWriters = &WriterCache{}

func (c *WriterCache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// hostKey is a GitHub client's host in a writerKey: its API address.
type hostKey string

// hostOf is what names src's host in a writerKey (#3848): a GitHub
// client's API address (in lower case, with no trailing slash), so each
// copy of the client, or a new one for the same host, finds the answers
// another kept; else src itself, for a Source of another kind or a client
// with no address. ok is false when src can't be part of a key (nil, or an
// uncomparable value, which would panic as a map key): nothing is kept.
func hostOf(src any) (host any, ok bool) {
	if c, isClient := src.(*github.Client); isClient && c != nil {
		if base := strings.ToLower(strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")); base != "" {
			return hostKey(base), true
		}
	}
	if src == nil || !reflect.TypeOf(src).Comparable() {
		return nil, false
	}
	return src, true
}

// usable says whether k names a host (hostOf said ok).
func usable(k writerKey) bool { return k.host != nil }

func (c *WriterCache) get(k writerKey) (writer, ok bool) {
	if !usable(k) {
		return false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		return false, false
	}
	a, found := c.m.Get(k)
	if !found {
		return false, false
	}
	if d := c.now().Sub(a.at); d < 0 || d >= writerCacheFor {
		c.m.Delete(k)
		return false, false
	}
	return a.writer, true
}

func (c *WriterCache) put(k writerKey, writer bool) {
	if !usable(k) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = listcache.NewLRU[writerKey, writerAns](writerCacheMax, writerCacheMax, func(k writerKey) string {
			return strings.ToLower(k.owner)
		})
	}
	c.m.Put(k, writerAns{writer, c.now()})
}

// IssueTrust is the optional part of a Source that tells whether an issue
// may be a task (#1640): only one opened by someone with write access, or
// labelled by someone with write access, is, so an issue template's labels
// or an outsider can't make or rank tasks. The GitHub client is one
// (source_test.go checks it); GitHubIssues checks every issue of a Source
// that is one.
type IssueTrust interface {
	// LabelAdders lists who added each label to an issue: label name in
	// lower case → logins.
	LabelAdders(ctx context.Context, owner, name string, number int) (map[string][]string, error)
	// Permission is a login's permission on the repository: "admin",
	// "maintain", "write", "read" or "none".
	Permission(ctx context.Context, owner, name, login string) (string, int64, error)
}

// maxTrustReads is how many issues per read GitHubIssues reads the label
// events of (issues whose author has no write access), or asks about an
// author the host gave no association for. Issues past it aren't tasks
// this time: they are read again on the next read.
const maxTrustReads = 100

// Name is "github".
func (GitHubIssues) Name() string { return "github" }

// Tasks lists repo's open issues carrying the task label, oldest first,
// with those that also carry the urgent label marked urgent. The urgent
// label costs a second read; if it fails, the whole read fails, so tasks
// are never handed out in the wrong order. When Src is an IssueTrust, an
// issue counts only when its author has write access or someone with
// write access added the task label (trusted); its urgent label counts on
// the same terms. An issue whose label events or labellers' access can't
// be read isn't a task this time (fail closed). A task assigned to anyone,
// or carrying one of Held's labels, is listed with HeldBy set: another
// agent (or a person) has it, so the router doesn't hand it out.
func (g GitHubIssues) Tasks(ctx context.Context, repo string) ([]Task, error) {
	owner, name, _ := strings.Cut(repo, "/")
	label := g.Label(repo)
	issues, err := g.Src.OpenIssues(ctx, owner, name, label)
	if err != nil {
		return nil, err
	}
	var urgent map[int]bool
	if u := g.urgentLabel(repo); u != "" && !strings.EqualFold(u, label) && len(issues) > 0 {
		marked, err := g.Src.OpenIssues(ctx, owner, name, u)
		if err != nil {
			return nil, err
		}
		urgent = make(map[int]bool, len(marked))
		for _, is := range marked {
			urgent[is.Number] = true
		}
	}
	trust, _ := g.Src.(IssueTrust)
	cache := g.Writers
	if cache == nil {
		cache = sharedWriters
	}
	host, _ := hostOf(g.Src)
	tc := trustCheck{src: trust, host: host, cache: cache, owner: owner, name: name, repo: repo, texts: g.Approvals,
		planner: g.Planner, self: g.Self, writer: map[string]bool{}}
	tasks := make([]Task, 0, len(issues))
	for _, is := range issues {
		isUrgent := urgent[is.Number]
		plannerOnly, plannerUnread := false, false
		if trust != nil {
			ok, urgentOK, planner := tc.check(ctx, is, label, g.urgentLabel(repo))
			if !ok {
				continue
			}
			isUrgent = isUrgent && urgentOK
			plannerOnly = planner != plannerNone
			plannerUnread = planner == plannerUnreadRow
		}
		t := Task{
			Ref:        "#" + strconv.Itoa(is.Number),
			Number:     is.Number,
			Title:      is.Title,
			URL:        is.HTMLURL,
			Order:      is.CreatedAt,
			SourceName: "github",
			after:      ParseAfterRefs(is.Body),
			afterMany:  tooManyAfterRefs(is.Body),
			forPerson:  ParseForPerson(is.Body),
			// Counts only as a task Mergepace wrote for a planner: held
			// for a person on a risky Paths line, whatever ideas says.
			plannerOnly:   plannerOnly,
			plannerUnread: plannerUnread,
		}
		form := taskform.Read(is.Body)
		t.Paths, t.PathsUnread = form.PathNames(), PathsUnread(form.PathsUnread)
		t.text = suggestText(is.Body, t.Paths, t.PathsUnread)
		t.CheckText = CutCheckText(is.Body)
		// The files in its text, from the text alone: nothing is opened.
		t.Attached = githubhost.FindAttachments(is.Body, is.HTMLURL)
		t.AttachedBy = tc.authorOf(is)
		// The whole text, hashed: an edit after it was labelled is told
		// from it (editedafterlabel.go).
		t.textKey = TextKey(is.Body)
		t.updated = is.UpdatedAt
		for _, l := range is.Labels {
			t.labels = append(t.labels, l.Name)
		}
		if trust != nil {
			t.securityOK = tc.securityBy(ctx, is)
		}
		if isUrgent {
			t.Priority = UrgentPriority
		}
		t.heldBy, t.heldByLabel = heldBy(is, g.heldLabels(repo))
		tasks = append(tasks, t)
	}
	return tasks, nil
}

// trustCheck answers, for one read of one repository, whether issues may be
// tasks (IssueTrust), asking each account's access once per read.
type trustCheck struct {
	src         IssueTrust
	host        any          // the host in the cache's keys (hostOf); nil keeps nothing
	cache       *WriterCache // answers kept across reads
	owner, name string
	repo        string                           // owner/name, as the saved task texts are keyed
	texts       TaskTextStore                    // the saved approvals (appApproved); nil trusts no app's label
	planner     PlannerTaskStore                 // the tasks written for planners (plannerApproved); nil trusts none
	self        func(ctx context.Context) string // Mergepace's own account; nil trusts no planner task
	selfRead    bool                             // self was asked this read
	selfName    string                           // its answer
	writer      map[string]bool                  // login (lower case) → has write access
	reads       int                              // label event reads so far
	adders      map[int]map[string][]string      // issue → its label events read this read (securityBy)
}

// check says whether issue is a task (ok) and whether its urgent label, if
// any, counts (urgent): both when the author has write access; otherwise
// each when someone with write access added that label. A task label an
// app's account added counts too when a writer approved the issue's text
// as it is now (appApproved; its urgent label never counts that way), and
// so does one on a task Mergepace wrote for a planner start while it still
// counts that way (plannerApproved; planner plannerWritten: only that way,
// so it is held for a person on a risky Paths line). Any read that fails
// counts as no, except the planner row: a task Mergepace's own account
// opened and labelled whose row can't be read counts as plannerUnreadRow,
// held for a person whatever its Paths line says, so its pull request is
// held at merge too rather than read as no task at all (fail closed).
func (c *trustCheck) check(ctx context.Context, is github.Issue, label, urgent string) (ok, urgentOK bool, planner plannerHow) {
	// The owner, organization members and collaborators write (Listed);
	// an association the host didn't send, or one not known, is asked
	// about (the lookup decides).
	st := match.StandingOf(is.AuthorAssociation)
	if st == match.Listed {
		return true, true, plannerNone
	}
	if st == match.Unknown && is.User.Login != "" {
		// The host didn't say: ask about the author. A lookup not
		// answered already counts against maxTrustReads, as a label
		// event read does, so issues with no association can't make
		// one read ask without end (#2326).
		if !c.knows(is.User.Login) {
			if c.reads >= maxTrustReads {
				return false, false, plannerNone
			}
			c.reads++
		}
		if c.isWriter(ctx, is.User.Login) {
			return true, true, plannerNone
		}
	}
	if c.reads >= maxTrustReads {
		return false, false, plannerNone
	}
	c.reads++
	adders, err := c.src.LabelAdders(ctx, c.owner, c.name, is.Number)
	if err != nil {
		return false, false, plannerNone
	}
	c.keepAdders(is.Number, adders)
	labelAdders := adders[strings.ToLower(strings.TrimSpace(label))]
	if !c.anyWriter(ctx, labelAdders) && !c.appApproved(ctx, is, labelAdders) {
		how := c.plannerApproved(ctx, is, labelAdders)
		if how == plannerNone {
			return false, false, plannerNone
		}
		// Its urgent label never counts this way.
		return true, false, how
	}
	return true, urgent != "" && c.anyWriter(ctx, adders[strings.ToLower(urgent)]), plannerNone
}

// securityBy says whether issue's SecurityLabel counts (#1381): someone
// with write access added it, as its label events say, whoever wrote the
// issue. An app's account never counts by itself (anyWriter), and a read
// that fails, or one past maxTrustReads, counts as no (fail closed). The
// events check already read are used again; otherwise it costs one read,
// only for an issue carrying the label.
func (c *trustCheck) securityBy(ctx context.Context, is github.Issue) bool {
	if !issueHasLabel(is.Labels, SecurityLabel) {
		return false
	}
	adders, ok := c.adders[is.Number]
	if !ok {
		if c.reads >= maxTrustReads {
			return false
		}
		c.reads++
		var err error
		if adders, err = c.src.LabelAdders(ctx, c.owner, c.name, is.Number); err != nil {
			return false
		}
		c.keepAdders(is.Number, adders)
	}
	return c.anyWriter(ctx, adders[SecurityLabel])
}

// keepAdders keeps the label events read for issue number, for the rest
// of this read.
func (c *trustCheck) keepAdders(number int, adders map[string][]string) {
	if c.adders == nil {
		c.adders = map[int]map[string][]string{}
	}
	c.adders[number] = adders
}

// appApproved is true when an app's account ("…[bot]") is one of adders
// of the task label and the saved approval of the issue's text (texts)
// says a person who has write access now approved exactly the text the
// issue has now, with no hold since (#6060). Add the task label on a
// triage note adds the label as Mergepace's GitHub App, whose account the
// host never counts as a writer, and saves the text as approved by the
// person who pressed it, asked fresh for write access, first. An app's
// account never counts by itself, and neither does an approval by one, an
// approval of another text (an edit after it, which the edited-after-label
// hold catches too), an approver who no longer writes, or a store that
// can't be read (fail closed). Reading the approver's access costs at most
// one lookup per approver per read (isWriter keeps the answers).
//
// An issue Mergepace opened and wrote itself counts too, while its text is
// still exactly that (OwnTaskText, #616): no person approved it, so its
// author must be an app's account as well.
func (c *trustCheck) appApproved(ctx context.Context, is github.Issue, adders []string) bool {
	if c.texts == nil || !slices.ContainsFunc(adders, isAppLogin) {
		return false
	}
	ref := "#" + strconv.Itoa(is.Number)
	saved, err := c.texts.TaskTexts(ctx, c.repo, []string{ref})
	if err != nil {
		return false
	}
	tt, ok := saved[ref]
	by := strings.TrimSpace(tt.ApprovedBy)
	if !ok || tt.Held || by == "" || isAppLogin(by) || tt.Approved == "" || tt.Approved != TextKey(is.Body) {
		return false
	}
	if by == OwnTaskText {
		return isAppLogin(is.User.Login)
	}
	return c.isWriter(ctx, by)
}

// OwnTaskText stands in TaskText.ApprovedBy for the text of an issue
// Mergepace opened and wrote itself, from its own facts, with no person
// asking (an unreliable test, #616; an error of its own server, #675). It has spaces, so it is never a login
// a git host sends, and no delivery can save it.
const OwnTaskText = "Mergepace wrote it"

// isAppLogin says whether login is an app's account ("…[bot]").
func isAppLogin(login string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(login)), "[bot]")
}

// anyWriter is true when one of logins, labellers, has write access. An
// app's account ("…[bot]") never counts by itself, whatever the host
// answers about it (#6060): its label counts only as appApproved says.
func (c *trustCheck) anyWriter(ctx context.Context, logins []string) bool {
	for _, l := range logins {
		if !isAppLogin(l) && c.isWriter(ctx, l) {
			return true
		}
	}
	return false
}

// knows says whether isWriter answers login without asking the host: it
// was asked this read, or the cache keeps its answer.
func (c *trustCheck) knows(login string) bool {
	key := strings.ToLower(strings.TrimSpace(login))
	if _, seen := c.writer[key]; seen {
		return true
	}
	_, ok := c.cache.get(writerKey{c.host, strings.ToLower(c.owner), strings.ToLower(c.name), key})
	return ok
}

// isWriter is true when login has write access or more; false when it
// can't be read (asked again on the next read).
func (c *trustCheck) isWriter(ctx context.Context, login string) bool {
	key := strings.ToLower(strings.TrimSpace(login))
	if w, seen := c.writer[key]; seen {
		return w
	}
	ck := writerKey{c.host, strings.ToLower(c.owner), strings.ToLower(c.name), key}
	if w, ok := c.cache.get(ck); ok {
		c.writer[key] = w
		return w
	}
	perm, _, err := c.src.Permission(ctx, c.owner, c.name, login)
	w := err == nil && (perm == "admin" || perm == "maintain" || perm == "write")
	c.writer[key] = w
	if err == nil {
		c.cache.put(ck, w)
	}
	return w
}

// authorOf is whether the author of issue's text can write to the
// repository: from the association GitHub sent with it, or else from the
// answer this read already had about the author (nothing more is asked).
// Unknown when neither says.
func (c *trustCheck) authorOf(is github.Issue) attachments.Author {
	switch match.StandingOf(is.AuthorAssociation) {
	case match.Listed:
		return attachments.Writer
	case match.Contributor, match.Outsider:
		return attachments.NotWriter
	}
	if w, seen := c.writer[strings.ToLower(strings.TrimSpace(is.User.Login))]; seen && is.User.Login != "" {
		if w {
			return attachments.Writer
		}
		return attachments.NotWriter
	}
	return attachments.Unknown
}

// heldBy is who has issue on the git host: its first assignee's login, or
// else the first of its labels that held lists (label true); "" when
// neither.
func heldBy(is github.Issue, held []string) (by string, label bool) {
	for _, a := range is.Assignees {
		if l := strings.TrimSpace(a.Login); l != "" {
			return l, false
		}
	}
	for _, l := range is.Labels {
		for _, h := range held {
			if h = strings.TrimSpace(h); h != "" && strings.EqualFold(strings.TrimSpace(l.Name), h) {
				return l.Name, true
			}
		}
	}
	return "", false
}

func (g GitHubIssues) heldLabels(repo string) []string {
	if g.Held == nil {
		return nil
	}
	return g.Held(repo)
}

func (g GitHubIssues) urgentLabel(repo string) string {
	if g.Urgent == nil {
		return ""
	}
	return strings.TrimSpace(g.Urgent(repo))
}

// Labelled lists the refs of repo's open issues carrying label, whether or
// not they carry the task label (for the question label, question.go). Only
// issues whose labels name it count, whatever the list read returned.
func (g GitHubIssues) Labelled(ctx context.Context, repo, label string) ([]string, error) {
	owner, name, _ := strings.Cut(repo, "/")
	issues, err := g.Src.OpenIssues(ctx, owner, name, label)
	if err != nil {
		return nil, err
	}
	refs := make([]string, 0, len(issues))
	for _, is := range issues {
		for _, l := range is.Labels {
			if strings.EqualFold(strings.TrimSpace(l.Name), label) {
				refs = append(refs, "#"+strconv.Itoa(is.Number))
				break
			}
		}
	}
	return refs, nil
}

// Owns is true for "#" + digits refs.
func (GitHubIssues) Owns(ref string) bool { return issueNumber(ref) > 0 }

// Done does nothing: GitHub closes the issue.
func (GitHubIssues) Done(context.Context, string, string) error { return nil }
