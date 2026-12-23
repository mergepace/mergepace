// Package jira is the task source for Jira Cloud: an adapter that registers
// itself in sources.Default. It reads the open issues of one project that
// carry a label, and moves one to a "done" status when its pull request
// merges. The server imports it for that.
//
// Everything it calls goes through integration.Client, and the "Paths:" line
// and the priority scale are the shared helpers in taskhelp.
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
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources/jira/jiracloud"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// Name is the source's name: its Spec's, and Task.SourceName.
const Name = "jira"

// The options and the secret, as the Spec names them.
const (
	OptSite    = "url"
	OptEmail   = "email"
	OptProject = "project"
	OptLabel   = "label"
	SecToken   = "token"
)

// DefaultLabel is what a person doesn't have to type.
const DefaultLabel = "agent-ready"

// keyExpr is a Jira project key: 2 to 10 capitals, digits or "_", starting
// with a letter.
const keyExpr = `[A-Z][A-Z0-9_]{1,9}`

// RefPattern is the form of ref this source owns: an issue key ("MOB-123").
const RefPattern = keyExpr + `-[1-9][0-9]{0,8}`

var (
	keyRe  = regexp.MustCompile(`^` + keyExpr + `$`)
	refOwn = taskhelp.MustPattern(RefPattern)
)

func cleanProject(v string) (string, error) {
	k := strings.ToUpper(strings.TrimSpace(v))
	if !keyRe.MatchString(k) {
		return "", errors.New("the project is its key in Jira, such as MOB: it is the letters before the dash in an issue's key (MOB-123)")
	}
	return k, nil
}

func cleanEmail(v string) (string, error) {
	v = strings.TrimSpace(v)
	if !strings.Contains(v, "@") || strings.ContainsAny(v, ": \t\r\n") {
		return "", errors.New("give the email of the Jira account that made the API token, such as you@example.com")
	}
	return v, nil
}

// cleanLabel checks a label: Jira's have no spaces, and one with a quote or
// a backslash could change the search it is put in.
func cleanLabel(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return DefaultLabel, nil
	}
	if len(v) > 255 || !taskhelp.PlainText(v) || strings.ContainsAny(v, " \t\"\\") {
		return "", errors.New("the label can't hold spaces, quotes or invisible characters: type it as Jira shows it, such as agent-ready")
	}
	return v, nil
}

// check is a clean function as an option's check.
func check(clean func(string) (string, error)) func(string) error {
	return func(v string) error { _, err := clean(v); return err }
}

// Spec describes the source: what a person sets, and the one secret.
func Spec() integration.Spec {
	return integration.Spec{
		Name: Name, Title: "Jira", Area: integration.AreaTaskSource, Docs: "docs/tasks/jira.md",
		Options: []integration.Option{
			{Key: OptSite, Label: "Jira site", Kind: integration.OptionURL, Validate: jiracloud.CheckSite,
				Help: "The address of your Jira site, such as https://acme.atlassian.net."},
			{Key: OptProject, Label: "Project", Kind: integration.OptionText, Validate: check(cleanProject),
				Help: "The project's key, such as MOB: the letters before the dash in an issue's key (MOB-123)."},
			{Key: OptLabel, Label: "Label", Kind: integration.OptionText, Default: DefaultLabel, Validate: check(cleanLabel),
				Help: "Open issues of the project with this label are the tasks agents can take."},
			{Key: OptEmail, Label: "Account email", Kind: integration.OptionText, Validate: check(cleanEmail),
				Help: "The email of the Jira account that made the API token."},
		},
		Secrets: []integration.SecretSpec{{Key: SecToken, Label: "API token",
			Help: "An API token from id.atlassian.com (Security, API tokens). Its account needs to see the project's issues and move them."}},
	}
}

// Source is the registered kind of this source.
func Source() sources.Source {
	s := sources.Tracker(Spec(), refOwn, []string{"MOB-123", "WEB_2-1"}, New)
	s.Keyed = true
	return s
}

func init() { sources.Default.Register(Source()) }

// Tracker is the Jira task source for one project.
type Tracker struct {
	client               *integration.Client
	site, project, label string
	auth                 string // the Authorization header
}

// New makes the source from the options and secrets (keyed as the Spec
// names them), calling Jira through client. It reaches nothing yet. It
// fails, in plain words, on a value it can't use.
func New(opts, secrets map[string]string, client *integration.Client) (*Tracker, error) {
	t := &Tracker{client: client}
	var err error
	if t.site, err = jiracloud.Site(opts[OptSite]); err != nil {
		return nil, err
	}
	if t.project, err = cleanProject(opts[OptProject]); err != nil {
		return nil, err
	}
	if t.label, err = cleanLabel(opts[OptLabel]); err != nil {
		return nil, err
	}
	email, err := cleanEmail(opts[OptEmail])
	if err != nil {
		return nil, err
	}
	token := secrets[SecToken]
	if token == "" || strings.ContainsAny(token, "\r\n \t") {
		return nil, errors.New("paste a Jira API token: make one at id.atlassian.com, under Security, API tokens")
	}
	t.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(email+":"+token))
	return t, nil
}

// Name is the source's name.
func (*Tracker) Name() string { return Name }

// Owns says whether ref is an issue key ("MOB-123").
func (*Tracker) Owns(ref string) bool { return refOwn.Owns(ref) }

func (t *Tracker) request(method, path string) integration.Request {
	return integration.Request{Method: method, URL: t.site + path, Header: http.Header{"Authorization": {t.auth}}}
}

// issue is what Mergepace reads of a Jira issue.
type issue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Created     string          `json:"created"`
		Priority    *struct {
			Name string `json:"name"`
		} `json:"priority"`
		Status status `json:"status"`
	} `json:"fields"`
}

type status struct {
	Name     string `json:"name"`
	Category struct {
		Key string `json:"key"`
	} `json:"statusCategory"`
}

// done says whether s is one of the statuses Jira counts as done.
func (s status) done() bool { return s.Category.Key == "done" }

const (
	pageSize = 100
	maxItems = integration.DefaultMaxItems
	maxPages = 100
)

// Tasks reads the project's open issues with the label, oldest first. repo
// isn't used: the project is the option's. Jira pages with a token; a page
// that brings nothing new ends the read, as Jira is known to repeat one.
func (t *Tracker) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	q := url.Values{
		"jql":        {fmt.Sprintf(`project = "%s" AND labels = "%s" AND statusCategory != Done ORDER BY created ASC, key ASC`, t.project, t.label)},
		"fields":     {"summary,description,created,priority"},
		"maxResults": {fmt.Sprint(pageSize)},
	}
	var out []route.Task
	seen := map[string]bool{}
	for page := 0; page < maxPages && len(out) < maxItems; page++ {
		var data struct {
			Issues []issue `json:"issues"`
			Next   string  `json:"nextPageToken"`
		}
		if _, err := t.client.JSON(ctx, t.request(http.MethodGet, "/rest/api/3/search/jql?"+q.Encode()), nil, &data); err != nil {
			return nil, err
		}
		before := len(out)
		for _, is := range data.Issues {
			if !t.mine(is.Key) || seen[is.Key] || len(out) >= maxItems {
				continue
			}
			seen[is.Key] = true
			out = append(out, t.task(is))
		}
		if data.Next == "" || len(out) == before {
			break
		}
		q.Set("nextPageToken", data.Next)
	}
	return out, nil
}

// mine says whether ref is an issue of the project set.
func (t *Tracker) mine(ref string) bool {
	return t.Owns(ref) && strings.HasPrefix(ref, t.project+"-")
}

func (t *Tracker) task(is issue) route.Task {
	title := is.Fields.Summary
	if title == "" || !taskhelp.PlainText(title) {
		title = is.Key
	}
	desc := jiracloud.Text(is.Fields.Description)
	paths, unread := taskhelp.ParsePathsChecked(desc)
	created, _ := time.Parse("2006-01-02T15:04:05.000-0700", is.Fields.Created) // unread: the zero time, first in its priority
	prio := 0
	if is.Fields.Priority != nil {
		prio = priority(is.Fields.Priority.Name)
	}
	return route.Task{Ref: is.Key, Title: title, URL: t.site + "/browse/" + is.Key, DoneWhen: taskhelp.DoneWhen(desc, route.BuiltinDoneWhenMax),
		Paths: paths, PathsUnread: unread, Order: created.UTC(), Priority: prio, SourceName: Name}
}

// priority maps Jira's priority names to 0 to 3: the ones it starts with,
// and the older ones. Teams can rename them; a name Mergepace doesn't know
// is 0, so it never raises a task.
func priority(name string) int {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "highest", "blocker", "critical", "urgent":
		return route.UrgentPriority
	case "high", "major":
		return 2
	case "medium":
		return 1
	}
	return 0
}

// Done moves the issue ref names to a "done" status through a step its
// workflow offers. A ref of another project, an issue already done and one
// that is gone are left alone.
func (t *Tracker) Done(ctx context.Context, repo, ref string) error {
	if !t.mine(ref) {
		return nil
	}
	path := "/rest/api/3/issue/" + ref
	var is issue
	switch _, err := t.client.JSON(ctx, t.request(http.MethodGet, path+"?fields=status"), nil, &is); {
	case gone(err):
		return nil
	case err != nil:
		return err
	}
	// An issue that moved to another project answers with its new key.
	if is.Key != ref || is.Fields.Status.done() {
		return nil
	}
	var steps struct {
		Transitions []transition `json:"transitions"`
	}
	if _, err := t.client.JSON(ctx, t.request(http.MethodGet, path+"/transitions"), nil, &steps); err != nil {
		return err
	}
	id := pick(steps.Transitions)
	if id == "" {
		return fmt.Errorf("Jira offers no step from %q to a done status for %s, so Mergepace can't finish it: move it yourself, or let the workflow go from any status to Done.", is.Fields.Status.Name, ref)
	}
	_, err := t.client.JSON(ctx, t.request(http.MethodPost, path+"/transitions"), map[string]any{"transition": map[string]string{"id": id}}, nil)
	return err
}

// gone says whether err is Jira's 404.
func gone(err error) bool {
	var e *integration.Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

type transition struct {
	ID string `json:"id"`
	To status `json:"to"`
}

// dropped are words in the names of done statuses for work that wasn't done.
var dropped = []string{"won't", "wont", "cancel", "reject", "duplicate", "declin", "abandon", "invalid"}

// pick is the step to the status that says the work is done: "Done" by name,
// else the first done status that doesn't say it was dropped; "" when none.
func pick(steps []transition) string {
	first := ""
	for _, s := range steps {
		if !s.To.done() || s.ID == "" {
			continue
		}
		name := strings.ToLower(strings.ReplaceAll(s.To.Name, "’", "'"))
		if name == "done" {
			return s.ID
		}
		bad := false
		for _, w := range dropped {
			bad = bad || strings.Contains(name, w)
		}
		if first == "" && !bad {
			first = s.ID
		}
	}
	return first
}
