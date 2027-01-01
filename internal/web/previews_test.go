package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
)

// previewHead is the full commit the preview tests use.
var previewHead = strings.Repeat("ab", 20)

// fakePreviews is a deploy fact store that keeps previews too, as the
// database does.
type fakePreviews struct {
	mu    sync.Mutex
	saved map[string]deploy.Preview // by lower-case repo@commit
	reads int
}

func (f *fakePreviews) DeployFact(context.Context, string) (deploy.Fact, bool, error) {
	return deploy.Fact{}, false, nil
}

func (f *fakePreviews) SaveDeployFact(context.Context, deploy.Fact) error { return nil }

func (f *fakePreviews) Preview(_ context.Context, repo, commit string) (deploy.Preview, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	p, ok := f.saved[strings.ToLower(repo+"@"+commit)]
	return p, ok, nil
}

func (f *fakePreviews) Previews(_ context.Context, repo string, commits []string) (map[string]deploy.Preview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	out := map[string]deploy.Preview{}
	for _, c := range commits {
		if p, ok := f.saved[strings.ToLower(repo+"@"+c)]; ok {
			out[strings.ToLower(c)] = p
		}
	}
	return out, nil
}

func (f *fakePreviews) SavePreview(_ context.Context, p deploy.Preview) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saved == nil {
		f.saved = map[string]deploy.Preview{}
	}
	f.saved[strings.ToLower(p.Repo+"@"+p.Commit)] = p
	return nil
}

// get is the saved preview of repo's commit.
func (f *fakePreviews) get(repo, commit string) (deploy.Preview, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.saved[strings.ToLower(repo+"@"+commit)]
	return p, ok
}

// deploymentStatusHook is a deployment_status delivery for acme/app of
// previewHead.
func deploymentStatusHook(state, url string, production bool) string {
	prod := "false"
	if production {
		prod = "true"
	}
	return `{"action":"created","repository":{"full_name":"acme/app","default_branch":"main","owner":{"login":"acme","id":9}},` +
		`"deployment_status":{"state":"` + state + `","environment_url":"` + url + `","target_url":"https://ci.example.com/logs/1"},` +
		`"deployment":{"sha":"` + previewHead + `","ref":"feature","environment":"pr-7","production_environment":` + prod + `}}`
}

// The code host's deployment status deliveries save the preview of the
// deployment's exact commit (#1523): building, then ready at its https
// address. A production deploy is never a preview. Mergepace never opens
// the address.
func TestPreviewFromDeploymentStatus(t *testing.T) {
	t.Parallel()
	var opened atomic.Int32
	preview := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { opened.Add(1) }))
	defer preview.Close()
	st := &fakePreviews{}
	wt := newWebTest(t, withServer(func(s *Server) { s.WebhookSecret, s.Deploys = "s3cret", st }))

	deliverOK(t, wt.Srv.URL, "deployment_status", deploymentStatusHook("in_progress", "", false))
	if p, ok := st.get("acme/app", previewHead); !ok || p.State != deploy.PreviewBuilding || p.Source != "github-deployments" {
		t.Fatalf("building: %+v %v", p, ok)
	}
	deliverOK(t, wt.Srv.URL, "deployment_status", deploymentStatusHook("success", preview.URL, false))
	if p, _ := st.get("acme/app", previewHead); p.Ready(previewHead) != preview.URL {
		t.Fatalf("ready: %+v", p)
	}

	other := &fakePreviews{}
	wt = newWebTest(t, withServer(func(s *Server) { s.WebhookSecret, s.Deploys = "s3cret", other }))
	deliverOK(t, wt.Srv.URL, "deployment_status", deploymentStatusHook("success", "https://app.example.com", true))
	if _, ok := other.get("acme/app", previewHead); ok {
		t.Fatal("a production deploy was saved as a preview")
	}
	if n := opened.Load(); n != 0 {
		t.Fatalf("Mergepace opened the preview %d times", n)
	}
}

// The signed preview webhook is served: a request that isn't signed is
// refused, as an address that isn't connected is, and saves nothing.
func TestPreviewHookServed(t *testing.T) {
	t.Parallel()
	st := &fakePreviews{}
	wt := newWebTest(t, withServer(func(s *Server) { s.Deploys = st }))
	body := `{"commit":"` + previewHead + `","state":"ready","url":"https://pr-7.example.com"}`
	resp, err := webhookClient.Post(wt.Srv.URL+"/api/v1/previews/acme/app", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unsigned: %d", resp.StatusCode)
	}
	if _, ok := st.get("acme/app", previewHead); ok {
		t.Fatal("an unsigned preview was saved")
	}
}

// tryItStartApp is kindStartApp with Try the app in force and s-00000000e2
// a Try the app start on pull request 42's head previewHead, with previews
// kept in st.
func tryItStartApp(t *testing.T, st *fakePreviews) *Server {
	t.Helper()
	app, kdb := kindStartApp(t)
	app.Deploys = st
	start := databaseStart()
	start.ID, start.Kind, start.Head = "s-00000000e2", reviewkinds.TryItName, previewHead
	kdb.mu.Lock()
	kdb.starts = append(kdb.starts, start)
	kdb.mu.Unlock()
	if _, _, err := app.Settings.Update("acme/app", func(s *settings.Settings) {
		s.Kinds = append(s.Kinds, reviewkinds.Kind{Name: reviewkinds.TryItName, Files: []string{reviewkinds.EveryPull}, Text: "Use the flows.", Size: reviewkinds.SizeStandard, Advice: true})
	}); err != nil {
		t.Fatal(err)
	}
	return app
}

// Try the app's run is given the ready preview of its exact commit with its
// start (#1523), read from what was saved, so a restart asks nobody again.
// A preview still being made, an older commit's preview and another kind's
// run give none.
func TestStartInfoTryItPreview(t *testing.T) {
	t.Parallel()
	st := &fakePreviews{}
	ctx := context.Background()
	t0 := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	if err := st.SavePreview(ctx, deploy.Preview{Repo: "acme/app", Commit: previewHead, State: deploy.PreviewBuilding, At: t0}); err != nil {
		t.Fatal(err)
	}
	if ans := startInfoAs(t, tryItStartApp(t, st), "s-00000000e2"); ans.Preview != "" {
		t.Fatalf("a preview still being made was given: %q", ans.Preview)
	}
	// An older commit's preview is never given for this one.
	if err := st.SavePreview(ctx, deploy.Preview{Repo: "acme/app", Commit: strings.Repeat("cd", 20), State: deploy.PreviewReady, URL: "https://old.example.com", At: t0}); err != nil {
		t.Fatal(err)
	}
	if ans := startInfoAs(t, tryItStartApp(t, st), "s-00000000e2"); ans.Preview != "" {
		t.Fatalf("an older commit's preview was given: %q", ans.Preview)
	}
	if err := st.SavePreview(ctx, deploy.Preview{Repo: "acme/app", Commit: previewHead, State: deploy.PreviewReady, URL: "https://pr-42.example.com", At: t0}); err != nil {
		t.Fatal(err)
	}
	// A new server (a restart) on the same saved previews gives it.
	app := tryItStartApp(t, st)
	ans := startInfoAs(t, app, "s-00000000e2")
	if ans.Preview != "https://pr-42.example.com" || !strings.Contains(ans.RoleText, "If start_info's answer has preview") {
		t.Fatalf("preview: %q\n%s", ans.Preview, ans.RoleText)
	}
	if other := startInfoAs(t, app, "s-00000000e1"); other.Preview != "" {
		t.Fatalf("the Database reviewer was given a preview: %q", other.Preview)
	}
}

// The dispatcher's facts carry the saved preview of each waiting head, one
// read, only while Try the app is in force.
func TestFillPreviews(t *testing.T) {
	t.Parallel()
	st := &fakePreviews{}
	if err := st.SavePreview(context.Background(), deploy.Preview{Repo: "acme/app", Commit: previewHead, State: deploy.PreviewBuilding}); err != nil {
		t.Fatal(err)
	}
	app := newWebTest(t, withServer(func(s *Server) { s.Deploys = st })).App
	f := dispatch.RepoFacts{Repo: "acme/app", WaitingReview: []dispatch.PRHead{{PR: 7, Head: strings.ToUpper(previewHead)}, {PR: 8, Head: strings.Repeat("ef", 20)}}}
	fillPreviews(context.Background(), app, &f)
	if f.Previews != nil || st.reads != 0 {
		t.Fatalf("read without Try the app: %+v %d", f.Previews, st.reads)
	}
	f.Kinds = []reviewkinds.Kind{{Name: reviewkinds.TryItName}}
	fillPreviews(context.Background(), app, &f)
	if len(f.Previews) != 1 || f.Previews[7].State != deploy.PreviewBuilding || st.reads != 1 {
		t.Fatalf("previews: %+v, %d reads", f.Previews, st.reads)
	}
}
