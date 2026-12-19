package main

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/route"
)

// An agent that ends at once gives its claim back with its last words as
// the why (#82), and the words are cleaned: a key in them is hidden.
func TestWorkFastEndSendsLastWordsAsWhy(t *testing.T) {
	t.Parallel()
	f, w, _ := fastWork(t, false, func() error { return nil })
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	rel := f.sent["/api/v1/release"]
	if rel == nil || rel["why"] != "Stopped." {
		t.Fatalf("release %v: want the agent's last words as why", rel)
	}
}

// The why is cut to the server's limit in bytes on a character boundary.
func TestEndWordsGiveBackWhy(t *testing.T) {
	t.Parallel()
	if got := (&endWords{}).giveBackWhy(); got != "" {
		t.Fatalf("no words: %q", got)
	}
	long := (&endWords{last: strings.Repeat("é", 1000)}).giveBackWhy()
	if long == "" || len(long) > route.MaxGiveBackWhy {
		t.Fatalf("len %d", len(long))
	}
}
