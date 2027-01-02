package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestHostLimitOutSaysWhatStoppedWhatTookMostAndWhenItGoesOn(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 30, 0, 0, time.UTC)
	l := Links{Repo: func(r string) string { return "https://mp.example/" + r }}
	o := LimitOut{Host: "Somehost", Owner: "Acme", Until: now.Add(27 * time.Minute), Top: "Dispatcher", TopCalls: 2100, Calls: 5000, Case: 7}
	d, ok := HostLimitOut("acme/app", o, now, l)
	if !ok || d.To != Admins || d.Kind != KindLimitOut {
		t.Fatalf("got %+v ok=%v, want an admins' limit-out notice", d, ok)
	}
	for _, want := range []string{"Somehost's limit ran out", "stopped until 2 Jan 12:57 UTC", "dispatcher (42%)"} {
		if !strings.Contains(d.Text, want) {
			t.Fatalf("text %q lacks %q", d.Text, want)
		}
	}
	if d.Link != "https://mp.example/acme/app"+LimitOutPath {
		t.Fatalf("link %q, want the report", d.Link)
	}
	// Each time it runs out is its own notice; the same one is the same key.
	again, _ := HostLimitOut("acme/other", o, now, l)
	o.Case = 8
	next, _ := HostLimitOut("acme/app", o, now, l)
	if d.Key != "host_limit_out:acme:7" || again.Key != d.Key || next.Key == d.Key {
		t.Fatalf("keys %q %q %q", d.Key, again.Key, next.Key)
	}
}

func TestHostLimitOutLeavesOutWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 30, 0, 0, time.UTC)
	o := LimitOut{Owner: "acme", Until: now.Add(time.Minute), Case: 1}
	d, ok := HostLimitOut("acme/app", o, now, Links{})
	if !ok || strings.Contains(d.Text, "Most of it") || d.Link != "" {
		t.Fatalf("got %+v, want no top caller and no link", d)
	}
	for name, bad := range map[string]LimitOut{"no reset": {Owner: "acme", Case: 1}, "no case": {Owner: "acme", Until: now}} {
		if _, ok := HostLimitOut("acme/app", bad, now, Links{}); ok {
			t.Fatalf("%s: a notice was made", name)
		}
	}
	if _, ok := HostLimitOut("", o, now, Links{}); ok {
		t.Fatal("a notice was made without a repository")
	}
}

// #2007: the limit running out tells the admins of the installation's
// repositories, once for each time, from what the store knows.
func TestTellLimitOutReachesOwnersAdminsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2027, 1, 2, 12, 30, 0, 0, time.UTC)
	mem := NewMemory()
	for _, v := range []Viewer{
		{Person: 1, Login: "ann", Repo: "acme/app", Access: "admin", Seen: now.Add(-time.Hour)},
		{Person: 2, Login: "bo", Repo: "acme/app", Access: "write", Seen: now.Add(-time.Hour)},
		{Person: 3, Login: "cy", Repo: "other/app", Access: "admin", Seen: now.Add(-time.Hour)},
	} {
		if err := mem.SeeRepo(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	// An Access that asks Somehost must never be used: the limit is out.
	r := Recipients{Access: func(context.Context, Viewer) (string, error) { t.Error("looked up access"); return "", nil }}
	o := LimitOut{Host: "Somehost", Owner: "Acme", Until: now.Add(27 * time.Minute), Top: "dispatcher", TopCalls: 30, Calls: 100, Case: 5}
	for i := 0; i < 2; i++ { // the second: another server copy, or a restart
		if err := TellLimitOut(ctx, mem, r, Links{}, o, now); err != nil {
			t.Fatal(err)
		}
	}
	count := func(person int64) int {
		items, err := mem.Items(ctx, person, now.Add(-24*time.Hour), 50)
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	if n := count(1); n != 1 {
		t.Fatalf("the admin got %d notices, want 1", n)
	}
	if count(2) != 0 || count(3) != 0 {
		t.Fatal("a writer, or an admin of another owner, was told")
	}
	o.Case = 6 // the next time it runs out
	if err := TellLimitOut(ctx, mem, r, Links{}, o, now); err != nil || count(1) != 2 {
		t.Fatalf("after a second outage: err %v, %d notices, want 2", err, count(1))
	}
	// The App's own calls and a missing case tell nobody.
	TellLimitOut(ctx, mem, r, Links{}, LimitOut{Owner: "app", Until: o.Until, Case: 7}, now)
	TellLimitOut(ctx, mem, r, Links{}, LimitOut{Owner: "acme", Until: o.Until}, now)
	if n := count(1); n != 2 {
		t.Fatalf("got %d notices, want still 2", n)
	}
}
