package hosthooks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
)

var clock = time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)

// site is a Keeper and all it uses: group 5 on forge.example has the
// repositories 70 and 71, and the host has their webhooks in hooks.
type site struct {
	*Keeper
	mu     sync.Mutex
	due    []Due
	saved  map[string]string // repository: how its webhook was saved
	hooks  map[string]string // repository: its webhook's secret there
	refuse map[string]error  // repository: why the host refuses
	token  error
	down   error
	failed []string  // Refuse's answers
	since  time.Time // the last activeSince asked for
	active []string  // the connections said to be active, with when
}

const connection = "5:forge.example"

func newSite() *site {
	s := &site{saved: map[string]string{}, hooks: map[string]string{}, refuse: map[string]error{}}
	for _, id := range []string{"70", "71"} {
		s.due = append(s.due, Due{Host: "forge.example", RepoID: id, Connection: connection, GroupID: "5", New: true, HookKey: []byte(hostconnect.HookKeySealID(connection) + "|key")})
	}
	s.Keeper = &Keeper{PublicURL: "https://mergepace.example/", Store: func() Store { return s }, Tokens: s, Sealer: plain{}, Log: slog.New(slog.DiscardHandler),
		Now:     func() time.Time { return clock },
		Blocked: func(http.ResponseWriter, *http.Request) bool { return false },
		Refuse: func(w http.ResponseWriter, _ *http.Request, code int, text string) {
			s.failed = append(s.failed, text)
			w.WriteHeader(code)
		},
		Hosts: []Host{{ID: "forge.example",
			Open: func(token string) (Hooks, error) {
				if token != "group's" {
					return nil, errors.New("opened with another token")
				}
				return s, nil
			},
			EventRepo: func(body []byte) string { return string(body) },
			About:     func(body []byte) codehost.Event { return codehost.Event{SHA: string(body)} },
			Check: func(h http.Header, _, secret []byte) error {
				if h.Get("Secret") != string(secret) {
					return errors.New("wrong")
				}
				return nil
			}}}}
	return s
}

type plain struct{}

func (plain) Seal(id, s string) []byte { return []byte(id + "|" + s) }
func (plain) Open(id string, b []byte) (string, error) {
	v, ok := strings.CutPrefix(string(b), id+"|")
	if !ok {
		return "", errors.New("sealed for something else")
	}
	return v, nil
}

func (s *site) Token(_ context.Context, group, host string) (string, error) {
	if group != "5" || host != "forge.example" {
		return "", errors.New("another group")
	}
	return "group's", s.token
}

func (s *site) EnsureWebhook(ctx context.Context, repo, url string, secret []byte, replace bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if url != "https://mergepace.example/webhooks/host/forge.example" {
		return false, errors.New("another address")
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err := s.refuse[repo]; err != nil {
		return false, err
	}
	if _, ok := s.hooks[repo]; ok && !replace {
		return false, nil
	}
	s.hooks[repo] = string(secret)
	return true, nil
}

func (s *site) RemoveWebhook(_ context.Context, repo, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse[repo] == nil {
		delete(s.hooks, repo)
	}
	return s.refuse[repo]
}

func (s *site) TakeDueHostHooks(_ context.Context, conn string, now, until, activeSince time.Time, limit int) ([]Due, error) {
	s.since = activeSince
	if (conn != "" && conn != connection) || !until.After(now) {
		return nil, nil
	}
	n := min(limit, len(s.due))
	out := s.due[:n]
	s.due = s.due[n:]
	return out, s.down
}

func (s *site) SetHostHook(ctx context.Context, d Due, at time.Time, problem string, next time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saved[d.RepoID] = fmt.Sprintf("in place: %v, problem: %q, next in %v", !at.IsZero(), problem, next.Sub(clock))
	return ctx.Err()
}

func (s *site) HostConnectionsActive(_ context.Context, ids []string, at time.Time) error {
	for _, id := range ids {
		s.active = append(s.active, fmt.Sprintf("%s at %v", id, at.Sub(clock)))
	}
	return nil
}

func (s *site) HostHookKeyOfRepo(_ context.Context, _, repo string) (HookKey, bool, error) {
	return HookKey{Connection: connection, Path: "acme/apps/" + repo, Key: []byte(hostconnect.HookKeySealID(connection) + "|key")}, repo == "70" || repo == "71", s.down
}

func TestRunAddsWebhooks(t *testing.T) {
	t.Parallel()

	s := newSite()
	s.hooks["70"] = "an earlier connection's" // the host never shows it
	s.refuse["71"] = errors.New("The host said no.")
	s.Run(t.Context())
	if want := string(hostconnect.HookSecret("key", "70")); len(s.hooks) != 1 || s.hooks["70"] != want {
		t.Errorf("webhooks %q, want 70's own secret and nothing else", s.hooks)
	}
	if got := s.saved["70"]; got != `in place: true, problem: "", next in 24h0m0s` {
		t.Errorf("70 saved as %s", got)
	}
	if got := s.saved["71"]; got != `in place: false, problem: "The host said no.", next in 1h0m0s` {
		t.Errorf("71 saved as %s", got)
	}
	// Groups quiet for a week are left alone (the store leaves them out).
	if want := clock.Add(-7 * 24 * time.Hour); !s.since.Equal(want) {
		t.Errorf("asked for groups active since %v, want %v", s.since, want)
	}

	// The daily look adds one back that is gone and leaves one that is there.
	s.refuse = nil
	s.hooks["70"] = "kept as it is"
	for _, id := range []string{"70", "71"} {
		s.due = append(s.due, Due{Host: "forge.example", RepoID: id, Connection: connection, GroupID: "5", HookKey: []byte(hostconnect.HookKeySealID(connection) + "|key")})
	}
	s.Run(t.Context())
	if s.hooks["70"] != "kept as it is" || s.hooks["71"] != string(hostconnect.HookSecret("key", "71")) {
		t.Errorf("a day later: %q", s.hooks)
	}
}

func TestAConnectionThatEndedAddsNothing(t *testing.T) {
	t.Parallel()

	for err, want := range map[error]string{oauthclient.ErrSignInAgain: "Mergepace lost its access to this group. Connect it again.",
		errors.New("down"): "Mergepace couldn't use this group's connection just now."} {
		s := newSite()
		s.token = err
		s.Run(t.Context())
		if len(s.hooks) != 0 || !strings.Contains(s.saved["70"], want) {
			t.Errorf("%v: %d webhooks, saved %s", err, len(s.hooks), s.saved["70"])
		}
	}
}

// Everything due is looked at, past one batch; out of time, what is left is
// due at once and has no problem.
func TestAdded(t *testing.T) {
	t.Parallel()

	s := newSite()
	one := s.due[0]
	for i := range batch + 5 {
		one.RepoID = fmt.Sprint(1000 + i)
		s.due = append(s.due, one)
	}
	s.Added(t.Context(), "another")
	if len(s.saved) != 0 {
		t.Error("another connection's were taken")
	}
	s.Added(t.Context(), connection)
	if len(s.hooks) != batch+7 {
		t.Errorf("%d webhooks, want %d", len(s.hooks), batch+7)
	}

	s = newSite()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.Added(ctx, connection)
	if got := s.saved["70"]; got != `in place: false, problem: "", next in 0s` {
		t.Errorf("out of time, saved as %s", got)
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()

	s := newSite()
	s.Run(t.Context())
	repos := []hostconnect.Repo{{ID: "70", Path: "a/x"}, {ID: "71", Path: "a/y"}}
	if left := s.Remove(t.Context(), "forge.example", "", repos); left != 2 || len(s.hooks) != 2 {
		t.Errorf("without a token: %d left, %d there", left, len(s.hooks))
	}
	s.refuse["71"] = errors.New("no")
	if left := s.Remove(t.Context(), "forge.example", "group's", repos); left != 1 || len(s.hooks) != 1 {
		t.Errorf("%d left, %d there; want the refused one", left, len(s.hooks))
	}
}

func TestReceive(t *testing.T) {
	t.Parallel()

	mine := string(hostconnect.HookSecret("key", "70"))
	tooMany := func(s *site) {
		s.Blocked = func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
	}
	for name, c := range map[string]struct {
		host, repo, secret string
		change             func(s *site)
		code               int
		counted            bool
	}{
		"its own secret":              {"forge.example", "70", mine, nil, http.StatusNoContent, false},
		"another repository's secret": {"forge.example", "71", mine, nil, http.StatusUnauthorized, true},
		"no secret":                   {"forge.example", "70", "", nil, http.StatusUnauthorized, true},
		"a repository not connected":  {"forge.example", "99", string(hostconnect.HookSecret("key", "99")), nil, http.StatusUnauthorized, true},
		"no repository":               {"forge.example", "", mine, nil, http.StatusUnauthorized, true},
		"too long":                    {"forge.example", strings.Repeat("7", maxBody+1), mine, nil, http.StatusBadRequest, true},
		"a key it can't open":         {"forge.example", "70", mine, func(s *site) { s.Sealer = broken{} }, http.StatusUnauthorized, true},
		"a host not listed":           {"gone.example", "70", mine, nil, http.StatusNotFound, true},
		"the database can't answer":   {"forge.example", "70", mine, func(s *site) { s.down = errors.New("down") }, http.StatusServiceUnavailable, false},
		"no database":                 {"forge.example", "70", mine, func(s *site) { s.Store = func() Store { return nil } }, http.StatusServiceUnavailable, false},
		"a host not listed, from an address that sent too many": {"gone.example", "70", mine, tooMany, http.StatusTooManyRequests, false},
		"an address that sent too many":                         {"forge.example", "70", mine, tooMany, http.StatusTooManyRequests, false},
	} {
		s := newSite()
		if c.change != nil {
			c.change(s)
		}
		var told []string
		s.Arrived = func(_ context.Context, repo string, about codehost.Event) error {
			told = append(told, repo+" "+about.SHA)
			return nil
		}
		mux := http.NewServeMux()
		mux.HandleFunc("POST "+ReceivePath, s.Receive)
		r := httptest.NewRequest("POST", "/webhooks/host/"+c.host, strings.NewReader(c.repo))
		r.Header.Set("Secret", c.secret)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != c.code || (len(s.failed) > 0) != c.counted {
			t.Errorf("%s: %d, counted %v; want %d, %v", name, w.Code, s.failed, c.code, c.counted)
		}
		if c.code == http.StatusUnauthorized && !slices.Equal(s.failed, []string{"This webhook isn't one Mergepace added."}) {
			t.Errorf("%s: says why: %q", name, s.failed)
		}
		// Only an event that is believed wakes its group.
		if woke := c.code == http.StatusNoContent; !slices.Equal(s.active, map[bool][]string{true: {connection + " at 0s"}}[woke]) {
			t.Errorf("%s: active %q, want woken %v", name, s.active, woke)
		} else if !slices.Equal(told, map[bool][]string{true: {"forge.example:acme/apps:70 70"}}[woke]) {
			t.Errorf("%s: told of %q", name, told)
		}
	}
}

// An event that couldn't be acted on is asked for again.
func TestAnEventIsAskedForAgain(t *testing.T) {
	t.Parallel()
	s := newSite()
	s.Arrived = func(context.Context, string, codehost.Event) error { return errors.New("the tasks can't be read") }
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+ReceivePath, s.Receive)
	r := httptest.NewRequest("POST", "/webhooks/host/forge.example", strings.NewReader("70"))
	r.Header.Set("Secret", string(hostconnect.HookSecret("key", "70")))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "tasks") || len(s.failed) != 0 {
		t.Errorf("%d %q, counted %q; want 503, no reason and nothing counted", w.Code, w.Body, s.failed)
	}
}

type broken struct{ plain }

func (broken) Open(string, []byte) (string, error) { return "", errors.New("another key") }

func TestANilKeeperDoesNothing(t *testing.T) {
	t.Parallel()

	var k *Keeper
	k.Run(t.Context())
	(&Keeper{}).Run(t.Context())
	if left := (&Keeper{}).Remove(t.Context(), "x", "t", []hostconnect.Repo{{ID: "1", Path: "a"}}); left != 0 {
		t.Error("it has none to leave")
	}
}

// A panic in one item is caught: the others still finish, its slot is given
// back, and each returns.
func TestEachSurvivesAPanic(t *testing.T) {
	t.Parallel()
	items := make([]int, 3*atOnce)
	for i := range items {
		items[i] = i
	}
	var mu sync.Mutex
	var done []int
	each(items, func(i int) {
		if i%atOnce == 0 {
			panic(fmt.Sprintf("item %d", i))
		}
		mu.Lock()
		done = append(done, i)
		mu.Unlock()
	})
	if want := len(items) - 3; len(done) != want {
		t.Fatalf("%d items finished, want %d", len(done), want)
	}
}
