package web

import (
	"context"
	"errors"
	"testing"
)

// A check of checkAll that panics counts as refused, with an error, gives
// its slot back (more panics than slots still let the rest be checked) and
// doesn't stop the server (#424).
func TestCheckAllPanicIsRefused(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/ok"}
	for i := range 12 { // more than checkAll's 8 slots
		repos = append(repos, "acme/bad"+string(rune('a'+i)))
	}
	got, err := checkAll(context.Background(), repos, func(_ context.Context, repo string) (bool, error) {
		if repo != "acme/ok" {
			panic("test: the check broke")
		}
		return true, nil
	})
	if !errors.Is(err, errCheckPanicked) {
		t.Fatalf("err %v, want errCheckPanicked", err)
	}
	if !got["acme/ok"] {
		t.Fatal("the check that worked was lost")
	}
	for _, r := range repos[1:] {
		if ok, seen := got[r]; !seen || ok {
			t.Fatalf("%s: %v, %v; want refused", r, ok, seen)
		}
	}
}
