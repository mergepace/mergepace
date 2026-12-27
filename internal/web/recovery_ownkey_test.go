package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/model"
	"github.com/mergepace/mergepace/internal/model/openaicompat"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/watchdog"
)

const ownKeyTestKey = "sk-own-model-key-value-9876"

// ownKeySite is a server whose acme organization saved one model key,
// sealed, with a fake chat-completions provider behind it that records
// the Authorization header it was sent. The logs are kept to search.
type ownKeySite struct {
	s     *Server
	db    *fakeRecoveryStore
	conns *fakeConnections
	conn  store.Connection
	logs  *syncBuffer
	mu    sync.Mutex
	auth  []string
}

func (o *ownKeySite) asked() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.auth...)
}

func newOwnKeySite(t *testing.T, now *time.Time) *ownKeySite {
	t.Helper()
	o := &ownKeySite{logs: &syncBuffer{}}
	o.s, o.db = recoveryServer(t, now, nil)
	o.s.Log = slog.New(slog.NewTextHandler(o.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sealer, err := secret.NewSealer("own model key test: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	o.s.Launch.Sealer = sealer
	o.s.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		return store.Repository{Name: repo, Host: "github.com", OwnerID: "42", OwnerLogin: "acme"}, nil
	}
	ad := &openaicompat.Kind{}
	f := integrationtest.Start(t, ad.Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		o.mu.Lock()
		o.auth = append(o.auth, r.Header.Get("Authorization"))
		o.mu.Unlock()
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{
			"content": `{"cause":"The builder's sign-in expired.","action":"ask_person","sure":"medium"}`}}}})
		w.Write(b)
	})
	ad.Client = f.Client
	b, _ := json.Marshal(map[string]string{"key": ownKeyTestKey})
	o.conn = store.Connection{ID: "c-ownkey1", Level: "org", LevelID: store.OrgKey("github.com", "42"), Integration: openaicompat.Name,
		Options: map[string]string{"model": "small-1", "url": f.URL + "/v1", modelKeyEndOption: "9876"}, Audience: store.ConnectionAudienceAdmins,
		SealedSecret: sealer.Seal("c-ownkey1", string(b))}
	o.conns = &fakeConnections{rows: map[string]store.Connection{o.conn.ID: o.conn}}
	o.s.Connections = o.conns
	m := o.s.OwnModelKeys()
	m.Adapter = func(name string) (model.Model, bool) {
		if name == openaicompat.Name {
			return ad, true
		}
		return nil, false
	}
	o.s.Recovery.Models = m
	return o
}

func ownKeyCfg(conn string, perMonth int) config.Config {
	return config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperModel), Connection: conn, ChecksAMonth: perMonth}}
}

func ownKeyFacts(now time.Time, inv watchdog.Invariant) recovery.Facts {
	return savedfacts.From(dispatch.RepoFacts{}, []watchdog.Finding{{Invariant: inv, Since: now.Add(-time.Hour), NeedsYou: "x"}}, now)
}

// An organization's own model key is asked: the provider gets the key in
// its Authorization header, the cause is told under the key's plain name,
// the check counts against the connection's own checks a month (used up:
// not asked again), and the key never shows in the logs.
func TestRecoveryAsksTheOrganizationsOwnKey(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	o := newOwnKeySite(t, &now)
	ctx := context.Background()
	facts := ownKeyFacts(now, watchdog.IdleTeam)
	if err := o.s.recoveryCheckFor(ctx, "acme/app", ownKeyCfg(o.conn.ID, 1), facts); err != nil {
		t.Fatal(err)
	}
	if got := o.asked(); len(got) != 1 || got[0] != "Bearer "+ownKeyTestKey {
		t.Fatalf("the provider was asked with %q", got)
	}
	c, _, _ := o.db.LastRecoveryCheck(ctx, "acme/app")
	if c.Open() || c.Helper != string(recovery.HelperModel) || c.Connection != o.conn.ID || c.Decision != "tell" {
		t.Fatalf("saved check: %+v", c)
	}
	line := o.s.recoveryHeldLine(ctx, "acme/app", recovery.StuckKey(facts), now)
	if line != `Stuck. Suggested by your model key: “The builder's sign-in expired.”` {
		t.Fatalf("held line %q", line)
	}
	if o.db.counts[askwho.CountKey(askwho.CountModel, store.OrgKey("github.com", "42"), o.conn.ID)] != 1 {
		t.Fatalf("counted %v, want 1 under the connection", o.db.counts)
	}
	// Other stuck things the same month: its one check is used up.
	now = now.Add(2 * time.Hour)
	if err := o.s.recoveryCheckFor(ctx, "acme/app", ownKeyCfg(o.conn.ID, 1), ownKeyFacts(now, watchdog.ApprovedNotMerged)); err != nil {
		t.Fatal(err)
	}
	if n := len(o.asked()); n != 1 {
		t.Fatalf("asked %d times past the connection's checks a month", n)
	}
	if strings.Contains(o.logs.String(), ownKeyTestKey) {
		t.Fatalf("the key is in the logs:\n%s", o.logs.String())
	}
}

// A key that is gone, can't be opened, or isn't the repository's own
// organization's is never asked: the error says so without the key, and
// recovery tells with the rules' words.
func TestRecoveryOwnKeyFailsClosed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		conn   string
		change func(o *ownKeySite)
	}{
		"gone":                   {conn: "c-removed"},
		"unsealed":               {change: func(o *ownKeySite) { o.conn.SealedSecret = []byte("not sealed") }},
		"no secret":              {change: func(o *ownKeySite) { o.conn.SealedSecret = nil }},
		"another organization's": {change: func(o *ownKeySite) { o.conn.LevelID = store.OrgKey("github.com", "77") }},
		"not a model":            {change: func(o *ownKeySite) { o.conn.Integration = "webhook" }},
		"wrong seal": {change: func(o *ownKeySite) {
			other, _ := secret.NewSealer("another server's key: at least thirty-two characters")
			b, _ := json.Marshal(map[string]string{"key": ownKeyTestKey})
			o.conn.SealedSecret = other.Seal(o.conn.ID, string(b))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
			o := newOwnKeySite(t, &now)
			if tc.change != nil {
				tc.change(o)
				o.conns.rows[o.conn.ID] = o.conn
			}
			conn := tc.conn
			if conn == "" {
				conn = o.conn.ID
			}
			ctx := context.Background()
			_, err := o.s.Recovery.Models.Ask(ctx, "acme/app", conn, "system", "user")
			if err == nil {
				t.Fatal("asked")
			}
			if strings.Contains(err.Error(), ownKeyTestKey) || strings.Contains(err.Error(), "http") {
				t.Fatalf("the error shows a secret or an address: %v", err)
			}
			facts := ownKeyFacts(now, watchdog.IdleTeam)
			if err := o.s.recoveryCheckFor(ctx, "acme/app", ownKeyCfg(conn, 10), facts); err != nil {
				t.Fatal(err)
			}
			if n := len(o.asked()); n != 0 {
				t.Fatalf("the provider was asked %d times", n)
			}
			c, _, _ := o.db.LastRecoveryCheck(ctx, "acme/app")
			if c.Open() || c.Action != string(recovery.AskPerson) {
				t.Fatalf("saved check: %+v", c)
			}
			if o.s.recoveryHeldLine(ctx, "acme/app", recovery.StuckKey(facts), now) != "" {
				t.Fatal("a cause was told without an answer")
			}
			if strings.Contains(o.logs.String(), ownKeyTestKey) {
				t.Fatalf("the key is in the logs:\n%s", o.logs.String())
			}
		})
	}
}

// Its name is plain words, never the key or an address.
func TestRecoveryOwnKeyName(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	o := newOwnKeySite(t, &now)
	if got := o.s.Recovery.Models.Name(o.conn.ID); got != "your model key" {
		t.Fatalf("name %q", got)
	}
}

// Rules offers a saved model key only where this server can ask it, so a
// choice there is never one that quietly uses rules (TestModelKeyAddAndShow
// shows it offered where it can).
func TestRulesOffersOwnKeysOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	o, _ := modelKeySite(t)
	o.app.Recovery.Models = nil
	if code, page := o.post(modelKeyForm, form("provider", fakeModelName, "model", "small-1", "key", "sk-secret-value-wxyz")); code != http.StatusOK {
		t.Fatalf("add: %d\n%s", code, page)
	}
	_, page := o.get("/w/acme/defaults?open=helper")
	wantIn(t, "rules", page, "None, only the rules")
	wantNotIn(t, "rules", page, "Your own model key: small-1")
}

// With the hosted model's checks used up this month, the fallback (#263)
// asks the organization's own key through this asker, counted under it.
func TestRecoveryHostedFallsBackToTheOwnKey(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	o := newOwnKeySite(t, &now)
	hosted := &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`, perMonth: 1}
	o.s.Recovery.Hosted = hosted
	o.db.counts = map[string]int{"hosted:acme": 1}
	cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted), ChecksAMonth: 5}}
	facts := ownKeyFacts(now, watchdog.IdleTeam)
	if err := o.s.recoveryCheckFor(context.Background(), "acme/app", cfg, facts); err != nil {
		t.Fatal(err)
	}
	if len(hosted.asked) != 0 {
		t.Fatal("the hosted model was asked past its checks")
	}
	if got := o.asked(); len(got) != 1 || got[0] != "Bearer "+ownKeyTestKey {
		t.Fatalf("the provider was asked with %q", got)
	}
	if o.db.counts[askwho.CountKey(askwho.CountModel, store.OrgKey("github.com", "42"), o.conn.ID)] != 1 {
		t.Fatalf("counted %v, want 1 under the connection", o.db.counts)
	}
	if strings.Contains(o.logs.String(), ownKeyTestKey) {
		t.Fatal("the key is in the logs")
	}
}

// A repository naming another organization's key (or one that is gone)
// never asks it and never spends any of its checks: the pick is rules.
func TestRecoveryOtherOrgsKeyIsNeverCounted(t *testing.T) {
	t.Parallel()
	for name, conn := range map[string]string{"another organization's": "", "gone": "c-removed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
			o := newOwnKeySite(t, &now)
			if conn == "" {
				// The key belongs to organization 77; acme/app is 42's.
				o.conn.LevelID = store.OrgKey("github.com", "77")
				o.conns.rows[o.conn.ID] = o.conn
				conn = o.conn.ID
			}
			if err := o.s.recoveryCheckFor(context.Background(), "acme/app", ownKeyCfg(conn, 1000), ownKeyFacts(now, watchdog.IdleTeam)); err != nil {
				t.Fatal(err)
			}
			if n := len(o.asked()); n != 0 {
				t.Fatalf("asked %d times", n)
			}
			if len(o.db.counts) != 0 {
				t.Fatalf("counted %v, want nothing", o.db.counts)
			}
			c, _, _ := o.db.LastRecoveryCheck(context.Background(), "acme/app")
			if c.Open() || c.Helper != string(recovery.HelperRules) {
				t.Fatalf("saved check: %+v", c)
			}
		})
	}
}

// ownerOnlyStore is a launcher store that keeps only the owner IDs
// recorded from the code host's deliveries.
type ownerOnlyStore struct {
	LauncherStore
	*fakeRepoOwners
}

// With the repository's owner not kept in memory (after a restart), its
// organization comes from the owner ID recorded from deliveries: one
// database read, no wait on the code host. With none recorded, the key
// isn't asked, and the error says the organization isn't known yet.
func TestRecoveryOwnKeyOwnerFromDeliveries(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		owners map[string]store.RepoOwners
		asked  int
	}{
		"recorded":     {owners: map[string]store.RepoOwners{"acme": {IDs: []int64{42}}}, asked: 1},
		"not recorded": {owners: map[string]store.RepoOwners{}},
		"disagree":     {owners: map[string]store.RepoOwners{"acme": {IDs: []int64{42, 43}}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
			o := newOwnKeySite(t, &now)
			// A code host that never has the repository: only the saved
			// owner IDs can name its organization.
			gh := httptest.NewServer(http.NotFoundHandler())
			t.Cleanup(gh.Close)
			o.s.GitHub = &github.Client{BaseURL: gh.URL, HTTP: gh.Client()}
			o.s.levelsRepoOf = nil
			o.s.Launch.Store = ownerOnlyStore{fakeRepoOwners: &fakeRepoOwners{owners: tc.owners}}
			o.conn.LevelID = store.OrgKey(o.s.GitHub.Host(), "42")
			o.conns.rows[o.conn.ID] = o.conn
			_, err := o.s.Recovery.Models.Ask(context.Background(), "acme/app", o.conn.ID, "system", "user")
			if n := len(o.asked()); n != tc.asked {
				t.Fatalf("asked %d, want %d (err %v)", n, tc.asked, err)
			}
			if tc.asked == 0 && (err == nil || !strings.Contains(err.Error(), "doesn't know this repository's organization yet")) {
				t.Fatalf("err %v", err)
			}
		})
	}
}

// Rules shows the helper a check would really use: a chosen key that
// isn't among the organization's saved keys any more shows Rules only.
func TestRecoveryHelperInUseNeedsTheSavedKey(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	o := newOwnKeySite(t, &now)
	c := &levelCall{orgHost: "github.com", orgOwnerID: "42", target: levelTarget{Owner: "acme"}}
	ctx := context.Background()
	if got := o.s.recoveryHelperInUse(ctx, c, "model:"+o.conn.ID); got != "Your own model key" {
		t.Fatalf("saved key shows %q", got)
	}
	if got := o.s.recoveryHelperInUse(ctx, c, "model:c-removed"); got != "Rules only" {
		t.Fatalf("removed key shows %q", got)
	}
}
