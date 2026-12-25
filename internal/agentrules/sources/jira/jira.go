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

// Connected is true once the source reads with a connection.
func (j *Jira) Connected() bool { return j != nil && j.connected }

// ForConnection makes a Jira that reads with one connection: opts and scope
// as the Spec names them, secrets holding the API token. It reaches nothing
// yet. Its errors say in plain words what to fix.
func (j *Jira) ForConnection(opts, scope, secrets map[string]string) (*Jira, error) {
	site, err := cleanJiraSite(opts[OptURL])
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

// cleanJiraSite checks the Jira site address: a public https address
// (integration.CheckPublicURLAs, the same rule as the calls) with nothing
// after the name.
func cleanJiraSite(v string) (string, error) {
	v = strings.TrimSpace(v)
	if err := integration.CheckPublicURLAs(v, integration.URLWords{Address: "the Jira site address", Example: "https://acme.atlassian.net", Sentence: true}); err != nil {
		return "", err
	}
	u, _ := url.Parse(v) // CheckPublicURLAs read it
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("Give the address of your Jira site, like https://acme.atlassian.net, with nothing after the name.")
	}
	return "https://" + u.Host, nil
}

// checkJiraSite is the site option's check: cleanJiraSite.
func checkJiraSite(v string) error {
	_, err := cleanJiraSite(v)
	return err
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
				Help: "The address of your Jira site, like https://acme.atlassian.net.", Validate: checkJiraSite},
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
	return sources.Doc{Title: key + ": " + strings.TrimSpace(issue.Fields.Summary), Text: ToText(issue.Fields.Description), Version: issue.Fields.Updated}, nil
}

// adfNode is one node of Jira's document format.
type adfNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text"`
	Attrs   map[string]any `json:"attrs"`
	Content []adfNode      `json:"content"`
}

// maxADFDepth stops a document nested without end.
const maxADFDepth = 30

// ToText turns a description in Jira's document format into Markdown:
// headings, lists, code, quotes and tables are kept; images, files and
// anything it doesn't know are dropped. "" when it can't read it.
func ToText(raw json.RawMessage) string {
	var doc adfNode
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	return strings.TrimSpace(strings.Join(adfBlocks(doc.Content, 0), "\n\n"))
}

// adfBlocks renders block nodes, each as text that may span lines.
func adfBlocks(nodes []adfNode, depth int) []string {
	if depth > maxADFDepth {
		return nil
	}
	var out []string
	for _, n := range nodes {
		var s string
		switch n.Type {
		case "paragraph":
			s = adfInline(n.Content)
		case "heading":
			level := 1
			if f, ok := n.Attrs["level"].(float64); ok && f >= 1 && f <= 6 {
				level = int(f)
			}
			s = strings.Repeat("#", level) + " " + adfInline(n.Content)
		case "bulletList", "orderedList":
			s = adfList(n, depth)
		case "codeBlock":
			s = "```\n" + adfInline(n.Content) + "\n```"
		case "blockquote":
			s = "> " + strings.ReplaceAll(strings.Join(adfBlocks(n.Content, depth+1), "\n\n"), "\n", "\n> ")
		case "rule":
			s = "---"
		case "table":
			s = adfTable(n, depth)
		case "panel", "expand", "nestedExpand":
			s = strings.Join(adfBlocks(n.Content, depth+1), "\n\n")
		}
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func adfList(n adfNode, depth int) string {
	var lines []string
	for i, item := range n.Content {
		marker := "- "
		if n.Type == "orderedList" {
			marker = fmt.Sprintf("%d. ", i+1)
		}
		parts := adfBlocks(item.Content, depth+1)
		if len(parts) == 0 {
			continue
		}
		// Every line after the first sits under the marker.
		text := strings.ReplaceAll(strings.Join(parts, "\n"), "\n", "\n  ")
		lines = append(lines, marker+text)
	}
	return strings.Join(lines, "\n")
}

func adfTable(n adfNode, depth int) string {
	var rows [][]string
	for _, row := range n.Content {
		var cells []string
		for _, c := range row.Content {
			text := strings.Join(adfBlocks(c.Content, depth+1), " ")
			text = strings.ReplaceAll(strings.Join(strings.Fields(text), " "), "|", `\|`)
			cells = append(cells, text)
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	if len(rows) == 0 {
		return ""
	}
	width := 0
	for _, r := range rows {
		width = max(width, len(r))
	}
	line := func(r []string) string {
		for len(r) < width {
			r = append(r, "")
		}
		return "| " + strings.Join(r, " | ") + " |"
	}
	out := []string{line(rows[0]), "|" + strings.Repeat(" --- |", width)}
	for _, r := range rows[1:] {
		out = append(out, line(r))
	}
	return strings.Join(out, "\n")
}

// adfInline renders the text of inline nodes. Media, which the issue's
// files and images are, is dropped.
func adfInline(nodes []adfNode) string {
	var b strings.Builder
	for _, n := range nodes {
		switch n.Type {
		case "text":
			b.WriteString(n.Text)
		case "hardBreak":
			b.WriteString("\n")
		case "mention", "emoji", "status":
			if t, ok := n.Attrs["text"].(string); ok {
				b.WriteString(t)
			}
		case "inlineCard":
			if u, ok := n.Attrs["url"].(string); ok {
				b.WriteString(u)
			}
		}
	}
	return b.String()
}
