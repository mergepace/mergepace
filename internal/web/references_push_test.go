package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

// pushRefsDB is the saved git references of one repository (ID 42 on
// host), and the pushes noted on them.
type pushRefsDB struct {
	LauncherStore
	host  string
	refs  []store.StoredReference
	fail  atomic.Bool
	mu    sync.Mutex
	asked []string // host/id of each ReferencesTo
	noted []pushNote
}

type pushNote struct {
	ids  []int64
	push store.ReferencePush
}

func (f *pushRefsDB) ReferencesTo(_ context.Context, host, repoID string) ([]store.StoredReference, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, host+"/"+repoID)
	if host != f.host || repoID != "42" {
		return nil, nil
	}
	return f.refs, nil
}

func (f *pushRefsDB) NoteReferencePush(_ context.Context, ids []int64, push store.ReferencePush, _ time.Time) error {
	if f.fail.Load() {
		return errors.New("database gone")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noted = append(f.noted, pushNote{ids, push})
	return nil
}

func (f *pushRefsDB) take() []pushNote {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.noted
	f.noted = nil
	return n
}

// A push to the branch a git reference reads asks for its read, found by
// the repository's ID: with the pushed commit and who pushed it when the
// branch requires reviews (so the pin moves to it), without when it
// doesn't or its protection can't be read (the new version is held).
// Other branches, wikis and other repositories ask for nothing and read
// no protection; a database that can't be written has the delivery tried
// again.
func TestPushAsksForReferenceReads(t *testing.T) {
	t.Parallel()
	var rules atomic.Value // the rules on every branch
	rules.Store(`[{"type":"pull_request","parameters":{"required_approving_review_count":1}}]`)
	var calls atomic.Int32
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body := rules.Load().(string)
		if body == "refused" {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
			return
		}
		// Classic protection isn't listed: not protected (404).
		githubtest.Routes{
			"/repos/acme/handbook/rules/branches/main":    body,
			"/repos/acme/handbook/rules/branches/release": body,
		}.ServeHTTP(w, r)
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	s, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ref := func(id int64, address string) store.StoredReference {
		return store.StoredReference{ID: id, Level: store.RefLevelRepository, Repo: "acme/app", Org: "acme",
			Reference: agentrules.Reference{Source: "git", Address: address, Title: "Doc"}}
	}
	// The addresses still say "handbook-old": the repository was renamed,
	// and its ID is what counts.
	db := &pushRefsDB{host: strings.ToLower(client.Host()), refs: []store.StoredReference{
		ref(1, "acme/handbook-old:docs/rules.md"), ref(2, "acme/handbook-old:docs@release"), ref(3, "acme/handbook-old.wiki"),
	}}
	s.Launch.Store = db
	s.WebhookSecret = "s3"
	site := serveApp(t, s)
	push := func(id, ref, sender string, want int) {
		t.Helper()
		body := `{"ref":"` + ref + `","after":"c2","repository":{"id":` + id + `,"full_name":"acme/handbook","default_branch":"main"},` +
			`"sender":{"login":"` + sender + `"},"commits":[]}`
		if code := deliver(t, site.URL, "push", body, sign("s3", body)); code != want {
			t.Fatalf("push to %s: %d, want %d", ref, code, want)
		}
	}
	by := "push to protected main by octo"
	for _, c := range []struct {
		name, repo, ref, rules string
		want                   []pushNote
		readsProtection        bool
	}{
		{"protected default branch", "42", "refs/heads/main", "", []pushNote{{[]int64{1}, store.ReferencePush{Head: "c2", By: by}}}, true},
		{"named branch, unprotected", "42", "refs/heads/release", "[]", []pushNote{{[]int64{2}, store.ReferencePush{}}}, true},
		{"protection unreadable", "42", "refs/heads/main", "refused", []pushNote{{[]int64{1}, store.ReferencePush{}}}, true},
		{"another branch", "42", "refs/heads/feature", "", nil, false},
		{"a tag", "42", "refs/tags/main", "", nil, false},
		{"another repository", "99", "refs/heads/main", "", nil, false},
	} {
		if c.rules != "" {
			rules.Store(c.rules)
		}
		before := calls.Load()
		push(c.repo, c.ref, "octo", http.StatusNoContent)
		if got := db.take(); !slices.EqualFunc(got, c.want, func(a, b pushNote) bool { return slices.Equal(a.ids, b.ids) && a.push == b.push }) {
			t.Errorf("%s: noted %+v, want %+v", c.name, got, c.want)
		}
		if read := calls.Load() > before; read != c.readsProtection {
			t.Errorf("%s: protection read %v, want %v", c.name, read, c.readsProtection)
		}
		rules.Store(`[{"type":"pull_request","parameters":{"required_approving_review_count":1}}]`)
	}
	// A login that can't be shown as it is isn't.
	push("42", "refs/heads/main", "<b>octo</b>", http.StatusNoContent)
	if got := db.take(); len(got) != 1 || got[0].push.By != "push to protected main" {
		t.Errorf("odd login: %+v", got)
	}
	db.fail.Store(true)
	push("42", "refs/heads/main", "octo", http.StatusServiceUnavailable)
}
