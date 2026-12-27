package web

import (
	"context"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
)

// histLevels is fakeLevels that also keeps each setting's history, as the
// database does: what a save replaced, newest first.
type histLevels struct {
	*fakeLevels
	hmu  sync.Mutex
	hist map[levels.Setting][]store.HistoryEntry
}

func (h *histLevels) Save(ctx context.Context, level levels.Ref, who store.Who, changes []store.Change) (int64, error) {
	h.fakeLevels.mu.Lock()
	old := map[levels.Setting]levels.Entry{}
	if h.fakeLevels.repo != nil {
		maps.Copy(old, h.fakeLevels.repo.Level.Settings)
	}
	h.fakeLevels.mu.Unlock()
	v, err := h.fakeLevels.Save(ctx, level, who, changes)
	if err != nil {
		return v, err
	}
	h.hmu.Lock()
	defer h.hmu.Unlock()
	for _, c := range changes {
		e := store.HistoryEntry{Version: v, ValueBefore: old[c.Setting].Value, LockBefore: old[c.Setting].Lock, Summary: c.Summary}
		h.hist[c.Setting] = append([]store.HistoryEntry{e}, h.hist[c.Setting]...)
	}
	return v, nil
}

func (h *histLevels) SaveAsServer(ctx context.Context, level levels.Ref, changes []store.Change) (int64, error) {
	return h.Save(ctx, level, store.ServerWho, changes)
}

func (h *histLevels) History(_ context.Context, _ levels.Ref, s levels.Setting) ([]store.HistoryEntry, error) {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	return slices.Clone(h.hist[s]), nil
}

func (h *histLevels) LevelsBelow(context.Context, levels.Ref, levels.Setting) (store.Below, error) {
	return store.Below{}, nil
}

// undoSite is the Rules page signed in as an admin with settings kept at
// levels and their history. A client that doesn't follow redirects.
func undoSite(t *testing.T) (*httptest.Server, *Server, *prHost, *histLevels, *http.Client) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	hl := &histLevels{fakeLevels: &fakeLevels{version: 1}, hist: map[levels.Setting][]store.HistoryEntry{}}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return hl })
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return srv, app, h, hl, &nc
}

// undoPost sends form to path and answers its status and Location.
func undoPost(t *testing.T, c *http.Client, site, path string, form url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Header.Get("Location")
}

// undoPick presses answer name on the Merging page as it is now.
func undoPick(t *testing.T, c *http.Client, site, name string, extra url.Values) (int, string) {
	t.Helper()
	_, b := get(t, c, site+"/r/acme/app/rules?open=more")
	form := url.Values{"action": {"answer:" + name}, "v": {rulesVersionOn(t, b)}}
	for k, v := range extra {
		form[k] = v
	}
	return undoPost(t, c, site, "/r/acme/app/settings/merge", form)
}

var undoForm = regexp.MustCompile(`(?s)<form method="post" action="/r/acme/app/rules/undo"[^>]*>(.*?)</form>`)

// undoFields are the hidden fields of the Undo (or "Use it") form on page.
func undoFields(page string) url.Values {
	m := undoForm.FindStringSubmatch(page)
	if m == nil {
		return nil
	}
	out := url.Values{}
	for _, f := range regexp.MustCompile(`<input type="hidden" name="(\w+)" value="([^"]*)">`).FindAllStringSubmatch(m[1], -1) {
		out.Set(f[1], html.UnescapeString(f[2]))
	}
	return out
}

// An earlier value in a link reads back in words only as a value its setting
// can have; free text never reads back.
func TestWasLink(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		setting     levels.Setting
		link, words string
	}{
		{levels.ClaimMinutes, "60", "60"},
		{levels.Agents, "1-3", "1 to 3"},
		{levels.Planner, "questions", "questions"},
	} {
		if words, ok := wasFromLink(tc.setting, tc.link); !ok || words != tc.words {
			t.Fatalf("%s %q: words %q %v, want %q", tc.setting, tc.link, words, ok, tc.words)
		}
	}
	for _, raw := range []string{"", "own ", "Sign in", "1-", "-1-3"} {
		if _, ok := wasFromLink(levels.Agents, raw); ok {
			t.Fatalf("agents %q read", raw)
		}
	}
	if w, ok := wasFromLink(levels.Merge, answerOwn); !ok || w != "Your own rules" {
		t.Fatalf("merge own: %q %v", w, ok)
	}
	if _, ok := wasFromLink(levels.Label, "ready"); ok {
		t.Fatal("free text read from a link")
	}
}

// normalSaveLooser is the "Looser:" lines a normal save at the repository's
// level (the settings API's PUT or DELETE, changeLevel) shows for change.
func normalSaveLooser(t *testing.T, app *Server, change store.Change) []string {
	t.Helper()
	ctx := context.Background()
	c := app.undoCall(ctx, httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil), "acme/app")
	d, ok := levels.Lookup(change.Setting)
	if c == nil || !ok {
		t.Fatalf("no level for %s", change.Setting)
	}
	ck, p := app.checkLevelChange(ctx, c, d, change)
	if p != nil {
		t.Fatalf("normal save of %s: %s", change.Setting, p.detail)
	}
	return ck.allLooser()
}

// assertAsksOnce checks that page asks with exactly lines, each shown once,
// and that "Use it" confirms exactly them.
func assertAsksOnce(t *testing.T, page string, lines []string) url.Values {
	t.Helper()
	if len(lines) == 0 {
		t.Fatal("a normal save shows no Looser: lines")
	}
	for _, l := range lines {
		if n := strings.Count(page, html.EscapeString(l)); n != 1 {
			t.Fatalf("line %q shown %d times:\n%s", l, n, page)
		}
	}
	use := undoFields(page)
	if use.Get("confirm") != undoKey(lines) {
		t.Fatalf("Use it confirms other lines than %q: %v", lines, use)
	}
	return use
}

// undoFailClosed adds a line whenever an undo may be looser and the checked
// change's own lines don't say so, and never one they say already.
func TestUndoFailClosed(t *testing.T) {
	t.Parallel()

	merge, _ := levels.Lookup(levels.Merge)
	perHour, _ := levels.Lookup(levels.MaxPerHour)
	strict, loose := levelsNever, levelsReviewer
	if strict.Validate() != nil || loose.Validate() != nil {
		t.Fatal("test policies don't validate")
	}
	var looseLines []string
	for _, ch := range mergerule.ChangesLines(strict, loose) {
		if ch.Kind == mergerule.ChangeLooser {
			looseLines = append(looseLines, ch.Text)
		}
	}
	if len(looseLines) == 0 {
		t.Fatal("test policies: loose isn't looser")
	}
	have := []string{"Looser: something the normal save said."}
	for _, tc := range []struct {
		name    string
		d       levels.Def
		have    []string
		cur, to any
		unread  bool
		want    []string
	}{
		{"can't be read", perHour, nil, 2, 5, true, []string{inForceLooserText}},
		{"can't be read, said already", perHour, []string{inForceLooserText}, 2, 5, true, nil},
		{"merge rules not rules", merge, have, "x", loose, false, []string{undoCantCompareText}},
		{"merge rules that don't validate", merge, have, strict, mergerule.Policy{Rules: []mergerule.Rule{{Name: "x"}}}, false, []string{undoCantCompareText}},
		{"merge rules, said already", merge, have, strict, loose, false, nil},
		{"merge rules looser, nothing said", merge, nil, strict, loose, false, looseLines},
		{"merge rules stricter", merge, nil, loose, strict, false, nil},
		{"setting looser, nothing said", perHour, nil, 2, 5, false, []string{"Looser: Merges per hour goes back to 5 (now 2)."}},
		{"setting looser, said already", perHour, have, 2, 5, false, nil},
		{"setting stricter", perHour, nil, 5, 2, false, nil},
	} {
		if got := undoFailClosed(tc.d, tc.have, tc.cur, tc.to, tc.unread); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
