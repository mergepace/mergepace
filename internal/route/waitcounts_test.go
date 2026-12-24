package route

import (
	"context"
	"fmt"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
)

// The queue lists 20 tasks, but counts every one that hasn't started, each
// under the one reason it waits for.
func TestWaitCountsPastTheList(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.issues, f.open, f.files = nil, nil, map[int][]string{}
	add := func(n int, body string) {
		f.issues = append(f.issues, github.Issue{Number: n, Title: "Task", Body: body})
	}
	add(1, "Paths: free/a.go")
	add(2, "Paths: free/b.go")
	add(3, "Paths: free/a.go") // free, but #1 goes first on the same file
	for i := range 30 {
		add(100+i, fmt.Sprintf("Paths: later/%d.go\nAfter: #1", i))
	}
	for i := range 5 {
		add(200+i, fmt.Sprintf("Paths: web/page%d.go", i)) // web is at its limit
	}
	for i := range 4 {
		add(300+i, "Paths: held/x.go") // #90 changes it
	}
	for i := range 3 {
		add(400+i, fmt.Sprintf("Paths: big/%d.go", i)) // set aside: a person decides
	}
	for i, file := range []string{"web/other0.go", "web/other1.go", "held/x.go"} {
		n := 90 - i
		if file == "held/x.go" {
			n = 80
		}
		f.open = append(f.open, samePull(n, fmt.Sprintf("claude/%d-x", n), "claude[bot]"))
		f.files[n] = []string{file}
	}
	r := newRouter(t, f)
	r.Config.Pace.MaxOpenPerFolder = 2
	r.Holds = holdsFake{lim: TaskLimits{ReviewRounds: 3}, rounds: map[string]int{"#400": 3, "#401": 3, "#402": 3}}
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if want := (WaitCounts{Ready: 2, AfterTask: 30, Folder: 5, Files: 5, Person: 3}); q.Waits != want {
		t.Errorf("waits = %+v, want %+v", q.Waits, want)
	}
	if len(q.Tasks) != MaxQueue {
		t.Errorf("%d tasks listed, want %d", len(q.Tasks), MaxQueue)
	}
	if n := q.Waits.Total(); n != 45 {
		t.Errorf("total = %d, want 45", n)
	}
}
