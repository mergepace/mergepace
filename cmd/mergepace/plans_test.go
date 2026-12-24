package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/web"
)

// registerFakePlans puts the fake plan provider in plans.Registry once for
// every test of this package (a repeated name would panic).
var registerFakePlans = sync.OnceFunc(func() { plans.Registry.Register(planstest.NewFake("whsec-test")) })

// The server file's plans.provider turns plans on (#91); the environment
// is used only when the file names none; a file naming no registered
// provider stops the server, and nothing named leaves plans off.
func TestPlansFrom(t *testing.T) {
	t.Parallel()
	registerFakePlans()
	keeper := &persister{}
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == EnvPlansProvider {
				return v
			}
			return ""
		}
	}
	quiet := slog.New(slog.DiscardHandler)
	cases := []struct {
		name     string
		file     string
		env      string
		want     string // the provider turned on; "" none
		wantErr  bool
		noKeeper bool
	}{
		{name: "nothing named", want: ""},
		{name: "server file", file: "fake", want: "fake"},
		{name: "file wins over the environment", file: "fake", env: "other", want: "fake"},
		{name: "environment only", env: "fake", want: "fake"},
		{name: "file names an unknown provider", file: "nobody", wantErr: true},
		{name: "environment names an unknown provider", env: "nobody", want: ""},
		{name: "no database", file: "fake", want: "", noKeeper: true},
	}
	for _, c := range cases {
		k := keeper
		if c.noKeeper {
			k = nil
		}
		got, err := plansFrom(config.Plans{Provider: c.file}, env(c.env), k, quiet)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err %v; want error %v", c.name, err, c.wantErr)
			continue
		}
		if err != nil && !strings.Contains(err.Error(), "plans.provider") {
			t.Errorf("%s: err %q doesn't say to fix plans.provider", c.name, err)
		}
		name := ""
		if got.Provider != nil {
			name = got.Provider.Name()
			if got.Store == nil {
				t.Errorf("%s: a provider without a store", c.name)
			}
		}
		if name != c.want {
			t.Errorf("%s: provider %q; want %q", c.name, name, c.want)
		}
	}
}

// A wrong name in the environment is said plainly in the log, naming where
// it came from.
func TestPlansFromWarnsOnUnknownEnv(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	_, err := plansFrom(config.Plans{}, func(string) string { return "nobody" }, &persister{}, slog.New(slog.NewTextHandler(&buf, nil)))
	if err != nil || !strings.Contains(buf.String(), EnvPlansProvider+" names no registered provider") {
		t.Fatalf("err %v, log %q", err, buf.String())
	}
}

// The database's plan store says where an account stands in its
// workspace's plan (#804), so Settings › Plan and Upgrade see whose plan
// is in use; with no database connected yet, it answers an error, never
// a plan of none.
func TestPlansDBStanding(t *testing.T) {
	t.Parallel()
	registerFakePlans()
	got, err := plansFrom(config.Plans{Provider: "fake"}, func(string) string { return "" }, &persister{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ps, ok := got.Store.(web.PlanStandings)
	if !ok {
		t.Fatal("the database's plan store doesn't say where an account stands in its workspace")
	}
	if _, err := ps.PlanStanding(context.Background(), "acme"); err == nil {
		t.Fatal("PlanStanding with no database: no error")
	}
}
