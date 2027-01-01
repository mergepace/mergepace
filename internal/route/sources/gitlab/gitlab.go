// Package gitlab is the task source for GitLab issues: an adapter that
// registers itself in sources.Default. It reads the open issues of one
// project that carry a label, and closes one when its pull request merges.
// The server imports it for that.
//
// Everything it calls goes through integration.Client (the address people
// type in is checked as any integration's is), and the "Paths:" line and the
// priority scale are the shared helpers in taskhelp.
package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
	"github.com/mergepace/mergepace/internal/taskform"
)

// Name is the source's name: its Spec's, and Task.SourceName.
const Name = "gitlab"

// The options, as the Spec names them.
const (
	OptBaseURL = "base_url"
	OptProject = "project"
	OptLabel   = "label"
	SecToken   = "token"
)

// Defaults a person doesn't have to type.
const (
	DefaultBaseURL = "https://gitlab.com"
	DefaultLabel   = "agent-ready"
)

// projectExpr is a GitLab project path: a group (or several, as subgroups)
// and a project, joined by "/". Each name starts with a letter, digit or
// "_" and goes on with those, "-" and "."; the whole path is at most 200
// characters (checked in code, as a pattern can't count).
const projectExpr = `[A-Za-z0-9_][A-Za-z0-9_.-]*(?:/[A-Za-z0-9_][A-Za-z0-9_.-]*)+`

// RefPattern is the form of ref this source owns: the project path, "#" and
// the issue's number in the project ("group/project#12"), never a bare
// "#12", which is GitHub's.
const RefPattern = projectExpr + `#[1-9][0-9]{0,8}`

const maxProject = 200

var (
	projectRe = regexp.MustCompile(`^` + projectExpr + `$`)
	refRe     = regexp.MustCompile(`^(` + projectExpr + `)#([1-9][0-9]{0,8})$`)
	refOwn    = taskhelp.MustPattern(RefPattern)
)

// splitRef is the project path and issue number of a ref this source owns.
func splitRef(ref string) (project string, iid int, ok bool) {
	m := refRe.FindStringSubmatch(ref)
	if m == nil || len(m[1]) > maxProject {
		return "", 0, false
	}
	n, _ := strconv.Atoi(m[2])
	return m[1], n, true
}

// Spec describes the source: what a person sets, and the one secret.
func Spec() integration.Spec {
	return integration.Spec{
		Name:  Name,
		Title: "GitLab",
		Area:  integration.AreaTaskSource,
		Docs:  "docs/tasks/gitlab.md",
		Options: []integration.Option{
			{Key: OptProject, Label: "Project", Kind: integration.OptionText,
				Help:     "The project's path in GitLab, such as my-group/my-project.",
				Validate: validateProject},
			{Key: OptLabel, Label: "Label", Kind: integration.OptionText, Default: DefaultLabel,
				Help: "Open issues with this label are the tasks agents can take."},
			{Key: OptBaseURL, Label: "GitLab address", Kind: integration.OptionURL, Default: DefaultBaseURL,
				Help:     "Leave it for gitlab.com. For your own GitLab server, its address, such as https://gitlab.example.com.",
				Validate: func(v string) error { _, err := cleanBase(v); return err }},
		},
		Secrets: []integration.SecretSpec{{Key: SecToken, Label: "Access token",
			Help: "A project access token with the api scope and the Reporter role. On gitlab.com's free plan, which has none, a personal access token with the api scope. GitLab has no narrower scope that can close issues."}},
	}
}

func validateProject(v string) error {
	if len(v) > maxProject || !projectRe.MatchString(v) {
		return fmt.Errorf("the project is its path in GitLab, such as my-group/my-project: copy it from the project's address, after the server name")
	}
	return nil
}

// cleanBase checks a server address and returns it with no trailing "/".
// It refuses what the calls would refuse (a private or local address), so
// a person sees it when saving, not at the first read.
func cleanBase(v string) (string, error) {
	v = strings.TrimSpace(v)
	if err := integration.CheckPublicURLAs(v, integration.URLWords{Address: "the GitLab address", Example: DefaultBaseURL}); err != nil {
		return "", err
	}
	u, _ := url.Parse(v) // CheckPublicURLAs read it
	if u.RawQuery != "" || strings.Contains(v, "?") {
		return "", fmt.Errorf("take the ?part off the end of the GitLab address; give the server's address alone, such as %s", DefaultBaseURL)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// Source is the registered kind of this source.
func Source() sources.Source {
	return sources.Tracker(Spec(), refOwn, []string{"group/project#12", "group/sub-group/project#7"}, New)
}

func init() { sources.Default.Register(Source()) }

// Tracker is the GitLab task source for one project.
type Tracker struct {
	client  *integration.Client
	base    string // no trailing "/"
	project string
	label   string
	token   string
}

// New makes the source from the options and secrets (keyed as the Spec
// names them), calling GitLab through client. It reaches nothing yet. It
// fails, in plain words, on a missing project or token and on a value it
// can't use.
func New(opts, secrets map[string]string, client *integration.Client) (*Tracker, error) {
	for k := range opts {
		if k != OptBaseURL && k != OptProject && k != OptLabel {
			return nil, fmt.Errorf("the GitLab task source has no option %q: remove it", k)
		}
	}
	for k := range secrets {
		if k != SecToken {
			return nil, fmt.Errorf("the GitLab task source has no secret %q: remove it", k)
		}
	}
	t := &Tracker{client: client, label: strings.TrimSpace(opts[OptLabel]), token: secrets[SecToken]}
	if t.label == "" {
		t.label = DefaultLabel
	}
	if !taskhelp.PlainText(t.label) || len(t.label) > 255 || strings.Contains(t.label, ",") {
		return nil, fmt.Errorf("the label can't hold a comma or invisible characters: type the label's name as GitLab shows it")
	}
	t.project = strings.Trim(strings.TrimSpace(opts[OptProject]), "/")
	if t.project == "" {
		return nil, fmt.Errorf("say which GitLab project to read, as its path, such as my-group/my-project")
	}
	if err := validateProject(t.project); err != nil {
		return nil, err
	}
	base := opts[OptBaseURL]
	if strings.TrimSpace(base) == "" {
		base = DefaultBaseURL
	}
	var err error
	if t.base, err = cleanBase(base); err != nil {
		return nil, err
	}
	if t.token == "" {
		return nil, fmt.Errorf("paste a GitLab access token: it needs the api scope and the Reporter role on the project")
	}
	return t, nil
}

// Name is the source's name.
func (*Tracker) Name() string { return Name }

// Owns says whether ref is a GitLab ref ("group/project#12").
func (*Tracker) Owns(ref string) bool {
	_, _, ok := splitRef(ref)
	return ok
}

func (t *Tracker) header() http.Header { return http.Header{"Private-Token": {t.token}} }

func (t *Tracker) issuesURL() string {
	return t.base + "/api/v4/projects/" + url.PathEscape(t.project) + "/issues"
}

// issue is what Tasks reads of a GitLab issue.
type issue struct {
	IID         int       `json:"iid"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	WebURL      string    `json:"web_url"`
	CreatedAt   time.Time `json:"created_at"`
	Labels      []string  `json:"labels"`
}

// pageSize is GitLab's largest page.
const pageSize = 100

// Tasks reads the project's open issues with the label, oldest first. repo
// (the Mergepace repository) isn't used: the project is the option's.
func (t *Tracker) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	q := url.Values{"state": {"opened"}, "labels": {t.label}, "scope": {"all"},
		"order_by": {"created_at"}, "sort": {"asc"}, "per_page": {strconv.Itoa(pageSize)}}
	page, err := integration.Pages(ctx, t.client, integration.Request{URL: t.issuesURL() + "?" + q.Encode(), Header: t.header()},
		func(r *integration.Response) ([]issue, string, error) {
			var is []issue
			if err := json.Unmarshal(r.Body, &is); err != nil {
				return nil, "", fmt.Errorf("GitLab answered with something Mergepace can't read. Check the address, or try again later.")
			}
			return is, integration.NextLink(r.Header), nil
		})
	if err != nil {
		return nil, err
	}
	out := make([]route.Task, 0, len(page.Items))
	for _, is := range page.Items {
		if is.IID <= 0 {
			continue
		}
		ref := t.project + "#" + strconv.Itoa(is.IID)
		title := is.Title
		if title == "" || !taskhelp.PlainText(title) {
			title = ref
		}
		form := taskform.Read(is.Description)
		paths, unread := form.PathNames(), taskhelp.PathsUnread(form.PathsUnread)
		task := route.Task{
			Ref: ref, Title: title, URL: is.WebURL, DoneWhen: form.DoneWhenText(route.BuiltinDoneWhenMax), CheckText: route.CutCheckText(is.Description),
			Paths: paths, PathsUnread: unread, Order: is.CreatedAt, Priority: priority(is.Labels), SourceName: Name,
		}
		task.SetAfter(is.Description)
		out = append(out, task)
	}
	return out, nil
}

// priorityLabel starts a scoped label that sets the priority:
// "priority::1" is the most urgent and "priority::4" the least, GitLab's
// usual scale.
const priorityLabel = "priority::"

// priority maps the issue's priority label to 0 to 3 (1 is urgent). With no
// label, or one that isn't a number from 1 to 4, it is 0; with several, the
// most urgent counts.
func priority(labels []string) int {
	best := 0
	for _, l := range labels {
		n, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(l)), priorityLabel)
		if !ok {
			continue
		}
		v, err := strconv.Atoi(n)
		if err != nil || v < 1 || v > 4 {
			continue
		}
		best = max(best, taskhelp.Priority(v, 1, 4, true))
	}
	return best
}

// RefState says whether the issue ref names is closed. GitLab has one way to
// close an issue and doesn't say whether its work was done. It answers 404
// both for an issue that isn't there and for a project the token can't open,
// so the issue is missing only while the token opens the project. A ref of
// another project than the one set is not this source's.
func (t *Tracker) RefState(ctx context.Context, repo, ref string) (string, error) {
	project, iid, ok := splitRef(ref)
	if !ok || project != t.project {
		return "", route.ErrRefNotHere
	}
	var is struct {
		State string `json:"state"`
	}
	_, err := t.client.JSON(ctx, integration.Request{Header: t.header(), URL: t.issuesURL() + "/" + strconv.Itoa(iid)}, nil, &is)
	if taskhelp.NotFound(err) {
		if _, err := t.Place(ctx); err != nil {
			return "", err
		}
		return "", route.ErrRefMissing
	}
	if err != nil {
		return "", err
	}
	if is.State == "closed" {
		return route.RefClosedUnsaid, nil
	}
	return route.RefOpen, nil
}

// Place is the project's path, when the token can open the project set.
func (t *Tracker) Place(ctx context.Context) (string, error) {
	_, err := t.client.JSON(ctx, integration.Request{Header: t.header(), URL: strings.TrimSuffix(t.issuesURL(), "/issues")}, nil, nil)
	if taskhelp.NotFound(err) {
		return "", fmt.Errorf("GitLab can't find %s with this token. Check the path, and that the token's account can open the project", t.project)
	}
	return t.project, err
}

// Done closes the issue ref names. A ref it doesn't own, or one of another
// project than the one set, is left alone: the token may reach more than
// the project it was given for. Closing an issue already closed finds
// nothing to do.
func (t *Tracker) Done(ctx context.Context, repo, ref string) error {
	project, iid, ok := splitRef(ref)
	if !ok || project != t.project {
		return nil
	}
	_, err := t.client.JSON(ctx, integration.Request{
		Method: http.MethodPut, Header: t.header(), Idempotent: true,
		URL: t.issuesURL() + "/" + strconv.Itoa(iid) + "?state_event=close",
	}, nil, nil)
	return err
}
