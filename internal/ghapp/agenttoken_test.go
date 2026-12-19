package ghapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

// agentTokenServer is an installation on acme/* with perms, answering
// token requests and keeping each request's body.
type agentTokenServer struct {
	perms   string // the installation's permissions, as JSON
	expires time.Time
	mu      sync.Mutex
	bodies  []map[string]any
	minted  int
}

func (s *agentTokenServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/") && strings.HasSuffix(r.URL.Path, "/installation"):
		fmt.Fprintf(w, `{"id":42,"permissions":%s}`, s.perms)
	case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(b, &body)
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		s.minted++
		n, exp := s.minted, s.expires
		s.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("ghs_agent_%d", n), "expires_at": exp})
	default:
		http.NotFound(w, r)
	}
}

func agentTokenSetup(t *testing.T, perms string) (*App, *agentTokenServer, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	s := &agentTokenServer{perms: perms, expires: now.Add(time.Hour)}
	srv := githubtest.NewServer(t, s)
	t.Cleanup(srv.Close)
	a := New(7, testKey, srv.URL)
	a.HTTP = githubtest.HTTP(srv)
	a.Now = func() time.Time { return now }
	return a, s, &now
}

// The agent's token is for that one repository and can push and read pull
// requests and issues (#81): never write them, and never administration or
// workflows, whatever the installation has.
func TestAgentTokenIsNarrowed(t *testing.T) {
	t.Parallel()
	a, s, _ := agentTokenSetup(t, `{"contents":"write","pull_requests":"write","issues":"read","administration":"write","workflows":"write","metadata":"read"}`)
	tok, exp, err := a.AgentToken(context.Background(), "acme", "a")
	if err != nil {
		t.Fatal(err)
	}
	if tok != "ghs_agent_1" || exp.IsZero() {
		t.Fatalf("token %q, expires %v", tok, exp)
	}
	got := fmt.Sprint(s.bodies[0])
	want := "map[permissions:map[contents:write issues:read metadata:read pull_requests:read] repositories:[a]]"
	if got != want {
		t.Fatalf("token request %s, want %s", got, want)
	}
}

// One token is reused until near its expiry, then a new one is minted; the
// server's own repository token is never handed out.
func TestAgentTokenReusedUntilNearExpiry(t *testing.T) {
	t.Parallel()
	a, s, now := agentTokenSetup(t, `{"contents":"write","pull_requests":"write","issues":"write"}`)
	ctx := context.Background()
	first, _, _ := a.AgentToken(ctx, "acme", "a")
	if again, _, _ := a.AgentToken(ctx, "Acme", "A"); again != first || s.minted != 1 {
		t.Fatalf("got %q after %d mints, want %q reused", again, s.minted, first)
	}
	*now = now.Add(time.Hour - tokenMargin + time.Second)
	s.mu.Lock()
	s.expires = now.Add(time.Hour)
	s.mu.Unlock()
	next, _, _ := a.AgentToken(ctx, "acme", "a")
	if next == first || s.minted != 2 {
		t.Fatalf("near expiry: got %q after %d mints", next, s.minted)
	}
	rt, err := a.RepoToken(ctx, "acme", "a")
	if err != nil {
		t.Fatal(err)
	}
	if rt == first || rt == next || s.minted != 3 {
		t.Fatalf("the server's own token %q after %d mints: it is an agent's", rt, s.minted)
	}
	if again, _, _ := a.AgentToken(ctx, "acme", "a"); again != next {
		t.Fatalf("agent token %q after the server's own, want %q", again, next)
	}
}

// The agents' tokens kept are bounded: one more repository past the cap
// makes room for its token instead of growing without end.
func TestAgentTokenCacheIsBounded(t *testing.T) {
	t.Parallel()
	a, s, _ := agentTokenSetup(t, `{"contents":"write","pull_requests":"write","issues":"write"}`)
	ctx := context.Background()
	for i := range maxAgentTokens + 1 {
		if _, _, err := a.AgentToken(ctx, "acme", fmt.Sprintf("r%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	a.mu.Lock()
	n := len(a.agentTok)
	a.mu.Unlock()
	if n != maxAgentTokens {
		t.Fatalf("%d tokens kept, want %d", n, maxAgentTokens)
	}
	last := fmt.Sprintf("r%d", maxAgentTokens)
	minted := s.minted
	if _, _, err := a.AgentToken(ctx, "acme", last); err != nil || s.minted != minted {
		t.Fatalf("the newest repository's token wasn't kept (%v, %d mints)", err, s.minted-minted)
	}
}

// Without contents: write an agent couldn't push: no token is minted.
func TestAgentTokenNeedsContentsWrite(t *testing.T) {
	t.Parallel()
	a, s, _ := agentTokenSetup(t, `{"contents":"read","pull_requests":"write"}`)
	if _, _, err := a.AgentToken(context.Background(), "acme", "a"); !errors.Is(err, ErrNoAgentAccess) {
		t.Fatalf("err %v, want ErrNoAgentAccess", err)
	}
	if s.minted != 0 {
		t.Fatalf("%d tokens minted", s.minted)
	}
}

// An installation that can't read pull requests or issues still gets a
// token for what it has: a permission it lacks is left out, never asked
// for, and never raised to write.
func TestAgentTokenLeavesOutWhatTheInstallationLacks(t *testing.T) {
	t.Parallel()
	a, s, _ := agentTokenSetup(t, `{"contents":"write","metadata":"read"}`)
	if _, _, err := a.AgentToken(context.Background(), "acme", "a"); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(s.bodies[0])
	want := "map[permissions:map[contents:write metadata:read] repositories:[a]]"
	if got != want {
		t.Fatalf("token request %s, want %s", got, want)
	}
}
