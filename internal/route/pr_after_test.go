package route

import (
	"context"
	"testing"
)

func TestPullAfterWaits(t *testing.T) {
	t.Parallel()
	sf := &stateFake{fake: orderFake(""), states: map[int]string{129: "open", 130: "closed", 20: "open", 10: "open"}, missing: map[int]bool{404: true}}
	r := newRouter(t, sf.fake)
	r.Src = sf
	got := r.PullAfterWaits(context.Background(), "acme/app", map[int]string{
		103: "After: #129",
		104: "After: #130",               // closed: no wait
		105: "After: #105",               // itself: no wait
		106: "After: #130, #129",         // one open
		107: "After: #404",               // doesn't exist: waits, fail closed
		108: "After: #999",               // can't read: waits, fail closed
		109: "After: the review",         // not an After line
		110: "Depends on: #129 and #130", // a second spelling
		111: "After: #20, #10",           // #10 is its own task (closed by it)
		112: "After: #129, #10",          // its branch names #10
	}, map[int][]int{111: OwnTasks("x", []int{10}, nil), 112: OwnTasks("fix/10-a-title", nil, nil)})
	want := map[int]string{
		103: "#129",
		106: "#129",
		107: "#404" + missingNote,
		108: "#999 (can't read it)",
		110: "#129",
		111: "#20",
		112: "#129",
	}
	if len(got) != len(want) {
		t.Fatalf("PullAfterWaits = %v, want %v", got, want)
	}
	for pr, w := range want {
		if got[pr] != w {
			t.Errorf("PR %d waits %q, want %q", pr, got[pr], w)
		}
	}
	// Each ref is read once, whatever number of pull requests name it.
	if sf.reads > 6 {
		t.Errorf("reads = %d, want one per ref", sf.reads)
	}
}
