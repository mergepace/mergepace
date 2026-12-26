package route

import (
	"context"
	"maps"
	"strconv"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
)

// A pull request unblocks the tasks that wait only for it and, through
// their After: lines, whole chains (#1166): each task once, and tasks that
// wait for each other end the walk.
func TestPullChains(t *testing.T) {
	t.Parallel()
	task := func(n int, after ...string) Task {
		return Task{Ref: "#" + strconv.Itoa(n), Number: n, after: after}
	}
	tasks := []Task{
		task(1),
		task(2, "#1"),
		task(3, "#2"),
		task(4, "#3"),
		task(5, "#2", "#3"), // two ways to the chain: counted once
		task(6, "#7"),       // 6 and 7 wait for each other
		task(7, "#6"),
		task(8, "#4", "#1"), // back to the pull request's own task: not looped
	}
	open := []InFlight{{PR: 10, closes: []int{1}}, {PR: 11, closes: []int{9}}}
	// 1 ← 2 ← 3 ← 4 (and 5, 8 on the chain); 6 ⇄ 7.
	got := pullChains(map[int][]string{10: {"#2"}, 11: {"#6"}}, tasks, open)
	if want := map[int]int{10: 5, 11: 2}; !maps.Equal(got, want) {
		t.Fatalf("chains %v, want %v", got, want)
	}
	plain := []Task{task(1), task(2, "#1"), task(3, "#2"), task(4, "#3")}
	if got := pullChains(map[int][]string{10: {"#2"}}, plain, open); got[10] != 3 {
		t.Fatalf("1 ← 2 ← 3 ← 4 counts %d, want 3", got[10])
	}
	if got := pullChains(nil, tasks, open); got != nil {
		t.Fatalf("no blocks: %v", got)
	}
}

// Only the repository's own pull requests whose task carries the security
// label are security fixes; a fork's names nothing.
func TestSecurityPulls(t *testing.T) {
	t.Parallel()
	tasks := []Task{{Ref: "#1", Number: 1, labels: []string{"agent-strong", "Security"}}, {Ref: "#2", Number: 2, labels: []string{"now"}}}
	open := []InFlight{{PR: 10, closes: []int{1}}, {PR: 11, closes: []int{2}}, {PR: 12, closes: []int{1}, fork: true}, {PR: 13, closes: []int{3, 1}}}
	if got, want := securityPulls(tasks, open), map[int]bool{10: true, 13: true}; !maps.Equal(got, want) {
		t.Fatalf("security %v, want %v", got, want)
	}
	if got := securityPulls(tasks[1:], open); got != nil {
		t.Fatalf("no security task: %v", got)
	}
}

// The queue counts whole chains from the same read: PR #7 holds #30, #20
// waits for #30 and #22 for #20, so #7 unblocks two tasks. #30 carries the
// security label, so #7 is a security fix.
func TestQueuePullChains(t *testing.T) {
	t.Parallel()
	f := afterBlocksFake(map[int]string{20: "After: #30"})
	f.issues[0].Labels = []github.Label{{Name: "security"}}
	f.issues = append(f.issues, github.Issue{Number: 22, Title: "Fourth", Body: "Paths: d/**\nAfter: #20"})
	sf := &stateFake{fake: f, states: map[int]string{30: "open"}, missing: map[int]bool{}}
	r := newRouter(t, f)
	r.Src = sf
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if q.PullChains[7] != 2 {
		t.Fatalf("chains %v, want #7: 2", q.PullChains)
	}
	if !q.Security[7] || len(q.Security) != 1 {
		t.Fatalf("security %v, want #7", q.Security)
	}
}
