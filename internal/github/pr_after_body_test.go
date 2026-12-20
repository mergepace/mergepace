package github

import "testing"

func TestAfterLines(t *testing.T) {
	t.Parallel()
	body := "Fixes #5\r\nAfter: #129\nSome text after: #1\n- Depends on: #7, #8\nAfterwards we go on\n"
	got := AfterLines(body)
	want := "After: #129\n- Depends on: #7, #8"
	if got != want {
		t.Fatalf("AfterLines = %q, want %q", got, want)
	}
	if got := AfterLines("nothing here"); got != "" {
		t.Fatalf("AfterLines = %q, want empty", got)
	}
}
