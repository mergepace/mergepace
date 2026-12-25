package web

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/plannertask"
	"github.com/mergepace/mergepace/internal/route"
)

// needsPersonFacts asks the router where handing the task out would hold
// it (#964): with planner tasks kept, a pull request that changes agent
// rules or CI needs a person when the tasks can't be read, whatever the
// ideas setting says. A person's pull request never does, and without a
// router only ideas at decide holds one (fail closed: no allow can be
// read).
func TestNeedsPersonFactsPlannerUnread(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	t.Cleanup(gh.Close)
	leases, _ := lease.Open("")
	ask := config.Default()
	ask.Ideas = config.IdeasAsk
	s := &Server{Router: &route.Router{Src: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, Leases: leases,
		Config: ask, Now: time.Now, PlannerTasks: plannertask.NewMemStore()}}
	agent := mergerule.Facts{ByAgent: true, Task: "#54", Files: []string{"internal/sim/sim.go", "AGENTS.md"}}
	needs, files, noTask := s.needsPersonFacts(ctx, "acme/app", ask, agent)
	if !needs || noTask || !slices.Equal(files, []string{"AGENTS.md"}) {
		t.Errorf("ideas ask, tasks unread: %v %v %v, want a person for AGENTS.md", needs, files, noTask)
	}
	person := agent
	person.ByAgent = false
	if needs, _, _ := s.needsPersonFacts(ctx, "acme/app", ask, person); needs {
		t.Error("a person's pull request needs a person")
	}
	// No planner tasks kept: at ask nothing can count as a planner's.
	s.Router.PlannerTasks = nil
	if needs, _, _ := s.needsPersonFacts(ctx, "acme/app", ask, agent); needs {
		t.Error("ideas ask, no planner tasks: needs a person")
	}

	decide := config.Default()
	decide.Ideas = config.IdeasDecide
	bare := &Server{}
	if needs, _, noTask := bare.needsPersonFacts(ctx, "acme/app", decide, mergerule.Facts{ByAgent: true, Files: []string{".mergepace.yml"}}); !needs || !noTask {
		t.Errorf("no router, decide, no task: %v %v, want a person", needs, noTask)
	}
	if needs, _, _ := bare.needsPersonFacts(ctx, "acme/app", ask, agent); needs {
		t.Error("no router, ideas ask: needs a person")
	}
}
