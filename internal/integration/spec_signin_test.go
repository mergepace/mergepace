package integration_test

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// signInSpec is a doc source's Spec with a sign-in that is right.
func signInSpec() integration.Spec {
	return integration.Spec{
		Name: "docs", Title: "Docs", Area: integration.AreaDocSource, Docs: "docs/doc-sources/docs.md",
		Scope:   []integration.Option{{Key: "documents", Label: "Documents", Kind: integration.OptionList}},
		Reaches: func(integration.Request) (integration.Reach, bool) { return integration.Reach{}, false },
		Secrets: []integration.SecretSpec{{Key: "sign_in", Label: "Sign-in", SignedIn: true}},
		SignIn: &integration.SignIn{Label: "Connect", More: "Choose more",
			AuthorizeURL: "https://auth.example/authorize", TokenURL: "https://auth.example/token",
			Scopes: []string{"read"}, Secret: "sign_in", ScopeKey: "documents",
			Picked: func(url.Values) []string { return nil },
			Who:    func(context.Context, *integration.Client, string) (string, error) { return "", nil }},
	}
}

func TestSignInSpecCheck(t *testing.T) {
	t.Parallel()
	if err := signInSpec().Check(); err != nil {
		t.Fatal(err)
	}
	for name, breakIt := range map[string]func(s *integration.Spec){
		"http sign-in page": func(s *integration.Spec) { s.SignIn.AuthorizeURL = "http://auth.example/authorize" },
		"no token address":  func(s *integration.Spec) { s.SignIn.TokenURL = "" },
		"no scopes":         func(s *integration.Spec) { s.SignIn.Scopes = nil },
		"no labels":         func(s *integration.Spec) { s.SignIn.Label = "" },
		"no Picked":         func(s *integration.Spec) { s.SignIn.Picked = nil },
		"unknown secret":    func(s *integration.Spec) { s.SignIn.Secret = "other" },
		"secret not marked": func(s *integration.Spec) { s.Secrets[0].SignedIn = false },
		"unknown scope":     func(s *integration.Spec) { s.SignIn.ScopeKey = "pages" },
		"second marked": func(s *integration.Spec) {
			s.Secrets = append(s.Secrets, integration.SecretSpec{Key: "other", Label: "Other", SignedIn: true})
		},
	} {
		s := signInSpec()
		breakIt(&s)
		if err := s.Check(); err == nil {
			t.Errorf("%s: no problem found", name)
		}
	}
}

// The tokens a sign-in keeps go back and forth, and never show in text.
func TestSignedInTokens(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	tok := integration.SignedInTokens{Access: "ACCESSX", Refresh: "REFRESHX", Expiry: at}
	got, ok := integration.DecodeSignedIn(tok.Encode())
	if !ok || got.Access != "ACCESSX" || got.Refresh != "REFRESHX" || !got.Expiry.Equal(at) {
		t.Errorf("decoded %v, %v", ok, got.Expiry)
	}
	for _, shown := range []string{fmt.Sprint(tok), fmt.Sprintf("%+v %#v %s", tok, tok, tok)} {
		if strings.Contains(shown, "ACCESSX") || strings.Contains(shown, "REFRESHX") {
			t.Errorf("tokens shown: %s", shown)
		}
	}
	for _, bad := range []string{"", "{}", `{"r":"x"}`, "not json"} {
		if _, ok := integration.DecodeSignedIn(bad); ok {
			t.Errorf("DecodeSignedIn(%q) took it", bad)
		}
	}
}
