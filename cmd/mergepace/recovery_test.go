package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// The server's model is on only when the host set a known adapter, a model
// and a key; part of it logs what to fix, never the key.
func TestRecoveryFromEnv(t *testing.T) {
	t.Parallel()
	keeper := &persister{}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for name, tc := range map[string]struct {
		env  map[string]string
		on   bool
		says string
		per  int
	}{
		"nothing set": {env: map[string]string{}},
		"anthropic":   {env: map[string]string{EnvRecoveryModelKind: "anthropic", EnvRecoveryModelName: "m", EnvRecoveryModelKey: "sk-secret-value", EnvRecoveryModelPerMonth: "300"}, on: true, per: 300},
		"no monthly number": {env: map[string]string{EnvRecoveryModelKind: "anthropic", EnvRecoveryModelName: "m", EnvRecoveryModelKey: "sk-secret-value"}, on: true,
			says: EnvRecoveryModelPerMonth},
		"openai needs only a model and a key": {env: map[string]string{EnvRecoveryModelKind: "openai", EnvRecoveryModelName: "m", EnvRecoveryModelKey: "sk-secret-value", EnvRecoveryModelPerMonth: "300"}, on: true, per: 300},
		"groq needs only a model and a key":   {env: map[string]string{EnvRecoveryModelKind: "groq", EnvRecoveryModelName: "m", EnvRecoveryModelKey: "sk-secret-value", EnvRecoveryModelPerMonth: "300"}, on: true, per: 300},
		"compatible needs an address": {env: map[string]string{EnvRecoveryModelKind: "openai_compatible", EnvRecoveryModelName: "m", EnvRecoveryModelKey: "sk-secret-value"},
			says: "no address"},
		"unknown kind": {env: map[string]string{EnvRecoveryModelKind: "magic", EnvRecoveryModelName: "m", EnvRecoveryModelKey: "sk-secret-value"}, says: EnvRecoveryModelKind},
		"no key":       {env: map[string]string{EnvRecoveryModelKind: "anthropic", EnvRecoveryModelName: "m"}, says: "no key"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			r := recoveryFrom(env(tc.env), keeper, slog.New(slog.NewTextHandler(&logs, nil)))
			if r.Store == nil {
				t.Fatal("no store")
			}
			if r.Cases == nil || r.Cases.Store == nil {
				t.Fatal("stuck work opens no operator cases")
			}
			if (r.Hosted != nil) != tc.on {
				t.Fatalf("hosted model on = %v, want %v", r.Hosted != nil, tc.on)
			}
			if tc.on && r.Hosted.(*askwho.ServerModel).Name("") != "the hosted model" {
				t.Fatal("name")
			}
			if tc.on && r.Hosted.(*askwho.ServerModel).ChecksAMonth() != tc.per {
				t.Fatalf("checks a month %d, want %d", r.Hosted.(*askwho.ServerModel).ChecksAMonth(), tc.per)
			}
			if tc.says != "" && !strings.Contains(logs.String(), tc.says) {
				t.Fatalf("log %q lacks %q", logs.String(), tc.says)
			}
			if strings.Contains(logs.String(), "sk-secret-value") {
				t.Fatal("the key was logged")
			}
		})
	}
}

// With the database and the sealing key, recovery asks organizations' own
// model keys for this server (#264); without either, none is offered.
func TestUseRecoveryAsksOwnModelKeys(t *testing.T) {
	t.Parallel()
	none := func(string) string { return "" }
	sealer, err := secret.NewSealer("use recovery test: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	app := &web.Server{Log: slog.New(slog.DiscardHandler)}
	app.Launch.Sealer = sealer
	useRecovery(app, none, &persister{}, app.Log)
	if m, ok := app.Recovery.Models.(*askwho.OwnKeys); !ok || !m.SameHost(app.OwnModelKeys()) || app.Recovery.Store == nil {
		t.Fatalf("recovery %+v: want this server's organizations' own model keys", app.Recovery)
	}
	if app.Recovery.Models.Name("c-1") != "your model key" {
		t.Fatalf("name %q", app.Recovery.Models.Name("c-1"))
	}
	for name, app := range map[string]*web.Server{"no database": {}, "no sealing key": {}} {
		app.Log = slog.New(slog.DiscardHandler)
		keeper := &persister{}
		if name == "no database" {
			app.Launch.Sealer, keeper = sealer, nil
		}
		useRecovery(app, none, keeper, app.Log)
		if app.Recovery.Models != nil {
			t.Fatalf("%s: own model keys offered", name)
		}
	}
}

// Before the database connects, stuck work's cases aren't saved, and say
// so; without one at all, there are none (#735).
func TestStuckCasesNeedTheDatabase(t *testing.T) {
	t.Parallel()
	f := stuckCases(func() *store.DB { return nil }, slog.New(slog.DiscardHandler))
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	items := []recovery.Item{{Kind: "no_reviewer", Ref: "PR #4", Since: now.Add(-5 * time.Hour)}}
	if _, err := f.Note(context.Background(), "acme/app", items, time.Hour, now); !errors.Is(err, errRecoveryNoDatabase) {
		t.Fatalf("err %v, want errRecoveryNoDatabase", err)
	}
	if r := recoveryFrom(func(string) string { return "" }, nil, slog.New(slog.DiscardHandler)); r.Cases != nil {
		t.Fatal("cases without a database")
	}
}
