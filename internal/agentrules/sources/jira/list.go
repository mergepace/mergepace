package jira

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
)

// Picking issues, and the projects a connection may read
// (sources.Lister, sources.Placer).

const (
	searchPath   = "/rest/api/3/search/jql"
	projectsPath = "/rest/api/3/project/search"
	// projectHeader names the project a search is in, for the scope check.
	// Jira ignores it.
	projectHeader = "X-Mergepace-Scope-Project"
	// listProjects is the most projects one search looks in: a call each.
	listProjects = 10
)

var (
	_ sources.Lister = (*Jira)(nil)
	_ sources.Placer = (*Jira)(nil)
)

// inProject is how a search starts: the one project it looks in.
func inProject(key string) string { return `project = "` + key + `"` }

// List searches the titles of the issues in each of conn's projects.
func (j *Jira) List(ctx context.Context, conn integration.Connection, find string, most int) ([]sources.Listed, error) {
	s, err := placeSite(conn)
	if err != nil {
		return nil, err
	}
	tok := conn.Secrets[SecretToken]
	if tok == "" {
		return nil, errors.New("The connection has no API token. Add one to the Jira connection.")
	}
	words := sources.PlainWords(find)
	var out []sources.Listed
	for _, p := range s.projects[:min(len(s.projects), listProjects)] {
		if !projectKey.MatchString(p) {
			continue
		}
		jql := inProject(p)
		if words != "" {
			jql += ` AND summary ~ "` + words + `*"`
		}
		q := url.Values{"jql": {jql + " ORDER BY updated DESC"}, "fields": {"summary"}, "maxResults": {strconv.Itoa(most)}}
		hdr := s.header(tok)
		hdr.Set(projectHeader, p)
		var res struct {
			Issues []struct {
				Key    string `json:"key"`
				Fields struct {
					Summary string `json:"summary"`
				} `json:"fields"`
			} `json:"issues"`
		}
		if err := j.get(ctx, s.base+searchPath+"?"+q.Encode(), hdr, "Jira can't show the project "+p+". Check that the account can browse it.", &res); err != nil {
			return nil, err
		}
		for _, is := range res.Issues {
			out = append(out, sources.Listed{Title: is.Key + " " + is.Fields.Summary, Address: is.Key})
		}
	}
	return out, nil
}

// Listing is whether r is Places's read of the projects.
func (*Jira) Listing(r integration.Request) bool {
	u, err := url.Parse(r.URL)
	return err == nil && (r.Method == "" || r.Method == http.MethodGet) && u.Path == projectsPath
}

// Places are the projects conn's account can browse.
func (j *Jira) Places(ctx context.Context, conn integration.Connection) ([]sources.PlaceSeen, error) {
	s, err := placeSite(conn)
	if err != nil {
		return nil, err
	}
	tok := conn.Secrets[SecretToken]
	if tok == "" {
		return nil, errors.New("Paste the key first.")
	}
	var res struct {
		Values []struct {
			Key  string `json:"key"`
			Name string `json:"name"`
		} `json:"values"`
	}
	if err := j.get(ctx, s.base+projectsPath+"?orderBy=name&maxResults="+strconv.Itoa(sources.MaxPlaces), s.header(tok), "There's no Jira at that address, or the account can't use it.", &res); err != nil {
		return nil, err
	}
	var out []sources.PlaceSeen
	for _, p := range res.Values {
		out = append(out, sources.PlaceSeen{Entry: strings.ToUpper(p.Key), Title: p.Name})
	}
	return out, nil
}
