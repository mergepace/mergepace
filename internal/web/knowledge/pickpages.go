package knowledge

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Pages in the picker (docs/design/knowledge/README.md, "The picker"):
// the titles a connected app's connection may read, beside the
// repositories, so nobody pastes a link. The titles are shown to the
// person searching and never saved: a ticked page is saved as a pasted
// link is, by its address.

// appIn is how the picker's In names an app rather than a repository
// ("app:confluence").
const appIn = "app:"

// PageKind is the kind of a ticked page in the picker's values ("page
// confluence ENG:7").
const PageKind = "page"

// AppIn is the picker's In for the app name.
func AppIn(name string) string { return appIn + name }

// AppOf is the app a picker's In names; ok is false for a repository.
func AppOf(in string) (name string, ok bool) {
	name, ok = strings.CutPrefix(strings.TrimSpace(in), appIn)
	return name, ok && name != ""
}

// App is an app the picker offers, as the page knows it without asking the
// app anything.
type App struct {
	Name, Title string
	// Connected is whether a connection serves this place now.
	Connected bool
	// Chooser is the label of the app's own file chooser ("Choose
	// documents in Google"), for an app that picks there instead of
	// listing; "" for one that lists.
	Chooser string
}

// Apps are the registered sources the picker can offer: those that list
// their pages, and those with their own file chooser. connected says
// which have a connection here.
func Apps(connected func(sources.DocSource) bool) []App {
	var out []App
	for _, src := range sources.Default.All() {
		a := App{Name: src.Name(), Title: src.Spec().Title}
		_, lists := sources.ListerOf(src)
		if si := src.Spec().SignIn; !lists && si != nil && si.Picked != nil {
			a.Chooser = si.More
		} else if !lists {
			continue
		}
		a.Connected = connected != nil && connected(src)
		out = append(out, a)
	}
	return out
}

// AppOptions are the picker's choices for apps, in is the one chosen.
func AppOptions(apps []App, in string) []ui.PanelOption {
	var out []ui.PanelOption
	for _, a := range apps {
		out = append(out, ui.PanelOption{Value: AppIn(a.Name), Text: a.Title, On: strings.EqualFold(in, AppIn(a.Name))})
	}
	return out
}

// PagesOnly is form with only the ticked pages among what is ticked: where
// the picker lists pages alone (the workspace's own rules), a file or skill
// sent along is never added.
func PagesOnly(form url.Values) url.Values {
	out := url.Values{}
	for k, v := range form {
		if k != PickField {
			out[k] = v
			continue
		}
		for _, one := range v {
			if kind, _, _ := strings.Cut(strings.TrimSpace(one), " "); kind == PageKind {
				out[k] = append(out[k], one)
			}
		}
	}
	return out
}

// pageValue is a page's value in the picker: its title comes along, so a
// ticked page is listed by its name.
func pageValue(source, address, title string) string {
	if title != "" {
		title = "\t" + title
	}
	return PageKind + " " + source + " " + address + title
}

// pickedPage is the page a ticked value names: a registered source that
// lists, and an address it reads. ok is false for anything else.
func pickedPage(rest string) (pageRef, bool) {
	rest, named, _ := strings.Cut(strings.TrimSpace(rest), "\t")
	name, address, _ := strings.Cut(strings.TrimSpace(rest), " ")
	src, found := sources.Default.Lookup(name)
	if !found {
		return pageRef{}, false
	}
	if _, lists := sources.ListerOf(src); !lists || src.Check(address) != nil {
		return pageRef{}, false
	}
	return pageRef{source: name, app: src.Spec().Title, address: strings.TrimSpace(address), title: shortTitle(named)}, true
}

// pageRef is one ticked page of app, the source's title; title is its own,
// "" when the form doesn't say.
type pageRef struct{ source, app, address, title string }

// pageKey is how Had names a page agents get: its source and address, in
// lower case.
func pageKey(source, address string) string {
	return strings.ToLower(source + " " + strings.TrimSpace(address))
}

// PageRows are the rows of the pages found in the app source (Title, its
// name), after what is ticked (Rows); had says what agents already get.
func PageRows(source string, found []sources.Listed, form url.Values, had map[string]string) []PickRow {
	ticked := map[string]bool{}
	for _, r := range PickedDocs(form) {
		ticked[pageKey(r.Source, r.Address)] = true
	}
	var out []PickRow
	for _, p := range found {
		if ticked[pageKey(source, p.Address)] {
			continue
		}
		out = append(out, PickRow{Value: pageValue(source, p.Address, p.Title), Title: p.Title, Line: p.Address, Have: had[pageKey(source, p.Address)]})
	}
	return out
}

// PagesCounted says how many of the n pages a search found are shown (at most
// most), and what to do when the one looked for isn't among them. An app is
// asked for sources.MaxListed at a time, so as many as that may be more.
func PagesCounted(n, most int, find string) string {
	switch {
	case n == 0 && find != "":
		return "No page is named like that. Search other words, or paste its link."
	case n == 0:
		return "This connection can read no page yet. Paste a link, or ask a workspace admin to widen it."
	case n >= sources.MaxListed:
		return "Showing " + strconv.Itoa(most) + " of more than " + strconv.Itoa(n-1) + ". Search to find the others."
	case n > most:
		return Counted(most, n, find)
	}
	return wording.Count(n, "found", "found") + "."
}

// Reading is what the picker says while it asks for the list in: the files
// of a repository, or the pages of an app (title).
func Reading(in, title string) string {
	if _, ok := AppOf(in); ok {
		return "Reading the pages of " + title + "."
	}
	return "Reading the files of " + in + "."
}
