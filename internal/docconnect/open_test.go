package docconnect_test

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// What a connection needs comes from the document's address, so only the key
// (and an account's email) is typed; an address that says too little, and a
// source with a sign-in of its own, are left to the workspace's form.
func TestOpeningFor(t *testing.T) {
	t.Parallel()
	conf, notion := &sources.Confluence{}, &sources.Notion{}
	specs := []integration.Spec{conf.Spec(), notion.Spec()}
	page := "https://acme.atlassian.net/wiki/spaces/ENG/pages/7/Start"
	o, ok := docconnect.OpeningFor(conf, page, specs, nil)
	if !ok || o.Options["url"] != "https://acme.atlassian.net/wiki" || o.Scope["spaces"] != "ENG" || len(o.Ask) != 1 || o.Ask[0].Key != "email" {
		t.Errorf("Confluence: %+v %v", o, ok)
	}
	if got := o.Says("acme/app"); got != "This page is in Confluence. Connect Confluence to read it: Mergepace then reads only the space ENG, for acme/app." {
		t.Errorf("says %q", got)
	}
	o, ok = docconnect.OpeningFor(notion, "https://app.notion.com/p/Handbook-0123456789abcdef0123456789abcdef", specs, nil)
	if !ok || len(o.Ask) != 0 || o.Scope["pages"] != "01234567-89ab-cdef-0123-456789abcdef" || !strings.Contains(o.Says("acme/app"), "reads only this page") {
		t.Errorf("Notion: %+v %v", o, ok)
	}
	for name, src := range map[string]sources.Through{"ENG:7": conf, "https://docs.google.com/document/d/0123456789abcdefghijklmnop/edit": &sources.GoogleDocs{}} {
		if o, ok := docconnect.OpeningFor(src, name, specs, nil); ok {
			t.Errorf("%s: %+v", name, o)
		}
	}

	saved := map[string]*store.Connection{"confluence": {Options: map[string]string{"url": "https://acme.atlassian.net/wiki", "email": "a@example.com"},
		Scope: map[string]string{"spaces": "OPS"}, SealedSecret: []byte("x"), SecretsSet: map[string]store.SecretSet{"token": {}}}}
	if o, ok := docconnect.OpeningFor(conf, page, specs, saved); !ok || o.Conn == nil || o.Scope["spaces"] != "OPS\nENG" {
		t.Errorf("connected, not serving: %+v %v", o, ok)
	}
	if _, ok := docconnect.OpeningFor(conf, strings.Replace(page, "acme", "other", 1), specs, saved); ok {
		t.Error("a page of another site is let through the saved connection")
	}
}

// Ticks keep what is picked, also what the key can't see; a form that only
// takes away needs no try.
func TestTicksAndSameReach(t *testing.T) {
	t.Parallel()
	got := docconnect.Ticks([]sources.PlaceSeen{{Entry: "ENG", Title: "Engineering"}, {Entry: "HR", Title: "People"}}, "hr\nGONE")
	if len(got) != 3 || got[0].On || !got[1].On || !got[2].On || got[2].Entry != "GONE" {
		t.Errorf("ticks %+v", got)
	}
	if docconnect.Ticks(make([]sources.PlaceSeen, sources.MaxPlaces), "") != nil {
		t.Error("a list that may not be whole is offered as if it were")
	}
	c := store.Connection{Options: map[string]string{"url": "https://a.example", "email": ""}, Scope: map[string]string{"spaces": "ENG\nHR"}, SealedSecret: []byte("x")}
	form := func(url, spaces, key string) docconnect.Form {
		f := docconnect.Form{Options: map[string]string{"url": url}, Scope: map[string]string{"spaces": spaces}}
		if key != "" {
			f.Secrets = map[string]string{"token": key}
		}
		return f
	}
	for _, tc := range []struct {
		f    docconnect.Form
		want bool
	}{{form("https://a.example", "ENG", ""), true}, {form("https://a.example", "ENG\nOPS", ""), false}, {form("https://b.example", "ENG", ""), false}, {form("https://a.example", "ENG", "new"), false}} {
		if got := docconnect.SameReach(c, tc.f); got != tc.want {
			t.Errorf("%+v: %v", tc.f, got)
		}
	}
}

func TestWideningWords(t *testing.T) {
	t.Parallel()
	w := docconnect.Widening{Title: "Issues", Label: "Projects", Entry: "KAN"}
	if w.Do() != "Let Mergepace read the project KAN" || w.Says() != "Mergepace may read all of the project KAN in Issues then, not only this document." {
		t.Errorf("%q, %q", w.Do(), w.Says())
	}
	w = docconnect.Widening{Title: "Notion", Label: "Pages", Entry: "448809be-35ac-80a8-0000-000000000000"}
	if w.Do() != "Let Mergepace read this page" || w.Says() != "Mergepace may read this page in Notion then." {
		t.Errorf("%q, %q", w.Do(), w.Says())
	}
}
