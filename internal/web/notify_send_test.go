package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/emailchoice"
	"github.com/mergepace/mergepace/internal/notify"
)

// #46: what needs a person reaches the address they confirmed, once, with
// its own words and a way to stop; not what is over, and not what is about a
// repository they can't open any more.
func TestChosenEmails(t *testing.T) {
	t.Parallel()
	srv, app, c, fake := emailChoiceSite(t)
	st := &emailchoice.MemorySends{Repos: map[int64][]notify.Viewer{1: {
		{Person: 1, Login: "octo", Repo: "acme/app"}, {Person: 1, Login: "octo", Repo: "acme/gone"},
	}}}
	notes := notify.NewMemory()
	app.Notify = struct {
		*notify.Memory
		emailchoice.Store
		emailchoice.Sends
	}{notes, st, st}
	ctx := context.Background()
	chose := app.Now().Add(-time.Hour)
	if err := errors.Join(st.AskEmailAddress(ctx, 1, "me@example.com", "h", chose), st.ConfirmEmailAddress(ctx, 1, "h", chose)); err != nil {
		t.Fatal(err)
	}
	if _, b := hxPost(t, c, srv.URL, "/notifications/email", url.Values{"choice": {"needs"}, "address": {"me@example.com"}, "tz": {"-300"}}); !strings.Contains(b, "Saved ✓") {
		t.Fatalf("saving:\n%s", b)
	}
	if ps, _ := st.EmailPeople(ctx, emailchoice.Needs); len(ps) != 1 || ps[0].ZoneMinutes != -300 {
		t.Fatalf("the browser's zone: %+v", ps)
	}
	at := app.Now().Add(-10 * time.Minute)
	for repo, kinds := range map[string][]string{"acme/app": {notify.KindMainRed, notify.KindMerged}, "acme/gone": {notify.KindMainRed}} {
		for _, kind := range kinds {
			it := notify.Item{Person: 1, Repo: repo, Kind: kind, Key: kind, At: at}
			it.Text = "This is " + kind + " in " + repo + "."
			if n, err := notes.AddItems(ctx, []notify.Item{it}); err != nil || n != 1 {
				t.Fatalf("%s in %s: %d, %v", kind, repo, n, err)
			}
		}
	}
	for range 2 {
		sendChosenEmails(ctx, app)
		settleBackground(t, app)
	}
	msgs, _, _ := fake.Seen()
	if len(msgs) != 1 {
		t.Fatalf("%d emails, want one", len(msgs))
	}
	m := msgs[0]
	if !strings.Contains(m, "This is "+notify.KindMainRed+" in acme/app.") || !strings.Contains(m, "/settings?open=told#email-me") {
		t.Errorf("the email:\n%s", m)
	}
	if strings.Contains(m, "This is "+notify.KindMerged) || strings.Contains(m, "acme/gone") {
		t.Errorf("more than what needs them:\n%s", m)
	}
}
