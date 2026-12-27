package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
)

func getJSON(t *testing.T, url, key string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// waitBG keeps a wait open from another goroutine (no t.Fatal there).
func waitBG(url, key string) {
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
}

// stateLaunchers is fakeLaunchers with the waiting-worker start states,
// as the store keeps them (internal/store/workerstarts.go).
type stateLaunchers struct {
	*fakeLaunchers
	askedRepos [][]string // the repositories each OfferedStarts asked for
	onAnswer   func()     // called inside AnswerStart, before it answers
}

// each calls f on every start of repo ("" any) with id ("" any), under the
// lock.
func (f *stateLaunchers) each(repo, id string, do func(s *launcher.Start)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.starts {
		s := &f.starts[i]
		if (repo == "" || strings.EqualFold(s.Repo, repo)) && (id == "" || s.ID == id) {
			do(s)
		}
	}
}

func (f *stateLaunchers) SetStartOutcome(ctx context.Context, repo, startID string, result launcher.Result, runID, detail string) (bool, error) {
	final := false
	f.each(repo, startID, func(s *launcher.Start) { final = s.Offer == launcher.OfferSent || s.Offer == launcher.OfferFailed })
	if final {
		return false, nil
	}
	return f.fakeLaunchers.SetStartOutcome(ctx, repo, startID, result, runID, detail)
}

func (f *stateLaunchers) OfferStart(_ context.Context, repo, startID, tier string, now time.Time) (ok bool, _ error) {
	f.each(repo, startID, func(s *launcher.Start) {
		if s.Offer == "" && s.Result == launcher.ResultPending {
			s.Offer, s.Tier, s.OfferAt, ok = launcher.OfferOffered, tier, now, true
		}
	})
	return ok, nil
}

func (f *stateLaunchers) AnswerStart(_ context.Context, repo, startID, holder string, now time.Time) (ok bool, _ error) {
	if f.onAnswer != nil {
		f.onAnswer()
	}
	f.each(repo, startID, func(s *launcher.Start) {
		if s.Offer == launcher.OfferOffered {
			s.Offer, s.Holder, s.OfferAt, ok = launcher.OfferAnswered, holder, now, true
			s.Offers++
		}
	})
	return ok, nil
}

func (f *stateLaunchers) AckStart(_ context.Context, startID, holder, _, _ string, now time.Time) (got launcher.Start, ok bool, _ error) {
	f.each("", startID, func(s *launcher.Start) {
		if s.Offer == launcher.OfferAnswered && s.Holder == holder && !ok {
			s.Offer, s.Result, s.OfferAt = launcher.OfferSent, launcher.ResultSent, now
			got, ok = *s, true
		}
	})
	return got, ok, nil
}

func (f *stateLaunchers) FailStart(_ context.Context, repo, startID, _ string, now time.Time) (ok bool, _ error) {
	f.each(repo, startID, func(s *launcher.Start) {
		if s.Offer.Live() || s.Offer == launcher.OfferSent {
			s.Offer, s.Result, s.Holder, s.OfferAt, ok = launcher.OfferFailed, launcher.ResultFailed, "", now, true
		}
	})
	return ok, nil
}

func (f *stateLaunchers) ExpireAnswers(_ context.Context, before time.Time, _ string, now time.Time) (out []launcher.Start, _ error) {
	f.each("", "", func(s *launcher.Start) {
		if s.Offer != launcher.OfferAnswered || !s.OfferAt.Before(before) {
			return
		}
		old := s.Holder
		s.Offer, s.Holder, s.OfferAt = launcher.OfferOffered, "", now
		if s.Offers >= launcher.MaxOffers {
			s.Offer, s.Result = launcher.OfferFailed, launcher.ResultFailed
		}
		c := *s
		c.Holder = old
		out = append(out, c)
	})
	return out, nil
}

func (f *stateLaunchers) OfferedStarts(_ context.Context, repos []string) (out []launcher.Start, _ error) {
	f.mu.Lock()
	f.askedRepos = append(f.askedRepos, slices.Clone(repos))
	f.mu.Unlock()
	f.each("", "", func(s *launcher.Start) {
		if s.Offer == launcher.OfferOffered && slices.Contains(repos, strings.ToLower(s.Repo)) {
			out = append(out, *s)
		}
	})
	return out, nil
}

func (f *stateLaunchers) SilentWorkerKeys(_ context.Context, since, silentBefore time.Time, n int) (out []string, _ error) {
	byKey := map[string][]launcher.Start{}
	f.each("", "", func(s *launcher.Start) {
		if s.Offer == launcher.OfferSent && s.Holder != "" && !s.OfferAt.Before(since) {
			byKey[s.Holder] = append(byKey[s.Holder], *s)
		}
	})
	for k, ss := range byKey {
		slices.SortFunc(ss, func(a, b launcher.Start) int { return b.OfferAt.Compare(a.OfferAt) })
		if len(ss) < n {
			continue
		}
		silent := true
		for _, s := range ss[:n] {
			silent = silent && s.CalledIn.IsZero() && s.OfferAt.Before(silentBefore)
		}
		if silent {
			out = append(out, k)
		}
	}
	return out, nil
}

// start returns repo's start id as the fake keeps it.
func (f *stateLaunchers) start(id string) (got launcher.Start) {
	f.each("", id, func(s *launcher.Start) { got = *s })
	return got
}

// clock is a test's time, safe to move while the server reads it.
type clock struct{ at atomic.Int64 }

func (c *clock) now() time.Time         { return time.Unix(0, c.at.Load()) }
func (c *clock) add(d time.Duration)    { c.at.Add(int64(d)) }
func newClock(t time.Time) *clock       { c := &clock{}; c.at.Store(t.UnixNano()); return c }
func (c *clock) set(app *Server) *clock { app.Now = c.now; return c }

func workHubServer(t *testing.T) (*Server, *httptest.Server, *stateLaunchers) {
	return workHubServerWith(t, nil)
}

// workHubServerWith is workHubServer whose launcher store is wrap(db)
// (db itself when wrap is nil), set before the server starts.
func workHubServerWith(t *testing.T, wrap func(*stateLaunchers) LauncherStore) (*Server, *httptest.Server, *stateLaunchers) {
	app, _, fake := launcherServer(t)
	db := &stateLaunchers{fakeLaunchers: fake}
	app.Launch.Store = db
	if wrap != nil {
		app.Launch.Store = wrap(db)
	}
	app.WaitLength = 300 * time.Millisecond
	srv := serveApp(t, app)
	return app, srv, db
}

// record records a start as the dispatcher does before it starts it.
func record(t *testing.T, db *stateLaunchers, id, role string, at time.Time) launcher.Request {
	t.Helper()
	if err := db.AddStart(context.Background(), launcher.Start{ID: id, Repo: "acme/app", LauncherID: "w-1", Role: launcher.Role(role), Rule: "new_work", Reason: "2 free tasks", At: at, Result: launcher.ResultPending}); err != nil {
		t.Fatal(err)
	}
	return launcher.Request{Repo: "acme/app", Role: launcher.Role(role), StartID: id, Reason: "2 free tasks", Tier: "standard"}
}

// waitFor opens a wait in the background and returns what it answered.
func waitFor(url, key string) chan map[string]any {
	got := make(chan map[string]any, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		var out map[string]any
		if resp, err := http.DefaultClient.Do(req); err == nil {
			json.NewDecoder(resp.Body).Decode(&out)
			resp.Body.Close()
		}
		got <- out
	}()
	return got
}

func waiting(app *Server, n int) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		app.hub.mu.Lock()
		got := len(app.hub.waiting)
		app.hub.mu.Unlock()
		if got >= n {
			return
		}
		runtime.Gosched()
	}
}

func worker(t *testing.T, app *Server, role string) (string, agenttoken.Claims) {
	t.Helper()
	tok, c, err := app.Tokens.MakeWorker([]string{"acme/app"}, role, "", 0, app.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(c, app.Now())
	return tok, c
}
