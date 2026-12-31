package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/faults"
	"github.com/mergepace/mergepace/internal/launcher"
)

// #1883: a launcher that stopped is named, with why, and linked to the
// Agents page; two launchers stopping at once are two different
// notifications that say which is which. An event naming no launcher
// keeps the general line.
func TestFromEventLauncherBrokenNamesIt(t *testing.T) {
	t.Parallel()

	ev := func(detail string) Draft {
		t.Helper()
		d, ok := FromEvent(events.Event{Repo: "acme/app", Kind: events.LauncherBroken, Agent: "mergepace", Detail: detail, At: t0}, "", links)
		if !ok {
			t.Fatalf("%q: no notification", detail)
		}
		return d
	}
	a := ev("l-1a (webhook builder, hooks.example:8443): Its last 3 starts never called Mergepace.")
	if want := "Mergepace can't start the builder agent in acme/app."; a.Text != want {
		t.Errorf("text %q, want %q", a.Text, want)
	}
	if a.Link != "/r/acme/app/agents?open=connections#launcher-l-1a" || a.To != Writers || a.Kind != KindLauncherBroken {
		t.Errorf("got %+v", a)
	}
	b := ev("l-2b (webhook reviewer, hooks.example): Its last 3 starts never called Mergepace.")
	if a.Key == b.Key || a.Text == b.Text {
		t.Errorf("two launchers stopping at once share key %q or text %q", a.Key, a.Text)
	}
	if again := ev("l-1a (webhook builder, hooks.example:8443): Its last 3 starts never called Mergepace."); again.Key != a.Key {
		t.Errorf("the same event gives keys %q and %q", a.Key, again.Key)
	}
	if d := ev(""); d.Text != "Mergepace stopped starting agents in acme/app." || d.Link != "/r/acme/app/agents" {
		t.Errorf("no launcher named: got %+v", d)
	}
	if d := ev("l-3c (webhook builder, h)"); d.Text != "Mergepace can't start the builder agent in acme/app." {
		t.Errorf("no reason: text %q", d.Text)
	}
}

// #2041: the launcher a launcher_broken event is about comes from its own
// field; an event recorded before the field was kept still finds it at the
// start of Detail, so both count as the same launcher.
func TestFromEventLauncherBrokenReadsTheField(t *testing.T) {
	t.Parallel()

	const detail = "l-1a (webhook builder, hooks.example): Its last 3 starts never called Mergepace."
	draft := func(e events.Event) Draft {
		t.Helper()
		e.Repo, e.Kind, e.Agent, e.At = "acme/app", events.LauncherBroken, "mergepace", t0
		d, ok := FromEvent(e, "", links)
		if !ok {
			t.Fatalf("%+v: no notification", e)
		}
		return d
	}
	withField, before := draft(events.Event{Launcher: "l-1a", Detail: detail}), draft(events.Event{Detail: detail})
	if withField.Key != before.Key || withField.Text != before.Text {
		t.Errorf("with the field %+v, before it %+v: want the same notification", withField, before)
	}
	// The field wins over Detail's first word.
	if d := draft(events.Event{Launcher: "l-9z", Detail: detail}); d.Key == before.Key || !strings.Contains(d.Key, ":l-9z:") {
		t.Errorf("key %q doesn't follow the event's launcher l-9z", d.Key)
	}
}

// #2447: a launcher stopped by refused starts tells the refusal and its
// fix whole, never cut short.
func TestFromEventLauncherBrokenRefusedIsWhole(t *testing.T) {
	t.Parallel()

	repo := strings.Repeat("o", 39) + "/" + strings.Repeat("n", 100)
	why := launcher.RefusedReason(launcher.RefusedNoAccess)
	d, ok := FromEvent(events.Event{Repo: repo, Kind: events.LauncherBroken, Agent: "mergepace", Detail: "l-1a (webhook builder, hooks.example): " + why, At: t0}, "", links)
	if !ok {
		t.Fatal("no notification")
	}
	want := "Mergepace stopped starting agents in " + repo + "."
	if d.Text != want {
		t.Errorf("text %q, want %q", d.Text, want)
	}
}

// An applied suggestion is one notice for each admin who has seen the
// repository (not writers, not an admin who came after), with Undo's link
// on the Report; delivered twice (two server copies) it is still one each;
// while away it is held (the digest says it).
func TestSuggestionAppliedNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := t0.Add(-time.Hour)
	d, ok := SuggestionApplied("acme/app", "file_clash", "go.sum", "added go.sum to “One pull request at a time”", "Most pull requests at once: 4", at, links)
	if !ok || d.To != Admins || d.Kind != KindSuggestionApplied || d.Link != "/r/acme/app/report?open=rp6#applied" {
		t.Fatalf("draft = %+v, %v", d, ok)
	}
	if want := "Mergepace added go.sum to “One pull request at a time” in acme/app."; d.Text != want {
		t.Errorf("text = %q, want %q", d.Text, want)
	}
	if _, ok := SuggestionApplied("acme/app", "file_clash", "", "x", "", at, links); ok {
		t.Error("a notice without its target was made")
	}
	other, _ := SuggestionApplied("acme/app", "file_clash", "go.sum", "added go.sum to “One pull request at a time”", "", at.Add(time.Minute), links)
	if other.Key == d.Key {
		t.Error("a later change to the same file has the same key")
	}

	st := NewMemory()
	for _, v := range []Viewer{
		{Person: 1, Login: "a", Repo: "acme/app", Access: "admin", Seen: t0.Add(-2 * time.Hour)},
		{Person: 2, Login: "b", Repo: "acme/app", Access: "admin", Seen: t0.Add(-2 * time.Hour)},
		{Person: 3, Login: "w", Repo: "acme/app", Access: "write", Seen: t0.Add(-2 * time.Hour)},
		{Person: 4, Login: "late", Repo: "acme/app", Access: "admin", Seen: t0, First: t0},
	} {
		if err := st.SeeRepo(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	away := false
	r := Recipients{Away: func(string) Away { return Away{On: away} }}
	away = true
	if n, err := Deliver(ctx, st, d, r, t0); err != nil || n != 0 {
		t.Fatalf("while away: %d, %v; want none", n, err)
	}
	away = false
	for i := range 2 { // a second server copy delivers the same change
		if _, err := Deliver(ctx, st, d, r, t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	for person, want := range map[int64]int{1: 1, 2: 1, 3: 0, 4: 0} {
		got, _ := st.Items(ctx, person, t0.Add(-time.Hour), 10)
		if len(got) != want {
			t.Errorf("person %d got %d notices, want %d", person, len(got), want)
		}
	}
}

// #5307: Mergepace undoing a merge that broke main is one notification for
// writers, "Mergepace undid #N: it broke main. See #M.", linking to
// the revert, the same for a repeated event; an event without a merge or a
// revert number is none.
func TestFromEventAutoReverted(t *testing.T) {
	t.Parallel()
	e := events.Event{Repo: "acme/app", Kind: events.AutoReverted, PR: 7, Detail: "51", At: t0}
	d, ok := FromEvent(e, "", links)
	if !ok {
		t.Fatal("no notification")
	}
	if want := "Mergepace undid #7 in acme/app because it broke main."; d.Text != want {
		t.Errorf("text %q, want %q", d.Text, want)
	}
	if d.To != Writers || d.Kind != KindAutoReverted || d.PR != 7 || d.Link != links.PR("acme/app", 51) || d.Link == "" {
		t.Errorf("got %+v", d)
	}
	e.At = t0.Add(time.Minute)
	if again, _ := FromEvent(e, "", links); again.Key != d.Key {
		t.Errorf("a repeated event gives keys %q and %q", d.Key, again.Key)
	}
	for _, bad := range []events.Event{
		{Repo: "acme/app", Kind: events.AutoReverted, Detail: "51", At: t0},
		{Repo: "acme/app", Kind: events.AutoReverted, PR: 7, Detail: "", At: t0},
		{Repo: "acme/app", Kind: events.AutoReverted, PR: 7, Detail: "x", At: t0},
		{Repo: "acme/app", Kind: events.AutoRevertSkipped, PR: 7, Detail: "a person merged #7", At: t0},
	} {
		if d, ok := FromEvent(bad, "", links); ok {
			t.Errorf("%+v: notification %+v", bad, d)
		}
	}
}

// No notification text names a page that is gone, or is longer than one
// short line (#4138).
func TestDraftsSayNoOldPageNames(t *testing.T) {
	t.Parallel()

	var texts []string
	for _, k := range []string{events.MainRed, events.PausedEverything, events.LauncherBroken, events.LauncherFixed, events.MainGreen, events.CIHoldStarted} {
		d, ok := FromEvent(events.Event{Kind: k, Repo: "acme/app", Agent: "octo", At: time.Unix(1e9, 0)}, "", links)
		if !ok {
			t.Fatalf("%s gave no draft", k)
		}
		texts = append(texts, d.Text)
	}
	for _, h := range []Held{{Code: "budget", Limit: 24}, {Code: "budget_near", Used: 20, Limit: 24}} {
		d, ok := FromHeld("acme/app", h, time.Unix(1e9, 0), links)
		if !ok {
			t.Fatalf("%s gave no draft", h.Code)
		}
		texts = append(texts, d.Text)
	}
	for _, text := range texts {
		for _, bad := range []string{"Overview", "on Agents", "Set for you", "Press "} {
			if strings.Contains(text, bad) {
				t.Errorf("%q says %q", text, bad)
			}
		}
		if n := len(strings.Fields(text)); n > 16 {
			t.Errorf("%q is %d words: a title and one short line", text, n)
		}
	}
}

// A new case is one notification per operator and case, with the same key
// on every server copy; it names no repository.
func TestOperatorCaseDraftsOnePerCase(t *testing.T) {
	t.Parallel()
	ds := OperatorCaseDrafts([]int64{4, 5}, 2, t0, "https://m.example.com/")
	if len(ds) != 2 {
		t.Fatalf("%d drafts, want 2", len(ds))
	}
	d := ds[0]
	if d.Kind != KindOperatorCase || d.Repo != "" || d.Key != "operator_case:4" || d.Link != "https://m.example.com/admin/case/4" || d.Text != "A new case needs you." {
		t.Errorf("got %+v", d)
	}
	if again := OperatorCaseDrafts([]int64{4}, 1, t0.Add(time.Hour), "https://m.example.com"); again[0].Key != d.Key {
		t.Errorf("the same case gives keys %q and %q", d.Key, again[0].Key)
	}
}

// faults.Together or more cases in a minute are one notification, the same
// for every case of that minute.
func TestOperatorCaseDraftsBurstIsOne(t *testing.T) {
	t.Parallel()
	ids := make([]int64, faults.Together)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	ds := OperatorCaseDrafts(ids, faults.Together, t0, "https://m.example.com")
	if len(ds) != 1 || ds[0].Text != "5 new cases need you." || ds[0].Link != "https://m.example.com/admin" {
		t.Fatalf("got %+v", ds)
	}
	later := OperatorCaseDrafts(ids[:1], faults.Together+2, t0.Add(30*time.Second), "https://m.example.com")
	if len(later) != 1 || later[0].Key != ds[0].Key {
		t.Errorf("same minute: keys %q and %q, want one", ds[0].Key, later[0].Key)
	}
	if few := OperatorCaseDrafts(ids[:2], faults.Together-1, t0, ""); len(few) != 2 {
		t.Errorf("one short of the limit gave %d, want 2", len(few))
	}
}

// The day's new workspaces being in is one notification a day, and the text
// fits one.
func TestNewOrgsFullDraftOnceADay(t *testing.T) {
	t.Parallel()
	d := NewOrgsFullDraft(1000000, t0, "https://m.example.com/")
	if d.Repo != "" || d.Link != "https://m.example.com/admin/workspaces" || len(d.Text) > maxText || !strings.HasPrefix(d.Text, "Today's 1000000 new workspaces are in.") {
		t.Errorf("got %+v", d)
	}
	day := t0.UTC().Truncate(24 * time.Hour)
	first, last, next := NewOrgsFullDraft(10, day, ""), NewOrgsFullDraft(10, day.Add(24*time.Hour-time.Second), ""), NewOrgsFullDraft(10, day.Add(24*time.Hour), "")
	if first.Key != last.Key || first.Key == next.Key {
		t.Errorf("keys %q, %q the same day and %q the next", first.Key, last.Key, next.Key)
	}
}

// Only the people given get it, once each however often it is delivered,
// and it never carries a repository.
func TestDeliverToOperators(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := NewMemory()
	d := OperatorCaseDrafts([]int64{9}, 1, t0, "")[0]
	d.Repo = "acme/app"
	for range 2 {
		if _, err := DeliverToOperators(ctx, st, d, []int64{1, 2, 0}, 0, t0); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []int64{1, 2} {
		items, _ := st.Items(ctx, p, time.Time{}, 10)
		if len(items) != 1 || items[0].Repo != "" || items[0].Kind != KindOperatorCase {
			t.Errorf("person %d: %+v", p, items)
		}
	}
	if items, _ := st.Items(ctx, 3, time.Time{}, 10); len(items) != 0 {
		t.Errorf("someone not given it got %+v", items)
	}
	if n, _ := DeliverToOperators(ctx, st, d, nil, 0, t0); n != 0 {
		t.Errorf("nobody: %d", n)
	}
}

// The team's answer tells the report's sender once per message, with no
// login and no text, and links to their report; the sender's message tells
// the operators once per message (#862).
func TestReportDraftsOnePerMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := NewMemory()
	a := ReportAnswerDraft(12, 40, "https://m.example.com/")
	if a.Kind != KindReportAnswer || a.Repo != "" || a.Link != "https://m.example.com/support/12" || a.Text != "Mergepace's team answered your report." {
		t.Errorf("answer: %+v", a)
	}
	for _, d := range []Draft{a, ReportAnswerDraft(12, 40, "https://m.example.com"), ReportAnswerDraft(12, 41, "")} {
		if _, err := DeliverToOperators(ctx, st, d, []int64{3}, 1, t0); err != nil {
			t.Fatal(err)
		}
	}
	if items, _ := st.Items(ctx, 3, time.Time{}, 10); len(items) != 2 {
		t.Errorf("two messages, two copies: %d notifications, want 2", len(items))
	}
	// Two server copies telling the operators of one message: once each.
	for range 2 {
		if _, err := DeliverToOperators(ctx, st, ReportMessageDraft(12, 41, ""), []int64{5, 6}, 0, t0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := DeliverToOperators(ctx, st, ReportMessageDraft(12, 43, ""), []int64{5, 6}, 0, t0); err != nil {
		t.Fatal(err)
	}
	for _, p := range []int64{5, 6} {
		if items, _ := st.Items(ctx, p, time.Time{}, 10); len(items) != 2 {
			t.Errorf("operator %d: %d notifications for two messages, want 2", p, len(items))
		}
	}
	m := ReportMessageDraft(12, 41, "")
	if m.Kind != KindOperatorCase || m.Link != "/admin/case/12" || m.Key == ReportMessageDraft(12, 42, "").Key || m.Key != ReportMessageDraft(12, 41, "x").Key {
		t.Errorf("message: %+v", m)
	}
}
