package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// #1234: a pick asks first whenever anything gets looser, by the answers'
// sentences or by the line-by-line comparison (with review.* and the
// brake), and for a kind of change it doesn't know (fail closed).
func TestAnswerLinesFailClosed(t *testing.T) {
	t.Parallel()

	people, docs, tests := mustPreset(t, "people_approve"), mustPreset(t, "only_docs"), mustPreset(t, "tests_pass")
	nothing := []mergerule.Change{{Kind: mergerule.ChangeNothingLooser, Text: "Nothing gets looser."}}

	// Stricter, and the answers' sentences agree: saves at once.
	if lines, ask, err := answerLines(docs, people, nothing, false); err != nil || ask || len(lines) != 0 {
		t.Fatalf("stricter: %v %v %v", lines, ask, err)
	}
	// Looser by the lines although the sentences say nothing is: asks,
	// listing the lines' "Looser:" sentences and not "Nothing gets looser.".
	lines, ask, err := answerLines(people, tests, nothing, false)
	if err != nil || !ask || len(lines) == 0 || !strings.HasPrefix(lines[0], "Looser: ") || slices.Contains(lines, "Nothing gets looser.") {
		t.Fatalf("looser by the lines: %q %v %v", lines, ask, err)
	}
	// Only the brake gets looser: asks, and says so.
	capped := docs
	capped.MaxPerHour = 3
	if lines, ask, err := answerLines(capped, docs, nothing, false); err != nil || !ask || !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "Looser: ") }) {
		t.Fatalf("looser brake: %q %v %v", lines, ask, err)
	}
	// A kind of change this page doesn't know: asks, and shows it.
	odd := append(slices.Clone(nothing), mergerule.Change{Kind: "something_new", Text: "Something new."})
	if lines, ask, err := answerLines(docs, docs, odd, false); err != nil || !ask || !slices.Contains(lines, "Something new.") {
		t.Fatalf("unknown kind: %q %v %v", lines, ask, err)
	}
	// Leaving the repository's own rules: asks, even when nothing is looser.
	if _, ask, _ := answerLines(docs, people, nothing, true); !ask {
		t.Fatal("leaving own rules saved at once")
	}
	// Rules that don't pass Validate are refused, never "nothing looser".
	bad := docs
	bad.Rules = append(slices.Clone(bad.Rules), mergerule.Rule{Then: mergerule.Outcome{Kind: "nope"}})
	if _, _, err := answerLines(docs, bad, nothing, false); err == nil {
		t.Fatal("invalid rules not refused")
	}
}

// Every the yes button form (Settings, the mode, the brake, the admin bypass)
// reads confirm through postedConfirm, so lines a browser sends back with
// "\r\n" still match, and other lines still don't.
func TestPostedConfirmTakesCRLF(t *testing.T) {
	t.Parallel()

	lines := []string{"Looser: one.", "Looser: two."}
	for sent, want := range map[string]bool{
		"Looser: one.\r\nLooser: two.": true,
		"Looser: one.\nLooser: two.":   true,
		"Looser: one.\rLooser: two.":   false,
		"Looser: one.":                 false,
		"":                             false,
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(url.Values{"confirm": {sent}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if got := postedConfirm(r) == looserKey(lines); got != want {
			t.Errorf("confirm %q matches: %v, want %v", sent, got, want)
		}
	}
}

// #1418 item 4: decisions kept from the old found entries are dropped when
// the entries change, not used until they expire; unchanged entries keep
// them.
func TestFoundChangeDropsKeptDecisions(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.pickerHost = foundHost{&pickerFake{head: "c1", paths: []string{"ledger/books.go", "CODEOWNERS"}}, "/ledger/ @acme/money\n"}
	ctx := context.Background()
	keep := func() {
		app.mu.Lock()
		if app.merges == nil {
			app.merges = map[string]*mergeEntry{}
		}
		app.merges["acme/app#42"] = &mergeEntry{at: now, done: make(chan struct{})}
		app.mu.Unlock()
	}
	kept := func() bool {
		app.mu.Lock()
		defer app.mu.Unlock()
		_, ok := app.merges["acme/app#42"]
		return ok
	}
	if !slices.Contains(foundJoined(app, ctx, "acme/app", config.Default(), nil).Merge.RiskyPaths(), "ledger/**") {
		t.Fatal("the found entry isn't joined")
	}
	keep()
	foundJoined(app, ctx, "acme/app", config.Default(), nil)
	if !kept() {
		t.Fatal("unchanged entries dropped the kept decision")
	}

	// A new head with other owners: the decision goes.
	app.pickerHost = foundHost{&pickerFake{head: "c2", paths: []string{"ledger/books.go", "CODEOWNERS"}}, "/vault/ @acme/money\n"}
	now = now.Add(codehost.HeadTTL + time.Second)
	if !slices.Contains(foundJoined(app, ctx, "acme/app", config.Default(), nil).Merge.RiskyPaths(), "vault/**") {
		t.Fatal("the new entry isn't joined")
	}
	if kept() {
		t.Error("the decision made with the old entries is still kept")
	}
}

func TestFoundChangedCap(t *testing.T) {
	t.Parallel()

	var p pickerCache
	if p.foundChanged("acme/app", [32]byte{1}) {
		t.Error("the first entries count as a change")
	}
	if p.foundChanged("ACME/app", [32]byte{1}) || !p.foundChanged("acme/app", [32]byte{2}) {
		t.Error("same entries changed, or new ones didn't")
	}
	for i := range foundSeenMax + 5 {
		p.foundChanged(fmt.Sprint("o/r", i), [32]byte{})
	}
	if p.found.Len() > foundSeenMax {
		t.Errorf("%d kept, cap %d", p.found.Len(), foundSeenMax)
	}
}

// foundJoined is withFound's settings alone.
func foundJoined(app *Server, ctx context.Context, repo string, cfg config.Config, off []string) config.Config {
	got, _ := app.withFound(ctx, repo, cfg, off)
	return got
}

// failingFound is a found-entries store that can't be read.
type failingFound struct{}

func (failingFound) LoadFound(context.Context, string) (codehost.Found, bool, error) {
	return codehost.Found{}, false, errors.New("database down")
}

func (failingFound) UpdateFound(context.Context, string, func(codehost.Found, bool) (codehost.Found, bool)) (codehost.Found, error) {
	return codehost.Found{}, errors.New("database down")
}

// #1418 item 5: while the saved found entries can't be read, every file is
// risky (fail closed) and the decision says why and what to do.
func TestFoundCantLoadSaysWhy(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	app.pickers.own.Saved = func() codehost.FoundStore { return failingFound{} }
	app.pickerHost = foundHost{&pickerFake{head: "c1", paths: []string{"web/app.ts"}}, ""}
	h.mu.Lock()
	h.files = `[{"filename":"web/app.ts"}]`
	h.mu.Unlock()
	app.forgetMerge("acme/app")
	_, out := canMerge(t, srv.URL, 42)
	if out["rule_name"] != mergerule.LineRisky || !strings.Contains(str(out["why"]), "can't read the risky files it found") {
		t.Fatalf("can't load: %v", out)
	}
}

// slowFoundHost is a foundHost whose head read takes delay, or until its ctx
// ends when block is set; entered counts the head reads begun.
type slowFoundHost struct {
	foundHost
	delay   time.Duration
	block   bool
	entered *atomic.Int32
}

func (h slowFoundHost) BranchHead(ctx context.Context, owner, name, branch string) (string, error) {
	if h.entered != nil {
		h.entered.Add(1)
	}
	var wait <-chan time.Time
	if !h.block {
		wait = time.After(h.delay)
	}
	select {
	case <-wait:
		return h.foundHost.BranchHead(ctx, owner, name, branch)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func ledgerHost() foundHost {
	return foundHost{&pickerFake{head: "c1", paths: []string{"ledger/books.go", "CODEOWNERS"}}, "/ledger/ @acme/money\n"}
}

// #1418 item 1: the found entries' read is bounded, but never shorter
// than the tree cache's own read limit, so a slow code host that answers
// within it is still read (shorter, its entries would be dropped: looser).
func TestFoundWaitOutlastsReadTimeout(t *testing.T) {
	t.Parallel()

	if foundWait <= codehost.ReadTimeout {
		t.Errorf("foundWait %v isn't longer than the read limit %v", foundWait, codehost.ReadTimeout)
	}
	var app Server
	if app.foundWaitFor() != foundWait {
		t.Errorf("default limit %v, want %v", app.foundWaitFor(), foundWait)
	}
}

// #1418 item 1: a slow read still joins its entries within the limit; a
// read slower than the limit returns at the limit, with the entries kept
// or saved (none here).
func TestWithFoundSlowRead(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, app, _ := mergeSite(t)
	app.foundWaitTest = 2 * time.Second
	app.pickerHost = slowFoundHost{foundHost: ledgerHost(), delay: 300 * time.Millisecond}
	if !slices.Contains(foundJoined(app, ctx, "acme/app", config.Default(), nil).Merge.RiskyPaths(), "ledger/**") {
		t.Error("a read within the limit isn't joined")
	}

	_, app, _ = mergeSite(t)
	app.foundWaitTest = 200 * time.Millisecond
	app.pickerHost = slowFoundHost{foundHost: ledgerHost(), block: true}
	start := time.Now()
	got := foundJoined(app, ctx, "acme/app", config.Default(), nil)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("a read slower than the limit took %v", d)
	}
	if slices.Contains(got.Merge.RiskyPaths(), "ledger/**") {
		t.Error("an unread entry is joined")
	}
}

// #1418 item 2: a server with no router (the CLI's, tests') still reads
// the found entries through its code host.
func TestWithFoundWithoutRouter(t *testing.T) {
	t.Parallel()

	app, err := New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = nil
	app.pickerHost = ledgerHost()
	if !slices.Contains(foundJoined(app, context.Background(), "acme/app", config.Default(), nil).Merge.RiskyPaths(), "ledger/**") {
		t.Error("no router: the found entry isn't joined")
	}
}

// #1418 item 1: mergeAllowed reads the found entries under its caller's
// ctx, so it returns when that ends rather than at foundWait.
func TestMergeAllowedFollowsCtx(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	var entered atomic.Int32
	app.pickerHost = slowFoundHost{foundHost: ledgerHost(), block: true, entered: &entered}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		app.mergeAllowed(ctx, mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: "passing",
			Decision: mergeAnswerAllowed(), byAgent: true, changesKnown: true, tasks: []string{"claude/x"}})
	}()
	waitUntil(t, "the found entries' read", func() bool { return entered.Load() != 0 })
	cancel() // the caller's ctx ends while the read is blocked: mergeAllowed returns with it
	<-returned
	if entered.Load() == 0 {
		t.Fatal("the found entries weren't read")
	}
	if got := merges(h); len(got) != 0 {
		t.Errorf("merged with the found entries unread: %v", got)
	}
}

// decideMerge reads with its own deadline (callers share the read), but a
// caller whose ctx ends stops waiting on it.
func TestDecideMergeWaiterFollowsCtx(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	var entered atomic.Int32
	app.pickerHost = slowFoundHost{foundHost: ledgerHost(), block: true, entered: &entered}
	app.foundWaitTest = 3 * time.Second
	first := make(chan struct{})
	go func() { defer close(first); app.decideMerge(context.Background(), "acme/app", 42) }()
	waitUntil(t, "the found entries' read", func() bool { return entered.Load() != 0 })
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the caller's ctx has ended: it stops waiting on the read that is still blocked
	if _, err := app.decideMerge(ctx, "acme/app", 42); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v, want the caller's ctx error", err)
	}
	<-first
}

// The "can't read" note goes only on the Risky files line, not on a rule
// people wrote with "**" themselves.
func TestFoundUnknownRuleIsTheRiskyLine(t *testing.T) {
	t.Parallel()

	all := mergerule.Cond{Touches: []string{"docs/**", settings.Unknown}}
	if !foundUnknownRule(mergerule.Rule{Name: mergerule.LineRisky, When: all}) {
		t.Error("the Risky files line with every file isn't matched")
	}
	if foundUnknownRule(mergerule.Rule{Name: "Everything", When: all}) {
		t.Error("a rule people wrote is matched")
	}
	if foundUnknownRule(mergerule.Rule{Name: mergerule.LineRisky, When: mergerule.Cond{Touches: []string{"docs/**"}}}) {
		t.Error("the Risky files line without every file is matched")
	}
}

// okFound is a found-entries store that answers, with nothing saved.
type okFound struct{}

func (okFound) LoadFound(context.Context, string) (codehost.Found, bool, error) {
	return codehost.Found{}, false, nil
}

func (okFound) UpdateFound(_ context.Context, _ string, f func(codehost.Found, bool) (codehost.Found, bool)) (codehost.Found, error) {
	got, _ := f(codehost.Found{}, false)
	return got, nil
}

// switchFound is a found-entries store that fails until ok is set.
type switchFound struct{ ok *atomic.Bool }

func (s switchFound) LoadFound(ctx context.Context, repo string) (codehost.Found, bool, error) {
	if s.ok.Load() {
		return okFound{}.LoadFound(ctx, repo)
	}
	return failingFound{}.LoadFound(ctx, repo)
}

func (s switchFound) UpdateFound(ctx context.Context, repo string, f func(codehost.Found, bool) (codehost.Found, bool)) (codehost.Found, error) {
	if s.ok.Load() {
		return okFound{}.UpdateFound(ctx, repo, f)
	}
	return failingFound{}.UpdateFound(ctx, repo, f)
}

// hookTransport calls hook before each request to the git host.
type hookTransport struct {
	base http.RoundTripper
	hook func(*http.Request)
}

func (h hookTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	h.hook(r)
	return h.base.RoundTrip(r)
}

// #1472 item 1: a decision says why every file counted as risky from its
// own read of the found entries, not from whatever read came last: here
// another read loads them while the decision reads the pull request.
func TestFoundCantLoadFromOwnRead(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	var ok atomic.Bool
	var clock atomic.Int64
	clock.Store(t0Found.UnixNano())
	app.pickers.own.Saved = func() codehost.FoundStore { return switchFound{&ok} }
	app.trees().Now = func() time.Time { return time.Unix(0, clock.Load()) } // after trees() sets its own
	app.pickerHost = foundHost{&pickerFake{head: "c1", paths: []string{"web/app.ts"}}, ""}
	h.mu.Lock()
	h.files = `[{"filename":"web/app.ts"}]`
	h.mu.Unlock()
	var once sync.Once
	base := app.GitHub.HTTP
	app.GitHub.HTTP = &http.Client{Transport: hookTransport{base.Transport, func(r *http.Request) {
		if !strings.Contains(r.URL.Path, "/pulls/42") {
			return
		}
		once.Do(func() {
			// The database answers again and another read loads the
			// entries, after this decision's own read couldn't.
			ok.Store(true)
			clock.Add(int64(codehost.HeadTTL))
			if _, load := app.withFound(context.Background(), "acme/app", config.Default(), nil); load != foundLoaded {
				t.Errorf("the other read: %v, want loaded", load)
			}
		})
	}}}
	app.forgetMerge("acme/app")
	_, out := canMerge(t, srv.URL, 42)
	if out["rule_name"] != mergerule.LineRisky || !strings.Contains(str(out["why"]), "can't read the risky files it found") {
		t.Fatalf("decided with the entries unread but says nothing: %v", out)
	}
}

var t0Found = time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)

// #1472 item 2: when the wait runs out while another read of the same
// repository's found entries holds its turn, the decision still counts
// every file as risky but says to try again, not to check the database.
func TestFoundBusySaysTryAgain(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	app.pickers.own.Saved = func() codehost.FoundStore { return okFound{} }
	var entered atomic.Int32
	host := slowFoundHost{foundHost: foundHost{&pickerFake{head: "c1", paths: []string{"web/app.ts"}}, ""}, block: true, entered: &entered}
	app.pickerHost = host
	app.foundWaitTest = 300 * time.Millisecond
	h.mu.Lock()
	h.files = `[{"filename":"web/app.ts"}]`
	h.mu.Unlock()
	// Another read holds the repository's turn until it's cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	held := make(chan struct{})
	go func() {
		defer close(held)
		app.trees().Found(ctx, pickerTrees{host}, "acme/app", "", time.Time{})
	}()
	waitUntil(t, "the found entries' read", func() bool { return entered.Load() != 0 })
	if _, load := app.withFound(context.Background(), "acme/app", config.Default(), nil); load != foundBusy {
		t.Errorf("busy: %v, want foundBusy", load)
	}
	app.forgetMerge("acme/app")
	_, out := canMerge(t, srv.URL, 42)
	why := str(out["why"])
	if out["rule_name"] != mergerule.LineRisky || !strings.Contains(why, "Try again shortly") || strings.Contains(why, "check the database") {
		t.Errorf("busy: %v", out)
	}
	cancel()
	<-held

	// A database that doesn't answer still says to check it.
	_, app2, _ := mergeSite(t)
	app2.pickers.own.Saved = func() codehost.FoundStore { return failingFound{} }
	app2.pickerHost = foundHost{&pickerFake{head: "c1", paths: []string{"web/app.ts"}}, ""}
	if _, load := app2.withFound(context.Background(), "acme/app", config.Default(), nil); load != foundCantLoad {
		t.Errorf("database down: %v, want foundCantLoad", load)
	}
}

// hungFound is a found-entries store whose calls hang until release (or
// their ctx ends), marking entered first.
type hungFound struct {
	entered chan struct{}
	release chan struct{}
	once    *sync.Once
}

func (s hungFound) hang(ctx context.Context) error {
	s.once.Do(func() { close(s.entered) })
	select {
	case <-s.release:
		return errors.New("database down")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s hungFound) LoadFound(ctx context.Context, _ string) (codehost.Found, bool, error) {
	return codehost.Found{}, false, s.hang(ctx)
}

func (s hungFound) UpdateFound(ctx context.Context, _ string, _ func(codehost.Found, bool) (codehost.Found, bool)) (codehost.Found, error) {
	return codehost.Found{}, s.hang(ctx)
}

// #1583 item 2: when the wait runs out while another read of the same
// repository's found entries hangs in the database (before it recorded a
// failure), the decision says to check the database, not to try again,
// and still counts every file as risky.
func TestFoundHungDatabaseSaysCheckIt(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	db := hungFound{entered: make(chan struct{}), release: make(chan struct{}), once: &sync.Once{}}
	app.pickers.own.Saved = func() codehost.FoundStore { return db }
	host := foundHost{&pickerFake{head: "c1", paths: []string{"web/app.ts"}}, ""}
	app.pickerHost = host
	app.foundWaitTest = 300 * time.Millisecond
	h.mu.Lock()
	h.files = `[{"filename":"web/app.ts"}]`
	h.mu.Unlock()
	held := make(chan struct{})
	go func() {
		defer close(held)
		app.trees().Found(context.Background(), pickerTrees{host}, "acme/app", "", time.Time{})
	}()
	<-db.entered
	if _, load := app.withFound(context.Background(), "acme/app", config.Default(), nil); load != foundCantLoad {
		t.Errorf("database hung: %v, want foundCantLoad", load)
	}
	app.forgetMerge("acme/app")
	_, out := canMerge(t, srv.URL, 42)
	why := str(out["why"])
	if out["rule_name"] != mergerule.LineRisky || !strings.Contains(why, "check the database") || strings.Contains(why, "Try again shortly") {
		t.Errorf("database hung: %v", out)
	}
	close(db.release)
	<-held
}

// #1472 item 7: what reads only the saved settings (the task label, the
// start budget, whether Mergepace merges, a webhook's agent or person
// label) never reads the repository's tree.
func TestSavedReadsSkipTheTree(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	fake := &pickerFake{head: "c1", paths: []string{"web/app.ts"}}
	app.pickerHost = fake
	app.WebhookSecret = "s3cret"
	ctx := context.Background()
	if _, err := app.taskLabel(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	app.startBudget(ctx, "acme/app")
	app.mergingOn(ctx, "acme/app")
	body := `{"action":"opened","repository":{"full_name":"acme/app","default_branch":"main"},` +
		`"pull_request":{"number":7,"state":"open","user":{"login":"octo"},` +
		`"head":{"ref":"claude/x","sha":"0123456789abcdef","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}}`
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("webhook: %d", code)
	}
	if got := kindEvents(app, events.PROpened); len(got) != 1 || !strings.HasPrefix(got[0].Detail, "agent ") {
		t.Fatalf("webhook label: %+v", got)
	}
	fake.mu.Lock()
	reads := fake.repos + fake.heads + fake.trees
	fake.mu.Unlock()
	if reads != 0 {
		t.Errorf("%d tree reads, want none", reads)
	}
	// What decides does read it.
	app.repoConfigChecked(ctx, "acme/app")
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.heads == 0 {
		t.Error("the found entries' read didn't read the tree: the check above proves nothing")
	}
}
