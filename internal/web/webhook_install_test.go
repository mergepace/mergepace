package web

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// #1448: a repository the app is installed on from now on starts on
// Small; one with saved settings keeps them, a redelivery changes nothing,
// and a repository no installation names keeps the defaults (Medium).
func TestInstallationStartsNewReposOnSmall(t *testing.T) {
	t.Parallel()

	// GitHub confirms the app reaches every repository but acme/four.
	gh := reachHost(t, func(repo string) bool { return repo != "acme/four" })
	app, err := New(gh, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.pickerHost = &pickerFake{head: "h1"} // the found entries read no real host
	app.Settings = &settings.Store{Base: config.Default()}
	app.WebhookSecret = "s3cret"
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	send := func(event, body string) {
		t.Helper()
		if code := deliver(t, srv.URL, event, body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("%s: %d", event, code)
		}
	}
	usage := func(repo string) string {
		return settings.UsageOf(app.Settings.Config(repo), app.Settings.For(repo).Reviewers())
	}
	// The settings are saved apart from the delivery, in the order the
	// delivery lists the repositories: once the last one is saved, the
	// others were looked at.
	waitSmall := func(repo string) {
		t.Helper()
		settleBackground(t, app)
		if usage(repo) != settings.UsageSmall {
			t.Fatalf("%s is %q, want small", repo, usage(repo))
		}
	}
	if _, _, err := app.Settings.Update("acme/kept", func(st *settings.Settings) { st.MaxAgents, st.DailyStarts = 9, 50 }); err != nil {
		t.Fatal(err)
	}

	send("installation", `{"action":"created","installation":{"id":5},"repositories":[{"full_name":"acme/kept"},{"full_name":"acme/app"}]}`)
	waitSmall("acme/app")
	if st, _ := app.Settings.Get("acme/kept"); st.MaxAgents != 9 || st.DailyStarts != 50 {
		t.Fatalf("saved settings changed: %+v", st)
	}
	saved, _ := app.Settings.Get("acme/app")
	if saved.UpdatedBy != newRepoBy {
		t.Fatalf("saved by %q, want %q", saved.UpdatedBy, newRepoBy)
	}

	send("installation_repositories", `{"action":"added","installation":{"id":5},"repositories_added":[{"full_name":"acme/app"},{"full_name":"acme/two"}]}`)
	waitSmall("acme/two")
	if again, _ := app.Settings.Get("acme/app"); !again.UpdatedAt.Equal(saved.UpdatedAt) {
		t.Fatalf("a redelivery changed the settings: %+v, was %+v", again, saved)
	}

	// Other actions, and repositories no installation names, keep the
	// defaults.
	send("installation", `{"action":"unsuspend","installation":{"id":5},"repositories":[{"full_name":"acme/three"}]}`)
	send("installation_repositories", `{"action":"removed","installation":{"id":5},"repositories_removed":[{"full_name":"acme/four"}]}`)
	send("installation_repositories", `{"action":"added","installation":{"id":5},"repositories_added":[{"full_name":"acme/five"}]}`)
	waitSmall("acme/five")
	for _, repo := range []string{"acme/three", "acme/four", "acme/old"} {
		if _, ok := app.Settings.Get(repo); ok || usage(repo) != settings.UsageMedium {
			t.Errorf("%s: saved %v, usage %q; want the defaults (medium)", repo, ok, usage(repo))
		}
	}
}

// A merged pull request's body is never read to release claims: anyone can
// write "Fixes #7" in it, even where GitHub links nothing. The issues closed
// event for #7 releases it.
func TestMergedBodyReleasesNoIssueClaims(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	for i, task := range []string{"#7", "#8", "#9", "claude/fix"} {
		app.Router.Leases.Grant("acme/app", fmt.Sprintf("a%d", i), task, []string{fmt.Sprintf("p%d/**", i)}, time.Hour, now)
	}
	held := func() map[string]bool {
		out := map[string]bool{}
		for _, l := range app.Router.Leases.AllActive(now) {
			out[l.Task] = true
		}
		return out
	}

	pr := `{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":12,"title":"x","closed_at":"` + stamp(now) + `",` +
		`"body":"Fixes #7\n\n` + "```" + `\nFixes #8\n` + "```" + `\n\n> Closes #9","merged":true,"base":{"ref":"main"},"head":{"ref":"claude/fix","repo":{"full_name":"acme/app"}}}}`
	if code := deliver(t, srv.URL, "pull_request", pr, sign("s3cret", pr)); code != http.StatusNoContent {
		t.Fatalf("delivery: %d", code)
	}
	if h := held(); !h["#7"] || !h["#8"] || !h["#9"] || h["claude/fix"] {
		t.Fatalf("after the merge: %v, want #7, #8 and #9 held and claude/fix released", h)
	}

	issue := `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":7,"state_reason":"completed","updated_at":"` + stamp(now) + `"}}`
	deliver(t, srv.URL, "issues", issue, sign("s3cret", issue))
	if h := held(); h["#7"] || !h["#8"] || !h["#9"] {
		t.Fatalf("after #7 closed: %v, want only #8 and #9 held", h)
	}
}

// After rateFails requests with a bad signature in a minute, an address is
// refused with 429 before its body is read; other addresses and signed
// deliveries are not held, and signed deliveries never count (#1768).
func TestWebhookBadSignaturesHoldTheAddress(t *testing.T) {
	t.Parallel()

	gh := fakeHost(t)
	defer gh.Close()
	app, _ := New(&github.Client{BaseURL: gh.URL, HTTP: gh.Client()}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	app.WebhookSecret = "s3cret"
	app.ClientIPHeader = "X-Forwarded-For"
	clock := &firstClock{}
	app.Now = clock.now
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	send := func(from, body, sig string) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/webhooks/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", "ping")
		req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d-%d", deliveryIDs.Add(1)))
		req.Header.Set("X-Forwarded-For", from)
		if sig != "" {
			req.Header.Set("X-Hub-Signature-256", sig)
		}
		resp, err := webhookClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header.Get("Retry-After")
	}
	body := `{"zen":"hi"}`
	good := sign("s3cret", body)

	// Signed deliveries never count.
	for range rateFails + 5 {
		if code, _, _ := send("192.0.2.1", body, good); code != http.StatusNoContent {
			t.Fatalf("signed delivery: %d", code)
		}
	}
	// Each kind of failure counts: no signature, a wrong one, a body too big.
	if code, _, _ := send("192.0.2.1", body, ""); code != http.StatusUnauthorized {
		t.Fatalf("unsigned: %d", code)
	}
	big := strings.Repeat("x", maxWebhookBody+1)
	if code, _, _ := send("192.0.2.1", big, sign("nope", big)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: %d", code)
	}
	for i := 2; i < rateFails; i++ {
		if code, _, _ := send("192.0.2.1", body, sign("nope", body)); code != http.StatusUnauthorized {
			t.Fatalf("bad signature %d: %d", i+1, code)
		}
	}
	// The address is held now, even for a signed delivery.
	code, msg, retry := send("192.0.2.1", body, good)
	if code != http.StatusTooManyRequests || !strings.Contains(msg, "bad signature from this address") || retry == "" {
		t.Fatalf("held address: %d %q Retry-After %q", code, msg, retry)
	}
	// Its body isn't read: headers alone get the answer at once.
	c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "POST /webhooks/github HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: 192.0.2.1\r\nX-GitHub-Event: ping\r\nX-Hub-Signature-256: %s\r\nContent-Length: 1000\r\n\r\n", good)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("no answer without the body: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("held address without its body: %d", resp.StatusCode)
	}
	// Another address isn't held, signed or not.
	if code, _, _ := send("192.0.2.2", body, good); code != http.StatusNoContent {
		t.Fatalf("other address, signed: %d", code)
	}
	if code, _, _ := send("192.0.2.2", body, sign("nope", body)); code != http.StatusUnauthorized {
		t.Fatalf("other address, bad signature: %d", code)
	}
	// A minute after its first failure the address is let through again.
	clock.add(time.Minute)
	if code, _, _ := send("192.0.2.1", body, good); code != http.StatusNoContent {
		t.Fatalf("after a minute: %d", code)
	}
}

// A person's account is named as one.
func TestInstalledAccountWords(t *testing.T) {
	t.Parallel()
	if got := installedAccountWords("acme", "Organization"); got != "GitHub organization acme" {
		t.Errorf("organization: %q", got)
	}
	if got := installedAccountWords("octo-owner", "User"); got != "GitHub account octo-owner" {
		t.Errorf("person: %q", got)
	}
}

// #5630: repositories added to the app on a code account the server
// file names join the file's project by the ID GitHub confirms, with no
// settings row; one the file doesn't name stays out.
func TestWebhookAddedReposJoinFileProject(t *testing.T) {
	t.Parallel()
	gh := githubtest.NewServer(t, githubtest.Routes{
		"/repos/acme/site":  `{"id":55,"full_name":"acme/site"}`,
		"/repos/acme/other": `{"id":56,"full_name":"acme/other"}`,
	})
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}
	app.Launch.Store = orgDeleteLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, od}
	db := sharedDB(t)
	app.LevelsDB = func() LevelsStore { return db }
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	defer app.orgDeleter().wg.Wait()
	ctx := context.Background()
	list, err := workspaces.CleanFile([]workspaces.FileWorkspace{{Name: "FABRIKAM", Accounts: []workspaces.FileAccount{{Host: client.Host(), Owner: "acme"}},
		Projects: []workspaces.FileProject{{Name: "Web", Repos: []string{"acme/site"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ApplyFileWorkspaces(ctx, list); err != nil {
		t.Fatal(err)
	}

	// The delivery's own IDs differ: the one GitHub confirms is saved.
	added := `{"action":"added","installation":{"id":7,"account":{"login":"acme","id":9,"type":"Organization"}},"repositories_added":[{"id":1,"full_name":"acme/site"},{"id":2,"full_name":"acme/other"}],"repositories_removed":[]}`
	if code, text := deliverBody(t, srv.URL, "installation_repositories", added); code != http.StatusNoContent {
		t.Fatalf("added: %d %q", code, text)
	}
	o, ok, err := db.WorkspaceOfAccount(ctx, client.Host(), "9")
	if err != nil || !ok || o.Name != "FABRIKAM" {
		t.Fatalf("acme's organization: %+v %v %v; want FABRIKAM", o, ok, err)
	}
	ps, err := db.Projects(ctx, client.Host(), "9")
	if err != nil || len(ps) != 1 {
		t.Fatalf("projects: %+v %v", ps, err)
	}
	repos, err := db.ProjectRepos(ctx, ps[0].ID)
	if err != nil || len(repos) != 1 || repos[0].Name != "acme/site" || repos[0].RepoID != "55" {
		t.Fatalf("project Web holds %+v, %v; want acme/site with ID 55", repos, err)
	}
}
