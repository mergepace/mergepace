package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// The whole server, as it starts, hears what happens to the changes of a
// connected repository: a merge ends the tasks it finishes, whoever merged it,
// and each step is recorded once.
func TestWhatHappensOnAnotherHost(t *testing.T) {
	t.Parallel()
	const repo = "gitlab.com:acme/web"
	p := hostServer(t, freshDB(t))
	fake := codehosttest.NewFake("79")
	fake.AddRepo("70", "acme/web")
	repos := p.App.MoreSignIns.Repos
	repos.Hosts["gitlab.com"] = aloneThere{otherHost{fake, repos.Token("gitlab.com")}}
	for i := range p.App.MoreSignIns.Hooks.Hosts { // the job that looks at the webhooks must not call the real one
		p.App.MoreSignIns.Hooks.Hosts[i].Open = func(string) (hosthooks.Hooks, error) { return nil, errors.New("not here") }
	}
	secret := string(hostconnect.HookSecret(connectAcme(t, p), "70"))
	signedIn(t, p, 1, "ana", "79", "ana's")

	if _, _, err := p.App.Settings.Update(repo, func(st *settings.Settings) { st.Sources = &settings.Sources{Builtin: true} }); err != nil {
		t.Fatal(err)
	}
	var list *route.Builtin
	for _, s := range p.App.Router.TaskSources {
		if b, ok := s.(*route.Builtin); ok {
			list = b
		}
	}
	add := func(title string) string {
		t.Helper()
		got, err := list.Put(t.Context(), repo, "ana", route.TaskInput{Title: title, Paths: []string{title + "/**"}})
		if err != nil {
			t.Fatal(err)
		}
		return got.Ref
	}
	key, c, err := p.App.Tokens.MakeFor(agenttoken.Repo{Name: repo, Host: "gitlab.com", ID: "70"}, "ana", 1, false, time.Now())
	if err == nil {
		err = p.App.Issued.Add(c, time.Now())
	}
	if err != nil {
		t.Fatal(err)
	}
	claim := func(agent, task string) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"repo": repo, "agent": agent, "task": task, "paths": []string{agent + "/a.go"}})
		if code, text := p.do(t, http.MethodPost, "/api/v1/claim", map[string]string{"Authorization": "Bearer " + key}, b); code != http.StatusOK || !strings.Contains(text, "assigned") {
			t.Fatalf("claiming %s: %d %s", task, code, text)
		}
	}
	send := func(n int, action, task string, more map[string]any) {
		t.Helper()
		attrs := map[string]any{"iid": n, "action": action, "title": "Greet", "description": "Fixes " + task, "source_branch": task, "target_branch": "main",
			"source_project_id": 70, "target_project_id": 70, "updated_at": time.Now().UTC().Format("2006-01-02 15:04:05 MST"),
			"last_commit": map[string]any{"id": strings.Repeat("b", 40)}}
		for k, v := range more {
			attrs[k] = v
		}
		b, _ := json.Marshal(map[string]any{"object_kind": "merge_request", "project": map[string]any{"id": 70, "default_branch": "main"}, "object_attributes": attrs})
		if code, text := p.do(t, http.MethodPost, "/webhooks/host/gitlab.com", map[string]string{"X-Gitlab-Token": secret}, b); code != http.StatusNoContent {
			t.Fatalf("%s: %d %s", action, code, text)
		}
	}
	state := func(task string) (open, held bool) {
		t.Helper()
		tasks, err := list.Tasks(t.Context(), repo)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range tasks {
			open = open || x.Ref == task
		}
		leases, err := p.App.Router.Leases.ReadActive(repo, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range leases {
			held = held || l.Task == task
		}
		return open, held
	}

	mine, other, stopped := add("mine"), add("other"), add("stopped")
	claim("builder-1", mine)
	claim("builder-2", other)
	claim("builder-3", stopped)
	for range 2 { // sent again: nothing more happens
		send(5, "open", mine, nil)
		send(5, "update", mine, map[string]any{"oldrev": strings.Repeat("a", 40)})
		send(5, "merge", mine, map[string]any{"merge_commit_sha": strings.Repeat("c", 40)})
	}
	send(6, "merge", other, map[string]any{"source_project_id": 99})
	send(7, "close", stopped, nil)

	if open, held := state(mine); open || held {
		t.Errorf("a merged change's task: open %v, held %v", open, held)
	}
	if open, held := state(other); !open || !held {
		t.Errorf("a task a fork's change names: open %v, held %v", open, held)
	}
	if open, held := state(stopped); !open || !held {
		t.Errorf("a closed change's task: open %v, held %v", open, held)
	}
	leases, err := p.App.Router.Leases.ReadActive(repo, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range leases {
		b, _ := json.Marshal(map[string]any{"lease_id": l.ID})
		_, text := p.do(t, http.MethodPost, "/api/v1/renew", map[string]string{"Authorization": "Bearer " + key}, b)
		if stops := strings.Contains(text, "pr_closed"); stops != (l.Task == stopped) {
			t.Errorf("the agent on %s is told: %s", l.Task, text)
		}
	}

	count := map[string]int{}
	for _, e := range p.App.Events.KeptLonger(repo) {
		if e.PR == 5 {
			count[e.Kind]++
			if e.Kind == events.PRMerged && (!strings.HasPrefix(e.Detail, "agent ") || e.Task != mine) {
				t.Errorf("the merge is recorded as %+v", e)
			}
		}
	}
	for _, kind := range []string{events.PROpened, events.PRPushed, events.PRMerged, events.MergeRecorded} {
		if count[kind] != 1 {
			t.Errorf("%s is recorded %d times, want once", kind, count[kind])
		}
	}
}
