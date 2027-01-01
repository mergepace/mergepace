package sources

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
)

// notionListPages is the most of a connection's pages one search reads the
// title of: one call each.
const notionListPages = 20

var _ Lister = (*Notion)(nil)

// notionPageJSON is a page's title and whether it is in the trash.
type notionPageJSON struct {
	ID         string      `json:"id"`
	Archived   bool        `json:"archived"`
	Properties notionProps `json:"properties"`
}

// notionScopePages are the IDs of the pages conn lists, each once.
func notionScopePages(conn integration.Connection) []string {
	var ids []string
	for _, line := range EntryLines(conn.Scope[NotionScopePages]) {
		if id, err := notionPageID(line); err == nil && !containsFold(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

var _ Placer = (*Notion)(nil)

// notionSearch is the path of Notion's search.
const notionSearch = "/v1/search"

// Listing is whether r is Places's search.
func (*Notion) Listing(r integration.Request) bool {
	u, err := url.Parse(r.URL)
	return err == nil && r.Method == http.MethodPost && u.Path == notionSearch
}

// Places are the pages a token was given access to, the last edited first.
func (n *Notion) Places(ctx context.Context, conn integration.Connection) ([]PlaceSeen, error) {
	tok := strings.TrimSpace(conn.Secrets[NotionSecretToken])
	if tok == "" {
		return nil, errors.New("Paste the key first.")
	}
	var res struct {
		Results []notionPageJSON `json:"results"`
	}
	resp, err := n.client().JSON(ctx, integration.Request{
		Method: http.MethodPost, URL: cmp.Or(strings.TrimRight(n.Base, "/"), notionBase) + notionSearch, Idempotent: true,
		Header: http.Header{"Authorization": {"Bearer " + tok}, "Notion-Version": {notionVersion}},
	}, map[string]any{"filter": map[string]string{"property": "object", "value": "page"},
		"sort": map[string]string{"timestamp": "last_edited_time", "direction": "descending"}, "page_size": MaxPlaces}, &res)
	if err != nil {
		if resp != nil && resp.Status == http.StatusUnauthorized || integration.IsSignInRefused(err) {
			return nil, errNotionKey
		}
		return nil, err
	}
	var out []PlaceSeen
	for _, p := range res.Results {
		if id, err := notionPageID(p.ID); err == nil && !p.Archived {
			out = append(out, PlaceSeen{Entry: id, Title: p.Properties.title()})
		}
	}
	return out, nil
}

// errNotionKey is a key Notion doesn't take.
var errNotionKey = errors.New("Notion refused the key. Copy it again from the connection's page in Notion, and paste it here.")

// List gives the titles of conn's own pages (at most notionListPages, one
// call each) that hold find. The key can't tell a page
// shared with it from one the connection lists, and only the listed ones
// may be read, so those are the ones read: Notion's search isn't used.
func (n *Notion) List(ctx context.Context, conn integration.Connection, find string, most int) ([]Listed, error) {
	tok := strings.TrimSpace(conn.Secrets[NotionSecretToken])
	if tok == "" {
		return nil, errors.New("The connection has no key. Paste one in the workspace's Knowledge › Documents.")
	}
	ids := notionScopePages(conn)
	var out []Listed
	for _, id := range ids[:min(len(ids), notionListPages)] {
		r := &notionRead{n: n, ctx: ctx, token: tok, root: id}
		var page notionPageJSON
		if err := r.get("/v1/pages/"+id, "", &page); err != nil {
			if errors.Is(err, notionNotShared) {
				continue // listed, but not shared with the integration: nothing to pick
			}
			return nil, err
		}
		if title := page.Properties.title(); !page.Archived && titleHas(title, find) {
			out = append(out, Listed{Title: title, Address: id})
		}
		if len(out) == most {
			break
		}
	}
	return out, nil
}
