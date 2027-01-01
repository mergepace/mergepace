package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Picking pages of a connected app (docs/design/knowledge/README.md, "The
// picker"), in one place for a repository's Knowledge and for the
// workspace's own rules: pagePlace is all that differs between them.

// pagePlace is where the picker lists an app's pages.
type pagePlace struct {
	// offered says which apps have a connection serving this place, from
	// what is kept.
	offered func(sources.DocSource) bool
	// here names the place in words ("acme/api", "this workspace").
	here string
	// org is the account the calls are logged for, by the person listing.
	org, by string
	// where is the place the pages are for; it is worked out only when the
	// app is asked.
	where func() docconnect.Place
	// ask is where the list of in is asked for with the words find (plain:
	// the whole page, for a browser without script).
	ask func(in, find string, plain bool) string
	// connect is the way to connect the app name here (label, the words on
	// it), nil for someone who may not.
	connect func(label, name string) *ui.Action
}

// pickPages is the picker's list of the pages of the app name that the
// place's connection may read. Only with read (or the list asked for with
// knowledge.PickRead) does it ask the app, so the page itself never waits
// for it; an app that isn't connected, or picks in its own chooser, says so
// from what is kept. rows are what is ticked already, which stay whatever
// the app answers. The titles found go to the list alone: nothing here
// keeps or logs them.
func pickPages(ctx context.Context, s *Server, pl pagePlace, q url.Values, had map[string]string, name string, read bool, rows []knowledge.PickRow) (l knowledge.PickList) {
	in, find := knowledge.AppIn(name), q.Get(knowledge.PickFind)
	l.Rows = rows
	var app knowledge.App
	for _, a := range knowledge.Apps(pl.offered) {
		if a.Name == name {
			app = a
		}
	}
	src, found := sources.Default.Lookup(name)
	lister, lists := sources.ListerOf(src)
	switch {
	case !found || app.Name == "":
		l.Say = "Mergepace can't list the pages of that app. Paste its link instead."
		return l
	case app.Chooser != "":
		l.Say = app.Title + " picks documents in its own file chooser, on the workspace's Knowledge page. Come back here once they are picked."
		l.Connect = pl.connect(app.Chooser, app.Name)
		return l
	case !app.Connected:
		return pagesNotConnected(pl, l, app, find, "")
	case !lists:
		l.Say = "Mergepace can't list the pages of " + app.Title + ". Paste its link instead."
		return l
	case !read && q.Get(knowledge.PickRead) == "":
		l.Say, l.Wait, l.Plain = knowledge.Reading(in, app.Title), pl.ask(in, find, false), pl.ask(in, find, true)
		return l
	}
	got := pagesFor(s, src, pl.org, pl.by).List(ctx, lister, pl.where(), find, knowledge.PickMost)
	switch {
	case got.NotConnected:
		return pagesNotConnected(pl, l, app, find, " any more")
	case got.Err != nil:
		l.Say = got.Err.Error()
		return l
	}
	l.Rows = append(l.Rows, knowledge.PageRows(name, got.Pages, q, had)...)
	l.Say = knowledge.PagesCounted(len(got.Pages), knowledge.PickMost, find)
	return l
}

// pagesNotConnected is the picker's list for app with no connection
// serving the place (still says " any more" when it went meanwhile):
// Connect in a new tab for an admin, and the list asked for again on
// coming back.
func pagesNotConnected(pl pagePlace, l knowledge.PickList, app knowledge.App, find, still string) knowledge.PickList {
	l.Say = app.Title + " isn't connected for " + pl.here + still + "."
	if l.Connect = pl.connect("Connect "+app.Title, app.Name); l.Connect != nil {
		l.Say += " Connect it (it opens in a new tab), then come back here: the list reads again."
	} else {
		l.Say += " Ask an admin of the workspace to connect it."
	}
	l.Again = pl.ask(knowledge.AppIn(app.Name), find, false)
	return l
}

// pagesFor lists src's pages through the workspace connections the
// server keeps, their secrets opened with its sealer, each call checked
// against the connection's scope and logged for org, by the person by.
func pagesFor(s *Server, src sources.DocSource, org, by string) *docconnect.Pages {
	p := &docconnect.Pages{Client: s.pageClient}
	if st := s.connectionStore(); st != nil {
		p.Store = st
	}
	if sealer := s.Launch.Sealer; sealer != nil {
		p.Open = func(ctx context.Context, c store.Connection) (map[string]string, error) {
			return openSecrets(ctx, sealer, c)
		}
	}
	spec := src.Spec()
	p.Guard = func(c store.Connection, forRepo string) *integration.Guard {
		return levelGuard(s, spec, c, spec.Title+" for this workspace", "A workspace admin can widen it.", org, forRepo, forRepo, by)
	}
	return p
}

// pageConnectAt is the way to connecting the app name on the Documents of
// the workspace whose page is at page (label, the words on it).
func pageConnectAt(page, label, name string) *ui.Action {
	return &ui.Action{Label: label, Href: docsSettingsLink(page) + "&connect=" + url.QueryEscape(name)}
}

// levelPagesPath is where the workspace's own rules ask for the pages of an
// app: its Knowledge's list (GET /w/{owner}/knowledge/pages).
const levelPagesPath = "/" + orgTabKnowledge + "/pages"

// levelPagePlace is the workspace's own rules (at the page base, of the
// workspace c) as a place to list pages for: only what the workspace's own
// connection may read, with no repository named.
func levelPagePlace(ctx context.Context, s *Server, r *http.Request, c *levelCall, base string) pagePlace {
	return pagePlace{offered: levelOffered(ctx, s, c), here: "this workspace", org: c.target.Owner, by: s.user(r),
		where: func() docconnect.Place { return docconnect.Place{Workspace: c.ref.ID} },
		ask: func(in, find string, plain bool) string {
			ask := url.Values{knowledge.PickIn: {in}, knowledge.PickFind: {find}, knowledge.PickRead: {"1"}}
			if !plain {
				return base + levelPagesPath + "?" + ask.Encode()
			}
			ask.Set("open", "docs2")
			return base + "/" + orgTabKnowledge + "?" + ask.Encode()
		},
		connect: func(label, name string) *ui.Action { return pageConnectAt(base, label, name) }}
}

// levelHad says of the workspace's own references how agents already get
// each (knowledge.Had).
func levelHad(own []agentrules.Reference) map[string]string {
	docs := make([]knowledge.Doc, 0, len(own))
	for _, ref := range own {
		docs = append(docs, knowledge.Doc{Ref: ref})
	}
	return knowledge.Had(docs)
}

// levelPickApp is the app q asks for among apps, or the first connected
// one (the first at all when none is).
func levelPickApp(q url.Values, apps []knowledge.App) string {
	if name, ok := knowledge.AppOf(q.Get(knowledge.PickIn)); ok {
		for _, a := range apps {
			if a.Name == name {
				return name
			}
		}
	}
	for _, a := range apps {
		if a.Connected {
			return a.Name
		}
	}
	return apps[0].Name
}

// levelDocPick is the picker of pages in the documents panel of a
// workspace's own rules (a), for someone who may add a document there; nil
// anywhere else, and where no app can be listed (the address is still
// there). Nothing in it waits for an app: the list is asked for by the page
// itself, once. own are the workspace's own references; q is what the
// panel was asked or posted with.
func levelDocPick(ctx context.Context, s *Server, r *http.Request, a *agentRulesView, c *levelCall, own []agentrules.Reference, q url.Values) *knowledge.ScopedPick {
	if c.ref.Kind != levels.Org || !a.CanEdit || !a.RoomRef || a.NoSignIn || a.RefsLocked != "" {
		return nil
	}
	base := strings.TrimSuffix(a.Post, "/rules")
	pl := levelPagePlace(ctx, s, r, c, base)
	apps := knowledge.Apps(pl.offered)
	if len(apps) == 0 {
		return nil
	}
	q = knowledge.PagesOnly(q)
	name := levelPickApp(q, apps)
	v := knowledge.Pick{Heading: "Add from your apps", FindLabel: "Find a page", Page: base + "/" + orgTabKnowledge, Part: base + levelPagesPath,
		In: knowledge.AppIn(name), Find: q.Get(knowledge.PickFind), Fit: knowledge.Fits(len(own)), Target: a.Target, Select: a.Select,
		Save: ui.Action{Label: "Add what is ticked", Post: a.Post, Fields: []ui.Field{{Name: "action", Value: agentRulesAddDocs}, {Name: "setting", Value: a.Setting},
			{Name: "v", Value: a.Version}, {Name: "rv", Value: a.RefsVersion}}},
		Paste: &ui.Action{Label: "Paste an address", Href: "#new_ref_address"}}
	v.Apps = knowledge.AppOptions(apps, v.In)
	had := levelHad(own)
	v.List = pickPages(ctx, s, pl, q, had, name, false, knowledge.Rows("", nil, q, had))
	return &knowledge.ScopedPick{Pick: v} // everyone in the workspace gets it: no question
}

// workspacePages is GET /w/{owner}/knowledge/pages: the list of the pages
// of one app the workspace's own connection may read, for the picker of
// its own rules, and only for someone who may change them: anyone else
// gets no title. It may wait for the app, as nothing else on the page
// does.
func workspacePages(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sp := levelSpot{owner: s.ownerSeen(r, r.PathValue("owner"))}
		if sp.owner == "" {
			s.notFound(w, r)
			return
		}
		base := "/w/" + url.PathEscape(r.PathValue("owner"))
		if !isHX(r) { // the page has it open
			q := r.URL.Query()
			q.Set("open", "docs2")
			http.Redirect(w, r, base+"/"+orgTabKnowledge+"?"+q.Encode(), http.StatusSeeOther)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), codehost.ReadTimeout)
		defer cancel()
		c, _, state, missing := s.readLevelPageCall(ctx, r.WithContext(ctx), sp)
		switch {
		case missing || c == nil:
			s.notFound(w, r)
			return
		case state != nil:
			w.Header().Set("Retry-After", "60")
			http.Error(w, "Mergepace can't read this workspace just now: "+state.Text, http.StatusServiceUnavailable)
			return
		case s.Auth == nil || c.ref.Kind != levels.Org:
			http.Error(w, "Only the workspace's admins can add documents, once people sign in.", http.StatusForbidden)
			return
		}
		if code, why := houseRulesRefusal(ctx, s, r, c, "adding documents to"); code != 0 {
			http.Error(w, "Nothing was listed"+why, code)
			return
		}
		own, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
		q := knowledge.PagesOnly(r.URL.Query())
		had := levelHad(own)
		rows := knowledge.Rows("", nil, q, had)
		l := knowledge.PickList{Rows: rows, Say: "Pick an app to list its pages, or paste a link."}
		if name, ok := knowledge.AppOf(q.Get(knowledge.PickIn)); ok {
			l = pickPages(ctx, s, levelPagePlace(ctx, s, r, c, base), q, had, name, true, rows)
		}
		w.Header().Set("Cache-Control", "no-store")
		s.renderHX(w, r, "levels", "docpick-list", l)
	}
}
