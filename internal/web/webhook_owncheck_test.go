package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// rereadOwnCheck is ownCheckSetup whose read of the install's events
// saves Yes, as GitHub's answer does once the install gets the event.
type rereadOwnCheck struct{ *ownCheckSetup }

func (o rereadOwnCheck) OwnCheckChanged() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.changed++
	o.own = setupcheck.Yes
}

// #4945: a merge queue's event delivered to the install while the saved
// answer says it doesn't get that event asks for one new read (ticking
// the event may send no new permissions), and Setup's row is done after
// it; once the answer is Yes, deliveries ask for none. Neither does one
// not sent to the install, nor any other event while the answer is No.
func TestWebhookQueueEventRereadsOwnCheck(t *testing.T) {
	t.Parallel()
	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer host.Close()
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	app.Now = func() time.Time { return now }
	app.pickerHost = &pickerFake{head: "h1"}
	app.WebhookSecret = "s3cret"
	src := rereadOwnCheck{&ownCheckSetup{queueCISetup: queueCISetup{ci: setupcheck.Yes}, own: setupcheck.No}}
	app.Setup = src
	srv := serveApp(t, app)
	changed := func() int {
		src.mu.Lock()
		defer src.mu.Unlock()
		return src.changed
	}
	ctx := context.Background()
	setup := queueServer("web_test_queue") // has the queue_event queue
	setup.Setup = src
	app.Queues = setup.Queues
	if row, _, ok := setup.mergeQueueSetup(ctx, "acme/app", true); !ok || row.State != setupcheck.Problem {
		t.Fatalf("before: %+v %v", row, ok)
	}
	installation := `"installation":{"id":5}`
	deliverOK(t, srv.URL, "queue_event", `{"action":"checks_requested"}`)
	deliverOK(t, srv.URL, "pull_request", `{"action":"opened",`+installation+`}`)
	if n := changed(); n != 0 {
		t.Fatalf("%d reads asked by deliveries that don't show the install gets the event", n)
	}
	deliverOK(t, srv.URL, "queue_event", `{"action":"checks_requested",`+installation+`}`)
	if n := changed(); n != 1 {
		t.Fatalf("%d reads asked, want 1", n)
	}
	if row, _, ok := setup.mergeQueueSetup(ctx, "acme/app", true); !ok || row.State != setupcheck.Done {
		t.Fatalf("after the read: %+v %v", row, ok)
	}
	for i := 0; i < 3; i++ {
		deliverOK(t, srv.URL, "queue_event", `{"action":"checks_requested",`+installation+`}`)
	}
	if n := changed(); n != 1 {
		t.Fatalf("%d reads asked while the answer is Yes, want 1", n)
	}
}

// #4791: an installation delivery that accepts new permissions asks for
// one new read of which events the server's install receives; the same
// delivery again, and any other installation delivery, ask for none.
func TestWebhookNewPermissionsRereadsOwnCheck(t *testing.T) {
	t.Parallel()
	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer host.Close()
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	app.Now = func() time.Time { return now }
	app.pickerHost = &pickerFake{head: "h1"}
	app.WebhookSecret = "s3cret"
	src := &ownCheckSetup{}
	app.Setup = src
	srv := serveApp(t, app)
	changed := func() int {
		src.mu.Lock()
		defer src.mu.Unlock()
		return src.changed
	}
	accepted := `{"action":"new_permissions_accepted","installation":{"id":5,"account":{"login":"acme","id":50,"type":"Organization"},"permissions":{"merge_queues":"read"}}}`
	deliverOK(t, srv.URL, "installation", accepted)
	if n := changed(); n != 1 {
		t.Fatalf("%d reads asked, want 1", n)
	}
	deliverOK(t, srv.URL, "installation", accepted)
	deliverOK(t, srv.URL, "installation", `{"action":"suspend","installation":{"id":5,"account":{"login":"acme","id":50,"type":"Organization"}}}`)
	if n := changed(); n != 1 {
		t.Fatalf("%d reads asked after a repeat and another action, want 1", n)
	}
	if src.needed != 0 {
		t.Errorf("a delivery asked for the first read: %d", src.needed)
	}
}
