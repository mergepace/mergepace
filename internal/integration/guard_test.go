package integration

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// scopedSpec places /projects/<key>/... under the "projects" scope list,
// /myself under nothing, and refuses anything else.
func scopedSpec() Spec {
	return Spec{Name: "tracker", Title: "Tracker", Area: AreaTaskSource, Docs: "docs/tracker.md",
		Scope: []Option{{Key: "projects", Label: "Projects", Kind: OptionList}, {Key: "space", Label: "Space", Kind: OptionText}},
		Reaches: func(r Request) (Reach, bool) {
			u, err := url.Parse(r.URL)
			if err != nil {
				return Reach{}, false
			}
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			switch {
			case len(parts) == 1 && parts[0] == "myself":
				return Reach{}, true
			case len(parts) >= 2 && parts[0] == "projects":
				return Reach{Key: "projects", Entry: parts[1]}, true
			case len(parts) >= 2 && parts[0] == "spaces":
				return Reach{Key: "space", Entry: parts[1]}, true
			case len(parts) >= 2 && parts[0] == "other":
				return Reach{Key: "other", Entry: parts[1]}, true
			}
			return Reach{}, false
		}}
}

type useLog struct {
	mu   sync.Mutex
	uses []Use
}

func (l *useLog) add(_ context.Context, u Use) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.uses = append(l.uses, u)
}

func (l *useLog) last(t *testing.T) Use {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.uses) == 0 {
		t.Fatal("nothing logged")
	}
	return l.uses[len(l.uses)-1]
}

// Calls inside the scope go out and are logged; calls outside it, ones
// the Spec can't place, and ones for a repository the connection may not
// serve are refused before anything is sent, and logged as refused.
func TestGuardScope(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var sent atomic.Int32
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			sent.Add(1)
			if strings.HasPrefix(r.URL.Path, "/projects/GONE") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Write([]byte(`{}`))
		})
		at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
		logs := &useLog{}
		g := &Guard{Spec: scopedSpec(), Scope: map[string]string{"projects": "WEB\n MOB \n\nGONE", "space": "DOCS"},
			Name: "Tracker for acme/app", Widen: "An admin of acme/app can widen it.",
			MayServe: []string{"acme/app"}, For: "Acme/App", Log: logs.add, Now: func() time.Time { return at }}
		ctx := WithCaller(WithGuard(context.Background(), g), "task source")

		for _, path := range []string{"/projects/WEB/issues", "/projects/MOB", "/spaces/DOCS/pages", "/myself"} {
			n := sent.Load()
			if resp, err := c.Do(ctx, Request{URL: base + path + "?token=s3cr3t"}); err != nil || resp.Status != http.StatusOK || sent.Load() != n+1 {
				t.Fatalf("%s inside the scope: %v %+v", path, err, resp)
			}
			if u := logs.last(t); u.Outcome != UseOK || u.Status != 200 || u.Write || u.Method != "GET" || u.Caller != "task source" || u.For != "Acme/App" || !u.At.Equal(at) {
				t.Errorf("%s logged as %+v", path, u)
			}
		}
		if u := logs.last(t); u.Reach != (Reach{}) || u.Target == "" || strings.Contains(u.Target, "/") {
			t.Errorf("/myself logged as %+v: no reach, and the target is the host only", u)
		}
		// A 404 is sent but failed.
		if _, err := c.Do(ctx, Request{Method: http.MethodPost, URL: base + "/projects/GONE/issues"}); err != nil {
			t.Fatal(err)
		}
		if u := logs.last(t); u.Outcome != UseFailed || u.Status != 404 || !u.Write || u.Reach != (Reach{Key: "projects", Entry: "GONE"}) {
			t.Errorf("a 404 write logged as %+v", u)
		}

		for path, want := range map[string]string{
			"/projects/FIN/issues": "Tracker for acme/app can't reach FIN: it isn't in its projects. An admin of acme/app can widen it.",
			"/projects/web":        "Tracker for acme/app can't reach web: it isn't in its projects.", // exact match only
			"/spaces/DOCS2":        "can't reach DOCS2: it isn't in its space.",
			"/other/WEB":           "can't make this call: Mergepace can't tell what it reaches.", // a scope key the Spec doesn't declare
			"/admin/users":         "can't make this call: Mergepace can't tell what it reaches.",
			"/projects/%0a/x":      "can't reach that in its projects.",
		} {
			n := sent.Load()
			_, err := c.Do(ctx, Request{Method: http.MethodDelete, URL: base + path + "?token=s3cr3t"})
			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, ErrOutOfScope) || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v, want %q", path, err, want)
			}
			if err != nil && (strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "example.com")) {
				t.Errorf("%s: the refusal names the address: %v", path, err)
			}
			if sent.Load() != n {
				t.Errorf("%s: sent although refused", path)
			}
			if u := logs.last(t); u.Outcome != UseRefused || u.Status != 0 || !u.Write {
				t.Errorf("%s logged as %+v", path, u)
			}
		}

		// A repository the connection may not serve, and no repository at all
		// outside a test.
		for _, tc := range []struct {
			g    Guard
			want string
		}{
			{Guard{For: "acme/web", MayServe: []string{"acme/app"}}, "may not serve acme/web."},
			{Guard{For: "acme/app"}, "may not serve acme/app."},
			{Guard{MayServe: []string{"acme/app"}}, "can't make a call for no repository"},
		} {
			g2 := tc.g
			g2.Spec, g2.Scope, g2.Name, g2.Log = g.Spec, g.Scope, g.Name, logs.add
			n := sent.Load()
			_, err := c.Do(WithGuard(context.Background(), &g2), Request{URL: base + "/projects/WEB"})
			if !errors.Is(err, ErrOutOfScope) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("for %q serving %v: %v, want %q", tc.g.For, tc.g.MayServe, err, tc.want)
			}
			if sent.Load() != n || logs.last(t).Outcome != UseRefused {
				t.Errorf("for %q: sent or not logged as refused", tc.g.For)
			}
		}
		// A test needs no repository.
		test := &Guard{Spec: g.Spec, Scope: g.Scope, Test: true, Log: logs.add}
		if _, err := c.Do(WithGuard(context.Background(), test), Request{URL: base + "/projects/WEB"}); err != nil {
			t.Fatalf("a test: %v", err)
		}
		if u := logs.last(t); u.Outcome != UseOK || u.For != "" {
			t.Errorf("a test logged as %+v", u)
		}
		// A read for a workspace's Rules says so in the log.
		ws := &Guard{Spec: g.Spec, Scope: g.Scope, Test: true, Level: LevelWorkspace, Log: logs.add}
		if _, err := c.Do(WithGuard(context.Background(), ws), Request{URL: base + "/projects/WEB"}); err != nil {
			t.Fatalf("a workspace read: %v", err)
		}
		if u := logs.last(t); u.Level != LevelWorkspace || u.For != "" {
			t.Errorf("a workspace read logged as %+v", u)
		}
		// An empty scope reaches nothing.
		empty := &Guard{Spec: g.Spec, Test: true}
		if _, err := c.Do(WithGuard(context.Background(), empty), Request{URL: base + "/projects/WEB"}); !errors.Is(err, ErrOutOfScope) {
			t.Errorf("an empty scope: %v", err)
		}
		// Without a guard, nothing is checked (calls not made for a connection).
		if _, err := c.Do(context.Background(), Request{URL: base + "/admin/users"}); err != nil {
			t.Errorf("no guard: %v", err)
		}
	})
}

// A Spec with scope options can't be placed without Reaches: Check says so
// and the guard refuses every call rather than allowing them.
func TestGuardNeedsReaches(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		spec := scopedSpec()
		spec.Reaches = nil
		if err := spec.Check(); err == nil || !strings.Contains(err.Error(), "no Reaches") {
			t.Errorf("Check: %v", err)
		}
		var sent atomic.Int32
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) { sent.Add(1) })
		g := &Guard{Spec: spec, Scope: map[string]string{"projects": "WEB"}, Test: true}
		if _, err := c.Do(WithGuard(context.Background(), g), Request{URL: base + "/projects/WEB"}); !errors.Is(err, ErrOutOfScope) || sent.Load() != 0 {
			t.Errorf("no Reaches: %v, %d sent", err, sent.Load())
		}
		// Without scope options, every call is inside.
		plain := Spec{Name: "hook", Title: "Hook"}
		g = &Guard{Spec: plain, Test: true}
		if _, err := c.Do(WithGuard(context.Background(), g), Request{URL: base + "/anything"}); err != nil || sent.Load() != 1 {
			t.Errorf("no scope: %v", err)
		}
	})
}
