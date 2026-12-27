package launcher

import (
	"strings"
	"testing"
)

func TestRefusalReason(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 200)
	for _, c := range []struct{ name, body, want string }{
		{"string", `{"error":"overloaded_error"}`, "overloaded_error"},
		{"type", `{"error":{"type":"rate.limit:x","message":"m"}}`, "rate.limit:x"},
		{"message only", `{"error":{"message":"Queue is full"}}`, "Queue is full"},
		{"code", `{"error":{"code":"E-42"}}`, "E-42"},
		{"control characters and markup", "{\"error\":\"a\\n\\u0000b <script>\\tc\"}", "a b script c"},
		{"long", `{"error":"` + long + `"}`, strings.Repeat("a", MaxRefusalReason)},
		{"not json", "BODY-WITH-DETAILS", ""},
		{"empty", "", ""},
		{"no error", `{"ok":false}`, ""},
		{"error a number", `{"error":5}`, ""},
		{"only symbols", `{"error":"<>!!"}`, ""},
	} {
		if got := RefusalReason([]byte(c.body)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRefusedLine(t *testing.T) {
	t.Parallel()
	if got := RefusedLine("The webhook", 500, []byte(`{"error":"busy"}`)); got != "The webhook answered 500 (busy)." {
		t.Fatalf("got %q", got)
	}
	if got := RefusedLine("The webhook", 502, []byte("<html>")); got != "The webhook answered 502." {
		t.Fatalf("got %q", got)
	}
}
