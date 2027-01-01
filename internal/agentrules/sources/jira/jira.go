// Package jira is the Jira doc source: it reads the description of one Jira
// issue or epic for agent references, through a workspace's connection
// (sources.Through; internal/docconnect finds the connection). It registers
// in sources.Default.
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

// Name is the registered name of the Jira doc source. It isn't "jira", the
// Jira that hands out tasks: that one is a repository's connection and may
// write, this one is a workspace's and only reads, so the two connections
// are kept apart and never taken for each other.
const Name = "jira-docs"

// The names of the connection's options, scope and secret.
const (
	OptURL      = "url"
	OptEmail    = "email"
	ScopeKey    = "projects"
	SecretToken = "token"
)

// maxTested is the most projects the connection's test reads.
const maxTested = 10

var (
	// issueKey is a Jira issue key: the project key, a dash and a number.
	issueKey = regexp.MustCompile(`^([A-Z][A-Z0-9_]{1,9})-([1-9][0-9]{0,8})$`)
	// issuePath is where an issue's web address names it.
	issuePath = regexp.MustCompile(`/(?:browse|issues)/([A-Za-z][A-Za-z0-9_]{1,9}-[1-9][0-9]{0,8})/?$`)
	// projectKey is a Jira project key, as the scope lists it.
	projectKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{1,9}$`)
)

// Jira reads the description of one Jira issue or epic as Markdown. A
// reference's address is the issue key (PROJ-123). Its version is the issue's
// last update time. Comments, attachments, images and linked pages aren't
// read. It reads only issues in the projects the connection names, and
// is read once a day unless a Jira webhook tells Mergepace first.
//
// The Jira registered in Default has no connection and refuses every read;
// Through makes a copy that reads with a connection's options, scope and
// token.
type Jira struct {
	// Client makes the calls; a shared default client when nil.
	Client *integration.Client
	// Connection gives the connection a read goes through (its options,
	// scope and token, opened for that read). The registered source has
	// none, so it says to connect Jira first.
	Connection sources.Opener
	// Event is true when the connection has a Jira webhook set up: Changes
	// then says "event".
	Event bool
}

var _ sources.Through = (*Jira)(nil)

// sharedClient is the client of a Jira given none, made once.
var sharedClient = sync.OnceValue(func() *integration.Client {
	return &integration.Client{Name: Name, Title: "Jira", Health: &integration.Health{}}
})

func (j *Jira) client() *integration.Client {
	if j != nil && j.Client != nil {
		return j.Client
	}
	return sharedClient()
}

func init() { sources.Default.Register(&Jira{}) }

// Connected is true once a connection is set; the registered source has none.
func (j *Jira) Connected() bool { return j != nil && j.Connection != nil }

// Through is a copy of j that reads through open's connection, with client
// (nil keeps j's).
func (j *Jira) Through(client *integration.Client, open sources.Opener) sources.DocSource {
	out := &Jira{Connection: open}
	if j != nil {
		out.Client, out.Event = j.Client, j.Event
	}
	if client != nil {
		out.Client = client
	}
	return out
}

// site is a connection's Jira site and account: what every call needs.
type site struct {
	base, email string
	projects    []string
}

// placeSite reads conn's site, account email and projects, with no call and
// no secret. Its errors say in plain words what to fix.
func placeSite(conn integration.Connection) (site, error) {
	base, err := cleanJiraSite(conn.Options[OptURL])
	if err != nil {
		return site{}, errors.New("The connection has no usable Jira site. " + err.Error())
	}
	email := strings.TrimSpace(conn.Options[OptEmail])
	if checkEmail(email) != nil {
		return site{}, errors.New("The connection has no usable account email. Give the email of the Jira account that made the API token, like you@example.com.")
	}
	return site{base: base, email: email, projects: sources.EntryLines(conn.Scope[ScopeKey])}, nil
}

// Within says, with no call, whether the issue at address is in one of
// conn's projects on its site.
func (j *Jira) Within(conn integration.Connection, address string) error {
	if err := j.Check(address); err != nil {
		return err
	}
	s, err := placeSite(conn)
	if err != nil {
		return err
	}
	is, _ := parseIssue(address) // Check read it
	return s.holds(is)
}

// Entry is the project conn must list to read the issue at address: the
// one its key names. A connection with no usable site places nothing.
func (j *Jira) Entry(conn integration.Connection, address string) (string, string, error) {
	if err := j.Check(address); err != nil {
		return "", "", err
	}
	s, err := placeSite(conn)
	if err != nil {
		return "", "", err
	}
	is, _ := parseIssue(address) // Check read it
	if err := s.onSite(is); err != nil {
		return "", "", err
	}
	return ScopeKey, is.project, nil
}

// onSite refuses an issue whose address is on another site.
func (s site) onSite(is issueAt) error {
	if here, _ := url.Parse(s.base); is.host != "" && !strings.EqualFold(is.host, here.Host) {
		return fmt.Errorf("That issue isn't on %s, the Jira this connection reads. Use an issue from there.", here.Host)
	}
	return nil
}

// holds refuses an issue on another site or in a project the connection
// doesn't list.
func (s site) holds(is issueAt) error {
	if err := s.onSite(is); err != nil {
		return err
	}
	return s.reaches(is.project)
}

// reaches refuses a project the connection doesn't list.
func (s site) reaches(project string) error {
	for _, p := range s.projects {
		if strings.EqualFold(p, project) {
			return nil
		}
	}
	return fmt.Errorf("This connection can't reach project %s: it isn't in its projects. A workspace admin can add it to the connection's projects.", project)
}

// header is the sign-in and answer format of every call.
func (s site) header(token string) http.Header {
	auth := base64.StdEncoding.EncodeToString([]byte(s.email + ":" + token))
	return http.Header{"Authorization": {"Basic " + auth}, "Accept": {"application/json"}}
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

// checkEmail is the account email option's check.
func checkEmail(v string) error {
	v = strings.TrimSpace(v)
	if v == "" || !strings.Contains(v, "@") || strings.ContainsAny(v, ":\r\n ") {
		return errors.New("Give the email of the Jira account that made the API token, like you@example.com.")
	}
	return nil
}

// checkProjects is the projects scope's check: project keys, one per line.
// An empty list is allowed: such a connection reads nothing.
func checkProjects(v string) error {
	for _, p := range sources.EntryLines(v) {
		if !projectKey.MatchString(p) {
			return errors.New("A Jira project key is letters and digits, like MOB. Put one on each line.")
		}
	}
	return nil
}

// Name is "jira-docs".
func (*Jira) Name() string { return Name }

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
		Name: Name, Title: "Jira", Tagline: "The description of a Jira issue or epic",
		Area: integration.AreaDocSource, Docs: "docs/doc-sources/jira.md",
		Options: []integration.Option{
			{Key: OptURL, Label: "Jira site", Kind: integration.OptionURL,
				Help: "The address of your Jira site, like https://acme.atlassian.net.", Validate: checkJiraSite},
			{Key: OptEmail, Label: "Account email", Kind: integration.OptionText,
				Help: "The email of the Jira account that made the API token.", Validate: checkEmail},
		},
		Scope: []integration.Option{
			{Key: ScopeKey, Label: "Projects", Kind: integration.OptionList,
				Help: "The Jira projects Mergepace may read, one key per line, like MOB.", Validate: checkProjects},
		},
		Reaches: jiraReaches,
		Secrets: []integration.SecretSpec{{Key: SecretToken, Label: "API token", Page: sources.AtlassianKeys,
			Help: "On Atlassian's page press \"Create API token\" (not the one with scopes), and paste the token here. Mergepace only reads with it."}},
		Account: &integration.Account{Group: sources.AtlassianAccount, Site: jiraSite,
			SiteOptions: func(site string) map[string]string { return map[string]string{OptURL: site} },
			Options:     []string{OptEmail}, Secrets: []string{SecretToken}},
	}
}

// jiraSite is the site a connection's options name ("https://" and its
// host in lower case), or "" when it isn't a site Mergepace can read.
func jiraSite(options map[string]string) string {
	site, err := cleanJiraSite(options[OptURL])
	if err != nil {
		return ""
	}
	return strings.ToLower(site)
}

// jiraReaches places a call in the connection's projects: a read of an
// issue belongs to the project in its key, and a read of a project (the
// connection's test) to that project. A call for anything else isn't known
// and is refused.
func jiraReaches(r integration.Request) (integration.Reach, bool) {
	u, err := url.Parse(r.URL)
	if err != nil || (r.Method != "" && r.Method != http.MethodGet) {
		return integration.Reach{}, false
	}
	if rest, ok := strings.CutPrefix(u.Path, "/rest/api/3/issue/"); ok {
		if m := issueKey.FindStringSubmatch(rest); m != nil {
			return integration.Reach{Key: ScopeKey, Entry: m[1]}, true
		}
	}
	// A search (a person picking issues) must be one inside that project.
	if p := r.Header.Get(projectHeader); u.Path == searchPath && projectKey.MatchString(p) && strings.HasPrefix(u.Query().Get("jql"), inProject(p)) {
		return integration.Reach{Key: ScopeKey, Entry: p}, true
	}
	if rest, ok := strings.CutPrefix(u.Path, "/rest/api/3/project/"); ok && rest != "search" && projectKey.MatchString(rest) {
		return integration.Reach{Key: ScopeKey, Entry: rest}, true
	}
	return integration.Reach{}, false
}

// issueAt is the issue an address names.
type issueAt struct {
	host         string // "" when the address is the key alone
	key, project string // in capitals, as Jira writes them
}

var errIssue = errors.New("That isn't a Jira issue. Use the issue's address or its key, like PROJ-123.")

// parseIssue reads an issue's key (in any case) or its web address: its own
// page, or a board or list it is open over.
func parseIssue(address string) (issueAt, error) {
	a := strings.TrimSpace(address)
	var is issueAt
	if strings.Contains(a, "://") {
		u, err := url.Parse(a)
		if err != nil || len(a) > 2000 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return issueAt{}, errIssue
		}
		is.host = u.Host
		if a = u.Query().Get("selectedIssue"); a == "" {
			m := issuePath.FindStringSubmatch(u.Path)
			if m == nil {
				return issueAt{}, errIssue
			}
			a = m[1]
		}
	}
	m := issueKey.FindStringSubmatch(strings.ToUpper(a))
	if m == nil {
		return issueAt{}, errIssue
	}
	is.key, is.project = m[0], m[1]
	return is, nil
}

// Check accepts an issue key such as PROJ-123, or the issue's address.
func (*Jira) Check(address string) error {
	_, err := parseIssue(address)
	return err
}

// Hosts is whether only Jira can read the page at u: an issue on one of
// Atlassian's sites.
func (*Jira) Hosts(u *url.URL) bool {
	_, err := parseIssue(u.String())
	return err == nil && strings.HasSuffix(strings.ToLower(u.Hostname()), ".atlassian.net")
}

// open is the connection this read goes through, its site and its token.
func (j *Jira) open(ctx context.Context) (site, string, error) {
	if !j.Connected() {
		return site{}, "", errors.New("Jira isn't connected here. A workspace admin can connect it, then add the issue.")
	}
	conn, err := j.Connection(ctx)
	if err != nil {
		return site{}, "", err
	}
	s, err := placeSite(conn)
	if err != nil {
		return site{}, "", err
	}
	tok := conn.Secrets[SecretToken]
	if tok == "" {
		return site{}, "", errors.New("The connection has no API token. A workspace admin can add one to the Jira connection.")
	}
	return s, tok, nil
}

// Read reads the issue's summary and description.
func (j *Jira) Read(ctx context.Context, address string) (sources.Doc, error) {
	is, err := parseIssue(address)
	if err != nil {
		return sources.Doc{}, err
	}
	s, tok, err := j.open(ctx)
	if err != nil {
		return sources.Doc{}, err
	}
	key := is.key
	if err := s.holds(is); err != nil {
		return sources.Doc{}, err
	}
	var issue struct {
		Fields struct {
			Summary     string          `json:"summary"`
			Description json.RawMessage `json:"description"`
			Updated     string          `json:"updated"`
		} `json:"fields"`
	}
	notFound := "Jira can't show that issue. Check the key, and that the account can read its project."
	if err := j.get(ctx, s.base+"/rest/api/3/issue/"+key+"?fields=summary,description,updated", s.header(tok), notFound, &issue); err != nil {
		return sources.Doc{}, err
	}
	return sources.Doc{Title: key + ": " + strings.TrimSpace(issue.Fields.Summary), Text: ToText(issue.Fields.Description), Version: issue.Fields.Updated}, nil
}

// get makes one read and decodes its JSON answer into out. notFound is
// what a 403 or 404 says.
func (j *Jira) get(ctx context.Context, u string, hdr http.Header, notFound string, out any) error {
	resp, err := j.client().Do(ctx, integration.Request{URL: u, Header: hdr})
	if err != nil {
		return err
	}
	switch {
	case resp.Status == http.StatusUnauthorized:
		return errors.New("Jira refused the email and token. Check them, and make a new API token if it expired.")
	case resp.Status == http.StatusForbidden || resp.Status == http.StatusNotFound:
		return errors.New(notFound)
	case resp.Status < 200 || resp.Status > 299:
		return fmt.Errorf("Jira answered with status %d. Try again later.", resp.Status)
	}
	if err := json.Unmarshal(resp.Body, out); err != nil {
		return errors.New("Jira's answer wasn't what Mergepace expected. Check the site address.")
	}
	return nil
}

// Test reads each of the connection's projects (at most 10) and says what
// it could read, for the connection's own test.
func (j *Jira) Test(ctx context.Context, conn integration.Connection) (string, error) {
	s, err := placeSite(conn)
	if err != nil {
		return "", err
	}
	tok := conn.Secrets[SecretToken]
	if tok == "" {
		return "", errors.New("The connection has no API token. Add one to the Jira connection.")
	}
	if len(s.projects) == 0 {
		return "", errors.New("The connection lists no projects, so it reads nothing. Add the project keys Mergepace may read, like MOB.")
	}
	list := s.projects
	if len(list) > maxTested {
		list = list[:maxTested]
	}
	var names []string
	for _, p := range list {
		var project struct{}
		notFound := fmt.Sprintf("Jira can't show the project %s. Check its key, and that the account can browse it.", p)
		if err := j.get(ctx, s.base+"/rest/api/3/project/"+url.PathEscape(p), s.header(tok), notFound, &project); err != nil {
			return "", err
		}
		names = append(names, strings.ToUpper(p))
	}
	msg := "Read the project " + names[0] + "."
	if len(names) > 1 {
		msg = "Read the projects " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + "."
	}
	if len(s.projects) > maxTested {
		msg += fmt.Sprintf(" The other %d weren't tried.", len(s.projects)-maxTested)
	}
	return msg, nil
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
