package sources

import (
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
	// NotionSecretToken is the internal integration token.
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
	// notionScopeHeader names the page a child page was found under. It is
	// set only on calls for a child that the parent's own listing named, so
	// a folder is read inside the scope of the page that was named. Notion
	// ignores it.
	notionScopeHeader = "X-Mergepace-Scope-Page"
)

// Notion reads a Notion page as Markdown, so an agent can be given it as a
// reference. It reads only the pages its connection's scope names (and, as
// a folder, their child pages), never a search of the account. Make one for
// a connection with NewNotion; the registered one has no token and says so.
type Notion struct {
	// Client makes the calls; a shared default client when nil.
	Client *integration.Client
	// Token is the internal integration token. It is never shown or logged.
	Token string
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

// Connected is true once an integration token is set.
func (n *Notion) Connected() bool { return n != nil && n.Token != "" }

// NewNotion makes the source for one connection: its token (opened for this
// call) and the client its calls go through.
func NewNotion(token string, client *integration.Client) *Notion {
	return &Notion{Client: client, Token: token}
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
			Help: "The pages Mergepace may read, one per line, each as the page's ID with dashes, like 01234567-89ab-cdef-0123-456789abcdef (the last 32 characters of its address, with dashes added). Their child pages are included.",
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
			Key: NotionSecretToken, Label: "Integration token",
			Help: "In Notion, make an internal integration (notion.so/profile/integrations) with only \"Read content\" and paste its token. Then share each page with it.",
		}},
	}
}

var (
	notionIDRe    = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	notionUUIDRe  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	notionTailRe  = regexp.MustCompile(`([0-9a-fA-F]{32})$`)
	errNotionAddr = errors.New("That isn't a Notion page. Use the page's address, like https://www.notion.so/Handbook-0123456789abcdef0123456789abcdef, or its ID.")
)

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
		host := strings.ToLower(u.Hostname())
		if host != "notion.so" && host != "www.notion.so" && !strings.HasSuffix(host, ".notion.so") && !strings.HasSuffix(host, ".notion.site") {
			return "", errNotionAddr
		}
		last := u.Path[strings.LastIndex(u.Path, "/")+1:]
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
// call's page with the saved line exactly, so a line must already be in the
// one form a call is placed in: the dashed, lower-case ID. Any other form
// is refused at save, saying what to write.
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

// Check accepts a Notion page's address or ID. It makes no call.
func (*Notion) Check(address string) error {
	_, err := notionPageID(address)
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

// Read reads the page as Markdown. Its version is the page's last edited
// time. Images and comments are left out.
func (n *Notion) Read(ctx context.Context, address string) (Doc, error) {
	return n.read(ctx, address, "")
}

// read reads a page. With parent set, the page is a child found under
// parent: every call is placed in parent's scope, and the page must say
// parent is its parent page, or it isn't read (fail closed).
func (n *Notion) read(ctx context.Context, address, parent string) (Doc, error) {
	id, err := notionPageID(address)
	if err != nil {
		return Doc{}, err
	}
	if strings.TrimSpace(n.token()) == "" {
		return Doc{}, errors.New("Notion isn't connected. Add the integration token on the Connections page, then share the page with that integration.")
	}
	rd := &notionRead{n: n, ctx: ctx, root: id, parent: parent}
	var page struct {
		LastEdited string `json:"last_edited_time"`
		Archived   bool   `json:"archived"`
		Parent     struct {
			Type   string `json:"type"`
			PageID string `json:"page_id"`
		} `json:"parent"`
		Properties map[string]struct {
			Type  string       `json:"type"`
			Title []notionText `json:"title"`
		} `json:"properties"`
	}
	if err := rd.get("/v1/pages/"+id, "", &page); err != nil {
		return Doc{}, err
	}
	if parent != "" {
		// Notion's listing named the child, but the caller passed it: check
		// with the page itself. A parent that isn't a page, or isn't this
		// one, or that can't be read, is refused.
		got, err := notionPageID(page.Parent.PageID)
		if page.Parent.Type != "page_id" || err != nil || got != parent {
			return Doc{}, errNotionNotChild
		}
	}
	if page.Archived {
		return Doc{}, errors.New("That Notion page is in the trash. Restore it, or use another page.")
	}
	title := ""
	for _, p := range page.Properties {
		if p.Type == "title" {
			title = notionPlain(p.Title)
			break
		}
	}
	var out strings.Builder
	if err := rd.blocks(id, "", 0, &out); err != nil {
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

func (n *Notion) token() string {
	if n == nil {
		return ""
	}
	return n.Token
}

// Children lists the child pages of a page, as addresses (IDs) Read takes,
// at most MaxFolderDocs, with a plain note when some were left out. A child
// is read with ReadChild, inside the scope of the page it was found under.
func (n *Notion) Children(ctx context.Context, address string) ([]string, string, error) {
	id, err := notionPageID(address)
	if err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(n.token()) == "" {
		return nil, "", errors.New("Notion isn't connected. Add the integration token on the Connections page, then share the page with that integration.")
	}
	rd := &notionRead{n: n, ctx: ctx, root: id}
	var ids []string
	cursor := ""
	for {
		var res notionBlocks
		if err := rd.get("/v1/blocks/"+id+"/children", cursor, &res); err != nil {
			return nil, "", err
		}
		for _, b := range res.Results {
			if b.Type == "child_page" {
				ids = append(ids, b.ID)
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

// ReadChild reads a child page that Children named under parent. The child
// is read only when Notion says its parent page is parent: any other page,
// or one whose parent can't be told, is refused.
func (n *Notion) ReadChild(ctx context.Context, parent, child string) (Doc, error) {
	p, err := notionPageID(parent)
	if err != nil {
		return Doc{}, err
	}
	return n.read(ctx, child, p)
}

var errNotionNotChild = errors.New("That Notion page isn't a child page of the page it was listed under, so Mergepace didn't read it. Add the page itself to the connection's pages to read it.")

// notionRead is one read's state: its call budget, and the parent a child
// page was found under (empty for a page read on its own).
type notionRead struct {
	n      *Notion
	ctx    context.Context
	root   string
	parent string
	calls  int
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
	if r.calls++; r.calls > notionMaxCalls {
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
			"Authorization":   {"Bearer " + r.n.Token},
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
				return errors.New("Notion refused the integration token. Paste a new one on the Connections page.")
			}
			return notionNotShared
		}
		return err
	}
	return nil
}

var notionNotShared = errors.New("Notion can't find that page. Share it with the integration (in Notion: the page's \"...\" menu, then Connections), and check its address.")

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
