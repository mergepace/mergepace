// Package jira is the task source for Jira Cloud: an adapter that registers
// itself in sources.Default. It reads the open issues of one project that
// carry a label, and moves one to a "done" status when its pull request
// merges.
//
// Everything it calls goes through integration.Client, and the "Paths:" line
// and the priority scale are the shared helpers in taskhelp. (The Jira doc
// source in internal/agentrules/sources/jira is a different adapter that
// reads documents; the two share the names of their options, so one
// connection can serve both.) Reading is safe to send again; moving an
// issue is sent once.
package jira

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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
const Name = "jira"

// The options, as the Spec names them. url, email and token are the names
// the Jira doc source uses.
const (
	OptURL     = "url"
	OptEmail   = "email"
	OptProject = "project"
	OptLabel   = "label"
	SecKey     = "token"
)

// DefaultLabel is what a person doesn't have to type.
const DefaultLabel = "agent-ready"

// projectExpr is a Jira project key: capitals, digits and underscores,
// starting with a capital, two to ten characters long.
const projectExpr = `[A-Z][A-Z0-9_]{1,9}`

// RefPattern is the form of ref this source owns: the project key, a dash
// and the issue's number ("MOB-123"), as Jira writes it.
const RefPattern = projectExpr + `-[1-9][0-9]{0,8}`

var (
	projectRe = regexp.MustCompile(`^` + projectExpr + `$`)
	refRe     = regexp.MustCompile(`^(` + projectExpr + `)-([1-9][0-9]{0,8})$`)
	refOwn    = taskhelp.MustPattern(RefPattern)
)

// splitRef is the project key of a ref this source owns.
func splitRef(ref string) (project string, ok bool) {
	m := refRe.FindStringSubmatch(ref)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// cleanProject checks a project key as a person typed it and returns it in
// capitals.
func cleanProject(v string) (string, error) {
	k := strings.ToUpper(strings.TrimSpace(v))
	if !projectRe.MatchString(k) {
		return "", fmt.Errorf("the project is its key in Jira, such as MOB: it is the letters before the dash in an issue's key (MOB-123)")
	}
	return k, nil
}

// cleanSite checks the site address a person typed: a public https address
// with nothing after the name. It returns it as "https://host".
func cleanSite(v string) (string, error) {
	return integration.CleanSiteRoot(v, "your Jira site", integration.URLWords{Address: "the Jira site address", Example: "https://acme.atlassian.net"})
}

// cleanLabel checks a label: Jira labels hold no spaces.
func cleanLabel(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return DefaultLabel, nil
	}
	if !taskhelp.PlainText(v) || len(v) > 255 || strings.ContainsAny(v, " \t\"\\") {
		return "", fmt.Errorf("the label can't hold spaces, quotes or invisible characters or be over 255 characters long: type the label's name as Jira shows it")
	}
	return v, nil
}

// Spec describes the source: what a person sets, and the one secret.
func Spec() integration.Spec {
	return integration.Spec{
		Name:  Name,
		Title: "Jira",
		Area:  integration.AreaTaskSource,
		Docs:  "docs/tasks/jira.md",
		Options: []integration.Option{
			{Key: OptURL, Label: "Jira site", Kind: integration.OptionURL,
				Help:     "The address of your Jira site, like https://acme.atlassian.net.",
				Validate: func(v string) error { _, err := cleanSite(v); return err }},
			{Key: OptEmail, Label: "Account email", Kind: integration.OptionText,
				Help:     "The email of the Jira account that made the API token.",
				Validate: checkEmail},
			{Key: OptProject, Label: "Project", Kind: integration.OptionText,
				Help:     "The project's key, such as MOB: the letters before the dash in an issue's key (MOB-123).",
				Validate: func(v string) error { _, err := cleanProject(v); return err }},
			{Key: OptLabel, Label: "Label", Kind: integration.OptionText, Default: DefaultLabel,
				Help:     "Open issues of the project with this label are the tasks agents can take.",
				Validate: func(v string) error { _, err := cleanLabel(v); return err }},
		},
		Secrets: []integration.SecretSpec{{Key: SecKey, Label: "API token", Page: "https://id.atlassian.com/manage-profile/security/api-tokens",
			Help: "An API token from id.atlassian.com (Security, API tokens), made by an account that can see and move the project's issues."}},
	}
}

func checkEmail(v string) error {
	v = strings.TrimSpace(v)
	if v == "" || !strings.Contains(v, "@") || strings.ContainsAny(v, ":\r\n \t") {
		return fmt.Errorf("Give the email of the Jira account that made the API token, like you@example.com.")
	}
	return nil
}

// Source is the registered kind of this source.
func Source() sources.Source {
	s := sources.Tracker(Spec(), refOwn, []string{"MOB-123", "WEB_2-1"}, New)
	s.Keyed, s.Place, s.Label = true, OptProject, OptLabel
	s.Places = func(ctx context.Context, opts, secrets map[string]string, client *integration.Client) ([]taskhelp.Place, error) {
		t := &Tracker{client: client}
		if err := t.signIn(opts, secrets); err != nil {
			return nil, err
		}
		return t.projects(ctx)
	}
	return s
}

func init() { sources.Default.Register(Source()) }

// Tracker is the Jira task source for one project.
type Tracker struct {
	client  *integration.Client
	site    string
	project string
	label   string
	auth    string
}

// New makes the source from the options and secrets (keyed as the Spec
// names them), calling Jira through client. It reaches nothing yet. It
// fails, in plain words, on a missing project, address, email or token and
// on a value it can't use.
func New(opts, secrets map[string]string, client *integration.Client) (*Tracker, error) {
	for k := range opts {
		switch k {
		case OptURL, OptEmail, OptProject, OptLabel:
		default:
			return nil, fmt.Errorf("the Jira task source has no option %q: remove it", k)
		}
	}
	for k := range secrets {
		if k != SecKey {
			return nil, fmt.Errorf("the Jira task source has no secret %q: remove it", k)
		}
	}
	t := &Tracker{client: client}
	err := t.signIn(opts, secrets)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts[OptProject]) == "" {
		return nil, fmt.Errorf("say which Jira project to read, by its key, such as MOB")
	}
	if t.project, err = cleanProject(opts[OptProject]); err != nil {
		return nil, err
	}
	if t.label, err = cleanLabel(opts[OptLabel]); err != nil {
		return nil, err
	}
	return t, nil
}

// signIn sets the site, and the account and token its calls are made with.
func (t *Tracker) signIn(opts, secrets map[string]string) (err error) {
	if t.site, err = cleanSite(opts[OptURL]); err != nil {
		return err
	}
	if err = checkEmail(opts[OptEmail]); err != nil {
		return err
	}
	tok := secrets[SecKey]
	if tok == "" || strings.ContainsAny(tok, "\r\n \t") {
		return fmt.Errorf("paste a Jira API token: make one at id.atlassian.com, under Security, API tokens")
	}
	t.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(strings.TrimSpace(opts[OptEmail])+":"+tok))
	return nil
}

// Name is the source's name.
func (*Tracker) Name() string { return Name }

// Owns says whether ref is a Jira ref ("MOB-123").
func (*Tracker) Owns(ref string) bool {
	_, ok := splitRef(ref)
	return ok
}

func (t *Tracker) header() http.Header {
	return http.Header{"Authorization": {t.auth}, "Accept": {"application/json"}}
}

// pageSize is the issues asked for at a time.
const pageSize = 100

// Reading stops at the same bounds integration.Pages uses.
const (
	maxItems = integration.DefaultMaxItems
	maxPages = 100
)

// issue is what Tasks reads of a Jira issue.
type issue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary     string                 `json:"summary"`
		Description string                 `json:"description"`
		Created     jiraTime               `json:"created"`
		Priority    *struct{ Name string } `json:"priority"`
		Links       []struct {
			Type struct {
				Name string `json:"name"`
			} `json:"type"`
			Inward *struct {
				Key string `json:"key"`
			} `json:"inwardIssue"`
		} `json:"issuelinks"`
	} `json:"fields"`
}

// blockedBy is the issues that block this one: the "Blocks" links whose
// inward end (the "is blocked by" side) is another issue. The search carries
// the links already, so reading them costs no call.
func (is issue) blockedBy() []string {
	var out []string
	for _, l := range is.Fields.Links {
		if strings.EqualFold(l.Type.Name, "Blocks") && l.Inward != nil && l.Inward.Key != "" {
			out = append(out, l.Inward.Key)
		}
	}
	return out
}

// jiraTime reads Jira's time form ("2026-11-03T10:00:00.000+0000"); one it
// can't read is the zero time, which sorts first.
type jiraTime struct{ time.Time }

func (j *jiraTime) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05.000-0700", time.RFC3339Nano, "2006-01-02T15:04:05-0700"} {
		if tm, err := time.Parse(layout, s); err == nil {
			j.Time = tm.UTC()
			return nil
		}
	}
	return nil
}

// jql quotes a value for Jira's query language.
func jql(v string) string { return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"` }

// Tasks reads the project's open issues with the label, oldest first. repo
// (the Mergepace repository) isn't used: the project is the option's. Jira
// pages with a token in the request, so the pages are read here.
func (t *Tracker) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	query := "project = " + jql(t.project) + " AND labels = " + jql(t.label) +
		" AND statusCategory != Done ORDER BY created ASC"
	var out []route.Task
	seen := map[string]bool{}
	token := ""
	for page := 0; page < maxPages && len(out) < maxItems; page++ {
		q := url.Values{"jql": {query}, "fields": {"summary,description,created,priority,issuelinks"}, "maxResults": {fmt.Sprint(pageSize)}}
		if token != "" {
			q.Set("nextPageToken", token)
		}
		var resp struct {
			Issues        []issue `json:"issues"`
			NextPageToken string  `json:"nextPageToken"`
			IsLast        bool    `json:"isLast"`
		}
		if _, err := t.client.JSON(ctx, integration.Request{URL: t.site + "/rest/api/2/search/jql?" + q.Encode(), Header: t.header()}, nil, &resp); err != nil {
			return nil, err
		}
		for _, is := range resp.Issues {
			proj, ok := splitRef(is.Key)
			if !ok || proj != t.project || seen[is.Key] || len(out) >= maxItems {
				continue
			}
			seen[is.Key] = true
			title := is.Fields.Summary
			if title == "" || !taskhelp.PlainText(title) {
				title = is.Key
			}
			desc := wikiToPlain(is.Fields.Description)
			form := taskform.Read(desc)
			paths, unread := form.PathNames(), taskhelp.PathsUnread(form.PathsUnread)
			pr := ""
			if is.Fields.Priority != nil {
				pr = is.Fields.Priority.Name
			}
			task := route.Task{
				Ref: is.Key, Title: title, URL: t.site + "/browse/" + is.Key,
				DoneWhen: form.DoneWhenText(route.BuiltinDoneWhenMax), CheckText: route.CutCheckText(desc),
				Paths: paths, PathsUnread: unread, Order: is.Fields.Created.Time, Priority: priority(pr), SourceName: Name,
			}
			task.SetAfter(desc)
			task.SetBlockedBy(is.blockedBy())
			out = append(out, task)
		}
		if resp.IsLast || resp.NextPageToken == "" || resp.NextPageToken == token {
			break
		}
		token = resp.NextPageToken
	}
	return out, nil
}

// priority maps Jira's default names to 0 to 3: Highest is 3, High 2.
// Medium is Jira's default for every new issue, so it is normal, like Low,
// Lowest, no priority and a name Mergepace doesn't know: 0, which never
// raises a task.
func priority(name string) int {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "highest", "blocker", "critical":
		return 3
	case "high", "major":
		return 2
	}
	return 0
}

// Done moves the issue ref names to a status in Jira's "done" category,
// through the transition the issue's workflow offers for it. A ref it
// doesn't own, one of another project than the one set, or an issue already
// done, is left alone: the token may reach more than the project it was
// given for. A workflow that offers no way to done is said in plain words.
func (t *Tracker) Done(ctx context.Context, repo, ref string) error {
	proj, ok := splitRef(ref)
	if !ok || proj != t.project {
		return nil
	}
	base := t.site + "/rest/api/2/issue/" + ref
	var is struct {
		Fields struct {
			Project struct {
				Key string `json:"key"`
			} `json:"project"`
			Status struct {
				Category struct {
					Key string `json:"key"`
				} `json:"statusCategory"`
			} `json:"status"`
		} `json:"fields"`
	}
	if _, err := t.client.JSON(ctx, integration.Request{URL: base + "?fields=project,status", Header: t.header()}, nil, &is); err != nil {
		if taskhelp.NotFound(err) {
			return nil
		}
		return err
	}
	if !strings.EqualFold(is.Fields.Project.Key, t.project) || is.Fields.Status.Category.Key == "done" {
		return nil
	}
	var tr struct {
		Transitions []transition `json:"transitions"`
	}
	if _, err := t.client.JSON(ctx, integration.Request{URL: base + "/transitions", Header: t.header()}, nil, &tr); err != nil {
		return err
	}
	id := pick(tr.Transitions)
	if id == "" {
		return fmt.Errorf("%s's workflow in Jira has no step that leads to a done status from where it is (one that says the work was dropped, such as Won't do, isn't used), so Mergepace can't finish it: add one under the project's workflow settings, or move the issue by hand", ref)
	}
	_, err := t.client.JSON(ctx, integration.Request{Method: http.MethodPost, URL: base + "/transitions", Header: t.header()},
		map[string]any{"transition": map[string]string{"id": id}}, nil)
	return err
}

// RefState says whether the issue ref names is open, done, or ended without
// the work being done: a status of Jira's "done" category whose name, or
// whose resolution, says it was dropped ("Won't Do"). Jira answers 404 both
// for an issue that isn't there and for one the account may not see, so it
// is missing only while the account sees the project. A ref of another
// project than the one set is not this source's.
func (t *Tracker) RefState(ctx context.Context, repo, ref string) (string, error) {
	proj, ok := splitRef(ref)
	if !ok || proj != t.project {
		return "", route.ErrRefNotHere
	}
	var is struct {
		Fields struct {
			Project struct {
				Key string `json:"key"`
			} `json:"project"`
			Status struct {
				Name     string `json:"name"`
				Category struct {
					Key string `json:"key"`
				} `json:"statusCategory"`
			} `json:"status"`
			Resolution *struct {
				Name string `json:"name"`
			} `json:"resolution"`
		} `json:"fields"`
	}
	_, err := t.client.JSON(ctx, integration.Request{URL: t.site + "/rest/api/2/issue/" + ref + "?fields=project,status,resolution", Header: t.header()}, nil, &is)
	if taskhelp.NotFound(err) {
		if _, err := t.seesProject(ctx); err != nil {
			return "", err
		}
		return "", route.ErrRefMissing
	}
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(is.Fields.Project.Key, t.project) {
		return "", route.ErrRefNotHere
	}
	switch {
	case is.Fields.Status.Category.Key != "done":
		return route.RefOpen, nil
	case taskhelp.Dropped(is.Fields.Status.Name), is.Fields.Resolution != nil && taskhelp.Dropped(is.Fields.Resolution.Name):
		return route.RefCanceled, nil
	}
	return route.RefClosed, nil
}

// errUnseen is the answer for a project the account can't see.
type errUnseen struct{ project string }

func (e errUnseen) Error() string {
	return fmt.Sprintf("this token can't see a Jira project with the key %s. Give its account access to the project in Jira, or use another account's token", e.project)
}

// seesProject is the project set, when the account can see it; errUnseen
// when it can't.
func (t *Tracker) seesProject(ctx context.Context) (taskhelp.Place, error) {
	var p struct {
		Name string `json:"name"`
	}
	_, err := t.client.JSON(ctx, integration.Request{URL: t.site + "/rest/api/2/project/" + t.project, Header: t.header()}, nil, &p)
	if taskhelp.NotFound(err) {
		err = errUnseen{t.project}
	}
	return taskhelp.Place{Key: t.project, Name: p.Name}, err
}

// projects are the projects the account can see, by their key.
func (t *Tracker) projects(ctx context.Context) ([]taskhelp.Place, error) {
	var page struct {
		Values []struct {
			Key  string `json:"key"`
			Name string `json:"name"`
		} `json:"values"`
	}
	_, err := t.client.JSON(ctx, integration.Request{URL: t.site + "/rest/api/2/project/search?orderBy=key&maxResults=" + strconv.Itoa(sources.MaxPlaces), Header: t.header()}, nil, &page)
	if err != nil {
		return nil, err
	}
	var out []taskhelp.Place
	for _, p := range page.Values {
		if projectRe.MatchString(p.Key) {
			out = append(out, taskhelp.Place{Key: p.Key, Name: p.Name})
		}
	}
	return out, nil
}

// Place is the project's name, or which projects the account can see when
// not this one: Jira's search answers "no issues" for a project it can't see.
func (t *Tracker) Place(ctx context.Context) (string, error) {
	p, err := t.seesProject(ctx)
	if !errors.As(err, new(errUnseen)) {
		return p.String(), err
	}
	all, listErr := t.projects(ctx)
	if listErr != nil {
		return "", err
	}
	return "", fmt.Errorf("this token can't see a Jira project with the key %s. %s Give its account access to %s in Jira, or choose another project.", t.project, taskhelp.CanSee("project", all), t.project)
}

// transition is one step an issue's workflow offers.
type transition struct {
	ID string `json:"id"`
	To struct {
		Name     string `json:"name"`
		Category struct {
			Key string `json:"key"`
		} `json:"statusCategory"`
	} `json:"to"`
}

// pick is the step to the status that says the work is done: "Done" by name,
// else the first done status whose name doesn't say the work was dropped
// ("Won't do" is in Jira's done category too); "" when there is none.
func pick(steps []transition) string {
	first := ""
	for _, s := range steps {
		if s.ID == "" || s.To.Category.Key != "done" || taskhelp.Dropped(s.To.Name) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(s.To.Name), "done") {
			return s.ID
		}
		if first == "" {
			first = s.ID
		}
	}
	return first
}
