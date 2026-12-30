package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/web"
)

// aloneThere is otherHost where only ana can write.
type aloneThere struct{ otherHost }

func (aloneThere) Writers(context.Context, string) ([]string, error) { return []string{"ana"}, nil }

// createdThen is aloneThere that says when its repositories were created.
type createdThen struct {
	aloneThere
	at time.Time
}

func (h createdThen) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	r, err := h.aloneThere.Repo(ctx, path)
	r.Created = h.at
	return r, err
}

// The whole server decides whether a change of a connected repository may
// merge, from the repository's own host: GitHub here knows no repository.
func TestAMergeDecisionOnAnotherHost(t *testing.T) {
	t.Parallel()
	const repo = "gitlab.com:acme/web"
	p := hostServer(t, freshDB(t))
	fake := codehosttest.NewFake("77", "79")
	fake.AddRepo("70", "acme/web")
	head := func(c string) string { return strings.Repeat(c, 40) }
	for n, sha := range map[int]string{5: head("b"), 6: head("c")} {
		fake.Put("70", codehost.Change{Number: n, HeadSHA: sha, Head: "feat", Base: "main", State: codehost.ChangeOpen, AuthorLogin: "ana", AuthorID: "77"},
			codehost.Files{Paths: []string{"main.go"}})
	}
	fake.AddRun("70", codehost.Run{SHA: head("b"), Status: codehost.RunFinished, Result: codehost.RunPassed})
	fake.AddRun("70", codehost.Run{SHA: head("c"), Status: codehost.RunFinished, Result: codehost.RunFailed})
	repos := p.App.MoreSignIns.Repos
	repos.Hosts["gitlab.com"] = aloneThere{otherHost{fake, repos.Token("gitlab.com")}}
	connectAcme(t, p)
	p.App.UseLevels(func(context.Context) bool { return true }, func() web.LevelsStore { return p.Persister.conn.Load() })
	signedIn(t, p, 1, "ana", "79", "ana's") // can write there
	signedIn(t, p, 77, "cleo", "", "")      // has the number here of someone who can write there

	call := func(path, key string, body map[string]any) (int, map[string]any) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "https://mergepace.example"+path, bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		p.Handler.ServeHTTP(w, r)
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	keyOf := func(login string, id int64) string {
		key, c, err := p.App.Tokens.MakeFor(agenttoken.Repo{Name: repo, Host: "gitlab.com", ID: "70"}, login, id, false, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := p.App.Issued.Add(c, time.Now()); err != nil {
			t.Fatal(err)
		}
		return key
	}
	ana := keyOf("ana", 1)
	cleo := keyOf("cleo", 77)
	ask := func(name string, pr, wantCode int, want string) map[string]any {
		t.Helper()
		code, ans := call("/api/v1/can-merge", ana, map[string]any{"repo": repo, "pr": pr})
		if text := fmt.Sprint(ans["needs"], ans["error"]); code != wantCode || !strings.Contains(text, want) {
			t.Errorf("%s: %d %s; want %d, %q", name, code, text, wantCode, want)
		}
		return ans
	}
	approve := func(who, key, sha string, want int) {
		t.Helper()
		if code, ans := call("/api/v1/approve", key, map[string]any{"repo": repo, "pr": 5, "agent": "reviewer-1", "head": sha}); code != want {
			t.Errorf("%s approves: %d %v, want %d", who, code, ans["error"], want)
		}
	}

	if ans := ask("its tests pass", 5, http.StatusOK, "Waiting for a review of this commit"); ans["allowed"] != false || ans["ci"] != "passing" || ans["head"] != head("b") {
		t.Errorf("before a review: %v", ans)
	}
	ask("its tests fail", 6, http.StatusOK, "Its tests fail")
	ask("one that isn't there", 99, http.StatusNotFound, "No pull request with that number")
	approve("someone with no access there", cleo, head("b"), http.StatusForbidden)
	approve("a reviewer of an older commit", ana, head("a"), http.StatusConflict)
	approve("a reviewer", ana, head("b"), http.StatusOK)
	ans := ask("reviewed", 5, http.StatusOK, "")
	if with := fmt.Sprint(ans["merge_with"]); ans["allowed"] != true || !strings.Contains(with, head("b")) || strings.Contains(with, "gh ") {
		t.Errorf("after a review: %v", ans)
	}

	repos.Hosts["gitlab.com"] = down{aloneThere{otherHost{fake, repos.Token("gitlab.com")}}}
	ask("the host is down", 5, http.StatusBadGateway, "from its code host")
}

// down is a host that answers nothing about a change.
type down struct{ aloneThere }

func (down) ChangeDetail(context.Context, string, int) (codehost.ChangeDetail, error) {
	return codehost.ChangeDetail{}, errors.New("away")
}

// The whole server, as it starts, checks a change of a connected repository when
// an event of it arrives, says on its commit what it decided, and merges the
// agents' work once a reviewer approved it, all on the repository's own host.
func TestMergingOnAnotherHost(t *testing.T) {
	t.Parallel()
	const repo = "gitlab.com:acme/web"
	clock := &fakeClock{t: time.Now().UTC()}
	asked := make(chan string, 1000)
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "acme") {
			asked <- r.URL.Path
		}
		if r.URL.Path == "/app" {
			_, _ = w.Write([]byte(`{"slug":"mp"}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	key, err := restartKey()
	if err != nil {
		t.Fatal(err)
	}
	p := hostServer(t, freshDB(t), func(in *serverInputs) {
		in.App = ghapp.New(99, key, gh.URL)
		in.App.HTTP, in.App.Now, in.Now = githubtest.HTTP(gh), clock.Now, clock.Now
		in.GH = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh), Now: clock.Now}
		env := in.Getenv
		in.Getenv = func(k string) string {
			if k == tickSecretEnv {
				return reqsTick
			}
			return env(k)
		}
	})
	head := strings.Repeat("b", 40)
	fake := codehosttest.NewFake("79", "81")
	fake.AddRepo("70", "acme/web")
	fake.AddRun("70", codehost.Run{Branch: "main", SHA: strings.Repeat("a", 40), Status: codehost.RunFinished, Result: codehost.RunPassed, Created: clock.Now()})
	repos := p.App.MoreSignIns.Repos
	repos.Hosts["gitlab.com"] = createdThen{aloneThere{otherHost{fake, repos.Token("gitlab.com")}}, clock.Now().Add(-24 * time.Hour)}
	for i := range p.App.MoreSignIns.Hooks.Hosts { // the job that looks at the webhooks must not call the real one
		p.App.MoreSignIns.Hooks.Hosts[i].Open = func(string) (hosthooks.Hooks, error) { return nil, errors.New("not here") }
	}
	secret := string(hostconnect.HookSecret(connectAcme(t, p), "70"))
	signedIn(t, p, 1, "ana", "79", "ana's")
	signedIn(t, p, 2, "ben", "81", "ben's")
	go p.App.StartChecks(t.Context()) // in this mode it only says the queue is on
	p.App.WaitChecksLoop(t.Context())

	post := func(path string, header map[string]string, body any) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if code, text := p.do(t, http.MethodPost, path, header, b); code != http.StatusOK && code != http.StatusNoContent {
			t.Fatalf("%s: %d %s", path, code, text)
		}
	}
	as := func(login string, id int64) map[string]string {
		key, c, err := p.App.Tokens.MakeFor(agenttoken.Repo{Name: repo, Host: "gitlab.com", ID: "70"}, login, id, false, clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := p.App.Issued.Add(c, clock.Now()); err != nil {
			t.Fatal(err)
		}
		return map[string]string{"Authorization": "Bearer " + key}
	}
	now := func(n int) (codehost.Change, codehost.Check) {
		t.Helper()
		d, err := fake.ChangeDetail(t.Context(), "70", n)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := fake.Checks("70", d.HeadSHA)
		return d.Change, c
	}
	event := func(n int) {
		t.Helper()
		post("/webhooks/host/gitlab.com", map[string]string{"X-Gitlab-Token": secret},
			map[string]any{"object_kind": "merge_request", "project": map[string]any{"id": 70}, "object_attributes": map[string]any{"iid": n}})
	}

	builder, reviewer := as("ana", 1), as("ben", 2)
	for _, n := range []int{5, 6} {
		post("/api/v1/claim", builder, map[string]any{"repo": repo, "agent": fmt.Sprint("builder-", n), "task": fmt.Sprint("mp-", n), "paths": []string{fmt.Sprint("dir", n, "/a.go")}})
	}
	for n, by := range map[int]string{5: "79", 6: "81"} { // ana's, and someone else's
		fake.Put("70", codehost.Change{Number: n, HeadSHA: head[n:] + strings.Repeat("c", n), Head: fmt.Sprint("mp-", n), Base: "main", State: codehost.ChangeOpen, AuthorLogin: "ana", AuthorID: by},
			codehost.Files{Paths: []string{fmt.Sprint("dir", n, "/a.go")}})
		fake.AddRun("70", codehost.Run{SHA: head[n:] + strings.Repeat("c", n), Status: codehost.RunFinished, Result: codehost.RunPassed})
	}
	event(5)
	ticksUntil(t, p, clock, "its check says it waits", func() bool { _, c := now(5); return c.Title != "" && c.State != codehost.CheckPass })
	if _, c := now(6); c.Title != "" {
		t.Errorf("an event about another change checked #6 too: %+v", c)
	}
	for _, n := range []int{5, 6} {
		c, _ := now(n)
		post("/api/v1/approve", reviewer, map[string]any{"repo": repo, "agent": "reviewer-1", "pr": n, "head": c.HeadSHA})
	}
	ticksUntil(t, p, clock, "the agents' work is merged", func() bool { c, _ := now(5); return c.State == codehost.ChangeMerged })
	if _, c := now(5); c.State != codehost.CheckPass {
		t.Errorf("it merged with the check %+v", c)
	}
	// Someone else opened #6 than the person whose agent claimed its task.
	ticksUntil(t, p, clock, "the other's check passes", func() bool { _, c := now(6); return c.State == codehost.CheckPass })
	clock.Advance(time.Minute)
	p.tick(t)
	if c, _ := now(6); c.State != codehost.ChangeOpen {
		t.Error("a change that isn't the agents' work was merged")
	}
	// Mergepace's own undo of a merge names no task, and merges too (#1616).
	p.App.Events.Add(events.Event{At: clock.Now(), Repo: repo, Kind: events.MergeUndone, PR: 5, Detail: "6"})
	event(6)
	ticksUntil(t, p, clock, "the undo Mergepace opened is merged", func() bool { c, _ := now(6); return c.State == codehost.ChangeMerged })
	close(asked)
	for path := range asked {
		t.Errorf("GitHub was asked for %s", path)
	}
}
