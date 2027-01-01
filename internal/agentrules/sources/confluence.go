package sources

import (
	"cmp"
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
	"sync"

	"github.com/mergepace/mergepace/internal/integration"
)

var (
	confluenceOnce   sync.Once
	confluenceShared *integration.Client
)

// confluenceName is the registered name of the Confluence source.
const confluenceName = "confluence"

// The keys of a Confluence connection's options, scope and secret.
const (
	ConfluenceOptionURL   = "url"
	ConfluenceOptionEmail = "email"
	ConfluenceScopeSpaces = "spaces"
	ConfluenceSecretToken = "token"
)

// AtlassianAccount is the account group (integration.Account) of the
// sources that sign in with an Atlassian Cloud account: one site, email and
// API token read every source of that group alike.
const AtlassianAccount = "atlassian"

// AtlassianKeys is the page where an Atlassian account makes its API tokens.
const AtlassianKeys = "https://id.atlassian.com/manage-profile/security/api-tokens"

// confluenceWiki is the path of Confluence on an Atlassian Cloud site,
// which the group's other sources share.
const confluenceWiki = "/wiki"

// confluenceSpaceHeader tells the scope check which space a call reaches
// (Spec.Reaches sees only the request). Confluence ignores it. The answer's
// own space is compared with it before any text is used.
const confluenceSpaceHeader = "X-Mergepace-Space"

// Confluence reads pages of a Confluence site as Markdown. It reads only the
// pages a reference names, in the spaces its connection lists, and never
// searches the site. Its calls go through integration.Client, with the
// connection's Guard on the context when the caller sets one.
type Confluence struct {
	// Client makes the calls; a shared default client when nil.
	Client *integration.Client
	// Connection gives the connection the reference is read through (its
	// options, scope and secret, opened for this call: #346's store). The
	// registered source has none, so it says to connect Confluence first;
	// internal/docconnect reads through a workspace's connection with a
	// copy that has one (Through).
	Connection Opener
	// Events is true when a signed webhook intake is set up for the
	// connection (ConfluenceChange reads its payloads): then a change comes
	// as an event, and the page is otherwise read once a day.
	Events bool
}

func init() { Default.Register(&Confluence{}) }

var _ Through = (*Confluence)(nil)

// Connected is true once a connection is set; the registered source has none.
func (c *Confluence) Connected() bool { return c != nil && c.Connection != nil }

// Name is "confluence".
func (*Confluence) Name() string { return confluenceName }

// Changes: an event when the webhook intake is set up, else a daily read.
func (c *Confluence) Changes() Changes {
	if c != nil && c.Events {
		return ChangesEvent
	}
	return ChangesDaily
}

var spaceKeyRe = regexp.MustCompile(`^[A-Za-z0-9~][A-Za-z0-9_.~-]{0,254}$`)

// Spec describes the source: where the site is, who reads it, which spaces
// it may reach, and the token.
func (*Confluence) Spec() integration.Spec {
	return integration.Spec{
		Name: confluenceName, Title: "Confluence", Tagline: "Pages in your Confluence spaces",
		Area: integration.AreaDocSource, Docs: "docs/doc-sources/confluence.md",
		Options: []integration.Option{
			{Key: ConfluenceOptionURL, Label: "Confluence address", Kind: integration.OptionURL,
				Help: "The address of your Confluence, like https://acme.atlassian.net/wiki.",
				Validate: func(v string) error {
					if _, err := confluenceBase(v); err != nil {
						return err
					}
					return nil
				}},
			{Key: ConfluenceOptionEmail, Label: "Account email", Kind: integration.OptionText,
				Help: "The email of the account that made the token. Leave it empty for a personal access token on a Confluence you run yourself."},
		},
		Scope: []integration.Option{
			{Key: ConfluenceScopeSpaces, Label: "Spaces", Kind: integration.OptionList,
				Help: "The short names of the spaces Mergepace may read, one per line, like ENG.",
				Validate: func(v string) error {
					for _, k := range strings.Split(v, "\n") {
						if k = strings.TrimSpace(k); k != "" && !spaceKeyRe.MatchString(k) {
							return errors.New("A space key is letters and digits, like ENG. Put one on each line.")
						}
					}
					return nil
				}},
		},
		Reaches: confluenceReaches,
		Secrets: []integration.SecretSpec{
			{Key: ConfluenceSecretToken, Label: "Token", Page: AtlassianKeys,
				Help: "On Atlassian's page press \"Create API token\" (not the one with scopes), and paste the token here. Mergepace only reads with it."},
		},
		Account: &integration.Account{Group: AtlassianAccount, Site: confluenceSite,
			SiteOptions: func(site string) map[string]string {
				return map[string]string{ConfluenceOptionURL: site + confluenceWiki}
			},
			Options: []string{ConfluenceOptionEmail}, Secrets: []string{ConfluenceSecretToken}},
	}
}

// confluenceSite is the Atlassian site a connection's address is on
// ("https://" and its host in lower case): only an address of the cloud's
// layout (the site, then /wiki), where the group's other sources are. Any other
// (a Confluence run on its own server) shares no site: "".
func confluenceSite(options map[string]string) string {
	base, err := confluenceBase(options[ConfluenceOptionURL])
	if err != nil || base.Path != confluenceWiki || base.User != nil || base.Port() != "" {
		return ""
	}
	return "https://" + strings.ToLower(base.Hostname())
}

var confluencePathRe = regexp.MustCompile(`/(?:rest/api/(?:content/\d+(?:/child/page)?|content/search|space/[^/]+)|api/v2/(?:pages/\d+(?:/direct-children)?|spaces))$`)

// confluenceReaches places a call: a read of one page, its children or a
// space, in the space the call says (confluenceSpaceHeader). Anything else
// is a call it doesn't know, as is a look at spaces that asks for any other
// than that one.
func confluenceReaches(r integration.Request) (integration.Reach, bool) {
	if r.Method != "" && r.Method != http.MethodGet {
		return integration.Reach{}, false
	}
	u, err := url.Parse(r.URL)
	if err != nil || !confluencePathRe.MatchString(u.Path) {
		return integration.Reach{}, false
	}
	space := strings.TrimSpace(r.Header.Get(confluenceSpaceHeader))
	if space == "" {
		return integration.Reach{}, false
	}
	// A search (a person picking pages) must be one inside that space.
	if strings.HasSuffix(u.Path, "/rest/api/content/search") && !strings.HasPrefix(u.Query().Get("cql"), confluenceCQLSpace(space)) {
		return integration.Reach{}, false
	}
	if strings.HasSuffix(u.Path, "/api/v2/spaces") {
		if q := u.Query(); len(q) != 1 || len(q["keys"]) != 1 || !strings.EqualFold(q.Get("keys"), space) {
			return integration.Reach{}, false
		}
	}
	return integration.Reach{Key: ConfluenceScopeSpaces, Entry: space}, true
}

// confluenceBase is the connection's address as a base for the REST calls:
// https, a host, no sign-in, no trailing slash.
func confluenceBase(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > 500 {
		return nil, errors.New("The Confluence address is too long; give the address of your Confluence alone, like https://acme.atlassian.net/wiki.")
	}
	if err := integration.CheckPublicURLAs(raw, integration.URLWords{Address: "the Confluence address", Example: "https://acme.atlassian.net/wiki", Sentence: true}); err != nil {
		return nil, err
	}
	u, _ := url.Parse(raw) // CheckPublicURLAs read it
	u.RawQuery, u.Fragment = "", ""
	u.Path = strings.TrimRight(u.Path, "/")
	return u, nil
}

// target is what an address names.
type target struct {
	host     string // "" when the address names no host
	space    string // "" when unknown
	id       string
	home     bool // the space's start page, which the address gives no number of
	children bool
}

var (
	errConfluenceAddress = errors.New("That isn't a Confluence page. Use its address (like https://acme.atlassian.net/wiki/spaces/ENG/pages/12345/Handbook), or the space and page number (like ENG:12345). Add + at the end to read its child pages too.")
	errConfluenceFolder  = errors.New("That is a Confluence folder, which has no text of its own. Open a page in it and use that page's address.")
	pageIDRe             = regexp.MustCompile(`^[0-9]{1,20}$`)
	pagePathRe           = regexp.MustCompile(`/spaces/([^/]+)/pages/(?:edit(?:-v2)?/)?([0-9]{1,20})(?:/|$)`)
	homePathRe           = regexp.MustCompile(`/spaces/([^/]+)(?:/overview)?/?$`)
	folderPathRe         = regexp.MustCompile(`/spaces/[^/]+/folder/[0-9]+`)
	shortPathRe          = regexp.MustCompile(`/x/([A-Za-z0-9_-]{1,11})/?$`)
)

// fromURL reads the page a web address of Confluence names: the page
// itself, also while it is edited, a space's start page, or a short link.
func (t *target) fromURL(u *url.URL) error {
	path, query := u.EscapedPath(), u.Query()
	if m := pagePathRe.FindStringSubmatch(path); m != nil {
		t.space, t.id = m[1], m[2]
		return nil
	}
	if id := query.Get("pageId"); pageIDRe.MatchString(id) && strings.HasSuffix(path, ".action") {
		t.id = id
		return nil
	}
	if m := homePathRe.FindStringSubmatch(path); m != nil {
		t.space = m[1]
		if t.id = query.Get("homepageId"); !pageIDRe.MatchString(t.id) {
			t.id, t.home = "", true
		}
		return nil
	}
	if folderPathRe.MatchString(path) {
		return errConfluenceFolder
	}
	if m := shortPathRe.FindStringSubmatch(path); m != nil {
		if id, ok := shortPageID(m[1]); ok {
			t.id = id
			return nil
		}
	}
	return errConfluenceAddress
}

// shortPageID is the page number in a short link (".../x/D4AB"): the
// number's bytes, lowest first, in base64 with "-" for "/", "_" for "+" and
// the zeros at the end left off.
func shortPageID(s string) (string, bool) {
	s = strings.NewReplacer("-", "/", "_", "+").Replace(s)
	for len(s)%4 != 0 {
		s += "A"
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return "", false
	}
	var id uint64
	for i, b := range raw {
		if i >= 8 {
			if b != 0 {
				return "", false
			}
			continue
		}
		id |= uint64(b) << (8 * i)
	}
	return strconv.FormatUint(id, 10), id != 0
}

func parseConfluence(address string) (target, error) {
	a := strings.TrimSpace(address)
	var t target
	if strings.HasSuffix(a, "+") {
		t.children = true
		a = strings.TrimSpace(strings.TrimSuffix(a, "+"))
	}
	if a == "" || len(address) > 2000 {
		return target{}, errConfluenceAddress
	}
	switch {
	case pageIDRe.MatchString(a):
		t.id = a
	case strings.Contains(a, "://"):
		u, err := url.Parse(a)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" {
			return target{}, errConfluenceAddress
		}
		if u.User != nil {
			return target{}, errors.New("Take the user name and password out of the address: Mergepace reads Confluence with the connection's token.")
		}
		t.host = u.Host
		if err := t.fromURL(u); err != nil {
			return target{}, err
		}
	default:
		space, id, ok := strings.Cut(a, ":")
		if !ok || !spaceKeyRe.MatchString(space) || !pageIDRe.MatchString(id) {
			return target{}, errConfluenceAddress
		}
		t.space, t.id = space, id
	}
	if t.space != "" && !spaceKeyRe.MatchString(t.space) {
		return target{}, errConfluenceAddress
	}
	return t, nil
}

// Check accepts a page's address, its space and number, or its number.
func (*Confluence) Check(address string) error {
	_, err := parseConfluence(address)
	return err
}

// confluenceChange is what a page-updated webhook says (Cloud and Data
// Center differ in what else they send).
type confluenceChange struct {
	Event string `json:"event"`
	Page  struct {
		ID       json.Number `json:"id"`
		SpaceKey string      `json:"spaceKey"`
	} `json:"page"`
}

// ConfluenceChange reads a Confluence webhook's body (after the intake has
// checked its signature) and says which page changed: its space and number.
// ok is false for an event that isn't a page change or has no page.
func ConfluenceChange(body []byte) (space, id string, ok bool) {
	var c confluenceChange
	if err := json.Unmarshal(body, &c); err != nil {
		return "", "", false
	}
	if c.Event != "" && c.Event != "page_updated" && c.Event != "page_created" && c.Event != "page_restored" {
		return "", "", false
	}
	id = c.Page.ID.String()
	if !pageIDRe.MatchString(id) {
		return "", "", false
	}
	return c.Page.SpaceKey, id, true
}

// Read reads the page, and with a trailing + its child pages (at most
// MaxFolderDocs), as one Markdown text. The version is the page's version
// number; with children it lists theirs too.
func (c *Confluence) Read(ctx context.Context, address string) (Doc, error) {
	t, err := parseConfluence(address)
	if err != nil {
		return Doc{}, err
	}
	if c == nil || c.Connection == nil {
		return Doc{}, errors.New("Confluence isn't connected here. Connect it first, then add the page.")
	}
	conn, err := c.Connection(ctx)
	if err != nil {
		return Doc{}, err
	}
	base, err := placeConfluence(conn, &t)
	if err != nil {
		return Doc{}, err
	}
	if conn.Secrets[ConfluenceSecretToken] == "" {
		return Doc{}, errors.New("The connection has no token. Add one to the Confluence connection.")
	}
	rd := cfRead{c: c, ctx: ctx, base: base.String(), hdr: confluenceHeader(conn, t.space), cloud: confluenceCloud(conn, base), t: t}
	page, kids, note, err := rd.pages()
	if err != nil {
		return Doc{}, err
	}
	doc := Doc{Title: page.Title, Text: page.markdown(), Version: strconv.Itoa(page.Version.Number)}
	if !t.children {
		return doc, nil
	}
	var text strings.Builder
	text.WriteString(doc.Text)
	version := []string{doc.Version}
	for _, k := range kids {
		text.WriteString("\n\n## " + oneLine(k.Title) + "\n\n" + k.markdown())
		version = append(version, k.ID+"="+strconv.Itoa(k.Version.Number))
	}
	if note != "" {
		text.WriteString("\n\n" + note)
	}
	doc.Text, doc.Version = strings.TrimSpace(text.String()), strings.Join(version, ";")
	return doc, nil
}

// placeConfluence checks that the page t names is inside conn: on its
// Confluence, in one of its spaces (t.space filled in when the address
// names none and the connection lists one). It makes no call and needs no
// secret, so a serve can check it again against the connection as it is
// now.
func placeConfluence(conn integration.Connection, t *target) (*url.URL, error) {
	base, err := confluenceBase(conn.Options[ConfluenceOptionURL])
	if err != nil {
		return nil, errors.New("The connection has no usable Confluence address. " + err.Error())
	}
	if t.host != "" && !strings.EqualFold(t.host, base.Host) {
		return nil, fmt.Errorf("That page isn't on %s, the Confluence this connection reads. Use a page from there.", base.Host)
	}
	spaces := EntryLines(conn.Scope[ConfluenceScopeSpaces])
	if t.space == "" && len(spaces) == 1 {
		t.space = spaces[0]
	}
	if t.space == "" {
		return nil, errors.New("That address doesn't say which space the page is in, and the connection reads more than one. Open the page in Confluence and use the address your browser shows, or write it as ENG:12345, with the space key first.")
	}
	if !containsFold(spaces, t.space) {
		return nil, fmt.Errorf("The space %s isn't one this connection may read. An admin can add it to the connection's spaces.", t.space)
	}
	return base, nil
}

// Within says whether the page at address is inside conn (its Confluence
// and its spaces), with no call.
func (*Confluence) Within(conn integration.Connection, address string) error {
	t, err := parseConfluence(address)
	if err != nil {
		return err
	}
	_, err = placeConfluence(conn, &t)
	return err
}

// Entry is the space conn must list to read the page at address: the one
// the address names, on conn's Confluence. An address that names no space
// (a page number alone, or viewpage.action) can't be placed: it says to
// give the space.
func (*Confluence) Entry(conn integration.Connection, address string) (string, string, error) {
	t, err := parseConfluence(address)
	if err != nil {
		return "", "", err
	}
	base, err := confluenceBase(conn.Options[ConfluenceOptionURL])
	if err != nil {
		return "", "", errors.New("The connection has no usable Confluence address. " + err.Error())
	}
	if t.host != "" && !strings.EqualFold(t.host, base.Host) {
		return "", "", fmt.Errorf("That page isn't on %s, the Confluence this connection reads. Use a page from there.", base.Host)
	}
	if t.space == "" {
		return "", "", errors.New("Say which space the page is in: write it as ENG:12345, with the space key first, or paste the page's address.")
	}
	return ConfluenceScopeSpaces, t.space, nil
}

// Through is a copy of c that reads through open's connection, with client
// (nil keeps c's).
func (c *Confluence) Through(client *integration.Client, open Opener) DocSource {
	return throughCopy(c, func(out *Confluence) {
		out.Connection = open
		if client != nil {
			out.Client = client
		}
	})
}

// cfPage is the part of a page's answer that is read.
type cfPage struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Version struct {
		Number int `json:"number"`
	} `json:"version"`
	Space struct {
		Key string `json:"key"`
	} `json:"space"`
	Body struct {
		ExportView struct {
			Value string `json:"value"`
		} `json:"export_view"`
	} `json:"body"`
}

// inSpace refuses a page the answer says is in another space than the one
// the call was checked for: nothing of it is used.
func (p cfPage) inSpace(space string) error {
	if !strings.EqualFold(p.Space.Key, space) {
		return fmt.Errorf("That page isn't in the space %s. Check the address.", space)
	}
	return nil
}

func (p cfPage) markdown() string { return ConfluenceHTMLToMarkdown(p.Body.ExportView.Value) }

func (c *Confluence) client() *integration.Client {
	if c != nil && c.Client != nil {
		return c.Client
	}
	confluenceOnce.Do(func() {
		confluenceShared = &integration.Client{Name: confluenceName, Title: "Confluence", Health: &integration.Health{}}
	})
	return confluenceShared
}

// get makes one read and decodes its JSON answer into out.
func (c *Confluence) get(ctx context.Context, u string, hdr http.Header, t target, out any) error {
	resp, err := c.client().Do(ctx, integration.Request{URL: u, Header: hdr})
	if err != nil {
		return err
	}
	if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
		return fmt.Errorf("Confluence wouldn't let Mergepace read the space %s. Check the connection's token and that it can read that space.", t.space)
	}
	return c.answer(resp, t.missing(), out)
}

// answer reads a 2xx answer into out, and says what any other means; missing
// is what a 404 says.
func (*Confluence) answer(resp *integration.Response, missing error, out any) error {
	switch {
	case resp.Status == http.StatusNotFound:
		return missing
	case resp.Status == http.StatusGone:
		return errConfluenceGone
	case resp.Status < 200 || resp.Status > 299:
		return fmt.Errorf("Confluence answered with status %d. Try again later.", resp.Status)
	}
	if err := json.Unmarshal(resp.Body, out); err != nil {
		return errors.New("Confluence's answer wasn't what Mergepace expected. Check that the connection's address is your Confluence, like https://acme.atlassian.net/wiki.")
	}
	return nil
}

// confluenceHeader is the header of one call of conn into space: the
// token, and the space the scope check places the call in.
func confluenceHeader(conn integration.Connection, space string) http.Header {
	hdr := http.Header{}
	hdr.Set("Accept", "application/json")
	hdr.Set(confluenceSpaceHeader, space)
	tok := conn.Secrets[ConfluenceSecretToken]
	if email := conn.Options[ConfluenceOptionEmail]; email != "" {
		hdr.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(email+":"+tok)))
	} else {
		hdr.Set("Authorization", "Bearer "+tok)
	}
	return hdr
}

func containsFold(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Test reads each of the connection's spaces (at most 10) and says what it
// could read, for the connection's own test.
func (c *Confluence) Test(ctx context.Context, conn integration.Connection) (string, error) {
	base, err := confluenceBase(conn.Options[ConfluenceOptionURL])
	if err != nil {
		return "", errors.New("The connection has no usable Confluence address. " + err.Error())
	}
	if conn.Secrets[ConfluenceSecretToken] == "" {
		return "", errors.New("The connection has no token. Add one to the Confluence connection.")
	}
	spaces := EntryLines(conn.Scope[ConfluenceScopeSpaces])
	if len(spaces) == 0 {
		return "", errors.New("The connection lists no spaces. Pick the spaces Mergepace may read.")
	}
	left := max(len(spaces)-10, 0)
	var names []string
	for _, s := range spaces[:len(spaces)-left] {
		rd := cfRead{c: c, ctx: ctx, base: base.String(), hdr: confluenceHeader(conn, s), cloud: confluenceCloud(conn, base), t: target{space: s}}
		name, err := rd.seesSpace()
		if err != nil {
			return "", err
		}
		names = append(names, cmp.Or(oneLine(name), s))
	}
	return readWords("space", "spaces", names, left), nil
}

// imgRe are the images of a page, which are dropped.
var imgRe = regexp.MustCompile(`(?is)<(?:img|figure)\b[^>]*>|</figure\s*>`)

// ConfluenceHTMLToMarkdown turns a page's rendered HTML into Markdown, as
// HTMLToText does. Images are dropped. The page is read as text and nothing
// in it runs.
func ConfluenceHTMLToMarkdown(page string) string {
	_, text := HTMLToText(imgRe.ReplaceAllString(page, ""))
	return text
}

// throughCopy is a copy of src (a zero value when nil) that set changes: what
// each source's Through method builds its connected copy with.
func throughCopy[T any](src *T, set func(out *T)) *T {
	var out T
	if src != nil {
		out = *src
	}
	set(&out)
	return &out
}
