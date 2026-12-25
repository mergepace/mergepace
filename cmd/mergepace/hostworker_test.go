package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/launcher"
)

// roles is a host that can be told not to say who may do what.
type roles struct {
	aloneThere
	down *atomic.Bool
}

func (r roles) AccountRole(ctx context.Context, repo, account string) (codehost.Role, error) {
	if r.down.Load() {
		return codehost.RoleNone, errors.New("away")
	}
	return r.aloneThere.AccountRole(ctx, repo, account)
}

// A computer's key starts runs on a connected repository of a server with a
// GitHub App: its maker's access there decides, and GitHub is asked nothing.
func TestAComputersRunsOnAnotherHost(t *testing.T) {
	t.Parallel()
	const repo = "gitlab.com:acme/web"
	var asked atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "acme") {
			asked.Add(1)
		}
		http.NotFound(w, r)
	}))
	key, err := restartKey()
	if err != nil {
		t.Fatal(err)
	}
	p := hostServer(t, freshDB(t), func(in *serverInputs) {
		in.App = ghapp.New(99, key, gh.URL)
		in.App.HTTP = githubtest.HTTP(gh)
	})
	fake := codehosttest.NewFake("77", "79", "80")
	fake.AddRepo("70", "acme/web")
	repos, down := p.App.MoreSignIns.Repos, &atomic.Bool{}
	repos.Hosts["gitlab.com"] = roles{aloneThere{otherHost{fake, repos.Token("gitlab.com")}}, down}
	connectAcme(t, p)
	signedIn(t, p, 1, "ana", "79", "ana's") // can write there
	signedIn(t, p, 2, "ben", "80", "ben's") // can too
	signedIn(t, p, 77, "cleo", "", "")      // has the number here of someone who can write there

	worker := func(role, login string, id int64) (string, agenttoken.Claims) {
		t.Helper()
		key, c, err := p.App.Tokens.MakeWorkerFor([]agenttoken.Repo{{Name: repo, Host: "gitlab.com", ID: "70"}}, role, login, id, time.Now())
		if err == nil {
			err = p.App.Issued.Add(c, time.Now())
		}
		if err != nil {
			t.Fatal(err)
		}
		return key, c
	}
	ask := func(name, method, path, key string, body any, want int) map[string]any {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		code, text := p.do(t, method, path, map[string]string{"Authorization": "Bearer " + key}, b)
		if code != want || strings.Contains(text, "GitHub") {
			t.Errorf("%s: %d %s, want %d and no GitHub", name, code, text, want)
		}
		out := map[string]any{}
		_ = json.Unmarshal([]byte(text), &out)
		return out
	}
	of := map[string]string{"repo": repo}

	builder, _ := worker(agenttoken.RoleBuilder, "ana", 1)
	if got := ask("where the code is", http.MethodPost, "/api/v1/work/git", builder, of, http.StatusOK); got["url"] != "https://gitlab.com/acme/web.git" || got["token"] != nil {
		t.Errorf("git access: %v", got)
	}
	run := fmt.Sprint(ask("a run", http.MethodPost, "/api/v1/work/start-key", builder, of, http.StatusOK)["token"])
	claim := map[string]any{"repo": repo, "agent": "builder-1", "task": "mp-5", "paths": []string{"a.go"}}
	if got := ask("its task", http.MethodPost, "/api/v1/claim", run, claim, http.StatusOK); got["status"] != "assigned" {
		t.Errorf("its task: %v", got)
	}

	// A start that Mergepace made, handed to a computer.
	startInfo := func(name, login string, id int64, start string, want int) {
		t.Helper()
		key, c := worker(agenttoken.RoleReviewer, login, id)
		st := launcher.Start{ID: start, Repo: repo, Role: launcher.Role(agenttoken.RoleReviewer), PR: 5, At: time.Now(), Result: launcher.ResultPending, Reason: "a review"}
		db := p.Persister.conn.Load()
		if err := db.AddStart(t.Context(), st); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.OfferStart(t.Context(), repo, start, "standard", time.Now()); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if ok, err := db.AnswerStart(t.Context(), repo, start, c.Nonce, time.Now()); !ok || err != nil {
			t.Fatal(ok, err)
		}
		ask(name, http.MethodGet, "/api/v1/starts/"+start+"?repo="+repo, key, nil, want)
	}
	startInfo("a start's text", "ana", 1, "s-00000000a1", http.StatusOK)
	startInfo("a start's text for someone with no access there", "cleo", 77, "s-00000000a2", http.StatusForbidden)

	stranger, _ := worker(agenttoken.RoleBuilder, "cleo", 77)
	down.Store(true)
	unread, _ := worker(agenttoken.RoleBuilder, "ben", 2)
	for _, path := range []string{"/api/v1/work/git", "/api/v1/work/start-key"} {
		ask("someone with no access there, "+path, http.MethodPost, path, stranger, of, http.StatusForbidden)
		ask("access that can't be read, "+path, http.MethodPost, path, unread, of, http.StatusServiceUnavailable)
	}
	startInfo("a start's text while access can't be read", "ben", 2, "s-00000000a3", http.StatusServiceUnavailable)
	if n := asked.Load(); n != 0 {
		t.Errorf("GitHub was asked %d times about the repository", n)
	}
}
