package sources

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/mergepace/mergepace/internal/integration"
)

// notionName is the registered name of the Notion source.
const notionName = "notion"

// The Spec's own keys.
const (
	// NotionScopePages is the scope option: the pages a connection may read.
	NotionScopePages = "pages"
	// NotionSecretToken is the key of the connection made in Notion.
	NotionSecretToken = "token"
)

// notionBase is Notion's API address; notionVersion is the API version the
// reading below is written against.
const (
	notionBase    = "https://api.notion.com"
	notionVersion = "2022-06-28"
)

// What one read may cost, so a huge page can't run away: the pages of blocks
// asked for, and the calls for nested blocks and child pages.
const (
	notionMaxCalls = 60
	notionMaxDepth = 3
	// notionMaxFolderCalls is the most calls one read of a page and its
	// child pages (a "+" address) may make in all.
	notionMaxFolderCalls = 600
	// notionScopeHeader names the page a child page was found under. It is
	// set only on calls for a child that the parent's own listing named, so
	// a folder is read inside the scope of the page that was named. Notion
	// ignores it.
	notionScopeHeader = "X-Mergepace-Scope-Page"
)

// Notion reads a Notion page as Markdown, so an agent can be given it as a
// reference. It reads only the pages its connection's scope names (and, with
// a "+" after the address, their child pages), never a search of the
// account. Its calls go through integration.Client, with the connection's
// Guard on the context when the caller sets one.
type Notion struct {
	// Client makes the calls; a shared default client when nil.
	Client *integration.Client
	// Connection gives the connection the page is read through (its scope
	// and its token, opened for this call). The registered source has none,
	// so it says to connect Notion first; internal/docconnect reads through
	// a workspace's connection with a copy that has one (Through).
	Connection Opener
	// Base is the API address; Notion's own when empty (tests point it at a
	// fake).
	Base string
}

var (
	notionOnce   sync.Once
	notionShared *integration.Client
)

func (n *Notion) client() *integration.Client {
	if n != nil && n.Client != nil {
		return n.Client
	}
	notionOnce.Do(func() {
		notionShared = &integration.Client{Name: notionName, Title: "Notion", Health: &integration.Health{}}
	})
	return notionShared
}

func init() { Default.Register(&Notion{}) }

var _ Through = (*Notion)(nil)

// Connected is true once a connection is set; the registered source has none.
func (n *Notion) Connected() bool { return n != nil && n.Connection != nil }

// Through is a copy of n that reads through open's connection, with client
// (nil keeps n's).
func (n *Notion) Through(client *integration.Client, open Opener) DocSource {
	return throughCopy(n, func(out *Notion) {
		out.Connection = open
		if client != nil {
			out.Client = client
		}
	})
}

// Within says, with no call, whether the page at address is one of conn's
// pages. A "+" after the address is ignored: the child pages are read
// inside the page they were found under.
func (*Notion) Within(conn integration.Connection, address string) error {
	id, _, err := notionTarget(address)
	if err != nil {
		return err
	}
	return notionPlace(conn, id)
}

// Entry is the page conn must list to read address: the page itself (its
// child pages, asked for with "+", are read inside it).
func (*Notion) Entry(_ integration.Connection, address string) (string, string, error) {
	id, _, err := notionTarget(address)
	if err != nil {
		return "", "", err
	}
	return NotionScopePages, id, nil
}

// notionPlace refuses a page that isn't one of conn's pages. A page the
// connection lists in no readable form counts as not listed (fail closed).
func notionPlace(conn integration.Connection, id string) error {
	for _, line := range strings.Split(conn.Scope[NotionScopePages], "\n") {
		if p, err := notionPageID(line); err == nil && p == id {
			return nil
		}
	}
	return errors.New("That page isn't one this connection may read. An admin can add it to the connection's pages.")
}

// notionTarget reads an address: the page's ID and whether a "+" after it
// asks for its child pages too.
func notionTarget(address string) (id string, children bool, err error) {
	a := strings.TrimSpace(address)
	if strings.HasSuffix(a, "+") {
		a, children = strings.TrimSpace(strings.TrimSuffix(a, "+")), true
	}
	id, err = notionPageID(a)
	return id, children, err
}

// Name is "notion".
func (*Notion) Name() string { return notionName }

// Changes: a read once a day. Notion's webhooks need a public address
// Mergepace can't ask every owner to set up, and a page's last edited time
// costs one call to read.
func (*Notion) Changes() Changes { return ChangesDaily }

// Spec describes the source: one secret, and the pages it may read.
func (*Notion) Spec() integration.Spec {
	return integration.Spec{
		Name: notionName, Title: "Notion", Tagline: "Pages shared with a Notion integration",
		Area: integration.AreaDocSource, Docs: "docs/doc-sources/notion.md",
		Scope: []integration.Option{{
			Key: NotionScopePages, Label: "Pages", Kind: integration.OptionList,
			Clean: func(line string) string {
				if id, err := notionPageID(line); err == nil {
					return id
				}
				return line // Validate says what is wrong with it
			},
			Help: "The pages Mergepace may read, one address per line. Add + after the address when you give a page to agents, to give its child pages too.",
			Validate: func(v string) error {
				for _, line := range strings.Split(v, "\n") {
					if strings.TrimSpace(line) == "" {
						continue
					}
					if err := notionScopeEntry(line); err != nil {
						return err
					}
				}
				return nil
			},
		}},
		Reaches: notionReaches,
		Secrets: []integration.SecretSpec{{
			Key: NotionSecretToken, Label: "Key", Page: "https://www.notion.so/profile/integrations",
			Help: "In Notion, press New connection, allow only \"Read content\" and choose the pages it may see. Then paste its key here.",
		}},
	}
}

var (
	notionIDRe    = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	notionUUIDRe  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	notionTailRe  = regexp.MustCompile(`([0-9a-fA-F]{32})$`)
	errNotionAddr = errors.New("That isn't a Notion page. Use the page's address, like https://app.notion.com/p/Handbook-0123456789abcdef0123456789abcdef, or its ID.")
)

// notionHost is whether host is one of Notion's: where people open their
// pages (notion.com, notion.so before it) or publish them (notion.site).
func notionHost(host string) bool {
	host = "." + strings.ToLower(host)
	return strings.HasSuffix(host, ".notion.com") || strings.HasSuffix(host, ".notion.so") || strings.HasSuffix(host, ".notion.site")
}

// Hosts is whether only Notion can read the page at u. Notion's own web
// pages (its help, its blog) name no page this way and are web pages.
func (*Notion) Hosts(u *url.URL) bool {
	_, err := notionPageID(u.String())
	return err == nil
}

// notionPageID reads a page's ID from its address or ID and gives it in
// Notion's dashed form, lower case.
func notionPageID(address string) (string, error) {
	a := strings.TrimSpace(address)
	if a == "" || len(a) > 2000 {
		return "", errNotionAddr
	}
	raw := ""
	switch {
	case notionIDRe.MatchString(a):
		raw = a
	case notionUUIDRe.MatchString(a):
		raw = strings.ReplaceAll(a, "-", "")
	default:
		u, err := url.Parse(a)
		if err != nil || u.Scheme != "https" || u.User != nil {
			return "", errNotionAddr
		}
		if !notionHost(u.Hostname()) {
			return "", errNotionAddr
		}
		last := u.Path[strings.LastIndex(u.Path, "/")+1:]
		if open := u.Query().Get("p"); notionIDRe.MatchString(open) {
			last = open // a page open over another: the address names both
		}
		m := notionTailRe.FindStringSubmatch(strings.ReplaceAll(last, "-", ""))
		if m == nil {
			return "", errNotionAddr
		}
		raw = m[1]
	}
	raw = strings.ToLower(raw)
	return raw[:8] + "-" + raw[8:12] + "-" + raw[12:16] + "-" + raw[16:20] + "-" + raw[20:], nil
}

// notionScopeEntry checks one line of the pages list. The guard compares a
// call's page with the saved line exactly, so a line is saved in the one form
// a call is placed in, the dashed, lower-case ID (the option's Clean); any
// other form is refused.
func notionScopeEntry(line string) error {
	line = strings.TrimSpace(line)
	id, err := notionPageID(line)
	if err != nil {
		return err
	}
	if line != id {
		return fmt.Errorf("Write this page as its ID with dashes, lower case: %s", id)
	}
	return nil
}

// Check accepts a Notion page's address or ID, with + after it for its
// child pages. It makes no call.
func (*Notion) Check(address string) error {
	_, _, err := notionTarget(address)
	return err
}

// notionReaches places a call in the scope: a read of one page or its
// blocks reaches that page. Anything else (a search, a write) is refused.
func notionReaches(r integration.Request) (integration.Reach, bool) {
	if r.Method != http.MethodGet {
		return integration.Reach{}, false
	}
	u, err := url.Parse(r.URL)
	if err != nil {
		return integration.Reach{}, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "v1" || (parts[1] != "pages" && parts[1] != "blocks") {
		return integration.Reach{}, false
	}
	if parts[1] == "pages" && len(parts) != 3 || parts[1] == "blocks" && (len(parts) != 4 || parts[3] != "children") {
		return integration.Reach{}, false
	}
	id, err := notionPageID(parts[2])
	if err != nil {
		return integration.Reach{}, false
	}
	if parent := r.Header.Get(notionScopeHeader); parent != "" {
		if p, err := notionPageID(parent); err == nil {
			id = p
		}
	}
	return integration.Reach{Key: NotionScopePages, Entry: id}, true
}

// Read reads the page as Markdown, and with a + after the address its child
// pages too (at most MaxFolderDocs), as one text. Its version is the page's
// last edited time; with children it lists theirs too. Images and comments
// are left out.
func (n *Notion) Read(ctx context.Context, address string) (Doc, error) {
	id, children, err := notionTarget(address)
	if err != nil {
		return Doc{}, err
	}
	rd, err := n.begin(ctx, id)
	if err != nil {
		return Doc{}, err
	}
	doc, err := rd.page(id, "")
	if err != nil || !children {
		return doc, err
	}
	kids, note, err := rd.children(id)
	if err != nil {
		return Doc{}, err
	}
	var text strings.Builder
	text.WriteString(doc.Text)
	version := []string{doc.Version}
	for _, k := range kids {
		d, err := rd.page(k, id)
		if err != nil {
			return Doc{}, err
		}
		text.WriteString("\n\n## " + oneLine(d.Title) + "\n\n" + d.Text)
		version = append(version, k+"="+d.Version)
	}
	if note != "" {
		text.WriteString("\n\n" + note)
	}
	doc.Text, doc.Version = strings.TrimSpace(text.String()), strings.Join(version, ";")
	return doc, nil
}

var errNotionNotConnected = errors.New("Notion isn't connected here. Connect it first, then add the page.")

// begin opens the connection for one read of the page id: its token, and
// the page must be one the connection lists (no call, so a page taken off
// the list is refused before anything is sent).
func (n *Notion) begin(ctx context.Context, id string) (*notionRead, error) {
	if n == nil || n.Connection == nil {
		return nil, errNotionNotConnected
	}
	conn, err := n.Connection(ctx)
	if err != nil {
		return nil, err
	}
	if err := notionPlace(conn, id); err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(conn.Secrets[NotionSecretToken])
	if tok == "" {
		return nil, errors.New("The connection has no key. Paste one in the workspace's Knowledge › Documents.")
	}
	return &notionRead{n: n, ctx: ctx, token: tok}, nil
}

// page reads one page. With parent set, the page is a child found under
// parent: every call is placed in parent's scope, and the page must say
// parent is its parent page, or it isn't read (fail closed).
func (r *notionRead) page(id, parent string) (Doc, error) {
	r.root, r.parent, r.calls = id, parent, 0
	var page struct {
		LastEdited string `json:"last_edited_time"`
		Archived   bool   `json:"archived"`
		Parent     struct {
			Type   string `json:"type"`
			PageID string `json:"page_id"`
		} `json:"parent"`
		Properties notionProps `json:"properties"`
	}
	if err := r.get("/v1/pages/"+id, "", &page); err != nil {
		return Doc{}, err
	}
	if parent != "" {
		// Notion's listing named the child, but check with the page itself.
		// A parent that isn't a page, or isn't this one, is refused.
		got, err := notionPageID(page.Parent.PageID)
		if page.Parent.Type != "page_id" || err != nil || got != parent {
			return Doc{}, errNotionNotChild
		}
	}
	if page.Archived {
		return Doc{}, errors.New("That Notion page is in the trash. Restore it, or use another page.")
	}
	title := page.Properties.title()
	var out strings.Builder
	if err := r.blocks(id, "", 0, &out); err != nil {
		return Doc{}, err
	}
	text := strings.TrimSpace(out.String())
	if title == "" {
		title = "Notion page"
	}
	version := strings.TrimSpace(page.LastEdited)
	if version == "" {
		version = VersionOf(text)
	}
	return Doc{Title: title, Text: text, Version: version}, nil
}

// notionProps are a page's properties, of which its title is one.
type notionProps map[string]struct {
	Type  string       `json:"type"`
	Title []notionText `json:"title"`
}

// title is the page's title as plain text; "" when it has none.
func (p notionProps) title() string {
	for _, v := range p {
		if v.Type == "title" {
			return notionPlain(v.Title)
		}
	}
	return ""
}

// children lists the IDs of the child pages of page id, at most
// MaxFolderDocs, with a plain note when some were left out. Only blocks
// Notion says are child pages count; each is checked again when read.
func (r *notionRead) children(id string) ([]string, string, error) {
	r.root, r.parent, r.calls = id, "", 0
	var ids []string
	cursor := ""
	for {
		var res notionBlocks
		if err := r.get("/v1/blocks/"+id+"/children", cursor, &res); err != nil {
			return nil, "", err
		}
		for _, b := range res.Results {
			if b.Type != "child_page" {
				continue
			}
			if cid, err := notionPageID(b.ID); err == nil {
				ids = append(ids, cid)
			}
		}
		if !res.HasMore || res.NextCursor == "" || len(ids) > MaxFolderDocs {
			break
		}
		cursor = res.NextCursor
	}
	ids, note := CapFolder(ids)
	return ids, note, nil
}

var errNotionNotChild = errors.New("That Notion page isn't a child page of the page it was listed under, so Mergepace didn't read it. Add the page itself to the connection's pages to read it.")

// notionRead is one read's state: the token it makes calls with, its call
// budgets, and the parent a child page was found under (empty for a page
// read on its own).
type notionRead struct {
	n      *Notion
	ctx    context.Context
	token  string
	root   string
	parent string
	calls  int
	total  int
}

// scopePage is the page whose scope every call of this read is placed in:
// the parent a folder's child was found under, otherwise the page itself.
func (r *notionRead) scopePage() string {
	if r.parent != "" {
		return r.parent
	}
	return r.root
}

// get reads one Notion answer into out. Every call is a GET to a page or a
// page's blocks, so a read can't change anything in Notion.
func (r *notionRead) get(path, cursor string, out any) error {
	r.calls++
	if r.total++; r.calls > notionMaxCalls || r.total > notionMaxFolderCalls {
		return errors.New("That Notion page is too big to read: it has too many nested blocks. Split it into smaller pages.")
	}
	u := strings.TrimRight(r.n.Base, "/")
	if u == "" {
		u = notionBase
	}
	u += path
	if strings.Contains(path, "/children") {
		u += "?page_size=100"
		if cursor != "" {
			u += "&start_cursor=" + url.QueryEscape(cursor)
		}
	}
	resp, err := r.n.client().JSON(r.ctx, integration.Request{
		URL: u,
		Header: http.Header{
			"Authorization":   {"Bearer " + r.token},
			"Notion-Version":  {notionVersion},
			notionScopeHeader: {r.scopePage()},
		},
	}, nil, out)
	if err != nil {
		if resp != nil && (resp.Status == 404 || resp.Status == 403) {
			return notionNotShared
		}
		var ie *integration.Error
		if errors.As(err, &ie) && (ie.Status == 404 || ie.Status == 403 || ie.Status == 401) {
			if ie.Status == 401 {
				return errors.New("Notion refused the key. Copy it again from the connection's page in Notion, and paste it in the workspace's Knowledge › Documents.")
			}
			return notionNotShared
		}
		return err
	}
	return nil
}

// Test reads each of the connection's pages (at most 10) and says which
// it could read, for the connection's own test.
func (n *Notion) Test(ctx context.Context, conn integration.Connection) (string, error) {
	tok := strings.TrimSpace(conn.Secrets[NotionSecretToken])
	if tok == "" {
		return "", errors.New("The connection has no key. Paste one in the workspace's Knowledge › Documents.")
	}
	pages := notionScopePages(conn)
	if len(pages) == 0 {
		return "", errors.New("The connection lists no pages. Pick the pages Mergepace may read; Notion shows only those the connection was given access to.")
	}
	left := max(len(pages)-10, 0)
	var names []string
	for _, id := range pages[:len(pages)-left] {
		r := &notionRead{n: n, ctx: ctx, token: tok, root: id}
		var page notionPageJSON
		if err := r.get("/v1/pages/"+id, "", &page); err != nil {
			if errors.Is(err, notionNotShared) {
				return "", fmt.Errorf("The page %s: %w", id, err)
			}
			return "", err
		}
		names = append(names, cmp.Or(page.Properties.title(), "Untitled"))
	}
	return readWords("page", "pages", names, left), nil
}

var notionNotShared = errors.New("Notion can't find that page. Give the connection access to it (in Notion: the page's \"...\" menu, then Connections), and check its address.")

// notionBlockJSON is one block: its type and the content under that name.
type notionBlockJSON struct {
	ID          string
	Type        string
	HasChildren bool
	Content     notionContent
}

type notionContent struct {
	RichText []notionText   `json:"rich_text"`
	Checked  bool           `json:"checked"`
	Language string         `json:"language"`
	Title    string         `json:"title"`
	Header   bool           `json:"has_column_header"`
	Cells    [][]notionText `json:"cells"`
}

func (b *notionBlockJSON) UnmarshalJSON(data []byte) error {
	var head struct {
		ID          string `json:"id"`
		Type        string `json:"type"`
		HasChildren bool   `json:"has_children"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	b.ID, b.Type, b.HasChildren = head.ID, head.Type, head.HasChildren
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	if raw, ok := all[head.Type]; ok {
		// A block of a kind with other content just reads as empty.
		_ = json.Unmarshal(raw, &b.Content)
	}
	return nil
}

type notionBlocks struct {
	Results    []notionBlockJSON `json:"results"`
	HasMore    bool              `json:"has_more"`
	NextCursor string            `json:"next_cursor"`
}

type notionText struct {
	Plain string `json:"plain_text"`
	Href  string `json:"href"`
	Ann   struct {
		Bold   bool `json:"bold"`
		Italic bool `json:"italic"`
		Code   bool `json:"code"`
		Strike bool `json:"strikethrough"`
	} `json:"annotations"`
}

func notionPlain(t []notionText) string {
	var b strings.Builder
	for _, x := range t {
		b.WriteString(x.Plain)
	}
	return strings.TrimSpace(b.String())
}

// notionInline is rich text as Markdown: bold, italic, code, strike and
// links kept. A newline inside it is kept as a space (tables, headings).
func notionInline(t []notionText) string {
	var b strings.Builder
	for _, x := range t {
		s := x.Plain
		if strings.TrimSpace(s) == "" {
			b.WriteString(s)
			continue
		}
		lead, core, trail := s[:len(s)-len(strings.TrimLeft(s, " "))], strings.TrimSpace(s), s[len(strings.TrimRight(s, " ")):]
		switch {
		case x.Ann.Code:
			core = "`" + core + "`"
		default:
			if x.Ann.Strike {
				core = "~~" + core + "~~"
			}
			if x.Ann.Italic {
				core = "*" + core + "*"
			}
			if x.Ann.Bold {
				core = "**" + core + "**"
			}
		}
		if x.Href != "" && strings.HasPrefix(x.Href, "https://") {
			core = "[" + core + "](" + x.Href + ")"
		}
		b.WriteString(lead + core + trail)
	}
	return b.String()
}

// blocks writes the Markdown of the blocks under id (a page or a block)
// into out. indent is the list indent of nested items. It stops reading
// once the text is more than a document may hold: the rest would be cut.
func (r *notionRead) blocks(id, indent string, depth int, out *strings.Builder) error {
	cursor, number := "", 0
	for {
		var res notionBlocks
		if err := r.get("/v1/blocks/"+id+"/children", cursor, &res); err != nil {
			return err
		}
		for _, b := range res.Results {
			if out.Len() > MaxDocBytes+1024 {
				return nil
			}
			if b.Type == "numbered_list_item" {
				number++
			} else {
				number = 0
			}
			if err := r.block(b, indent, number, depth, out); err != nil {
				return err
			}
		}
		if !res.HasMore || res.NextCursor == "" {
			return nil
		}
		cursor = res.NextCursor
	}
}

// block writes one block. Kinds with no text (images, files, embeds,
// bookmarks, dividers between nothing) are dropped; comments aren't part of
// the blocks at all.
func (r *notionRead) block(b notionBlockJSON, indent string, number, depth int, out *strings.Builder) error {
	c := b.Content
	text := oneLine(notionInline(c.RichText))
	line := func(s string) { out.WriteString(indent + s + "\n") }
	para := func(s string) {
		if s != "" {
			out.WriteString(indent + s + "\n\n")
		}
	}
	kids := func(ind string) error {
		if b.HasChildren && depth < notionMaxDepth {
			return r.blocks(b.ID, ind, depth+1, out)
		}
		return nil
	}
	switch b.Type {
	case "paragraph":
		para(notionInline(c.RichText))
		return kids(indent)
	case "heading_1", "heading_2", "heading_3":
		para(strings.Repeat("#", int(b.Type[len(b.Type)-1]-'0')) + " " + text)
		return kids(indent)
	case "bulleted_list_item":
		line("- " + text)
		return kids(indent + "  ")
	case "numbered_list_item":
		line(fmt.Sprintf("%d. %s", number, text))
		return kids(indent + "   ")
	case "to_do":
		box := "[ ]"
		if c.Checked {
			box = "[x]"
		}
		line("- " + box + " " + text)
		return kids(indent + "  ")
	case "toggle":
		para(text)
		return kids(indent)
	case "quote", "callout":
		para("> " + text)
		return kids(indent)
	case "code":
		// Every line keeps the indent, so a code block in a list stays in it.
		code := strings.ReplaceAll(strings.TrimRight(notionPlainRaw(c.RichText), "\n"), "\n", "\n"+indent)
		para("```" + c.Language + "\n" + indent + code + "\n" + indent + "```")
	case "divider":
		para("---")
	case "child_page":
		para("Child page: " + c.Title)
	case "table":
		return r.table(b, indent, depth, out)
	case "synced_block", "column_list", "column":
		return kids(indent)
	}
	return nil
}

func notionPlainRaw(t []notionText) string {
	var b strings.Builder
	for _, x := range t {
		b.WriteString(x.Plain)
	}
	return b.String()
}

// table writes a table's rows as a Markdown table.
func (r *notionRead) table(b notionBlockJSON, indent string, depth int, out *strings.Builder) error {
	var rows []notionBlockJSON
	cursor := ""
	for {
		var res notionBlocks
		if err := r.get("/v1/blocks/"+b.ID+"/children", cursor, &res); err != nil {
			return err
		}
		rows = append(rows, res.Results...)
		if !res.HasMore || res.NextCursor == "" || len(rows) > 1000 {
			break
		}
		cursor = res.NextCursor
	}
	wrote := false
	for _, row := range rows {
		if row.Type != "table_row" {
			continue
		}
		var cells []string
		for _, cell := range row.Content.Cells {
			cells = append(cells, strings.ReplaceAll(oneLine(notionInline(cell)), "|", "\\|"))
		}
		out.WriteString(indent + "| " + strings.Join(cells, " | ") + " |\n")
		if !wrote {
			out.WriteString(indent + "|" + strings.Repeat(" --- |", len(cells)) + "\n")
			wrote = true
		}
	}
	if wrote {
		out.WriteString("\n")
	}
	return nil
}
