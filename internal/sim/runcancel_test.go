package sim

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/github"
)

// An ended train's CI stopped through the GitHub adapter on the fake host
// (#936): its queued and running runs end cancelled at once and free their
// runners; a run of the same commit on another branch, main's and a run of
// another commit on the train's branch go on.
func TestCancelTrainRunsOnTheFakeHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clk := &clock{t: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
	h := newHost(clk.now, HostLimits{}, CI{RunTime: time.Hour, Runners: 2}, 1)
	defer h.Close()
	h.addRepo("acme/app", []string{"a"}, 0, "agent-ready")
	const train = "mergepace/train/3"
	h.mu.Lock()
	rp := h.repos["acme/app"]
	head, other := rp.newSHA(), rp.newSHA()
	h.pushLocked(rp, head, train, false)    // running
	h.pushLocked(rp, head, "feat/x", false) // running: the second runner
	h.pushLocked(rp, head, train, false)    // queued: no runner free
	h.pushLocked(rp, other, train, false)   // another commit, queued
	h.pushLocked(rp, head, "main", false)   // main, queued
	h.mu.Unlock()

	gh := &github.Client{BaseURL: h.URL(), HTTP: &http.Client{Timeout: 30 * time.Second, Transport: h.Client().Transport}, Now: clk.now,
		RepoToken: func(context.Context, string, string) (string, error) { return serverToken, nil }}
	host := githubhost.NewAdapter(gh, "github", "", "")
	repo, err := host.Repo(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	n, err := codehost.CancelRuns(ctx, host, repo.ID, train, head)
	if err != nil || n != 2 {
		t.Fatalf("CancelRuns = %d, %v; want 2", n, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var got []string
	for _, run := range rp.runs {
		state := "running"
		switch {
		case run.conclude == "cancelled":
			state = "cancelled"
		case run.started.IsZero():
			state = "queued"
		}
		got = append(got, run.branch+"@"+run.sha[len(run.sha)-1:]+" "+state)
	}
	want := train + "@" + head[39:] + " cancelled|feat/x@" + head[39:] + " running|" + train + "@" + head[39:] + " cancelled|" +
		train + "@" + other[39:] + " running|main@" + head[39:] + " queued"
	if strings.Join(got, "|") != want {
		t.Errorf("runs\n%s\nwant\n%s", strings.Join(got, "|"), want)
	}
}
