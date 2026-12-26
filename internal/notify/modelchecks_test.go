package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestModelChecksUsedUp(t *testing.T) {
	t.Parallel()
	l := Links{Repo: func(repo string) string { return "/r/" + repo }}
	dec := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	d, ok := ModelChecksUsedUp("acme/app", true, dec, l)
	if !ok || d.To != Admins || d.Kind != KindModelChecksUsedUp || d.Link != "/r/acme/app/agents?open=helper" ||
		d.Key != "model_checks_used_up:2026-12:hosted" ||
		!strings.Contains(d.Text, "hosted model's checks") || !strings.Contains(d.Text, "Until 1 Jan 00:00 UTC") || !strings.Contains(d.Text, "add your own model key") {
		t.Fatalf("hosted: %+v %v", d, ok)
	}
	c, _ := ModelChecksUsedUp("acme/app", false, dec.AddDate(0, 0, 3), l)
	if c.Key != "model_checks_used_up:2026-12:connection" || !strings.Contains(c.Text, "raise its monthly limit") {
		t.Fatalf("connection: %+v", c)
	}
	// Another day of the month is the same notice; the next month is a new one.
	again, _ := ModelChecksUsedUp("acme/app", true, dec.AddDate(0, 0, 10), l)
	next, _ := ModelChecksUsedUp("acme/app", true, dec.AddDate(0, 1, 0), l)
	if again.Key != d.Key || next.Key == d.Key {
		t.Fatalf("keys: %q %q %q", d.Key, again.Key, next.Key)
	}
	if _, ok := ModelChecksUsedUp("", true, dec, l); ok {
		t.Fatal("no repository gave a notice")
	}
	if _, ok := ModelChecksUsedUp("acme/app", true, time.Time{}, l); ok {
		t.Fatal("no month gave a notice")
	}
}

// Delivered again and again, an admin gets it once for the month, and not
// while away mode holds ordinary alerts.
func TestModelChecksUsedUpOncePerAdmin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := NewMemory()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	_ = st.SeeRepo(ctx, Viewer{Person: 1, Login: "a", Repo: "acme/app", Access: "admin", Seen: now})
	_ = st.SeeRepo(ctx, Viewer{Person: 2, Login: "w", Repo: "acme/app", Access: "write", Seen: now})
	d, _ := ModelChecksUsedUp("acme/app", true, now, Links{})
	for range 3 {
		if _, err := Deliver(ctx, st, d, Recipients{}, now); err != nil {
			t.Fatal(err)
		}
	}
	if items, _ := st.Items(ctx, 1, time.Time{}, 10); len(items) != 1 || items[0].Kind != KindModelChecksUsedUp {
		t.Fatalf("admin: %+v", items)
	}
	if items, _ := st.Items(ctx, 2, time.Time{}, 10); len(items) != 0 {
		t.Fatalf("a writer got an admins' notice: %+v", items)
	}
	if AwayKeeps(KindModelChecksUsedUp, Away{On: true}) {
		t.Fatal("away mode should hold it")
	}
}
