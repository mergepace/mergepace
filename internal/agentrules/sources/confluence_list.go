package sources

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/mergepace/mergepace/internal/integration"
)

// confluenceListSpaces is the most spaces one search looks in: one call
// each.
const confluenceListSpaces = 10

var _ Lister = (*Confluence)(nil)

// confluenceCQLSpace is how a search's CQL starts: the one space it looks
// in, and pages only. The scope check (confluenceReaches) refuses a search
// whose CQL doesn't start so for the space the call says.
func confluenceCQLSpace(space string) string {
	return `space = "` + space + `" AND type = page`
}

// plainWords are the words of find a service's search can hold: letters
// and digits, the rest made spaces, so nothing in them is read as the
// search's own syntax.
func plainWords(find string) string {
	return strings.Join(strings.FieldsFunc(find, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
}

// List searches the titles of the pages in each of conn's spaces (at most
// confluenceListSpaces, one call each) with Confluence's own search, which
// the connection's token may use as it may read the space. A page the
// answer says is in another space is dropped.
func (c *Confluence) List(ctx context.Context, conn integration.Connection, find string, most int) ([]Listed, error) {
	base, err := confluenceBase(conn.Options[ConfluenceOptionURL])
	if err != nil {
		return nil, errors.New("The connection has no usable Confluence address. " + err.Error())
	}
	if conn.Secrets[ConfluenceSecretToken] == "" {
		return nil, errors.New("The connection has no token. Add one to the Confluence connection.")
	}
	spaces := EntryLines(conn.Scope[ConfluenceScopeSpaces])
	spaces = spaces[:min(len(spaces), confluenceListSpaces)]
	words := plainWords(find)
	var out []Listed
	for _, space := range spaces {
		if !spaceKeyRe.MatchString(space) {
			continue
		}
		cql := confluenceCQLSpace(space)
		if words != "" {
			cql += ` AND title ~ "` + words + `*"`
		}
		q := url.Values{"cql": {cql + " ORDER BY title"}, "limit": {strconv.Itoa(most)}, "expand": {"space"}}
		var res struct {
			Results []cfPage `json:"results"`
		}
		if err := c.get(ctx, base.String()+"/rest/api/content/search?"+q.Encode(), confluenceHeader(conn, space), target{space: space}, &res); err != nil {
			return nil, err
		}
		for _, p := range res.Results {
			if p.inSpace(space) != nil || !pageIDRe.MatchString(p.ID) {
				continue
			}
			out = append(out, Listed{Title: p.Title, Address: space + ":" + p.ID})
		}
	}
	return out, nil
}
