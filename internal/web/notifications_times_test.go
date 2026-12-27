package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
)

// The Notifications page puts each UTC time in an item's text in a <time
// datetime>, so the browser shows it in the viewer's zone, in a linked
// item and in one without a link alike (#3332).
func TestNotificationsLocalTimes(t *testing.T) {
	t.Parallel()

	srv, _, c, st := notifySite(t)
	get(t, c, srv.URL+"/r/acme/app/today") // octo is seen
	at := time.Now()
	if _, err := st.AddItems(context.Background(), []notify.Item{
		{Person: 1, Key: "linked", Repo: "acme/app", Kind: notify.KindBudgetUsedUp, Link: "/r/acme/app", At: at,
			Text: "All 24 agent starts a day in acme/app are used, so no agent starts until about 21 Nov 14:20 UTC."},
		{Person: 1, Key: "plain", Repo: "acme/app", Kind: notify.KindLimitHeld, At: at,
			Text: "Work in acme/app has waited 45 min. Wait for the reset at 21 Nov 16:05 UTC: Mergepace starts agents again by itself then."},
	}); err != nil {
		t.Fatal(err)
	}
	_, b := get(t, c, srv.URL+"/needs")
	for _, want := range []string{
		`All 24 agent starts a day in acme/app are used, so no agent starts until about <time datetime="`,
		`T14:20:00Z">21 Nov 14:20 UTC</time>.`,
		`Wait for the reset at <time datetime="`,
		`T16:05:00Z">21 Nov 16:05 UTC</time>: Mergepace starts`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("page doesn't show %q:\n%s", want, b)
		}
	}
}
