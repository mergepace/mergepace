package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// stopsAndHandoffs keeps hand-offs and interrupted tasks together, as the
// database does.
type stopsAndHandoffs struct {
	memHandoffs
	*interrupted.Memory
}

// holdsStore is a launcher store that also keeps the accounts held for
// credits.
type holdsStore struct {
	LauncherStore
	holds []interrupted.AccountHold
	err   error
}

func (h holdsStore) AccountHolds(context.Context, []string, []string) ([]interrupted.AccountHold, error) {
	return h.holds, h.err
}

func interruptedServer(t *testing.T, now time.Time, hold *holdsStore, handoffs ...route.Handoff) (*Server, *stopsAndHandoffs) {
	t.Helper()
	st := &stopsAndHandoffs{memHandoffs: memHandoffs{rows: handoffs}, Memory: &interrupted.Memory{}}
	for _, task := range []string{"#7", "#8", "#9", "#10"} {
		if _, err := st.SaveInterrupted(context.Background(), "acme/app", interrupted.Stop{Task: task, Account: "Bot", At: now.Add(-time.Hour)}, 7*24*time.Hour, 200); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{Router: &route.Router{Handoffs: st}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if hold != nil {
		s.Launch.Store = *hold
	}
	return s, st
}

func TestTodayLineForInterruptedTasks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	// Out of credits, with the time they come back.
	hold := &holdsStore{holds: []interrupted.AccountHold{{Account: "bot", Since: now.Add(-time.Hour), ResetsAt: now.Add(3*time.Hour + 45*time.Minute)}}}
	s, _ := interruptedServer(t, now, hold)
	want := "Out of credits. The work on 4 tasks is saved. Agents start again about 15:45 UTC."
	if got := s.interruptedLine(ctx, "acme/app", now); got != want {
		t.Fatalf("line = %q, want %q", got, want)
	}
	// It is Today's status line, ahead of anything else.
	if n := s.nextFor(ctx, "acme/app", route.Status{}, route.Queue{}, "", false, now); n == nil || n.Text != want {
		t.Fatalf("Today's line = %+v", n)
	}

	// No reset time known: Mergepace tries every hour.
	hold.holds[0].ResetsAt = time.Time{}
	s.Launch.Store = *hold
	if got := s.interruptedLine(ctx, "acme/app", now); !strings.HasSuffix(got, "The work on 4 tasks is saved. Mergepace tries every hour.") {
		t.Fatalf("no reset time: %q", got)
	}

	// The holds can't be read: the work is still said to be saved, and no
	// time is promised.
	hold.err = errors.New("database down")
	s.Launch.Store = *hold
	got := s.interruptedLine(ctx, "acme/app", now)
	if !strings.Contains(got, "The work on 4 tasks is saved.") || strings.Contains(got, "UTC") || strings.Contains(got, "credits") {
		t.Fatalf("unreadable holds: %q", got)
	}

	// Nothing interrupted, no store: no line, and Today's line is as before.
	if got := (&Server{Router: &route.Router{}}).interruptedLine(ctx, "acme/app", now); got != "" {
		t.Fatalf("no store: %q", got)
	}
	empty := &Server{Router: &route.Router{Handoffs: &stopsAndHandoffs{Memory: &interrupted.Memory{}}}}
	if got := empty.interruptedLine(ctx, "acme/app", now); got != "" {
		t.Fatalf("nothing interrupted: %q", got)
	}
}

func TestInterruptedTasksHaveNoSeparateItem(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	rows := []route.Handoff{
		{Task: "#7", Branch: "feat/7-x", Why: route.UnfinishedWhy, SavedAt: now.Add(-time.Hour)},   // the run stopped: said in the line
		{Task: "#8", Branch: "feat/8-y", Why: "the build is done", SavedAt: now.Add(-time.Hour)},   // finished, no pull request: still its own item
		{Task: "#20", Branch: "feat/20-z", Why: route.UnfinishedWhy, SavedAt: now.Add(-time.Hour)}, // not interrupted here: stays
	}
	s, _ := interruptedServer(t, now, nil, rows...)
	got := s.pendingHandoffs(context.Background(), "acme/app", now)
	if len(got) != 2 || got[0].Task != "#8" || got[1].Task != "#20" {
		t.Fatalf("an unfinished hand-off of an interrupted task is in the line, not its own item: %+v", got)
	}
}

// While starts are held, the held reason wins: the line never promises an
// agent start the hold prevents.
func TestTodayHeldReasonBeatsInterruptedLine(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	s, _ := interruptedServer(t, now, nil)
	s.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Why: "No agents start: the usage budget is used up.", Since: now}}
	}
	n := s.nextFor(context.Background(), "acme/app", route.Status{}, route.Queue{}, "", false, now)
	if n == nil || !strings.Contains(n.Text, "usage budget") || strings.Contains(n.Text, "start again") || strings.Contains(n.Text, "continues it") {
		t.Fatalf("held reason must win and promise no start: %+v", n)
	}
}

// A stopped task an agent claimed again waits for nobody: Today's line and its
// count leave it out at once, before the next decision deletes the stop
// (#1503).
func TestTodayLeavesOutATaskTakenAgain(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	s, _ := interruptedServer(t, now, nil)
	s.Now = func() time.Time { return now }
	s.Router.Leases, _ = lease.Open("")
	if _, err := s.Router.Leases.Grant("acme/app", "octo/builder-1", "#7", []string{"a.go"}, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	if got := s.interruptedLine(context.Background(), "acme/app", now); !strings.Contains(got, "The work on 3 tasks is saved.") {
		t.Fatalf("line = %q, want 3 tasks: #7 is claimed again", got)
	}
}

// On Needs you a stopped task's pushed branch has no item of its own, while
// one that was finished still has (#1503).
func TestNeedsYouHasNoItemForAStoppedTask(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := limitSite(t)
	at := time.Now().Add(-time.Hour)
	st := &stopsAndHandoffs{Memory: &interrupted.Memory{}, memHandoffs: memHandoffs{rows: []route.Handoff{
		{Task: "#907", Branch: "feat/907-x", Why: route.UnfinishedWhy, SavedAt: at},
		{Task: "#920", Branch: "feat/920-z", Why: "the build is done", SavedAt: at},
	}}}
	if _, err := st.SaveInterrupted(context.Background(), "acme/app", interrupted.Stop{Task: "#907", At: at}, 7*24*time.Hour, 200); err != nil {
		t.Fatal(err)
	}
	app.Router.Handoffs = st
	get(t, c, srv.URL+"/r/acme/app/live")
	settleBackground(t, app)
	_, page := get(t, c, srv.URL+"/needs")
	if !strings.Contains(page, "#920") {
		t.Fatalf("the finished branch isn't on Needs you:\n%s", page)
	}
	if strings.Contains(page, "#907") {
		t.Fatalf("a stopped task has its own item on Needs you:\n%s", page)
	}
}
