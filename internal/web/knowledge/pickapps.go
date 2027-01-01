package knowledge

import (
	"context"
	"net/url"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Listing the pages of a connected app in the picker, in one place for a
// repository's Knowledge and for the workspace's own rules: a PagePlace is
// all that differs between them.

// PagePlace is where the picker lists an app's pages.
type PagePlace struct {
	// Offered says which apps have a connection serving this place, from
	// what is kept.
	Offered func(sources.DocSource) bool
	// Here names the place in words ("acme/api", "this workspace").
	Here string
	// Where is the place the pages are for; it is worked out only when the
	// app is asked.
	Where func() docconnect.Place
	// Pages lists them, each call checked and logged as the caller set it.
	Pages *docconnect.Pages
	// Ask is where the list of in is asked for with the words find (plain:
	// the whole page, for a browser without script).
	Ask func(in, find string, plain bool) string
	// Connect is the way to connect the app name here (label, the words on
	// it), nil for someone who may not.
	Connect func(label, name string) *ui.Action
}

// ListPages is the picker's list of the pages of the app name that the
// place's connection may read. Only with read (or the list asked for with
// PickRead) does it ask the app, so the page itself never waits for it; an
// app that isn't connected, or picks in its own chooser, says so from what
// is kept. rows are what is ticked already, which stay whatever the app
// answers. The titles found go to the list alone: nothing here keeps or
// logs them.
func ListPages(ctx context.Context, pl PagePlace, q url.Values, had map[string]string, name string, read bool, rows []PickRow) (l PickList) {
	in, find := AppIn(name), q.Get(PickFind)
	l.Rows = rows
	var app App
	for _, a := range Apps(pl.Offered) {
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
		l.Connect = pl.Connect(app.Chooser, app.Name)
		return l
	case !app.Connected:
		return notConnected(pl, l, app, find, "")
	case !lists:
		l.Say = "Mergepace can't list the pages of " + app.Title + ". Paste its link instead."
		return l
	case !read && q.Get(PickRead) == "":
		l.Say, l.Wait, l.Plain = Reading(in, app.Title), pl.Ask(in, find, false), pl.Ask(in, find, true)
		return l
	}
	got := pl.Pages.List(ctx, lister, pl.Where(), find, sources.MaxListed)
	switch {
	case got.NotConnected:
		return notConnected(pl, l, app, find, " any more")
	case got.Err != nil:
		l.Say = got.Err.Error()
		return l
	}
	l.Rows = append(l.Rows, PageRows(name, got.Pages[:min(len(got.Pages), PickMost)], q, had)...)
	l.Say = PagesCounted(len(got.Pages), PickMost, find)
	return l
}

// notConnected is the picker's list for app with no connection serving the
// place (still says " any more" when it went meanwhile): Connect in a new
// tab for an admin, and the list asked for again on coming back.
func notConnected(pl PagePlace, l PickList, app App, find, still string) PickList {
	l.Say = app.Title + " isn't connected for " + pl.Here + still + "."
	if l.Connect = pl.Connect("Connect "+app.Title, app.Name); l.Connect != nil {
		l.Say += " Connect it (it opens in a new tab), then come back here: the list reads again."
	} else {
		l.Say += " Ask an admin of the workspace to connect it."
	}
	l.Again = pl.Ask(AppIn(app.Name), find, false)
	return l
}
