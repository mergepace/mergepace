package savework

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestParse(t *testing.T) {
	t.Parallel()
	msg := "Saved work: the run stopped\n\nMergepace-Start: s-7f3c01a9b2\nMergepace-Stopped: credits\n" +
		"Mergepace-Resets-At: 2026-12-27T15:45:00Z\nMergepace-Left-Out: .env (may hold a secret)\n" +
		"Mergepace-Stopped: error\nMergepace-Left-Out: notes.txt (not in the claim)\n"
	got := Parse(msg)
	want := Stop{StartID: "s-7f3c01a9b2", Reason: Credits, ResetsAt: time.Date(2026, 12, 27, 15, 45, 0, 0, time.UTC),
		LeftOut: []string{".env (may hold a secret)", "notes.txt (not in the claim)"}}
	if got.StartID != want.StartID || got.Reason != want.Reason || !got.ResetsAt.Equal(want.ResetsAt) || !slices.Equal(got.LeftOut, want.LeftOut) {
		t.Errorf("Parse = %+v, want %+v", got, want)
	}
	// Values it can't read count for nothing; a reset time needs a reason.
	for _, m := range []string{
		"Mergepace-Start: someone\nMergepace-Stopped: tired\nMergepace-Resets-At: 2026-12-27T15:45:00Z",
		"  Mergepace-Stopped: credits\nMergepace-Resets-At: soon",
	} {
		if got := Parse(m); got.StartID != "" || got.Reason != "" || !got.ResetsAt.IsZero() {
			t.Errorf("Parse(%q) = %+v, want nothing", m, got)
		}
	}
}

func TestWriteClaim(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := WriteClaim(dir, "s-0000abcd", Claim{Branch: branch, Paths: []string{"a.go"}}); err == nil {
		t.Error("wrote a claim with no git folder")
	}
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Claim{
		{Branch: "main", Paths: []string{"a.go"}},
		{Branch: "mergepace/saved/../main", Paths: []string{"a.go"}},
		{Branch: "mergepace/saved/x.lock", Paths: []string{"a.go"}},
		{Branch: branch, Paths: []string{"../a.go", "/etc/passwd", ":(top)x", "a b"}},
	} {
		if err := WriteClaim(dir, "s-0000abcd", c); err == nil {
			t.Errorf("WriteClaim(%+v) took it", c)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", ClaimFile)); err == nil {
		t.Fatal("a refused claim was written")
	}
	if err := WriteClaim(dir, "not-a-start", Claim{Branch: branch, Paths: []string{"internal/**", "../x", "docs/*.md"}}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, ".git", ClaimFile))
	if want := "branch=" + branch + "\npath=internal/**\npath=docs/*.md\n"; string(b) != want {
		t.Errorf("claim file %q, want %q", b, want)
	}
}

// The loop saves every 5 minutes while the run works and once more at the
// stop, with why, even when the run's context has ended.
func TestStartSavesEveryFiveMinutesAndAtTheStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var calls []string
		ctx, cancel := context.WithCancel(context.Background())
		stop := Start(ctx, Every, func(ctx context.Context, args ...string) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, strings.Join(args, " ")+map[bool]string{true: " (ended)"}[ctx.Err() != nil])
		})
		time.Sleep(11 * time.Minute)
		synctest.Wait()
		cancel() // the run ended
		stop(Credits)
		time.Sleep(time.Hour)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if want := []string{"save", "save", "stop credits"}; !slices.Equal(calls, want) {
			t.Errorf("calls %q, want %q", calls, want)
		}
	})
}

func TestReason(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		late, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		time.Sleep(2 * time.Minute)
		stopped, stop := context.WithCancel(context.Background())
		stop()
		for _, c := range []struct {
			ctx  context.Context
			err  error
			want string
		}{
			{late, errors.New("killed"), TimeLimit},
			{context.Background(), errors.New("exit 1"), Error},
			{stopped, errors.New("killed"), Error},
			{context.Background(), nil, ""},
		} {
			if got := Reason(c.ctx, c.err); got != c.want {
				t.Errorf("Reason(%v, %v) = %q, want %q", c.ctx.Err(), c.err, got, c.want)
			}
		}
	})
}

// A stop while a save is on its way waits for it, without cutting it off,
// also when the run's own context has ended; the last save comes after it.
func TestStopWaitsForTheSaveOnItsWay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var calls []string // one run at a time, so the loop and stop never write at once
		release := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		stop := Start(ctx, Every, func(ctx context.Context, args ...string) {
			calls = append(calls, strings.Join(args, " "))
			if args[0] != "save" {
				return
			}
			select {
			case <-ctx.Done():
				calls = append(calls, "cut off")
			case <-release:
				calls = append(calls, "saved")
			}
		})
		time.Sleep(Every)
		synctest.Wait() // the save is on its way
		cancel()
		stopped := make(chan struct{})
		go func() {
			stop(Error)
			close(stopped)
		}()
		synctest.Wait()
		if want := []string{"save"}; !slices.Equal(calls, want) {
			t.Errorf("while the save is on its way: %q, want %q", calls, want)
		}
		close(release)
		<-stopped
		if want := []string{"save", "saved", "stop error"}; !slices.Equal(calls, want) {
			t.Errorf("calls %q, want %q", calls, want)
		}
	})
}
