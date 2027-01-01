package sources

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
)

// Atlassian's own Confluence (Cloud) and one a team runs itself answer on
// different paths: Cloud took the older ones away (they answer 410, gone for
// good), and the newer ones exist only there. Cloud names a page's space by
// a number of its own, so the space's is read first and compared with each
// page's: nothing of a page in another space is used, on either.

// errConfluenceGone is a path Confluence took away.
var errConfluenceGone = errors.New("Confluence no longer offers the way Mergepace reads pages. This is ours to fix; nothing in your connection is wrong.")

// confluenceCloud is whether conn's Confluence is Atlassian's own: by its
// address, or because it signs in with an account's email (one a team runs
// itself takes a personal access token alone).
func confluenceCloud(conn integration.Connection, base *url.URL) bool {
	return strings.TrimSpace(conn.Options[ConfluenceOptionEmail]) != "" || atlassianHost(base.Hostname())
}

// atlassianHost is whether host is a site of Atlassian's own cloud.
func atlassianHost(host string) bool {
	return strings.HasSuffix(strings.ToLower(host), ".atlassian.net")
}

// Hosts is whether only Confluence can read the page at u: one of an
// Atlassian site's Confluence.
func (*Confluence) Hosts(u *url.URL) bool {
	return atlassianHost(u.Hostname()) && (u.Path == confluenceWiki || strings.HasPrefix(u.Path, confluenceWiki+"/"))
}

// missing is what a page or space that isn't there says.
func (t target) missing() error {
	switch {
	case t.id != "":
		return fmt.Errorf("Confluence has no page %s in the space %s that the token can see. Check the address.", t.id, t.space)
	case t.home:
		return fmt.Errorf("The space %s has no start page that the token can see. Use the address of one of its pages.", t.space)
	}
	return fmt.Errorf("Confluence has no space %s that the token can see. Check its key, and that the account can view it.", t.space)
}

// cfRead is one read through a connection: where its calls go and the page
// they are for.
type cfRead struct {
	c     *Confluence
	ctx   context.Context
	base  string
	hdr   http.Header
	cloud bool
	t     target
}

func (r cfRead) get(path string, t target, out any) error {
	return r.c.get(r.ctx, r.base+path, r.hdr, t, out)
}

// pages reads the page, and its child pages when the address asks for them
// (at most MaxFolderDocs, with a note when some were left out).
func (r cfRead) pages() (page cfPage, kids []cfPage, note string, err error) {
	if r.cloud {
		return r.cloudPages()
	}
	if r.t.home {
		return page, nil, "", errors.New("Use the address of the space's start page itself: open it in Confluence, press Share and copy its link.")
	}
	api := "/rest/api/content/" + r.t.id
	const expand = "expand=body.export_view,version,space"
	if err := r.get(api+"?"+expand, r.t, &page); err != nil {
		return page, nil, "", err
	}
	if err := page.inSpace(r.t.space); err != nil || !r.t.children {
		return page, nil, "", err
	}
	var res struct {
		Results []cfPage `json:"results"`
	}
	if err := r.get(api+"/child/page?limit="+strconv.Itoa(MaxFolderDocs+1)+"&"+expand, r.t, &res); err != nil {
		return page, nil, "", err
	}
	kids, note = CapFolder(res.Results)
	for _, k := range kids {
		if err := k.inSpace(r.t.space); err != nil {
			return page, nil, "", err
		}
	}
	return page, kids, note, nil
}

// cfSpace is a space as Cloud answers it.
type cfSpace struct {
	ID       string `json:"id"`
	Key      string `json:"key"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Homepage string `json:"homepageId"`
}

// space is the space the read is for, as Cloud knows it.
func (r cfRead) space() (cfSpace, error) {
	var res struct {
		Results []cfSpace `json:"results"`
	}
	t := target{space: r.t.space}
	if err := r.get("/api/v2/spaces?keys="+url.QueryEscape(t.space), t, &res); err != nil {
		return cfSpace{}, err
	}
	for _, s := range res.Results {
		if strings.EqualFold(s.Key, t.space) && s.ID != "" {
			return s, nil
		}
	}
	return cfSpace{}, t.missing()
}

// seesSpace is the name of the space, read with the page it starts with when
// Cloud names one: a key that sees a space but can't read a page of it fails
// here, not later.
func (r cfRead) seesSpace() (string, error) {
	if !r.cloud {
		var out struct {
			Name string `json:"name"`
		}
		err := r.get("/rest/api/space/"+url.PathEscape(r.t.space), r.t, &out)
		return out.Name, err
	}
	s, err := r.space()
	if err == nil && pageIDRe.MatchString(s.Homepage) {
		_, err = r.cloudPage(s.Homepage, s)
	}
	return s.Name, err
}

func (r cfRead) cloudPages() (page cfPage, kids []cfPage, note string, err error) {
	space, err := r.space()
	if err != nil {
		return page, nil, "", err
	}
	if r.t.home {
		if r.t.id = space.Homepage; !pageIDRe.MatchString(r.t.id) {
			r.t.id = ""
			return page, nil, "", r.t.missing()
		}
	}
	if page, err = r.cloudPage(r.t.id, space); err != nil || !r.t.children {
		return page, nil, "", err
	}
	var res struct {
		Results []struct {
			ID     string `json:"id"`
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"results"`
	}
	if err := r.get("/api/v2/pages/"+r.t.id+"/direct-children?limit=250", r.t, &res); err != nil {
		return page, nil, "", err
	}
	var ids []string
	for _, k := range res.Results {
		if k.Type == "page" && (k.Status == "" || k.Status == "current") && pageIDRe.MatchString(k.ID) {
			ids = append(ids, k.ID)
		}
	}
	ids, note = CapFolder(ids)
	for _, id := range ids {
		k, err := r.cloudPage(id, space)
		if err != nil {
			return page, nil, "", err
		}
		kids = append(kids, k)
	}
	return page, kids, note, nil
}

// cloudPage reads one page, which must say it is in space.
func (r cfRead) cloudPage(id string, space cfSpace) (cfPage, error) {
	var p struct {
		cfPage
		SpaceID string `json:"spaceId"`
	}
	if err := r.get("/api/v2/pages/"+id+"?body-format=export_view", target{id: id, space: r.t.space}, &p); err != nil {
		return cfPage{}, err
	}
	if p.SpaceID == space.ID {
		p.Space.Key = r.t.space
	} else {
		p.Space.Key = ""
	}
	return p.cfPage, p.inSpace(r.t.space)
}
