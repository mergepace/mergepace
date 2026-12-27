package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// knownPullsApp builds an app whose fake host lists one pull request from
// the repository and, when withFork, one from a fork. It returns the app
// and a count of the host reads.
func knownPullsApp(t *testing.T, withFork bool) (*Server, *atomic.Int64) {
	t.Helper()
	var reads atomic.Int64
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		switch p := r.URL.Path; {
		case p == "/repos/acme/app":
			io.WriteString(w, `{"default_branch":"main"}`)
		case p == "/repos/acme/app/pulls":
			list := `{"number":2,"user":{"login":"bot"},"head":{"ref":"claude/x","sha":"abc","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}`
			if withFork {
				list += `,{"number":3,"user":{"login":"eve"},"head":{"ref":"patch","sha":"def","repo":{"full_name":"eve/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}`
			}
			io.WriteString(w, "["+list+"]")
		case strings.HasSuffix(p, "/files"):
			io.WriteString(w, `[{"filename":"a.go"}]`)
		default:
			io.WriteString(w, `[]`)
		}
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: gh.Client()}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	now := time.Now()
	app.Now = func() time.Time { return now }
	if _, err := app.Router.OpenPulls(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	q := app.queue()
	q.mu.Lock()
	for _, n := range []int{2, 3} {
		q.answers.put("acme/app", n, keptAnswer{ans: mergeAnswer{Repo: "acme/app", PR: n, Head: "abc", Checked: now, CI: "passing"}, at: now})
	}
	q.mu.Unlock()
	return app, &reads
}

// With a pull request from a fork open, the known list would leave it out,
// so the Setup checker must read the host instead (its conflict counts).
func TestKnownPullsIncompleteWithFork(t *testing.T) {
	t.Parallel()
	app, _ := knownPullsApp(t, true)
	if got, ok := app.KnownPulls("acme/app"); ok {
		t.Fatalf("known %+v with a fork pull request open", got)
	}
}

// Without forks, fresh answers are used and nothing more is read.
func TestKnownPullsNoForksNoReads(t *testing.T) {
	t.Parallel()
	app, reads := knownPullsApp(t, false)
	before := reads.Load()
	got, ok := app.KnownPulls("acme/app")
	if !ok || len(got) != 1 || got[0].Number != 2 {
		t.Fatalf("known %+v %v, want pull request 2 only", got, ok)
	}
	if n := reads.Load(); n != before {
		t.Errorf("KnownPulls made %d host reads", n-before)
	}
}
