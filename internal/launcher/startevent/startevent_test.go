package startevent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
)

// fakeHost records what the kind asks of the code host.
type fakeHost struct {
	files    map[string]bool
	checkErr error
	out      launcher.Outcome
	err      error

	dispatched []dispatchCall
}

type dispatchCall struct {
	repo, file string
	inputs     map[string]string
}

func (h *fakeHost) Dispatch(_ context.Context, repo, file string, inputs map[string]string) (launcher.Outcome, error) {
	h.dispatched = append(h.dispatched, dispatchCall{repo, file, inputs})
	return h.out, h.err
}

func (h *fakeHost) HasWorkflow(_ context.Context, _, file string) (bool, error) {
	return h.files[file], h.checkErr
}

func on(context.Context, string) bool { return true }

func startEventLauncher() launcher.Launcher {
	return launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: Name, Role: launcher.RoleBuilder, URL: "mergepace.yml"}
}

func request() launcher.Request {
	return launcher.Request{Repo: "acme/app", Role: launcher.RoleBuilder, StartID: "s-0123456789",
		Reason: "A free task:\nfinish #42.", Task: "#42", Tier: "strong"}
}

func TestStartSendsTheInputsAndKeepsTheRunID(t *testing.T) {
	h := &fakeHost{out: launcher.Outcome{Result: launcher.ResultSent, RunID: "987", Detail: "started"}}
	k := &Kind{Host: h, Enabled: on}
	out, err := k.Start(context.Background(), startEventLauncher(), "", request())
	if err != nil || out.Result != launcher.ResultSent || out.RunID != "987" {
		t.Fatalf("Start = %+v, %v", out, err)
	}
	if len(h.dispatched) != 1 {
		t.Fatalf("%d dispatches, want 1", len(h.dispatched))
	}
	got := h.dispatched[0]
	if got.repo != "acme/app" || got.file != "mergepace.yml" {
		t.Errorf("dispatched %s %s", got.repo, got.file)
	}
	want := map[string]string{InputRole: "builder", InputStartID: "s-0123456789", InputReason: "A free task: finish #42."}
	if len(got.inputs) != len(want) {
		t.Errorf("inputs %v, want exactly %v", got.inputs, want)
	}
	for k, v := range want {
		if got.inputs[k] != v {
			t.Errorf("input %s = %q, want %q", k, got.inputs[k], v)
		}
	}
}

// Off unless the repository turned it on, and nothing without a code host
// (fail closed).
func TestStartIsOptIn(t *testing.T) {
	for _, c := range []struct {
		name string
		k    *Kind
		want string
	}{
		{"not turned on", &Kind{Host: &fakeHost{}, Enabled: func(context.Context, string) bool { return false }}, "start_event: true"},
		{"no switch", &Kind{Host: &fakeHost{}}, "start_event: true"},
		{"no code host", &Kind{Enabled: on}, "connected to a host"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, err := c.k.Start(context.Background(), startEventLauncher(), "", request())
			if err == nil || out.Result != launcher.ResultFailed || !strings.Contains(out.Detail, c.want) {
				t.Fatalf("Start = %+v, %v; want failed mentioning %q", out, err, c.want)
			}
			if h, ok := c.k.Host.(*fakeHost); ok && len(h.dispatched) != 0 {
				t.Fatal("dispatched anyway")
			}
			if err := c.k.CheckTarget(context.Background(), "acme/app", "mergepace.yml"); err == nil || !strings.Contains(err.Error(), c.want) || !errors.Is(err, ErrOff) {
				t.Fatalf("CheckTarget: %v; want one mentioning %q", err, c.want)
			}
		})
	}
}

// #1477: Enabled gets the caller's context, so a cancelled start or
// request stops the read it needs (and counts as off).
func TestEnabledGetsTheCallersContext(t *testing.T) {
	type key struct{}
	var got []any
	k := &Kind{Host: &fakeHost{files: map[string]bool{"mergepace.yml": true}}, Enabled: func(ctx context.Context, _ string) bool {
		got = append(got, ctx.Value(key{}))
		return ctx.Err() == nil
	}}
	ctx := context.WithValue(context.Background(), key{}, "mine")
	if err := k.CheckTarget(ctx, "acme/app", "mergepace.yml"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Start(ctx, startEventLauncher(), "", request()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "mine" || got[1] != "mine" {
		t.Fatalf("Enabled got %v, want the caller's context twice", got)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := k.CheckTarget(cancelled, "acme/app", "mergepace.yml"); !errors.Is(err, ErrOff) {
		t.Fatalf("cancelled: %v, want off", err)
	}
}

func TestStartRefusesBadStarts(t *testing.T) {
	h := &fakeHost{out: launcher.Outcome{Result: launcher.ResultSent}}
	k := &Kind{Host: h, Enabled: on}
	other := request()
	other.Repo = "acme/other"
	noID := request()
	noID.StartID = ""
	badFile := startEventLauncher()
	badFile.URL = "deploy.sh"
	noRole := request()
	noRole.Role = ""
	unknownRole := request()
	unknownRole.Role = "admin"
	for name, c := range map[string]struct {
		l   launcher.Launcher
		req launcher.Request
	}{
		"other repository": {startEventLauncher(), other},
		"no start ID":      {startEventLauncher(), noID},
		"not a yml file":   {badFile, request()},
		"no role":          {startEventLauncher(), noRole},
		"unknown role":     {startEventLauncher(), unknownRole},
	} {
		if out, err := k.Start(context.Background(), c.l, "", c.req); err == nil || out.Result != launcher.ResultFailed {
			t.Errorf("%s: %+v, %v; want failed", name, out, err)
		}
	}
	if len(h.dispatched) != 0 {
		t.Fatalf("bad starts were dispatched: %+v", h.dispatched)
	}
}

// #2436: every role the launcher package knows is started, planner
// included, not only builder and reviewer.
func TestStartSendsEveryKnownRole(t *testing.T) {
	t.Parallel()
	for _, role := range []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner} {
		h := &fakeHost{out: launcher.Outcome{Result: launcher.ResultSent, RunID: "1"}}
		k := &Kind{Host: h, Enabled: on}
		l := startEventLauncher()
		l.Role = role
		req := request()
		req.Role = role
		out, err := k.Start(context.Background(), l, "", req)
		if err != nil || out.Result != launcher.ResultSent {
			t.Fatalf("%s: Start = %+v, %v", role, out, err)
		}
		if len(h.dispatched) != 1 || h.dispatched[0].inputs[InputRole] != string(role) {
			t.Fatalf("%s: dispatched %+v", role, h.dispatched)
		}
	}
}

// An adapter's unclear answer counts as pending: the workflow may have
// started.
func TestStartUnclearAnswerIsPending(t *testing.T) {
	k := &Kind{Host: &fakeHost{err: errors.New("lost")}, Enabled: on}
	out, _ := k.Start(context.Background(), startEventLauncher(), "", request())
	if out.Result != launcher.ResultPending || out.Detail == "" {
		t.Fatalf("Start = %+v; want pending with a detail", out)
	}
}

func TestCheckTarget(t *testing.T) {
	h := &fakeHost{files: map[string]bool{"mergepace.yml": true}}
	k := &Kind{Host: h, Enabled: on}
	if err := k.CheckTarget(context.Background(), "acme/app", "mergepace.yml"); err != nil {
		t.Fatalf("existing file: %v", err)
	}
	if err := k.CheckTarget(context.Background(), "acme/app", "missing.yml"); err == nil || !strings.Contains(err.Error(), "default branch") || !errors.Is(err, ErrNoWorkflow) {
		t.Fatalf("missing file: %v", err)
	}
	if err := k.CheckTarget(context.Background(), "acme/app", ".github/workflows/mergepace.yml"); err == nil {
		t.Fatal("a path was accepted")
	}
	h.checkErr = errors.New("github: /repos/acme/app returned 500: SECRET-BODY")
	if err := k.CheckTarget(context.Background(), "acme/app", "mergepace.yml"); err == nil || strings.Contains(err.Error(), "SECRET-BODY") || !errors.Is(err, ErrUnchecked) {
		t.Fatalf("code host error: %v; want one without the code host's answer", err)
	}
	if len(h.dispatched) != 0 {
		t.Fatal("CheckTarget dispatched")
	}
}

func TestKindBasics(t *testing.T) {
	k := &Kind{}
	if k.Name() != "code_host_event" || k.PastedSecret() || k.HourlyLimit() != 0 {
		t.Fatalf("name %q, pasted %v, limit %d", k.Name(), k.PastedSecret(), k.HourlyLimit())
	}
	if len(k.Spec().Secrets) != 0 {
		t.Fatal("the start event keeps no secret")
	}
	for file, ok := range map[string]bool{"mergepace.yml": true, "agents.yaml": true, "a.json": false, "a/b.yml": false, "": false} {
		if err := k.CheckURL(file); (err == nil) != ok {
			t.Errorf("CheckURL(%q) = %v", file, err)
		}
	}
	var r launcher.Registry
	r.Register(k) // a valid launcher kind name
}
