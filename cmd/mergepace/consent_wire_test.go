package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/oauth"
)

// #1799: the server's connector gets the consent page's words from its
// own tools, as it starts.
func TestConnectorGetsConsentWords(t *testing.T) {
	t.Parallel()
	key, err := restartKey()
	if err != nil {
		t.Fatal(err)
	}
	p := hostServer(t, "", func(in *serverInputs) { in.App = ghapp.New(99, key, "http://127.0.0.1:1") })
	o := p.App.OAuth
	if o == nil {
		t.Fatal("the connector is off with sign-in, the GitHub App and a signing key")
	}
	if o.Words == nil {
		t.Fatal("the connector's consent page has no words for what it allows")
	}
	w := o.Words(httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil), oauth.User{Login: "octo", ID: 1})
	if !strings.Contains(w.Allows, "approves pull requests") || !strings.Contains(w.Allows, "can pause Mergepace") {
		t.Errorf("consent words %q don't say all the tools give", w.Allows)
	}
}
