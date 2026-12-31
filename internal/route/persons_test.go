package route

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
)

// The names of a chat a person guides by hand (#1674): person, or person-
// and a label. A name that only starts like one, or that ends in a start
// ID, is another agent's.
func TestHandGuided(t *testing.T) {
	t.Parallel()
	for agent, want := range map[string]bool{
		"octo/person":                            true,
		"octo/person-task-1":                     true,
		"octo/Person-Task-1":                     true,
		"octo/person-7f3c":                       true,
		"octo/person-" + strings.Repeat("a", 40): true,
		"octo/person-" + strings.Repeat("a", 41): false,
		"octo/person-":                           false,
		"octo/person-a-":                         false,
		"octo/person--a":                         false,
		"octo/person-a b":                        false,
		"octo/person-é":                          false,
		"octo/person_1":                          false,
		"octo/personal":                          false,
		"octo/builder-1":                         false,
		"octo/builder-person":                    false,
		"octo/person-s-7f3c01a9b2":               false,
		"octo/person-task-1-s-7f3c01a9b2":        false,
		"person":                                 false,
		"person-task-1":                          false,
	} {
		if got := HandGuided(agent); got != want {
			t.Errorf("HandGuided(%q) = %v, want %v", agent, got, want)
		}
	}
}

var offered = regexp.MustCompile(`call again with the agent name (person-[0-9a-f]{4})\.`)

// offer is the free name in the answer to a chat whose name is in use.
func offer(t *testing.T, res Result, task string) string {
	t.Helper()
	m := offered.FindStringSubmatch(res.Reason)
	if res.Status != Wait || res.Lease != nil || res.Task != nil || m == nil || !strings.Contains(res.Reason, "working on "+task+" under it") {
		t.Fatalf("answer under a name in use: %+v, want no work, %s and a free name", res, task)
	}
	return m[1]
}

// #1674: a second chat under a name that holds a claim gets neither that
// claim nor another one; it is told a free name, which works. The first
// chat's claim stays its own.
func TestNameInUseGetsAFreeName(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.open = nil
	r := newRouter(t, f)
	ctx := WithHolder(context.Background(), lease.AccountHolder(1))
	first := must(r.Next(ctx, "acme/app", "octo/person"))
	if first.Status != Assigned || first.Task.Ref != "#10" {
		t.Fatalf("first chat: %+v, want #10", first)
	}
	free := offer(t, must(r.Next(ctx, "acme/app", "octo/person")), "#10")
	offer(t, must(r.Next(ctx, "acme/app", "octo/Person")), "#10")
	offer(t, must(r.Claim(ctx, "acme/app", "octo/person", "#10", first.Lease.Paths)), "#10")
	offer(t, must(r.Claim(ctx, "acme/app", "octo/person", "other", []string{"docs/other.md"})), "#10")
	if got := r.Leases.Active("acme/app", r.now()); len(got) != 1 || got[0].ID != first.Lease.ID {
		t.Fatalf("claims after the second chat's asks: %+v, want only the first chat's", got)
	}
	if _, err := r.Leases.RenewBy(first.Lease.ID, lease.AccountHolder(1), time.Hour, r.now()); err != nil {
		t.Fatalf("the first chat renews its claim by its ID: %v", err)
	}
	if second := must(r.Next(ctx, "acme/app", "octo/"+free)); second.Status != Assigned || second.Task.Ref != "#11" {
		t.Fatalf("second chat as %s: %+v, want #11", free, second)
	}
}

// Two chats that ask at once under one name never both get work.
func TestNameInUseAtOnce(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.open = nil
	r := newRouter(t, f)
	ctx := WithHolder(context.Background(), lease.AccountHolder(1))
	got := make([]Result, 6)
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() {
			var err error
			if i%2 == 0 {
				got[i], err = r.Next(ctx, "acme/app", "octo/person")
			} else {
				got[i], err = r.Claim(ctx, "acme/app", "octo/person", "t"+string(rune('0'+i)), []string{"docs/" + string(rune('0'+i)) + ".md"})
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	granted := 0
	for _, res := range got {
		if res.Status == Assigned {
			granted++
		}
	}
	if n := len(r.Leases.Active("acme/app", r.now())); granted != 1 || n != 1 {
		t.Fatalf("%d of 6 asks got work and %d claims are held, want 1 and 1", granted, n)
	}
}

// Every other caller keeps its claim by asking again, as before: an agent
// with another name, a run Mergepace started, and an access key.
func TestNameInUseOnlyForChats(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ agent, holder string }{
		{"octo/builder-1", lease.AccountHolder(1)},
		{"octo/person-s-7f3c01a9b2", lease.AccountHolder(1)},
		{"octo/person", "token:abc"},
		{"octo/person", ""},
	} {
		f := baseFake()
		f.open = nil
		r := newRouter(t, f)
		ctx := WithHolder(context.Background(), c.holder)
		first := must(r.Next(ctx, "acme/app", c.agent))
		again := must(r.Next(ctx, "acme/app", c.agent))
		if first.Lease == nil || again.Lease == nil || again.Lease.ID != first.Lease.ID {
			t.Errorf("%s as %q: %+v then %+v, want the same claim", c.agent, c.holder, first, again)
		}
		if other := must(r.Claim(ctx, "acme/app", c.agent, "other", []string{"docs/other.md"})); other.Status != Assigned {
			t.Errorf("%s as %q, a second task: %+v, want it granted", c.agent, c.holder, other)
		}
	}
}
