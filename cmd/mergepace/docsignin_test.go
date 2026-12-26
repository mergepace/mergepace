package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// Connect with Google is offered only for a listed source with a sign-in
// whose secret is set: the rest is left out, saying why in the log, and the
// app's secret is read only for the call that sends it.
func TestDocSignIns(t *testing.T) {
	t.Parallel()
	sessions, err := auth.New(auth.Config{ClientID: "c", ClientSecret: "s", PublicURL: "https://mergepace.example", GitHubURL: "https://github.com",
		APIURL: "https://api.github.com", HTTP: http.DefaultClient})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DocSignIns: []config.DocSignIn{
		{Source: "googledocs", AppID: "app-1", SecretEnv: "GOOGLE_SECRET"},
		{Source: "notion", AppID: "app-2", SecretEnv: "GOOGLE_SECRET"},
		{Source: "nosuch", AppID: "app-3", SecretEnv: "GOOGLE_SECRET"}}}
	env := func(name string) string { return map[string]string{"GOOGLE_SECRET": "fake-secret"}[name] }
	var log bytes.Buffer
	h := docSignIns(cfg, sessions, &sources.Default, env, slog.New(slog.NewTextHandler(&log, nil)))
	if h == nil || len(h.Apps) != 1 {
		t.Fatalf("apps %+v, want Google Docs alone", h)
	}
	app, ok := h.App("googledocs")
	if !ok || app.Flow.ClientID != "app-1" || app.Flow.RedirectURL != "https://mergepace.example/auth/docs/googledocs" ||
		!slices.Equal(app.Flow.Scopes, []string{"https://www.googleapis.com/auth/drive.file"}) {
		t.Errorf("app %+v", app.Flow)
	}
	if got, err := app.Flow.ClientSecret(t.Context()); err != nil || got != "fake-secret" {
		t.Errorf("secret %q %v", got, err)
	}
	if out := log.String(); !strings.Contains(out, "notion") || !strings.Contains(out, "nosuch") || strings.Contains(out, "fake-secret") {
		t.Errorf("log %q", out)
	}
	// No secret set, nothing listed, or no sign-in here: no button.
	if h := docSignIns(cfg, sessions, &sources.Default, func(string) string { return "" }, slog.Default()); h != nil {
		t.Errorf("without its secret: %+v", h)
	}
	if h := docSignIns(config.Config{}, sessions, &sources.Default, env, slog.Default()); h != nil {
		t.Errorf("nothing listed: %+v", h)
	}
	if h := docSignIns(cfg, nil, &sources.Default, env, slog.Default()); h != nil {
		t.Errorf("without sign-in: %+v", h)
	}
}

// The reference reader renews a connection's sign-in before each read: its
// opener goes through the keeper (which leaves a connection with no
// sign-in as it is).
func TestRenewDocSignInsWrapsTheReader(t *testing.T) {
	t.Parallel()
	sessions, err := auth.New(auth.Config{ClientID: "c", ClientSecret: "s", PublicURL: "https://mergepace.example", GitHubURL: "https://github.com",
		APIURL: "https://api.github.com", HTTP: http.DefaultClient})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DocSignIns: []config.DocSignIn{{Source: "googledocs", AppID: "app-1", SecretEnv: "S"}}}
	h := docSignIns(cfg, sessions, &sources.Default, func(string) string { return "x" }, slog.Default())
	sealer, err := secret.NewSealer("doc sign-in test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	rr := &referenceReader{conn: func() *store.DB { return nil }}
	opened := 0
	rr.docs = &docconnect.Reader{Open: func(context.Context, store.Connection) (map[string]string, error) {
		opened++
		return map[string]string{"service_account": "{}"}, nil
	}}
	renewDocSignIns(rr, h, sealer, slog.Default())
	got, err := rr.docs.Open(t.Context(), store.Connection{ID: "c-1", Integration: "googledocs"})
	if err != nil || opened != 1 || got["service_account"] != "{}" {
		t.Errorf("opened %d: %v %v", opened, got, err)
	}
	// Without sign-ins nothing is wrapped.
	before := rr.docs.Open
	renewDocSignIns(rr, nil, sealer, slog.Default())
	if _, err := before(t.Context(), store.Connection{}); err != nil || opened != 2 {
		t.Error("the opener changed")
	}
}
