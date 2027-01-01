package label

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
)

// fakeHost is a task queue and code host in memory: tasks are handed out
// once each (a claim), labels are recorded.
type fakeHost struct {
	mu        sync.Mutex
	free      []Assigned
	claimed   map[string]string // lease -> agent
	labelled  map[int]string    // issue -> label
	assignErr error
	labelErr  error
	agents    []string
	released  []string
}

func (h *fakeHost) Assign(_ context.Context, _, agent string) (Assigned, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agents = append(h.agents, agent)
	if h.assignErr != nil {
		return Assigned{}, false, h.assignErr
	}
	if len(h.free) == 0 {
		return Assigned{}, false, nil
	}
	a := h.free[0]
	h.free = h.free[1:]
	if h.claimed == nil {
		h.claimed = map[string]string{}
	}
	h.claimed[a.LeaseID] = agent
	return a, true, nil
}

func (h *fakeHost) Release(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.released = append(h.released, id)
	delete(h.claimed, id)
}

func (h *fakeHost) AddLabel(_ context.Context, _ string, issue int, label string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.labelErr != nil {
		return h.labelErr
	}
	if h.labelled == nil {
		h.labelled = map[int]string{}
	}
	h.labelled[issue] = label
	return nil
}

// botLabel is the label the agent in these tests starts on.
const botLabel = "for-bots"

func botLauncher() launcher.Launcher {
	return launcher.Launcher{ID: "l-0a1b2c3d4e5f", Repo: "acme/app", Kind: Name, Role: launcher.RoleBuilder, URL: botLabel}
}

func req(role launcher.Role) launcher.Request {
	return launcher.Request{Repo: "acme/app", Role: role, StartID: "s-7f3c01a9b2"}
}

func twoTasks() *fakeHost {
	return &fakeHost{free: []Assigned{{Ref: "#11", Issue: 11, LeaseID: "a"}, {Ref: "#12", Issue: 12, LeaseID: "b"}}}
}

// A start claims the task for the agent named by the label and labels
// that issue; a second start gets the next task, never the labelled one.
func TestStartLabelsTheClaimedTask(t *testing.T) {
	t.Parallel()
	h := twoTasks()
	k := &Kind{Host: h}
	for i, want := range []int{11, 12} {
		out, err := k.Start(context.Background(), botLauncher(), "", req(launcher.RoleBuilder))
		if err != nil || out.Result != launcher.ResultSent || out.Broken != "" {
			t.Fatalf("start %d: %+v, %v", i, out, err)
		}
		if h.labelled[want] != botLabel || len(h.labelled) != i+1 {
			t.Fatalf("start %d: labelled %v, want issue %d", i, h.labelled, want)
		}
	}
	if h.claimed["a"] != botLabel || h.claimed["b"] != botLabel {
		t.Fatalf("claims = %v, want both held by for-bots", h.claimed)
	}
	// Nothing is left: no label, a plain reason, no claim.
	out, err := k.Start(context.Background(), botLauncher(), "", req(launcher.RoleBuilder))
	if err == nil || out.Result != launcher.ResultFailed || out.Broken != "" || !strings.Contains(out.Detail, "no free task") || len(h.labelled) != 2 {
		t.Fatalf("no free task: %+v, %v, labelled %v", out, err, h.labelled)
	}
}

// A refused write (no Issues: write) breaks the launcher with the words
// the design gives, and gives the claim back so the task isn't held.
func TestStartLabelRefusedBreaksLauncher(t *testing.T) {
	t.Parallel()
	h := twoTasks()
	h.labelErr = ErrNoAccess
	out, err := (&Kind{Host: h}).Start(context.Background(), botLauncher(), "", req(launcher.RoleBuilder))
	const want = "Mergepace can't manage labels here yet: turn on Issues: write (Setup, Optional)."
	if err == nil || out.Result != launcher.ResultFailed || out.Broken != want || out.Detail != want {
		t.Fatalf("got %+v, %v", out, err)
	}
	if len(h.released) != 1 || h.released[0] != "a" || len(h.claimed) != 0 {
		t.Fatalf("released %v, claimed %v: the claim must be given back", h.released, h.claimed)
	}
}

// Other failures don't break the launcher and keep the host's words out.
func TestStartOtherFailuresAreNotBroken(t *testing.T) {
	t.Parallel()
	h := twoTasks()
	h.labelErr = errors.New("boom: secret-token-in-the-answer")
	k := &Kind{Host: h}
	out, err := k.Start(context.Background(), botLauncher(), "", req(launcher.RoleBuilder))
	if err == nil || out.Result != launcher.ResultFailed || out.Broken != "" || strings.Contains(out.Detail+err.Error(), "secret-token") {
		t.Fatalf("label failure: %+v, %v", out, err)
	}
	h2 := twoTasks()
	h2.assignErr = errors.New("boom: secret-token-in-the-answer")
	out, err = (&Kind{Host: h2}).Start(context.Background(), botLauncher(), "", req(launcher.RoleBuilder))
	if err == nil || out.Result != launcher.ResultFailed || out.Broken != "" || strings.Contains(out.Detail+err.Error(), "secret-token") {
		t.Fatalf("pick failure: %+v, %v", out, err)
	}
	// A cancelled start may have labelled: pending, and the claim stays.
	h3 := twoTasks()
	ctx, cancel := context.WithCancel(context.Background())
	h3.labelErr = context.Canceled
	cancel()
	out, err = (&Kind{Host: h3}).Start(ctx, botLauncher(), "", req(launcher.RoleBuilder))
	if err == nil || out.Result != launcher.ResultPending || len(h3.released) != 0 {
		t.Fatalf("cancelled: %+v, %v, released %v", out, err, h3.released)
	}
}

// Never a reviewer, and nothing without a host or with a bad label or
// another repository.
func TestStartRefusals(t *testing.T) {
	t.Parallel()
	h := twoTasks()
	k := &Kind{Host: h}
	bad := botLauncher()
	bad.URL = "a,b"
	other := req(launcher.RoleBuilder)
	other.Repo = "acme/other"
	for name, c := range map[string]struct {
		k *Kind
		l launcher.Launcher
		r launcher.Request
	}{
		"reviewer":   {k, botLauncher(), req(launcher.RoleReviewer)},
		"planner":    {k, botLauncher(), req(launcher.RolePlanner)},
		"no host":    {&Kind{}, botLauncher(), req(launcher.RoleBuilder)},
		"bad label":  {k, bad, req(launcher.RoleBuilder)},
		"other repo": {k, botLauncher(), other},
	} {
		out, err := c.k.Start(context.Background(), c.l, "", c.r)
		if err == nil || out.Result != launcher.ResultFailed || out.Broken != "" {
			t.Errorf("%s: %+v, %v", name, out, err)
		}
	}
	if len(h.agents) != 0 || len(h.labelled) != 0 {
		t.Fatalf("a refused start picked or labelled: agents %v, labelled %v", h.agents, h.labelled)
	}
}

// The agent's name is the label, whatever its letter case.
func TestAgentName(t *testing.T) {
	t.Parallel()
	h := twoTasks()
	l := botLauncher()
	l.URL = "For-Bots"
	if _, err := (&Kind{Host: h}).Start(context.Background(), l, "", req(launcher.RoleBuilder)); err != nil {
		t.Fatal(err)
	}
	if h.agents[0] != botLabel || h.labelled[11] != "For-Bots" {
		t.Fatalf("agent %v, labelled %v: claim as for-bots, label as typed", h.agents, h.labelled)
	}
}

// The kind needs no secret and no address, and checks the label.
func TestKindShape(t *testing.T) {
	t.Parallel()
	k := &Kind{}
	if k.PastedSecret() || k.HourlyLimit() != 0 || k.Name() != "issue_label" {
		t.Fatalf("kind: pasted %v, limit %d, name %q", k.PastedSecret(), k.HourlyLimit(), k.Name())
	}
	for label, ok := range map[string]bool{botLabel: true, "my agent": true, "": false, " x": false, "a,b": false, strings.Repeat("x", 51): false, "x\ny": false} {
		if got := k.CheckLabel(label) == nil; got != ok {
			t.Errorf("CheckLabel(%q) ok = %v, want %v", label, got, ok)
		}
	}
	if sp := k.Spec(); sp.Name != Name || len(sp.Options) != 1 || len(sp.Secrets) != 0 {
		t.Fatalf("spec: %+v", sp)
	}
	l := botLauncher()
	l.Secret = "made-and-never-used"
	if err := l.Validate(); err != nil {
		t.Fatalf("a label launcher is valid with its label in URL: %v", err)
	}
	l.URL = ""
	if err := l.Validate(); err == nil {
		t.Fatal("a launcher without a label passed")
	}
}

// accessHost is a fakeHost that says whether Mergepace may add labels.
type accessHost struct {
	fakeHost
	can bool
	err error
}

func (h *accessHost) CanLabel(context.Context, string) (bool, error) { return h.can, h.err }

// A launcher is added only where Mergepace may add labels: without a Host
// (fail closed), refused access and access that can't be read each say
// what to do; a Host that can't tell lets it be added. Nothing is claimed.
func TestCheckAdd(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		host Host
		want string
	}{
		"no host":      {nil, NoHost},
		"allowed":      {&accessHost{can: true}, ""},
		"refused":      {&accessHost{}, "turn on Issues: write"},
		"can't tell":   {&accessHost{err: errors.New("down")}, CantTellAccess},
		"doesn't tell": {&fakeHost{}, ""},
	} {
		err := (&Kind{Host: c.host}).CheckAdd(context.Background(), "acme/app", botLabel)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "down")):
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
		if h, ok := c.host.(*accessHost); ok && len(h.agents) != 0 {
			t.Errorf("%s: assigned %v", name, h.agents)
		}
	}
}

// The label of an agent that has closed can't be added, and a connection that
// names one stops with what to do: no task is claimed or labelled for it.
func TestClosedAgentsLabel(t *testing.T) {
	t.Parallel()
	h := &accessHost{can: true}
	h.free = []Assigned{{Ref: "#1", Issue: 1, LeaseID: "a"}}
	k := &Kind{Host: h}
	if err := k.CheckAdd(context.Background(), "acme/app", "jules"); err == nil || !strings.Contains(err.Error(), "Jules closed") {
		t.Errorf("added: %v", err)
	}
	l := botLauncher()
	l.URL = "Jules"
	out, err := k.Start(context.Background(), l, "", req(launcher.RoleBuilder))
	if err == nil || out.Result != launcher.ResultFailed || !strings.Contains(out.Broken, "Remove this connection") {
		t.Errorf("started: %+v, %v", out, err)
	}
	if len(h.agents) != 0 || len(h.labelled) != 0 {
		t.Errorf("claimed by %v, labelled %v", h.agents, h.labelled)
	}
}
