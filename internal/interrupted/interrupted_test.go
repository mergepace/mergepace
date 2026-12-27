package interrupted

import (
	"context"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)

// Stops in a row count only while nothing new is pushed in between.
func TestAfterCountsStopsWithNothingNewPushed(t *testing.T) {
	t.Parallel()
	first := After(nil, Stop{Task: "#1", Head: ""})
	if first.InARow != 1 || first.SetAside() {
		t.Fatalf("first stop = %d in a row, set aside %v; want 1, false", first.InARow, first.SetAside())
	}
	second := After(&first, Stop{Task: "#1", Head: ""})
	third := After(&second, Stop{Task: "#1", Head: ""})
	if second.InARow != 2 || second.SetAside() || third.InARow != 3 || !third.SetAside() {
		t.Fatalf("in a row = %d, %d (set aside %v, %v); want 2, 3 (false, true)", second.InARow, third.InARow, second.SetAside(), third.SetAside())
	}
	pushed := After(&second, Stop{Task: "#1", Head: "abc"})
	if pushed.InARow != 1 || pushed.SetAside() {
		t.Fatalf("after a push = %d in a row; want 1", pushed.InARow)
	}
}

func TestMemoryKeepsOnePerTaskBounded(t *testing.T) {
	t.Parallel()
	var m Memory
	save := func(s Stop, keep time.Duration, most int) Stop {
		t.Helper()
		got, err := m.SaveInterrupted(context.Background(), "Acme/App", s, keep, most)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	end := func(task string, through time.Time) {
		t.Helper()
		if err := m.EndInterrupted(context.Background(), "acme/app", task, through); err != nil {
			t.Fatal(err)
		}
	}
	save(Stop{Task: "#1", At: t0, Paths: []string{"a.go"}}, time.Hour, 2)
	got := save(Stop{Task: "#1", At: t0.Add(time.Minute)}, time.Hour, 2)
	if got.InARow != 2 {
		t.Fatalf("second stop of #1 = %d in a row; want 2", got.InARow)
	}
	save(Stop{Task: "#2", At: t0.Add(2 * time.Minute)}, time.Hour, 2)
	save(Stop{Task: "#3", At: t0.Add(3 * time.Minute)}, time.Hour, 2)
	list := m.List("acme/app", 10)
	if len(list) != 2 || list[0].Task != "#3" || list[1].Task != "#2" {
		t.Fatalf("list = %+v; want #3, #2 (capped at 2, newest first)", list)
	}
	// Older than keep: dropped by the next save.
	save(Stop{Task: "#4", At: t0.Add(2 * time.Hour)}, time.Hour, 2)
	if list := m.List("acme/app", 10); len(list) != 1 || list[0].Task != "#4" {
		t.Fatalf("list = %+v; want only #4", list)
	}
	// End keeps a stop saved after through.
	end("#4", t0)
	if len(m.List("acme/app", 10)) != 1 {
		t.Fatal("End dropped a newer stop")
	}
	end("#4", t0.Add(2*time.Hour))
	if len(m.List("acme/app", 10)) != 0 {
		t.Fatal("End kept the stop")
	}
}
