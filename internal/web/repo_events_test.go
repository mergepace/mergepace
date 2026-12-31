package web

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Issue #148: every kind of event in internal/events/events.go has its own
// words, not the bare kind name.
func TestEventTextCoversEveryKind(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "../events/events.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, sp := range g.Specs {
			v := sp.(*ast.ValueSpec)
			for _, val := range v.Values {
				if l, ok := val.(*ast.BasicLit); ok && l.Kind == token.STRING {
					s, _ := strconv.Unquote(l.Value)
					kinds = append(kinds, s)
				}
			}
		}
	}
	if len(kinds) < 20 {
		t.Fatalf("found only %d event kinds; is the parser reading events.go?", len(kinds))
	}
	for _, k := range kinds {
		if slices.Contains(events.StatsOnly(), k) { // Recent leaves it out of the list
			continue
		}
		got := eventText(events.Event{Kind: k, Agent: "octo/b1", PR: 7, Task: "#3", Detail: "abcdef1234567"})
		if got == "" || got == k {
			t.Errorf("eventText has no words for kind %q: add a case in internal/web/repo.go", k)
		}
	}
}

func TestEventTextApproved(t *testing.T) {
	t.Parallel()

	got := eventText(events.Event{Kind: events.Approved, Agent: "octo/r1", PR: 12, Detail: "0123456789abcdef"})
	if want := "r1 approved #12 at 0123456"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A claim that ends with no news reads as given back (#78, #275): the clock
// alone on the page's day, in full otherwise; older events (no "quiet")
// read the same.
func TestEventTextClaimExpired(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 6, 17, 10, 0, 0, time.UTC)
	e := events.Event{At: at, Kind: events.ClaimExpired, Agent: "octo/b1", Task: "#3", Detail: "quiet 120"}
	if got, want := eventTextAt(e, at.Add(time.Hour)), "#3 was given back at 17:10 UTC (no news from b1)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := eventText(e), "#3 was given back at Fri Nov 6, 17:10 UTC (no news from b1)"; got != want {
		t.Errorf("without now: got %q, want %q", got, want)
	}
	if got, want := eventTextAt(e, at.Add(8*time.Hour)), "#3 was given back at Fri Nov 6, 17:10 UTC (no news from b1)"; got != want {
		t.Errorf("the next day: got %q, want %q", got, want)
	}
	if got := eventTextAt(events.Event{At: at, Kind: events.ClaimExpired, Task: "#3"}, at); got != "#3 was given back at 17:10 UTC (no news from its agent)" {
		t.Errorf("an older event: %q", got)
	}
}

func TestClaimEventQuiet(t *testing.T) {
	t.Parallel()

	s := &Server{Events: &events.Log{}, Now: time.Now}
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	s.ClaimEvent("expired", lease.Lease{Repo: "acme/app", Agent: "octo/b1", Task: "#3", Granted: at, LastSeen: at.Add(10 * time.Minute), Expires: at.Add(130 * time.Minute)})
	r := s.Events.Recent("acme/app", 1)
	if len(r) != 1 || r[0].Kind != events.ClaimExpired || r[0].Detail != "quiet 120" || !r[0].At.Equal(at.Add(130*time.Minute)) {
		t.Fatalf("event %+v, want claim_expired, Detail quiet 120, at its end", r)
	}
}

// A claim granted records who made its key and the key self-review counts
// it as from memory only (Registry.Held): the key claiming was just checked
// on this copy. A key memory doesn't hold isn't read from the database: it
// counts by its own nonce, with no maker.
func TestClaimEventReadsNoDatabase(t *testing.T) {
	t.Parallel()

	s := &Server{Events: &events.Log{}, Issued: &agenttoken.Registry{}, Now: time.Now}
	db := &sharedKeys{rows: map[string]agenttoken.Issued{"n-other": {Nonce: "n-other", By: "kate", MakerID: 9, Group: "g-other"}}}
	if err := s.Issued.UseBackend(context.Background(), db, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.Issued.Restore([]agenttoken.Issued{{Nonce: "n-held", Repo: "acme/app", By: "octo", MakerID: 5, Group: "g-1", Expires: time.Now().Add(time.Hour)}})
	db.mu.Lock()
	db.reads = 0
	db.mu.Unlock()
	s.ClaimEvent("granted", lease.Lease{Repo: "acme/app", Agent: "octo/b1", Task: "#3", Holder: "token:n-held"})
	s.ClaimEvent("granted", lease.Lease{Repo: "acme/app", Agent: "kate/b2", Task: "#4", Holder: "token:n-other"})
	r := s.Events.Recent("acme/app", 2)
	if len(r) != 2 {
		t.Fatalf("events %+v", r)
	}
	byTask := map[string]events.Event{r[0].Task: r[0], r[1].Task: r[1]}
	if e := byTask["#3"]; e.MakerID != 5 || e.Maker != "octo" || e.Holder != "g-1" {
		t.Errorf("held key: %+v, want maker 5 octo and its group", e)
	}
	if e := byTask["#4"]; e.MakerID != 0 || e.Holder != "n-other" {
		t.Errorf("key not held: %+v, want no maker and its own nonce", e)
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.reads != 0 {
		t.Fatalf("%d database reads for claim events", db.reads)
	}
}

// "Working now" says "quiet for N" once an agent has been quiet for
// stuck.ClaimQuietAfter, with the same words as Stuck now.
func TestQuietText(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		ago  time.Duration
		want string
	}{
		{10 * time.Minute, ""},
		{stuck.ClaimQuietAfter - time.Minute, ""},
		{60 * time.Minute, "quiet for 1 h"},
	} {
		if got := quietText(now.Add(-c.ago), now); got != c.want {
			t.Errorf("%v ago: %q, want %q", c.ago, got, c.want)
		}
	}
}

// The launcher events read as plain words in the activity list, never as
// their kind names.
func TestEventTextLaunchers(t *testing.T) {
	t.Parallel()

	d := "l-1 (webhook builder, hooks.example.com)"
	for kind, want := range map[string]string{
		events.LauncherAdded:       "Someone using the server's own access key added a builder launcher",
		events.LauncherRemoved:     "Someone using the server's own access key removed a builder launcher",
		events.LauncherPaused:      "Someone using the server's own access key paused a builder launcher",
		events.LauncherResumed:     "Someone using the server's own access key resumed a builder launcher",
		events.LauncherTested:      "Someone using the server's own access key tested a builder launcher",
		events.LauncherBroken:      "A builder launcher stopped working",
		events.LauncherFixed:       "The builder launcher works again",
		events.LauncherTierChanged: "Someone using the server's own access key changed the size of tasks for a builder launcher",
		events.LaunchBudgetChanged: "Someone using the server's own access key changed the daily start budget: " + d,
		events.LaunchPaused:        "Someone using the server's own access key paused all starts",
		events.LaunchResumed:       "Someone using the server's own access key resumed starts",
	} {
		if got := eventText(events.Event{Kind: kind, Agent: launcherBy, Detail: d}); got != want {
			t.Errorf("%s: %q, want %q", kind, got, want)
		}
	}
}

// #3128: a page's change of a launcher keeps naming the signed-in person.
func TestEventTextLauncherByPerson(t *testing.T) {
	t.Parallel()

	e := events.Event{Kind: events.LauncherAdded, Agent: "octo-owner", Detail: "l-1 (webhook builder, hooks.example.com)"}
	if got, want := eventText(e), "octo-owner added a builder launcher"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}

// #2956: Setup's "Use my account for the reviewer connections" reads as who
// set which launcher to run as whom, before → after.
func TestEventTextLauncherRunsAs(t *testing.T) {
	t.Parallel()

	for detail, want := range map[string]string{
		"l-1 (claude_code_task reviewer, ): now runs as octo (was no one)": "octo-owner set a reviewer launcher to run as octo (was no one)",
		"l-1 (claude_code_task reviewer, ): now runs as octo":              "octo-owner set a reviewer launcher to run as octo",
		"l-1 (claude_code_task reviewer, )":                                "octo-owner set the account a reviewer launcher runs as",
	} {
		e := events.Event{Kind: events.LauncherRunsAsChanged, Agent: "octo-owner", Launcher: "l-1", Detail: detail}
		if got := eventText(e); got != want {
			t.Errorf("%q: %q, want %q", detail, got, want)
		}
	}
}

// #3128: a saved setting change reads as who changed what, before → after,
// with no word of whether it was looser.
func TestEventTextSettingChanged(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		e    events.Event
		want string
	}{
		{events.Event{Kind: events.SettingChanged, Agent: "octo-owner", Detail: events.SettingChangedDetail(true, "Agent starts a day: 200 → 1,000")},
			"octo-owner changed Agent starts a day: 200 → 1,000"},
		{events.Event{Kind: events.SettingChanged, Agent: "octo-owner", Detail: events.SettingChangedDetail(false, "who may merge: Agents merge small changes → Only people merge")},
			"octo-owner changed who may merge: Agents merge small changes → Only people merge"},
		{events.Event{Kind: events.SettingChanged, Agent: settingByMergepace, Detail: events.SettingChangedDetail(false, "Agents at the same time: 1 to 3 → 1 to 2")},
			"Mergepace changed Agents at the same time: 1 to 3 → 1 to 2"},
	} {
		if got := eventText(c.e); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}

// #5085: each person action that went only to the server log reads as a
// plain sentence in What happened.
func TestEventTextPersonActions(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		e    events.Event
		want string
	}{
		{events.Event{Kind: events.AwayStarted, Agent: "octo", Detail: "until 2026-11-30T09:00:00Z; pauses new work; only people merge"},
			"octo turned on away mode until Monday 30 November, 09:00 UTC (pauses new work, only people merge)"},
		{events.Event{Kind: events.AwayStarted, Agent: "octo", Detail: "until 2026-11-30T09:00:00Z"},
			"octo turned on away mode until Monday 30 November, 09:00 UTC"},
		{events.Event{Kind: events.AwayEnded, Agent: "octo"}, "octo ended away mode"},
		{events.Event{Kind: events.WorkerKeyMade, Agent: "octo", Detail: "builder access key for acme/app"}, "octo made a builder access key for acme/app"},
		{events.Event{Kind: events.WorkerKeyMade, Agent: "octo", Detail: "access key for acme/app"}, "octo made an access key for acme/app"},
		{events.Event{Kind: events.AgentForgotten, Agent: "octo", Detail: "builder-3"}, "octo forgot the agent builder-3"},
		{events.Event{Kind: events.MergeResumed, Agent: "octo", Detail: "#812"}, "octo resumed merging after #812 broke main"},
		{events.Event{Kind: events.MergeResumed, Agent: "octo"}, "octo resumed merging after the stop"},
		{events.Event{Kind: events.CheckRequired, Agent: "octo"}, "octo made GitHub require Mergepace's check"},
	} {
		if got := eventText(c.e); got != c.want {
			t.Errorf("%s: %q, want %q", c.e.Kind, got, c.want)
		}
	}
}

func TestEventTextTaskClosed(t *testing.T) {
	t.Parallel()

	e := events.Event{Kind: events.TaskClosed, Agent: "builder-1", Task: "mergepace:docs-12", Detail: route.NoDocsNeeded + ": only tests changed"}
	if got, want := eventText(e), "Builder closed mergepace:docs-12: no docs needed (only tests changed)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	e.Detail = ""
	if got, want := eventText(e), "Builder closed mergepace:docs-12"; got != want {
		t.Errorf("no detail: got %q, want %q", got, want)
	}
}

// A claim_paths_added event names the agent, the task and the files added,
// the first five and then how many more (#2749).
func TestEventTextClaimPathsAdded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		paths events.PathList
		want  string
	}{
		{events.ClaimPaths([]string{"a.go", "a_test.go"}), "added files to #3: a.go, a_test.go"},
		{events.ClaimPaths([]string{"a", "b", "c", "d", "e", "f", "g"}), "added files to #3: a, b, c, d, e and 2 more"},
		{events.AllPaths, "added files to #3"},
		{"", "added files to #3"},
	} {
		got := eventText(events.Event{Kind: events.ClaimPathsAdded, Agent: "octo/b1", Task: "#3", Paths: c.paths})
		if !strings.HasSuffix(got, c.want) || strings.HasSuffix(got, ": **") {
			t.Errorf("paths %q: %q, want it to end %q", c.paths, got, c.want)
		}
	}
}

// ---- A merge conflict is listed as stuck (#2829) ----

// A pin moved by a push reads as its Detail sentence, with the pusher's
// login from Agent (#5298), never the bare kind name.
func TestEventTextReferenceMoved(t *testing.T) {
	t.Parallel()

	detail := events.ReferenceMovedDetail("git:acme/handbook:docs", "c1", "c2", "push to protected main")
	if got, want := eventText(events.Event{Kind: events.ReferenceMoved, Detail: detail}), detail; got != want {
		t.Errorf("no login: got %q, want %q", got, want)
	}
	got := eventText(events.Event{Kind: events.ReferenceMoved, Agent: "octo", Detail: detail})
	if want := "Moved the pin of git:acme/handbook:docs from c1 to c2: push to protected main by octo."; !strings.Contains(got, "push to protected main by") || !strings.Contains(got, "octo") || strings.Contains(got, "reference_moved") {
		t.Errorf("got %q, want the sentence with the login (like %q)", got, want)
	}
}
