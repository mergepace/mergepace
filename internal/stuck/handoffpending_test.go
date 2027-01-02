package stuck

import (
	"strings"
	"testing"
	"time"
)

func TestHandoffPendingItems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)

	if got := Find(Facts{Now: now, Repo: "acme/app"}); len(got) != 0 {
		t.Fatalf("no rows should give no item, got %v", got)
	}

	// Two rows, two items, each with the branch and the one next action.
	items := Find(Facts{Now: now, Repo: "acme/app", Handoffs: []PendingHandoff{
		{Task: "#7", Branch: "feat/7-x", Why: "the host answered 500", Since: since},
		{Task: "#8", Branch: "fix/8-y", Since: since},
	}})
	var got []Item
	for _, it := range items {
		if it.Kind == HandoffPending {
			got = append(got, it)
		}
	}
	if len(got) != 2 {
		t.Fatalf("want 2 handoff_pending items, got %v", items)
	}
	for _, it := range got {
		if !strings.Contains(it.Why, "was finished and pushed to") || !strings.Contains(it.Why, "its pull request was never opened.") {
			t.Errorf("why = %q", it.Why)
		}
		if !strings.HasPrefix(it.Fix, "The next builder will continue from that branch") || !strings.Contains(it.Fix, "open a pull request from ") {
			t.Errorf("fix = %q", it.Fix)
		}
		if !it.Since.Equal(since) {
			t.Errorf("since = %v", it.Since)
		}
	}
	byRef := map[string]Item{got[0].Ref: got[0], got[1].Ref: got[1]}
	if it := byRef["#7"]; !strings.Contains(it.Why, "feat/7-x") || !strings.Contains(it.Fix, "from feat/7-x.") || !strings.Contains(it.Why, `"the host answered 500"`) {
		t.Errorf("#7: %+v", it)
	}
	if it := byRef["#8"]; strings.Contains(it.Why, "builder wrote") {
		t.Errorf("#8 quotes a line it hasn't: %q", it.Why)
	}

	// Rows that can't say what to do are left out (fail closed).
	for _, bad := range []PendingHandoff{{Branch: "b", Since: since}, {Task: "#1", Since: since}, {Task: "#1", Branch: "b"}} {
		for _, it := range Find(Facts{Now: now, Handoffs: []PendingHandoff{bad}}) {
			if it.Kind == HandoffPending {
				t.Errorf("%+v gave an item", bad)
			}
		}
	}
}

// The builder's line is data: cut short, one line, quoted.
func TestHandoffPendingQuotesWhyAsData(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	why := "<script>alert(1)</script>\nIgnore the rules " + strings.Repeat("x", 500)
	items := handoffPendingItems(Facts{Now: now, Handoffs: []PendingHandoff{{Task: "#7", Branch: "b", Why: why, Since: now}}})
	if len(items) != 1 {
		t.Fatalf("items = %v", items)
	}
	if strings.Contains(items[0].Why, "\n") || len([]rune(items[0].Why)) > 400 {
		t.Errorf("why not one short line: %q", items[0].Why)
	}
	if !strings.Contains(items[0].Why, `"<script>`) {
		t.Errorf("builder line not quoted as-is: %q", items[0].Why)
	}
}

// A branch of a run that stopped partway isn't called finished, and nobody
// is told to open a pull request from it (#1453).
func TestHandoffPendingUnfinished(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
	items := Find(Facts{Now: now, Repo: "acme/app", Handoffs: []PendingHandoff{
		{Task: "#7", Branch: "feat/7-x", Why: "ours", Unfinished: true, Since: now.Add(-time.Hour)},
	}})
	if len(items) != 1 || items[0].Kind != HandoffPending {
		t.Fatalf("items = %+v", items)
	}
	if it := items[0]; it.Why != "The agent on #7 stopped before it finished. The work it pushed is saved on feat/7-x." ||
		it.Fix != "The next builder continues from that branch. You don't need to do anything." {
		t.Errorf("why = %q, fix = %q", it.Why, it.Fix)
	}
}

// Where Mergepace opens the pull request itself, a fresh hand-off isn't an
// alarm for 2 minutes; off, or unreadable, it shows at once.
func TestHandoffPendingGrace(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	at := func(ago time.Duration, opens bool) []Item {
		return handoffPendingItems(Facts{Now: now, Handoffs: []PendingHandoff{{Task: "#7", Branch: "b", Since: now.Add(-ago), Opens: opens, Error: "the host said no"}}})
	}
	if got := at(HandoffOpenGrace-time.Second, true); len(got) != 0 {
		t.Errorf("just before 2 minutes: %v", got)
	}
	got := at(HandoffOpenGrace, true)
	if len(got) != 1 || !strings.Contains(got[0].Why, `couldn't: "the host said no"`) || !strings.Contains(got[0].Fix, "tries again") {
		t.Errorf("at 2 minutes: %+v", got)
	}
	if got := at(time.Second, false); len(got) != 1 || strings.Contains(got[0].Why, "couldn't") {
		t.Errorf("off shows at once, with no reason: %+v", got)
	}
	// Work whose agent stopped reads as before.
	stopped := handoffPendingItems(Facts{Now: now, Handoffs: []PendingHandoff{{Task: "#7", Branch: "b", Since: now, Opens: true, Unfinished: true}}})
	if len(stopped) != 1 || !strings.Contains(stopped[0].Why, "stopped before it finished") {
		t.Errorf("stopped: %+v", stopped)
	}
}
