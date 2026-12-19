package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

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
	}{
		"nothing set": {env: map[string]string{}},
		"anthropic":   {env: map[string]string{EnvRecoveryModelKind: "anthropic", EnvRecoveryModelName: "m", EnvRecoveryModelKey: "sk-secret-value"}, on: true},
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
			if (r.Hosted != nil) != tc.on {
				t.Fatalf("hosted model on = %v, want %v", r.Hosted != nil, tc.on)
			}
			if tc.on && r.Hosted.(*web.ServerModel).Name("") != "the hosted model" {
				t.Fatal("name")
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

// The hosted model's use is counted only with both prices set as whole
// cents; a bad value is said plainly and nothing is counted.
func TestRecoveryModelPrices(t *testing.T) {
	t.Parallel()
	base := map[string]string{EnvRecoveryModelKind: "anthropic", EnvRecoveryModelName: "m", EnvRecoveryModelKey: "sk-secret-value"}
	with := func(in, out string) map[string]string {
		m := map[string]string{EnvRecoveryModelCentsIn: in, EnvRecoveryModelCentsOut: out}
		for k, v := range base {
			m[k] = v
		}
		return m
	}
	for name, tc := range map[string]struct {
		env     map[string]string
		metered bool
		says    string
	}{
		"unset":  {env: base},
		"both":   {env: with("300", "1500"), metered: true},
		"broken": {env: with("3.5", "1500"), says: EnvRecoveryModelCentsIn},
	} {
		var logs bytes.Buffer
		r := recoveryFrom(func(k string) string { return tc.env[k] }, &persister{}, slog.New(slog.NewTextHandler(&logs, nil)))
		m := r.Hosted.(*web.ServerModel)
		if got := m.Spend != nil && m.InPerMTok == 300; got != tc.metered {
			t.Errorf("%s: metered %v, want %v", name, got, tc.metered)
		}
		if tc.says != "" && !strings.Contains(logs.String(), tc.says) {
			t.Errorf("%s: log %q lacks %q", name, logs.String(), tc.says)
		}
		if strings.Contains(logs.String(), "sk-secret-value") {
			t.Errorf("%s: the key was logged", name)
		}
	}
}
