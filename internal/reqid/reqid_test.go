package reqid

import (
	"context"
	"net/http"
	"testing"
)

const good = "4bf92f3577b34da6a3ce929d0e0e4736"

func TestRequestIDFromTraceparent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ in, want string }{
		"valid":      {"00-" + good + "-00f067aa0ba902b7-01", good},
		"all zero":   {"00-00000000000000000000000000000000-00f067aa0ba902b7-01", ""},
		"uppercase":  {"00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01", ""},
		"short":      {"00-4bf92f35-00f067aa0ba902b7-01", ""},
		"not hex":    {"00-4bf92f3577b34da6a3ce929d0e0e47zz-00f067aa0ba902b7-01", ""},
		"version ff": {"ff-" + good + "-00f067aa0ba902b7-01", ""},
		"junk":       {"<script>", ""},
		"empty":      {"", ""},
	} {
		if got := FromTraceparent(tc.in); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestRequestIDForRequestAndContext(t *testing.T) {
	t.Parallel()
	r, _ := http.NewRequest("GET", "/", nil)
	r.Header.Set("traceparent", "00-"+good+"-00f067aa0ba902b7-01")
	if got := ForRequest(r); got != good {
		t.Fatalf("got %q", got)
	}
	r.Header.Set("traceparent", "bad")
	a, b := ForRequest(r), ForRequest(r)
	if !Valid(a) || a == b {
		t.Fatalf("want new random valid IDs, got %q and %q", a, b)
	}
	ctx := With(context.Background(), "not-an-id")
	if From(ctx) != "" {
		t.Fatal("an invalid ID must be dropped")
	}
	ctx, cancel := context.WithCancel(With(context.Background(), good))
	kept := Keep(ctx)
	cancel()
	if From(kept) != good || kept.Err() != nil {
		t.Fatal("Keep must keep the ID and drop cancellation")
	}
}
