package sim

// The fake GitHub App (#4289): the parts of the App API Mergepace reads to
// know where it is installed and to get its tokens, served by the fake code
// host, so the server runs its merge rules check loop and its startup
// reconcile as with a real App (checksOn is true). It is an httptest fake:
// nothing here reaches a real host.

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
)

// simAppID is the fake App's ID.
const simAppID = 4242

var (
	appKeyOnce sync.Once
	appKey     *rsa.PrivateKey
	appKeyErr  error
)

// simAppKey is the key the fake App signs with (made once: the fake host
// never checks the signature).
func simAppKey() (*rsa.PrivateKey, error) {
	appKeyOnce.Do(func() { appKey, appKeyErr = rsa.GenerateKey(rand.Reader, 2048) })
	return appKey, appKeyErr
}

// newApp is the App a server copy uses against the fake host, on the run's
// clock.
func (s *runState) newApp() (*ghapp.App, error) {
	key, err := simAppKey()
	if err != nil {
		return nil, err
	}
	a := ghapp.New(simAppID, key, s.host.URL())
	a.HTTP, a.Now = s.host.Client(), s.clock.now
	return a, nil
}

// installID is the fake App's installation ID on owner's repositories.
func installID(owner string) int64 { return accountID(owner) + 1_000_000 }

// serveApp answers the App's own calls (GET /app, the installations and
// their tokens and repositories, and a repository's installation). It
// reports whether the call was one of them. They aren't Mergepace's calls
// on a repository, so they count against no installation's limits.
func (h *Host) serveApp(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	var owners []string
	h.mu.Lock()
	seen := map[string]bool{}
	for _, rp := range h.repos {
		o, _, _ := strings.Cut(rp.name, "/")
		if !seen[o] {
			seen[o] = true
			owners = append(owners, o)
		}
	}
	h.mu.Unlock()
	sort.Strings(owners)
	perms := jsonObj{"checks": "write", "contents": "read", "issues": "write", "pull_requests": "write", "statuses": "read", "metadata": "read"}
	reply := func(code int, v any) bool {
		writeJSON(w, code, v)
		return true
	}
	get := r.Method == http.MethodGet
	switch {
	case p == "/app" && get:
		return reply(200, jsonObj{"id": simAppID, "slug": "mergepace-sim", "permissions": perms})
	case p == "/app/installations" && get:
		list := []any{}
		for _, o := range owners {
			list = append(list, jsonObj{"id": installID(o), "account": account(o)})
		}
		return reply(200, list)
	case p == "/app/installation-requests" && get:
		// Every simulated account is installed already: nobody waits for
		// an owner's yes.
		return reply(200, []any{})
	case strings.HasPrefix(p, "/app/installations/") && strings.HasSuffix(p, "/access_tokens") && r.Method == http.MethodPost:
		// Every token is Mergepace's own (serverToken): its calls are
		// counted per installation by that.
		return reply(201, jsonObj{"token": serverToken, "expires_at": h.now().Add(time.Hour)})
	case p == "/installation/repositories" && get:
		list := []any{}
		h.mu.Lock()
		names := make([]string, 0, len(h.repos))
		for _, rp := range h.repos {
			names = append(names, rp.name)
		}
		h.mu.Unlock()
		sort.Strings(names)
		for _, n := range names {
			list = append(list, jsonObj{"full_name": n})
		}
		return reply(200, jsonObj{"total_count": len(list), "repositories": list})
	}
	rest, ok := strings.CutPrefix(p, "/repos/")
	parts := strings.Split(rest, "/")
	if ok && len(parts) == 3 && parts[2] == "installation" && get {
		h.mu.Lock()
		_, there := h.repos[strings.ToLower(parts[0]+"/"+parts[1])]
		h.mu.Unlock()
		if !there {
			return reply(404, jsonObj{"message": "Not Found"})
		}
		return reply(200, jsonObj{"id": installID(parts[0]), "permissions": perms,
			"html_url": fmt.Sprintf("https://sim.invalid/settings/installations/%d", installID(parts[0]))})
	}
	return false
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	raw, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	w.Write(raw)
}

// checkPostCount is how many check runs the App has created or changed.
func (h *Host) checkPostCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.checkPosts
}
