package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergequeue"
)

// The fake host serves TLS, as GitHub does: its address is https://, the
// default client doesn't trust its certificate, and the host's own client
// does.
func TestHostServesTLS(t *testing.T) {
	t.Parallel()
	clk := &clock{t: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	h := newHost(clk.now, HostLimits{}, CI{RunTime: time.Minute}, 1)
	defer h.Close()
	h.addRepo("acme/app", []string{"a"}, 0, "agent-ready")
	if !strings.HasPrefix(h.URL(), "https://") {
		t.Fatalf("URL = %q, want https://", h.URL())
	}
	if _, err := http.DefaultClient.Get(h.URL() + "/repos/acme/app"); err == nil {
		t.Fatal("the default client trusted the fake host's certificate")
	}
	resp := hostCall(t, h, http.MethodGet, "/repos/acme/app", agentToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /repos/acme/app through Client() = %d, want 200", resp.StatusCode)
	}
}

// openPull opens a pull request on the fake host that changes files, and
// returns its number.
func openPull(t *testing.T, h *Host, repo, branch string, files ...string) int {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"title": branch, "head": branch, "sim_files": files})
	req, _ := http.NewRequest(http.MethodPost, h.URL()+"/repos/"+repo+"/pulls", bytes.NewReader(b))
	req.Header.Set("Authorization", "token "+agentToken)
	resp, err := h.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ Number int }
	if resp.StatusCode != http.StatusCreated || json.NewDecoder(resp.Body).Decode(&out) != nil {
		t.Fatalf("opening %s: %d", branch, resp.StatusCode)
	}
	return out.Number
}

// fakeHostAdapter is the GitHub adapter reading h with the server's token
// on clk's time, and repository path as it reads it.
func fakeHostAdapter(t *testing.T, h *Host, clk *clock, path string) (*githubhost.Adapter, codehost.Repo) {
	t.Helper()
	gh := &github.Client{BaseURL: h.URL(), HTTP: &http.Client{Timeout: 30 * time.Second, Transport: h.Client().Transport}, Now: clk.now,
		RepoToken: func(context.Context, string, string) (string, error) { return serverToken, nil }}
	host := githubhost.NewAdapter(gh, "github", "", "")
	repo, err := host.Repo(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return host, repo
}

// A merge train built through the GitHub adapter on the fake host (#5868):
// with no host queue and three ready pull requests, the train branch holds
// exactly the heads that merge together, in order; the one that changes a
// file already in the train is left out with a fix start naming the pull
// request it conflicts with; and the branch's tree reads back.
func TestTrainBranchOnTheFakeHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clk := &clock{t: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}
	h := newHost(clk.now, HostLimits{}, CI{RunTime: time.Minute}, 1)
	defer h.Close()
	h.addRepo("acme/app", []string{"a", "b", "c"}, 0, "agent-ready")
	p1 := openPull(t, h, "acme/app", "feat/one", "a/main.go")
	p2 := openPull(t, h, "acme/app", "feat/two", "a/main.go", "b/main.go")
	p3 := openPull(t, h, "acme/app", "feat/three", "c/main.go")

	host, repo := fakeHostAdapter(t, h, clk, "acme/app")
	changes, err := host.OpenChanges(ctx, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	var ready []mergequeue.Ready
	heads := map[int]string{}
	for _, c := range changes {
		files, err := host.ChangeFiles(ctx, repo.ID, c.Number)
		if err != nil {
			t.Fatal(err)
		}
		heads[c.Number] = c.HeadSHA
		ready = append(ready, mergequeue.Ready{Number: c.Number, Head: c.HeadSHA, Since: clk.now().Add(time.Duration(c.Number) * time.Minute), Files: files.Paths})
	}
	h.mu.Lock()
	main := h.repos["acme/app"].mainSHA
	h.mu.Unlock()

	var fixes []string
	tr := mergequeue.Train{Host: host, Fix: func(_ context.Context, pr int, why string) {
		fixes = append(fixes, fmt.Sprintf("#%d %s", pr, why))
	}}
	b, err := tr.Build(ctx, repo.ID, 1, main, 6, ready)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := h.branchHeads("acme/app", "mergepace/train/1")
	if want := []string{heads[p1], heads[p3]}; !ok || !slices.Equal(got, want) {
		t.Fatalf("the train branch holds %v (%v), want exactly #%d's and #%d's heads %v", got, ok, p1, p3, want)
	}
	if len(b.Pulls) != 2 || b.Pulls[0].Number != p1 || b.Pulls[1].Number != p3 {
		t.Errorf("train pulls %+v", b.Pulls)
	}
	if want := []string{fmt.Sprintf("#%d conflicts with #%d in the train", p2, p1)}; !slices.Equal(fixes, want) {
		t.Errorf("fix starts %q, want %q", fixes, want)
	}
	if same, err := host.SameTree(ctx, repo.ID, b.Head, b.Head); err != nil || !same {
		t.Errorf("the train's tree: %v, %v", same, err)
	}

	// A second train can't take the same branch; deleting it frees it.
	if _, err := tr.Build(ctx, repo.ID, 1, main, 6, ready); err == nil {
		t.Error("a train reused a branch that exists")
	}
	if err := host.DeleteBranch(ctx, repo.ID, b.Branch); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.branchHeads("acme/app", b.Branch); ok {
		t.Error("the train branch is still there after DeleteBranch")
	}
	if err := host.DeleteBranch(ctx, repo.ID, b.Branch); err != nil {
		t.Errorf("deleting it again: %v, want no error", err)
	}
}

// A call without this simulation's tokens is another test's stray call
// (a client left running against a closed test server whose port the fake
// host now has): refused and never counted, so its owner can't show up in
// the report's installations (TestSimJSON on main, run 48981698216).
func TestHostRefusesStrangersUncounted(t *testing.T) {
	t.Parallel()
	clk := &clock{t: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	h := newHost(clk.now, HostLimits{}, CI{RunTime: time.Minute}, 1)
	defer h.Close()
	h.addRepo("org1/app", []string{"a"}, 0, "agent-ready")
	for _, tok := range []string{"", "someone-else"} {
		if resp := hostCall(t, h, http.MethodGet, "/repos/acme/app/issues", tok, ""); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: %d, want 401", tok, resp.StatusCode)
		}
	}
	if resp := hostCall(t, h, http.MethodGet, "/repos/org1/app", serverToken, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("Mergepace's own call: %d, want 200", resp.StatusCode)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.installs["acme"]; ok || len(h.installs) != 1 || len(h.unknown) != 0 {
		t.Errorf("installs %v, unknown %v: want only org1", h.installs, h.unknown)
	}
}
