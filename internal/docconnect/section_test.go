package docconnect_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

func when(t time.Time) string { return t.UTC().Format("Jan 2 15:04") }

// A row's state comes from the Spec and what is saved: not connected, or
// what it reaches, how many repositories may use it and when it was last
// used; a missing secret says nothing is read. A secret shows only as
// "Saved", by whom and when.
func TestStateAndSecrets(t *testing.T) {
	t.Parallel()
	spec := (&sources.Confluence{}).Spec()
	if got := docconnect.State(spec, nil, when); got != "Not connected." {
		t.Errorf("not connected: %q", got)
	}
	used := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	c := &store.Connection{Scope: map[string]string{"spaces": "ENG\n OPS \n"}, MayServe: []string{"acme/app", "acme/api"},
		LastUsed: &used, SealedSecret: []byte("sealed"), SecretsSet: map[string]store.SecretSet{"token": {At: used, By: "octo"}}}
	if got, want := docconnect.State(spec, c, when), "Connected. Spaces: ENG, OPS · 2 repositories may use it · last used Dec 1 09:30."; got != want {
		t.Errorf("connected: %q, want %q", got, want)
	}
	if got := docconnect.Secrets(spec, c, when); !reflect.DeepEqual(got, []string{"Token: Saved by octo, Dec 1 09:30."}) {
		t.Errorf("secrets: %q", got)
	}
	c.SealedSecret, c.MayServe, c.LastUsed = nil, nil, nil
	if got := docconnect.State(spec, c, when); !strings.Contains(got, "no repository may use it yet · not used yet.") || !strings.HasSuffix(got, "Nothing is read until its secret is saved.") {
		t.Errorf("revoked: %q", got)
	}
	if got := docconnect.Secrets(spec, c, when); !reflect.DeepEqual(got, []string{"Token: not saved."}) {
		t.Errorf("revoked secrets: %q", got)
	}
}

// Only a repository known to be private can be ticked; a saved one stays
// listed and ticked. Picked keeps only offered, unlocked names, all of
// them with Select all: a name the list never offered is dropped.
func TestRepoChoicesAndPicked(t *testing.T) {
	t.Parallel()
	private := func(r string) bool { return r == "acme/app" || r == "acme/api" }
	got := docconnect.RepoChoices([]string{"acme/site", "acme/app", "acme/api", "acme/App"}, []string{"acme/old"}, private)
	want := []docconnect.RepoChoice{
		{Name: "acme/api"},
		{Name: "acme/app"},
		{Name: "acme/old", Ticked: true},
		{Name: "acme/site", Locked: true, Line: docconnect.PublicLine},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("choices:\n%+v\nwant\n%+v", got, want)
	}
	if got := docconnect.RepoChoices([]string{"acme/app"}, nil, nil); !got[0].Locked {
		t.Error("ticked with nothing to tell it is private")
	}
	if p := docconnect.Picked([]string{"acme/site", "acme/app", "other/x"}, false, got[:0:0]); len(p) != 0 {
		t.Errorf("picked from no choice: %v", p)
	}
	if p := docconnect.Picked([]string{"acme/site", "ACME/APP", "other/x"}, false, want); !reflect.DeepEqual(p, []string{"acme/app"}) {
		t.Errorf("picked: %v", p)
	}
	if p := docconnect.Picked(nil, true, want); !reflect.DeepEqual(p, []string{"acme/api", "acme/app", "acme/old"}) {
		t.Errorf("select all: %v", p)
	}
}

// Disconnect counts the documents that read through the source, at every
// level given.
func TestReadThrough(t *testing.T) {
	t.Parallel()
	ref := func(src string) store.StoredReference {
		return store.StoredReference{Reference: agentrules.Reference{Source: src}}
	}
	if n := docconnect.ReadThrough("confluence", []store.StoredReference{ref("confluence"), ref("web")}, nil, []store.StoredReference{ref("confluence")}); n != 2 {
		t.Errorf("counted %d, want 2", n)
	}
}

// A line shows for a source that reads through a connection, isn't
// offered, and has a document listed: with the link, or "Ask an admin".
func TestNotConnectedLines(t *testing.T) {
	t.Parallel()
	all := sources.Default.All()
	got := docconnect.NotConnectedLines(all, func(sources.DocSource) bool { return false }, "repository", []string{"web", "confluence"}, "")
	if !reflect.DeepEqual(got, []docconnect.NotConnected{{Text: "Confluence isn't connected for this repository.", Ask: docconnect.AskAdmin, Source: "confluence"}}) {
		t.Errorf("lines: %+v", got)
	}
	got = docconnect.NotConnectedLines(all, func(sources.DocSource) bool { return false }, "workspace", []string{"confluence"}, "/w/acme/settings#documents")
	if len(got) != 1 || got[0].Href != "/w/acme/settings#documents" || got[0].Ask != "" || got[0].Text != "Confluence isn't connected for this workspace." {
		t.Errorf("with a link: %+v", got)
	}
	if got := docconnect.NotConnectedLines(all, func(sources.DocSource) bool { return true }, "repository", []string{"confluence"}, ""); len(got) != 0 {
		t.Errorf("connected: %+v", got)
	}
	if got := docconnect.NotConnectedLines(all, nil, "repository", []string{"web"}, ""); len(got) != 0 {
		t.Errorf("nothing listed: %+v", got)
	}
}

// FormValues reads prefix:key fields, one entry per line, empty ones out.
func TestFormValues(t *testing.T) {
	t.Parallel()
	form := map[string]string{"scope:spaces": " ENG\r\nOPS ", "option:url": "", "option:email": "a@example.com"}
	opts := []integration.Option{{Key: "url"}, {Key: "email"}}
	if got := docconnect.FormValues(func(k string) string { return form[k] }, "option", opts); !reflect.DeepEqual(got, map[string]string{"email": "a@example.com"}) {
		t.Errorf("options: %v", got)
	}
	if got := docconnect.FormValues(func(k string) string { return form[k] }, "scope", []integration.Option{{Key: "spaces"}}); got["spaces"] != "ENG\nOPS" {
		t.Errorf("scope: %v", got)
	}
}

// notesSpec is a source that shares Confluence's account on its site,
// with an email it checks.
func notesSpec() integration.Spec {
	return integration.Spec{Name: "notes", Title: "Notes", Area: integration.AreaDocSource, Docs: "docs/notes.md",
		Options: []integration.Option{{Key: "url", Label: "Site", Kind: integration.OptionURL},
			{Key: "email", Label: "Email", Kind: integration.OptionText, Validate: func(v string) error {
				if !strings.Contains(v, "@") {
					return errors.New("not an email")
				}
				return nil
			}}},
		Secrets: []integration.SecretSpec{{Key: "token", Label: "Token"}},
		Account: &integration.Account{Group: sources.AtlassianAccount, Options: []string{"email"}, Secrets: []string{"token"},
			Site:        func(o map[string]string) string { return o["url"] },
			SiteOptions: func(site string) map[string]string { return map[string]string{"url": site} }}}
}

// A new connection of a source that shares Confluence's account is offered
// it only while Confluence is connected on a cloud site with its token
// saved and not revoked, and Confluence itself is never offered its own.
// Nothing of the account is in an offer.
func TestAccountOffers(t *testing.T) {
	t.Parallel()
	j, c := notesSpec(), (&sources.Confluence{}).Spec()
	if err := j.Check(); err != nil {
		t.Fatal(err)
	}
	specs := []integration.Spec{c, j}
	at := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	conn := func(url string) *store.Connection {
		return &store.Connection{Options: map[string]string{"url": url, "email": "bot@example.com"},
			SealedSecret: []byte("sealed"), SecretsSet: map[string]store.SecretSet{"token": {At: at, By: "octo"}}}
	}
	saved := map[string]*store.Connection{c.Name: conn("https://acme.atlassian.net/wiki")}
	if got := docconnect.AccountOffers(j, specs, saved); !reflect.DeepEqual(got, []docconnect.AccountOffer{{Name: c.Name, Title: "Confluence"}}) {
		t.Fatalf("offers: %+v", got)
	}
	if got := docconnect.AccountOffers(c, specs, saved); len(got) != 0 {
		t.Errorf("Confluence offered its own account: %+v", got)
	}
	for name, change := range map[string]func(*store.Connection){
		"no token":     func(x *store.Connection) { x.SealedSecret = nil },
		"token unset":  func(x *store.Connection) { x.SecretsSet = nil },
		"revoked":      func(x *store.Connection) { x.RevokedAt = &at },
		"own server":   func(x *store.Connection) { x.Options["url"] = "https://wiki.example.com" },
		"no email":     func(x *store.Connection) { delete(x.Options, "email") },
		"a bad email":  func(x *store.Connection) { x.Options["email"] = "not an email" },
		"not saved at": nil,
	} {
		got := map[string]*store.Connection{}
		if change != nil {
			x := conn("https://acme.atlassian.net/wiki")
			change(x)
			got[c.Name] = x
		}
		if offers := docconnect.AccountOffers(j, specs, got); len(offers) != 0 {
			t.Errorf("%s: offered %+v", name, offers)
		}
	}
}
