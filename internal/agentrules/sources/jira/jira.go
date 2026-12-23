// Package jira is the Jira doc source: it reads the description of one Jira
// issue or epic for agent references. It registers in sources.Default.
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
	"sync"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/jira/jiracloud"
	"github.com/mergepace/mergepace/internal/integration"
)

// name is the registered name of the Jira source.
const name = "jira"

// The names of Jira's options, scope and secret. The Jira task source (#341)
// uses the same ones, so one connection serves both.
const (
	OptURL      = "url"
	OptEmail    = "email"
	ScopeKey    = "projects"
	SecretToken = "token"
)

// issueKey is a Jira issue key: the project key, a dash and a number.
var issueKey = regexp.MustCompile(`^([A-Z][A-Z0-9_]{1,9})-([1-9][0-9]{0,8})$`)

// Jira reads the description of one Jira issue or epic as Markdown. A
// reference's address is the issue key (PROJ-123). Its version is the issue's
// last update time. Comments, attachments, images and linked pages aren't
// read. It reads only issues in the projects the connection names, and
// is read once a day unless a Jira webhook tells Mergepace first.
//
// The Jira registered in Default has no connection and refuses every read;
// ForConnection makes one that reads with a connection's options, scope and
// token.
type Jira struct {
	// Client makes the calls; a shared default client when nil.
	Client *integration.Client
	// Event is true when the connection has a Jira webhook set up: Changes
	// then says "event".
	Event bool

	site, email, token string
	projects           map[string]bool
	connected          bool
}

var (
	jiraOnce   sync.Once
	jiraShared *integration.Client
)

func (j *Jira) client() *integration.Client {
	if j != nil && j.Client != nil {
		return j.Client
	}
	jiraOnce.Do(func() {
		jiraShared = &integration.Client{Name: name, Title: "Jira", Health: &integration.Health{}}
	})
	return jiraShared
}

func init() { sources.Default.Register(&Jira{}) }

// ForConnection makes a Jira that reads with one connection: opts and scope
// as the Spec names them, secrets holding the API token. It reaches nothing
// yet. Its errors say in plain words what to fix.
func (j *Jira) ForConnection(opts, scope, secrets map[string]string) (*Jira, error) {
	site, err := jiracloud.Site(opts[OptURL])
	if err != nil {
		return nil, err
	}
	email := strings.TrimSpace(opts[OptEmail])
	if email == "" || !strings.Contains(email, "@") || strings.ContainsAny(email, ":\r\n ") {
		return nil, errors.New("Give the email of the Jira account that made the API token, like you@example.com.")
	}
	if secrets[SecretToken] == "" {
		return nil, errors.New("Give the Jira API token: make one at id.atlassian.com, under Security, API tokens.")
	}
	projects := map[string]bool{}
	for _, p := range strings.Split(scope[ScopeKey], "\n") {
		if p = strings.TrimSpace(p); p != "" {
			projects[p] = true
		}
	}
	if len(projects) == 0 {
		return nil, errors.New("Name the Jira projects Mergepace may read, one per line, like MOB.")
	}
	n := &Jira{Event: j != nil && j.Event, site: site, email: email, token: secrets[SecretToken], projects: projects, connected: true}
	if j != nil {
		n.Client = j.Client
	}
	return n, nil
}

// Name is "jira".
func (*Jira) Name() string { return name }

// Changes is "event" when a Jira webhook is set up, else "daily".
func (j *Jira) Changes() sources.Changes {
	if j != nil && j.Event {
		return sources.ChangesEvent
	}
	return sources.ChangesDaily
}

// Spec describes the source.
func (*Jira) Spec() integration.Spec {
	return integration.Spec{
		Name: name, Title: "Jira", Tagline: "The description of a Jira issue or epic",
		Area: integration.AreaDocSource, Docs: "docs/doc-sources/jira.md",
		Options: []integration.Option{
			{Key: OptURL, Label: "Jira site", Kind: integration.OptionURL,
				Help: "The address of your Jira site, like https://acme.atlassian.net.", Validate: jiracloud.CheckSite},
			{Key: OptEmail, Label: "Account email", Kind: integration.OptionText,
				Help: "The email of the Jira account that made the API token."},
		},
		Scope: []integration.Option{
			{Key: ScopeKey, Label: "Projects", Kind: integration.OptionList,
				Help: "The Jira projects Mergepace may read, one key per line, like MOB."},
		},
		Reaches: jiraReaches,
		Secrets: []integration.SecretSpec{{Key: SecretToken, Label: "API token",
			Help: "An API token from id.atlassian.com (Security, API tokens) for an account that can only read the projects above."}},
	}
}

// jiraReaches places a call in the connection's projects: the issue it reads
// belongs to the project in its key. A call for anything else isn't known
// and is refused.
func jiraReaches(r integration.Request) (integration.Reach, bool) {
	u, err := url.Parse(r.URL)
	if err != nil || (r.Method != "" && r.Method != http.MethodGet) {
		return integration.Reach{}, false
	}
	rest, ok := strings.CutPrefix(u.Path, "/rest/api/3/issue/")
	if !ok {
		return integration.Reach{}, false
	}
	m := issueKey.FindStringSubmatch(rest)
	if m == nil {
		return integration.Reach{}, false
	}
	return integration.Reach{Key: ScopeKey, Entry: m[1]}, true
}

// Check accepts an issue key such as PROJ-123.
func (*Jira) Check(address string) error {
	if !issueKey.MatchString(strings.TrimSpace(address)) {
		return errors.New("That isn't a Jira issue key. Use the issue's key, like PROJ-123.")
	}
	return nil
}

// Read reads the issue's summary and description.
func (j *Jira) Read(ctx context.Context, address string) (sources.Doc, error) {
	if err := j.Check(address); err != nil {
		return sources.Doc{}, err
	}
	if j == nil || !j.connected {
		return sources.Doc{}, errors.New("Jira isn't connected here. Connect Jira first, then add the reference.")
	}
	key := strings.TrimSpace(address)
	project := issueKey.FindStringSubmatch(key)[1]
	if !j.projects[project] {
		return sources.Doc{}, fmt.Errorf("This connection can't reach project %s: it isn't in its projects. Someone who manages the connection can add it.", project)
	}
	auth := base64.StdEncoding.EncodeToString([]byte(j.email + ":" + j.token))
	resp, err := j.client().Do(ctx, integration.Request{
		URL:    j.site + "/rest/api/3/issue/" + key + "?fields=summary,description,updated",
		Header: http.Header{"Authorization": {"Basic " + auth}, "Accept": {"application/json"}},
	})
	if err != nil {
		return sources.Doc{}, err
	}
	switch {
	case resp.Status == http.StatusUnauthorized:
		return sources.Doc{}, errors.New("Jira refused the email and token. Check them, and make a new API token if it expired.")
	case resp.Status == http.StatusForbidden || resp.Status == http.StatusNotFound:
		return sources.Doc{}, errors.New("Jira can't show that issue. Check the key, and that the account can read its project.")
	case resp.Status < 200 || resp.Status > 299:
		return sources.Doc{}, fmt.Errorf("Jira answered with status %d. Try again later.", resp.Status)
	}
	var issue struct {
		Fields struct {
			Summary     string          `json:"summary"`
			Description json.RawMessage `json:"description"`
			Updated     string          `json:"updated"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(resp.Body, &issue); err != nil {
		return sources.Doc{}, errors.New("Jira's answer wasn't what Mergepace expected. Check the site address.")
	}
	return sources.Doc{Title: key + ": " + strings.TrimSpace(issue.Fields.Summary), Text: jiracloud.Text(issue.Fields.Description), Version: issue.Fields.Updated}, nil
}
