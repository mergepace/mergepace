package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// signLaunchers is stopLaunchers that saves and reads the runs' signs of
// life (route.WorkerSigner) as the store does, at most once a minute; fail makes
// every read and save fail.
type signLaunchers struct {
	*stopLaunchers
	signMu sync.Mutex
	signs  map[string]store.WorkerSign // lower-case start ID
	noted  []string                    // repo and start of each sign saved
	fail   bool
}

var _ route.WorkerSigner = (*signLaunchers)(nil)

func newSignLaunchers(starts ...launcher.Start) *signLaunchers {
	return &signLaunchers{stopLaunchers: &stopLaunchers{startsDB: newStartsDB(starts...)}, signs: map[string]store.WorkerSign{}}
}

func (f *signLaunchers) NoteWorkerSign(_ context.Context, repo, startID string, now time.Time) (bool, error) {
	f.signMu.Lock()
	defer f.signMu.Unlock()
	if f.fail {
		return false, errors.New("down")
	}
	id := strings.ToLower(startID)
	if w, ok := f.signs[id]; ok && now.Sub(w.At) < store.WorkerSignEvery {
		return false, nil
	}
	w := f.signs[id]
	w.At = now
	f.signs[id] = w
	f.noted = append(f.noted, repo+" "+startID)
	return true, nil
}

func (f *signLaunchers) WorkerSigns(_ context.Context, _ string, starts []string) (map[string]store.WorkerSign, error) {
	f.signMu.Lock()
	defer f.signMu.Unlock()
	if f.fail {
		return nil, errors.New("down")
	}
	out := map[string]store.WorkerSign{}
	for _, s := range starts {
		if w, ok := f.signs[strings.ToLower(s)]; ok {
			out[strings.ToLower(s)] = w
		}
	}
	return out, nil
}

func (f *signLaunchers) setSign(startID string, w store.WorkerSign) {
	f.signMu.Lock()
	defer f.signMu.Unlock()
	f.signs[strings.ToLower(startID)] = w
}

// downHost is a git host that answers nothing: the dispatcher's steps
// that read it give up, and only saved facts decide.
type downHost struct{ route.Source }

func (downHost) DefaultBranch(context.Context, string, string) (string, error) {
	return "", errors.New("down")
}

// aliveServer is a server with its own claims and clock at *clock, started
// an hour before it, with db as its launcher store.
func aliveServer(t *testing.T, db LauncherStore, clock *time.Time) *Server {
	t.Helper()
	leases, err := lease.Open("")
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return *clock }
	leases.Now = now
	s := &Server{Log: slog.New(slog.DiscardHandler), Now: now, Router: &route.Router{Leases: leases, Now: now, Src: downHost{}, Config: config.Default()}}
	s.Launch.Store = db
	s.started = clock.Add(-time.Hour)
	return s
}

// alive posts a sign of life with claims c to s and returns its answer.
func alive(t *testing.T, s *Server, c agenttoken.Claims) (int, map[string]string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/work/alive", strings.NewReader(`{}`))
	r = r.WithContext(context.WithValue(r.Context(), keyClaimsKey{}, c))
	w := httptest.NewRecorder()
	workAlive(s)(w, r)
	var out map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// #1861: a run's own start key sends its sign of life: it is saved (at most
// once a minute), the claim doesn't get longer, and once the run's claim
// was given back as quiet the answer says so. Only a start key may send it.
func TestWorkAliveSavesTheSignAndSaysWhenTheTaskIsGone(t *testing.T) {
	t.Parallel()
	clock := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	db := newSignLaunchers()
	s := aliveServer(t, db, &clock)
	run := agenttoken.Claims{Kind: agenttoken.KindStart, Repo: "acme/app", Start: "s-00000000a1", Nonce: "n1"}
	l, err := s.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000a1", "token:n1", "#41", []string{"a.go"}, 2*time.Hour, clock)
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(30 * time.Minute)
	if code, out := alive(t, s, run); code != http.StatusOK || out["status"] != aliveWorking {
		t.Fatalf("sign: %d %v, want working", code, out)
	}
	clock = clock.Add(20 * time.Second)
	alive(t, s, run)
	if len(db.noted) != 1 || db.noted[0] != "acme/app s-00000000a1" {
		t.Fatalf("signs saved %v, want one for the run", db.noted)
	}
	if got, _ := s.Router.Leases.Get(l.ID, clock); !got.Expires.Equal(l.Expires) || !got.LastNews().Equal(l.LastNews()) {
		t.Fatalf("the sign made the claim longer: %+v, was %+v", got, l)
	}
	// Another run's claim given back changes nothing for this one.
	if _, err := s.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000b2", "token:n2", "#42", []string{"b.go"}, 2*time.Hour, clock); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Router.Leases.ReleaseComputerQuiet("acme/app", func(x lease.Lease) bool { return x.Task == "#42" }); err != nil {
		t.Fatal(err)
	}
	if _, out := alive(t, s, run); out["status"] != aliveWorking {
		t.Fatalf("after another run's give-back: %v", out)
	}
	if _, err := s.Router.Leases.ReleaseComputerQuiet("acme/app", func(x lease.Lease) bool { return x.ID == l.ID }); err != nil {
		t.Fatal(err)
	}
	code, out := alive(t, s, run)
	if code != http.StatusOK || out["status"] != aliveGivenBack || out["why"] != lease.EndComputerQuiet ||
		!strings.Contains(out["message"], "computer went quiet") || !strings.Contains(out["message"], "End the agent now") {
		t.Fatalf("after the give-back: %d %v, want given_back with what to do", code, out)
	}
	// A sign that can't be saved is answered all the same.
	db.signMu.Lock()
	db.fail = true
	db.signMu.Unlock()
	if code, out := alive(t, s, run); code != http.StatusOK || out["status"] != aliveGivenBack {
		t.Fatalf("sign not saved: %d %v", code, out)
	}
	for _, c := range []agenttoken.Claims{{Kind: agenttoken.KindWorker, Nonce: "w"}, {Kind: agenttoken.KindStart, Repo: "acme/app", Nonce: "n3"}} {
		if code, _ := alive(t, s, c); code != http.StatusForbidden {
			t.Errorf("%s key with start %q: %d, want 403", c.Kind, c.Start, code)
		}
	}
	if !startKeyWorkPath("/api/v1/work/alive") {
		t.Error("a start key may not send its sign")
	}
}

// The dispatcher gives back a claim whose computer sent no sign for 15
// minutes, as stalled; a sign that can't be read gives nothing back, and
// a run with no sign saved keeps its claim.
func TestReleaseQuietGivesBackAQuietComputersClaim(t *testing.T) {
	t.Parallel()
	clock := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	db := newSignLaunchers()
	s := aliveServer(t, db, &clock)
	quiet, err := s.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000a1", "token:n1", "#41", []string{"a.go"}, 2*time.Hour, clock)
	if err != nil {
		t.Fatal(err)
	}
	older, err := s.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000b2", "token:n2", "#42", []string{"b.go"}, 2*time.Hour, clock)
	if err != nil {
		t.Fatal(err)
	}
	db.setSign("s-00000000a1", store.WorkerSign{At: clock, Computer: "laptop"})
	clock = clock.Add(workerstate.QuietAfter + workerstate.QuietGrace)
	db.signMu.Lock()
	db.fail = true
	db.signMu.Unlock()
	if s.releaseSilentStarts(context.Background(), "acme/app", nil) {
		t.Fatal("signs unread: gave a claim back")
	}
	db.signMu.Lock()
	db.fail = false
	db.signMu.Unlock()
	if !s.releaseSilentStarts(context.Background(), "acme/app", nil) {
		t.Fatal("the quiet computer's claim wasn't given back")
	}
	if _, ok := s.Router.Leases.Get(quiet.ID, clock); ok {
		t.Fatal("#41 is still held")
	}
	if _, ok := s.Router.Leases.Get(older.ID, clock); !ok {
		t.Fatal("a run with no sign lost its claim")
	}
	if s.releaseSilentStarts(context.Background(), "acme/app", nil) {
		t.Fatal("gave back twice")
	}
}

// #1861: after 5 minutes without a sign, the task says its computer went
// quiet and when its task goes to the next agent, with Give it back now
// (asking first) for people who may stop a run, in place of Stop this run;
// a reader sees the line alone. A run that signs keeps the page as before.
func TestTaskPageSaysItsComputerWentQuiet(t *testing.T) {
	t.Parallel()
	for _, perm := range []string{"write", "read"} {
		srv, app, h, c := signedInMergeSite(t)
		settleBackground(t, app)
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		now := app.Now()
		db := newSignLaunchers(launcher.Start{ID: "s-00000000d1", Repo: "acme/app", LauncherID: "l-x", Role: launcher.RoleBuilder, Rule: "new_work",
			At: now.Add(-time.Hour), Result: launcher.ResultSent})
		app.Launch.Store = db
		app.started = now.Add(-time.Hour)
		// Granted with its start, an hour ago: the claim's own news counts
		// as a sign too (route.QuietOf), so a claim granted just now is
		// never quiet.
		if _, err := app.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000d1", "token:n1", "#41", []string{"a.go"}, 2*time.Hour, now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		app.Why = fakeWhy{evs: []events.Event{{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b-s-00000000d1", Task: "#41"}}}
		seedCards(app, liveData{Repo: "acme/app", Working: []working{{Lease: lease.Lease{Agent: "octo/b-s-00000000d1", Task: "#41", Granted: now, LastSeen: now}, Title: "Explain stuck work"}}})

		db.setSign("s-00000000d1", store.WorkerSign{At: now.Add(-time.Minute), Computer: "laptop"})
		_, page := get(t, c, srv.URL+"/r/acme/app/task/%2341")
		wantNotIn(t, perm+": a run that signs", page, "went quiet", "Give it back now")

		wentQuiet := now.Add(-6 * time.Minute)
		db.setSign("s-00000000d1", store.WorkerSign{At: wentQuiet.Add(-workerstate.QuietAfter), Computer: "laptop"})
		_, page = get(t, c, srv.URL+"/r/acme/app/task/%2341")
		wantIn(t, perm+": quiet", page, "laptop went quiet at ", "Its task is given to the next agent at ")
		if perm == "read" {
			wantNotIn(t, "a reader's page", page, "Give it back now", "Stop this run")
			continue
		}
		inOrder(t, page, "laptop went quiet at ", "Give it back now", "Give the task of", "This can't be undone.", `name="start" value="s-00000000d1"`)
		wantNotIn(t, "a writer's quiet page", page, ">Stop this run<")
	}
}

// A run whose claim was given back because its agent stopped calling
// Mergepace is told that, not that its computer went quiet.
func TestWorkAliveSaysTheRunStalled(t *testing.T) {
	t.Parallel()
	clock := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	s := aliveServer(t, newSignLaunchers(), &clock)
	if _, err := s.Router.Leases.GrantBy("acme/app", "octo/b-s-00000000a1", "token:n1", "#41", []string{"a.go"}, 2*time.Hour, clock); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Hour)
	if got, err := s.Router.Leases.ReleaseStalled("acme/app", clock); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	_, out := alive(t, s, agenttoken.Claims{Kind: agenttoken.KindStart, Repo: "acme/app", Start: "s-00000000a1", Nonce: "n1"})
	if out["status"] != aliveGivenBack || out["why"] != lease.EndStalled || strings.Contains(out["message"], "quiet") || !strings.Contains(out["message"], "stopped calling Mergepace") {
		t.Fatalf("answer %v", out)
	}
}
