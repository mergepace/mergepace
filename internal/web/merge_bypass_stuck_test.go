package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notify"
)

// #4723: GitHub kept a bypass wider than pull requests and it couldn't be
// taken out: the person who pressed still sees the error, it is recorded
// as a looser change, and a second admin gets the "Looser:" notice with
// where to fix it.
func TestAdminBypassStuckTellsOtherAdmins(t *testing.T) {
	t.Parallel()
	const always = `[{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"always"}]`
	h := &bypassHost{actors: `[]`, kept: always, stuck: true}
	app := h.app(t)
	st := notify.NewMemory()
	app.Notify = st
	app.App = nil
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now})
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 2, Login: "root", Repo: "acme/app", Access: "admin", Seen: now})

	status, problem := app.addAdminBypass(ctx, "acme/app", "octo", bypassUnchanged)
	if status == 0 || !strings.Contains(problem, "remove the Repository admin bypass") {
		t.Fatalf("the person who pressed wasn't told: %d %q", status, problem)
	}
	got := kindEvents(app, events.SettingChanged)
	if len(got) != 1 {
		t.Fatalf("%d setting_changed events, want 1: %+v", len(got), got)
	}
	looser, change := events.ParseSettingChanged(got[0].Detail)
	if !looser || got[0].Agent != "octo" || !strings.HasPrefix(change, adminBypassName+": no → yes") ||
		!strings.Contains(change, "Rulesets") {
		t.Errorf("got looser %v, by %q, %q", looser, got[0].Agent, change)
	}
	items, err := notify.List(ctx, st, 2, 100, now)
	if err != nil || len(items) != 1 {
		t.Fatalf("second admin's notices: %+v, %v", items, err)
	}
	if !strings.HasPrefix(items[0].Text, "octo made a rule less strict in acme/app: ") || !strings.Contains(items[0].Text, "Admins can merge without") ||
		items[0].Link != "https://github.com/acme/app/settings/rules" {
		t.Errorf("notice %+v", items[0])
	}
}
