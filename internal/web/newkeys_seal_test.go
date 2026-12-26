package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// memNewKeys keeps the keys waiting to be shown once in memory, as the
// database does.
type memNewKeys struct {
	SignInStore
	mu   sync.Mutex
	keys map[string]store.NewKey
}

func (m *memNewKeys) KeepNewKey(_ context.Context, k store.NewKey, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys == nil {
		m.keys = map[string]store.NewKey{}
	}
	m.keys[k.ID] = k
	return nil
}

func (m *memNewKeys) GetNewKey(_ context.Context, id string) (store.NewKey, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[id]
	return k, ok, nil
}

func (m *memNewKeys) DeleteNewKey(_ context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.keys[id]
	delete(m.keys, id)
	return ok, nil
}

func (m *memNewKeys) TakeDeviceNotices(context.Context, string) ([]string, error) { return nil, nil }

func (m *memNewKeys) SetupCodes(context.Context, string, time.Time) ([]store.SetupCode, error) {
	return nil, nil
}

// only returns the one key kept, and how many there are.
func (m *memNewKeys) only() (store.NewKey, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range m.keys {
		return k, len(m.keys)
	}
	return store.NewKey{}, 0
}

// keepAndCookie keeps a new key for acme/app on app and returns the
// browser's cookie for it.
func keepAndCookie(t *testing.T, app *Server, tok string) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	app.keepNewKey(rec, httptest.NewRequest(http.MethodPost, "/", nil), newKey{Token: tok, Expires: app.Now().Add(time.Hour), Repo: "acme/app"})
	for _, c := range rec.Result().Cookies() {
		if c.Name == newKeyCookie {
			return c
		}
	}
	t.Fatal("no cookie for the new key")
	return nil
}

// takeWith takes the key waiting under cookie on app's Agents tab.
func takeWith(app *Server, cookie *http.Cookie) (k newKey, ok, gone bool, w *httptest.ResponseRecorder, err error) {
	r := httptest.NewRequest(http.MethodGet, "/r/acme/app/agents", nil)
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	k, ok, gone, err = app.takeNewKey(w, r, "acme/app")
	return k, ok, gone, w, err
}

// On a hosted server, an access key waiting to be shown once is sealed with
// its organization's key: the server key alone doesn't open it (#4221).
func TestNewKeySealedWithOrgKey(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	app.Launch.Sealer, _ = secret.NewSealer(testKey)
	keys := &memOrgKeys{}
	app.Launch.Sealer.UseOrgKeys(keys, true)
	db := &memNewKeys{}
	app.SignIns = func() SignInStore { return db }

	cookie := keepAndCookie(t, app, "mp_key")
	saved, n := db.only()
	if n != 1 {
		t.Fatalf("%d keys kept in the database, want 1", n)
	}
	if keys.byOrg["acme"] == "" {
		t.Fatalf("no key made for the organization: %v", keys.byOrg)
	}
	serverOnly, _ := secret.NewSealer(testKey)
	if _, err := serverOnly.Open(newKeySealID(saved.ID), saved.Token); err == nil {
		t.Fatal("the waiting key opens with the server key alone, want its organization's key needed")
	}
	if k, ok, gone, _, err := takeWith(app, cookie); !ok || gone || err != nil || k.Token != "mp_key" {
		t.Fatalf("shown %v (%q), gone %v, err %v; want the key shown", ok, k.Token, gone, err)
	}
}

// When the organization's key can't be read to seal a new key, it isn't
// kept in the database (never sealed with the server key in its place):
// this copy keeps it in memory and shows it.
func TestNewKeyNotSealedWithServerKey(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	app.Launch.Sealer, _ = secret.NewSealer(testKey)
	app.Launch.Sealer.UseOrgKeys(&memOrgKeys{fail: true}, true)
	db := &memNewKeys{}
	app.SignIns = func() SignInStore { return db }

	cookie := keepAndCookie(t, app, "mp_key")
	if _, n := db.only(); n != 0 {
		t.Fatalf("%d keys kept in the database without the organization's key, want none", n)
	}
	if k, ok, _, _, err := takeWith(app, cookie); !ok || err != nil || k.Token != "mp_key" {
		t.Fatalf("shown %v (%q), err %v; want this copy to show it", ok, k.Token, err)
	}
}

// A waiting key no key opens is never shown: it is removed and its cookie
// is cleared, so the page says it can't be shown any more. While its
// organization's key can't be read, it stays for the next visit. Each is
// another server copy sharing the database, so no opened key is kept in
// its memory.
func TestNewKeyThatCantBeOpened(t *testing.T) {
	t.Parallel()

	db := &memNewKeys{}
	copyWith := func(keys *memOrgKeys) *Server {
		_, app := connectorApp(t, "write")
		app.Launch.Sealer, _ = secret.NewSealer(testKey)
		app.Launch.Sealer.UseOrgKeys(keys, true)
		app.SignIns = func() SignInStore { return db }
		return app
	}
	cookie := keepAndCookie(t, copyWith(&memOrgKeys{}), "mp_key")

	// The organization's key can't be read now: kept, not gone.
	if _, ok, gone, w, err := takeWith(copyWith(&memOrgKeys{fail: true}), cookie); ok || gone || err == nil || len(w.Result().Cookies()) != 0 {
		t.Fatalf("org key unreadable: shown %v, gone %v, err %v, cookies %v; want kept, and an error", ok, gone, err, w.Result().Cookies())
	}
	if _, n := db.only(); n != 1 {
		t.Fatal("org key unreadable: the waiting key was removed")
	}

	// Its organization's key deleted: not shown, removed, gone.
	k, ok, gone, w, err := takeWith(copyWith(&memOrgKeys{}), cookie)
	if ok || !gone || err != nil || k.Token != "" {
		t.Fatalf("can't be opened: shown %v (%q), gone %v, err %v; want gone", ok, k.Token, gone, err)
	}
	if c := w.Result().Cookies(); len(c) != 1 || c[0].MaxAge >= 0 {
		t.Fatalf("can't be opened: cookies %v, want the key's cookie cleared", c)
	}
	if _, n := db.only(); n != 0 {
		t.Fatal("a key that can't be opened was left waiting")
	}
}

// The Agents tab says a key that can't be opened can't be shown, and what
// to do next.
func TestAgentsTabSaysNewKeyCantBeOpened(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	withPermission(t, app, "write")
	c, _ := signIn(t, site, "good")
	app.Launch.Sealer, _ = secret.NewSealer(testKey)
	other, _ := secret.NewSealer(strings.Repeat("0123456789abcdef", 4))
	h := signInHash("waiting")
	db := &memNewKeys{keys: map[string]store.NewKey{h: {ID: h, Token: other.Seal(newKeySealID(h), "mp_key"),
		Repo: "acme/app", Login: "octo", UserID: 1, Made: app.Now()}}}
	app.SignIns = func() SignInStore { return db }
	u, _ := url.Parse(site.URL + "/r/acme/app/agents")
	c.Jar.SetCookies(u, []*http.Cookie{{Name: newKeyCookie, Value: "waiting", Path: "/r/acme/app/agents"}})
	_, page := get(t, c, u.String())
	if strings.Contains(page, "mp_key") {
		t.Fatal("a key that can't be opened was shown")
	}
	if !strings.Contains(page, "The key you just made can't be shown any more.") || !strings.Contains(page, "make a new one") {
		t.Fatalf("the Agents tab doesn't say the key can't be shown and what to do:\n%s", page)
	}
}
