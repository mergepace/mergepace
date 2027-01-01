package sources

import (
	"context"
	"errors"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
)

// spListSites is the most sites one search looks in: one call each (and a
// sign-in for each, as the scope check places a sign-in in one site).
const spListSites = 10

var _ Lister = (*SharePoint)(nil)

// spDriveSite is the site a search or list of a site's files reaches:
// /sites/<host>/drive/root/… for a host's own site, or
// /sites/<host>:/<sites|teams|personal>/<name>:/drive/root/… for one under
// it, where … is children or search(q='…'). ok is false for any other
// address.
func spDriveSite(u *url.URL) (string, bool) {
	before, rest, ok := strings.Cut(u.Path, "/sites/")
	if !ok || strings.Contains(before, "/shares/") || strings.Contains(before, ":") {
		return "", false
	}
	host, tail, ok := strings.Cut(rest, "/drive/root/")
	if !ok || !(tail == "children" || strings.HasPrefix(tail, "search(q='") && strings.HasSuffix(tail, "')")) {
		return "", false
	}
	site := host
	if h, rel, under := strings.Cut(host, ":/"); under {
		rel, closed := strings.CutSuffix(rel, ":")
		parts := strings.Split(rel, "/")
		if !closed || len(parts) != 2 || parts[1] == "" || !containsFold([]string{"sites", "teams", "personal"}, parts[0]) {
			return "", false
		}
		site = h + "/" + rel
	}
	if site == "" || strings.ContainsAny(site, ":?#\\ ") || strings.Contains(site, "..") {
		return "", false
	}
	return strings.ToLower(site), true
}

// spDrivePath is the Graph path of site's files ("contoso.sharepoint.com"
// or "contoso.sharepoint.com/sites/handbook"): under /sites/, in the form
// spDriveSite reads.
func spDrivePath(site string) string {
	host, rel, under := strings.Cut(site, "/")
	if !under {
		return "/sites/" + host + "/drive/root/"
	}
	return "/sites/" + host + ":/" + rel + ":/drive/root/"
}

// List searches the files of each of conn's sites (at most spListSites,
// one call each) with Microsoft's own search, which an app with read
// access to a site (Sites.Selected) may use there; with nothing to find it
// lists the site's top folder. Only what Mergepace can read is listed: a
// folder, a Word file, a page or a text file.
func (s *SharePoint) List(ctx context.Context, conn integration.Connection, find string, most int) ([]Listed, error) {
	if conn.Secrets["client_secret"] == "" || conn.Options["client_id"] == "" || conn.Options["tenant"] == "" {
		return nil, errors.New("The connection is missing the Microsoft Entra app's tenant ID, client ID or client secret. Add what is missing, then try again.")
	}
	ctx = withSPConn(ctx, conn)
	var sites []string
	for _, e := range EntryLines(conn.Scope[sitesKey]) {
		if e = strings.ToLower(strings.Trim(e, "/")); e != "" && !strings.ContainsAny(e, ":?#\\ ") {
			sites = append(sites, e)
		}
	}
	words := PlainWords(find)
	var out []Listed
	for _, site := range sites[:min(len(sites), spListSites)] {
		p := spDrivePath(site) + "children"
		if words != "" {
			p = spDrivePath(site) + "search(q='" + words + "')"
		}
		var kids spChildren
		if err := s.getJSON(ctx, (&url.URL{Path: p}).EscapedPath()+"?$select=name,webUrl,file,folder&$top="+strconv.Itoa(most), &kids); err != nil {
			return nil, err
		}
		for _, k := range kids.Value {
			if k.Folder == nil && (k.File == nil || !readable(k.Name)) {
				continue
			}
			title := k.Name
			if k.Folder == nil {
				title = strings.TrimSuffix(k.Name, path.Ext(k.Name))
			}
			out = append(out, Listed{Title: title, Address: k.WebURL})
		}
	}
	return out, nil
}
