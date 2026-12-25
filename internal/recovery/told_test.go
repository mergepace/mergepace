package recovery

import (
	"strings"
	"testing"
)

// A quoted cause shows no code escapes: quotes, backslashes and accents
// stay as written, in plain curly quotes.
func TestToldLineShowsNoCodeEscapes(t *testing.T) {
	t.Parallel()
	cause := `main's "build" job fails: C:\tmp café`
	got := ToldLine("the helper", cause, "", nil)
	want := "Stuck. Suggested by the helper: “" + cause + "”"
	if got != want {
		t.Fatalf("ToldLine = %q, want %q", got, want)
	}
	if strings.Contains(got, `\"`) || strings.Contains(got, `\\`) || strings.Contains(got, `\u`) {
		t.Fatalf("code escapes in %q", got)
	}
}
