package sources

import (
	"context"
	"errors"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
)

// notionListPages is the most of a connection's pages one search reads the
// title of: one call each.
const notionListPages = 20

var _ Lister = (*Notion)(nil)

// List gives the titles of conn's own pages (at most notionListPages, one
// call each) that hold find. The integration token can't tell a page
// shared with it from one the connection lists, and only the listed ones
// may be read, so those are the ones read: Notion's search isn't used.
func (n *Notion) List(ctx context.Context, conn integration.Connection, find string, most int) ([]Listed, error) {
	tok := strings.TrimSpace(conn.Secrets[NotionSecretToken])
	if tok == "" {
		return nil, errors.New("The connection has no token. Add the integration token to the Notion connection.")
	}
	var ids []string
	for _, line := range EntryLines(conn.Scope[NotionScopePages]) {
		if id, err := notionPageID(line); err == nil && !containsFold(ids, id) {
			ids = append(ids, id)
		}
	}
	var out []Listed
	for _, id := range ids[:min(len(ids), notionListPages)] {
		r := &notionRead{n: n, ctx: ctx, token: tok, root: id}
		var page struct {
			Archived   bool        `json:"archived"`
			Properties notionProps `json:"properties"`
		}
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
