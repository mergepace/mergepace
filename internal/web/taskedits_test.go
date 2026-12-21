package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// textSaves is a route.TaskTextStore that records what the webhook saves;
// fail, when set, fails every save.
type textSaves struct {
	mu    sync.Mutex
	saves []string    // "approve #12 <key> octo", "hold #12 mallory"
	hosts []time.Time // each approval's git host time, in order
	fail  error
}

func (f *textSaves) TaskTexts(context.Context, string, []string) (map[string]route.TaskText, error) {
	return map[string]route.TaskText{}, nil
}

func (f *textSaves) SeenTaskTexts(context.Context, string, map[string]string, time.Time) error {
	return nil
}

func (f *textSaves) ApproveTaskText(_ context.Context, _, task, key, by string, _, hostAt time.Time) error {
	if err := f.note(fmt.Sprintf("approve %s %s %s", task, key, by)); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hosts = append(f.hosts, hostAt)
	return nil
}

func (f *textSaves) hostTimes() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.hosts...)
}

func (f *textSaves) HoldTaskText(_ context.Context, _, task, by string, _ time.Time) error {
	return f.note(fmt.Sprintf("hold %s %s", task, by))
}

func (f *textSaves) note(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.saves = append(f.saves, s)
	return nil
}

func (f *textSaves) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.saves...)
}

// textsServer is a server whose git host says octo writes, mallory reads
// and broken's access can't be read.
func textsServer(t *testing.T, texts route.TaskTextStore) string {
	t.Helper()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/app/collaborators/")
		login, perm := strings.TrimSuffix(login, "/permission"), ""
		switch login {
		case "octo":
			perm = "write"
		case "mallory":
			perm = "read"
		}
		if !ok || perm == "" {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, `{"permission":%q,"user":{"id":7}}`, perm)
	}))
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	leases, _ := lease.Open("")
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now, TaskTexts: texts}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)
	return srv.URL
}

// The task label added by a person with write access (or an issue opened
// with it by one), and an edit by one, approve the text the delivery
// carries; an edit by someone without write access, or whose access can't
// be read, holds the task with their login. Other labels, labels added by
// outsiders, title-only edits and issues that aren't tasks save nothing.
// Each approval keeps the delivery's updated_at, the git host's time of
// the text approved (#5503).
func TestWebhookSavesTaskTexts(t *testing.T) {
	t.Parallel()
	texts := &textSaves{}
	url := textsServer(t, texts)
	now := time.Now().UTC().Truncate(time.Second)
	at := func(i int) time.Time { return now.Add(time.Duration(i) * time.Second) }
	ready, bug := `{"name":"agent-ready"}`, `{"name":"bug"}`
	by := func(login string) string { return `"sender":{"login":"` + login + `"},` }
	lab := func(name string) string { return `"label":{"name":"` + name + `"},` }
	from := `"changes":{"body":{"from":"before"}},`
	body := "Do it.\nPaths: a/**"
	key := route.TextKey(body)

	deliverOK(t, url, "issues", issueHook("labeled", "", ready, body, by("octo")+lab("agent-ready"), at(0)))
	deliverOK(t, url, "issues", issueHook("labeled", "", ready+","+bug, body, by("octo")+lab("bug"), at(1)))             // another label
	deliverOK(t, url, "issues", issueHook("labeled", "", ready, body, by("mallory")+lab("agent-ready"), at(2)))          // an outsider's label
	deliverOK(t, url, "issues", issueHook("opened", "", ready, body, by("octo"), at(3)))                                 // opened with it
	deliverOK(t, url, "issues", issueHook("edited", "", ready, body+" b/**", by("mallory")+from, at(4)))                 // outsider edit
	deliverOK(t, url, "issues", issueHook("edited", "", ready, body, by("broken")+from, at(5)))                          // access unread
	deliverOK(t, url, "issues", issueHook("edited", "", ready, body, `"sender":null,`+from, at(6)))                      // no sender
	deliverOK(t, url, "issues", issueHook("edited", "", ready, body+"!", by("octo")+from, at(7)))                        // writer edit
	deliverOK(t, url, "issues", issueHook("edited", "", ready, body, by("mallory"), at(8)))                              // title only
	deliverOK(t, url, "issues", issueHook("edited", "", bug, body, by("mallory")+from, at(9)))                           // not a task
	deliverOK(t, url, "issues", issueHook("closed", "completed", ready, body, by("mallory")+lab("agent-ready"), at(10))) // not a label or edit
	want := []string{
		"approve #12 " + key + " octo",
		"approve #12 " + key + " octo",
		"hold #12 mallory",
		"hold #12 broken",
		"hold #12 ",
		"approve #12 " + route.TextKey(body+"!") + " octo",
	}
	if got := texts.list(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("saved:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got, want := texts.hostTimes(), []time.Time{at(0), at(3), at(7)}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("approvals' git host times %v, want %v", got, want)
	}
}

// A writer's edit delivered without the issue's updated_at is approved
// with no git host time (zero), never the server's clock in its place: the
// router then holds a listed text that differs (fail closed, #5503).
func TestWebhookTaskTextWithoutHostTime(t *testing.T) {
	t.Parallel()
	texts := &textSaves{}
	url := textsServer(t, texts)
	body := regexp.MustCompile(`"updated_at":"[^"]*",`).ReplaceAllString(
		issueHook("edited", "", `{"name":"agent-ready"}`, "x", `"sender":{"login":"octo"},"changes":{"body":{"from":"y"}},`, time.Now()), "")
	if strings.Contains(body, "updated_at") {
		t.Fatalf("the delivery still has a time: %s", body)
	}
	deliverOK(t, url, "issues", body)
	if got := texts.list(); len(got) != 1 || !strings.HasPrefix(got[0], "approve #12 ") {
		t.Fatalf("saved %q, want one approval", got)
	}
	if got := texts.hostTimes(); len(got) != 1 || !got[0].IsZero() {
		t.Fatalf("approval's git host time %v, want none", got)
	}
}

// A save that fails asks for the delivery again (503), so a hold is never
// lost silently.
func TestWebhookTaskTextSaveFails(t *testing.T) {
	t.Parallel()
	texts := &textSaves{fail: errors.New("database down")}
	url := textsServer(t, texts)
	body := issueHook("edited", "", `{"name":"agent-ready"}`, "x", `"sender":{"login":"mallory"},"changes":{"body":{"from":"y"}},`, time.Now())
	if code := deliver(t, url, "issues", body, sign("s3cret", body)); code != http.StatusServiceUnavailable {
		t.Fatalf("delivery answered %d, want 503", code)
	}
}
