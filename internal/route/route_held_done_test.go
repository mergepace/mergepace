package route

import "testing"

func TestHeldPhraseAlreadyDoneWaitsForReviewer(t *testing.T) {
	t.Parallel()
	got := heldPhrase(hold{class: heldAside, skip: Skip{Kind: SkipAlreadyDone}})
	if got != AlreadyDoneWaits {
		t.Fatalf("heldPhrase = %q, want %q", got, AlreadyDoneWaits)
	}
}
