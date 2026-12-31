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

// A told line says who can clear it in today's words, also when it was saved
// with the words before, and the words are never added twice.
func TestPersonSays(t *testing.T) {
	t.Parallel()
	line := strings.TrimPrefix(PersonLine, "Stuck. ")
	for told, want := range map[string]string{
		PersonLine: line, oldPersonLine: line,
		"Stuck. Because. " + PersonRest: PersonRest, "Stuck. Because. " + oldPersonRest: PersonRest,
		"Stuck. Because.": "", "": "",
	} {
		if got := PersonSays(told); got != want {
			t.Errorf("PersonSays(%q) = %q, want %q", told, got, want)
		}
		if again := PersonTold(told); want != "" && again != told {
			t.Errorf("PersonTold(%q) added to it: %q", told, again)
		}
	}
}
