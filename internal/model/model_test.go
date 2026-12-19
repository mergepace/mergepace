package model

import (
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cfg  Config
		def  string
		want error
	}{
		{Config{Model: "m"}, "https://d", ErrNoKey},
		{Config{Key: "k"}, "https://d", ErrNoModel},
		{Config{Key: "k", Model: "m"}, "", ErrNoURL},
		{Config{Key: "k", Model: "m", URL: "https://x"}, "", nil},
		{Config{Key: "k", Model: "m"}, "https://d", nil},
	} {
		if got := Check(tc.cfg, tc.def); got != tc.want {
			t.Errorf("Check(%+v, %q) = %v, want %v", Config{URL: tc.cfg.URL, Model: tc.cfg.Model}, tc.def, got, tc.want)
		}
	}
	for _, msg := range []error{ErrNoKey, ErrNoModel, ErrNoURL} {
		if !strings.Contains(msg.Error(), "save it again") {
			t.Errorf("%q doesn't say what to do next", msg)
		}
	}
}

func TestEndpoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ url, def, path, want string }{
		{"https://a/v1/", "", "/chat/completions", "https://a/v1/chat/completions"},
		{"", "https://d", "v1/messages", "https://d/v1/messages"},
		{" https://a ", "https://d", "x", "https://a/x"},
	} {
		if got := Endpoint(Config{URL: tc.url}, tc.def, tc.path); got != tc.want {
			t.Errorf("Endpoint(%q, %q, %q) = %q, want %q", tc.url, tc.def, tc.path, got, tc.want)
		}
	}
}

func TestCutKeepsWholeCharacters(t *testing.T) {
	t.Parallel()
	if Cut("short") != "short" {
		t.Fatal("cut a short reply")
	}
	got := Cut("a" + strings.Repeat("é", MaxAnswerBytes))
	if len(got) > MaxAnswerBytes || strings.ContainsRune(got, '\uFFFD') || !strings.HasPrefix(got, "aé") {
		t.Fatalf("Cut: %d bytes", len(got))
	}
}

func TestHTTPSOnly(t *testing.T) {
	t.Parallel()
	if HTTPSOnly("") != nil || HTTPSOnly("https://a") != nil || HTTPSOnly("http://a") == nil {
		t.Fatal("HTTPSOnly")
	}
	if !strings.Contains(EmptyAnswer("X").Error(), "X answered with no text") {
		t.Fatal("EmptyAnswer")
	}
}

func TestCentsRoundsUp(t *testing.T) {
	t.Parallel()
	// 1,000 in and 100 out at 300 and 1,500 cents per million tokens:
	// 0.3 + 0.15 = 0.45 cents, rounded up to 1.
	if got := Cents(Usage{In: 1000, Out: 100}, 300, 1500); got != 1 {
		t.Fatalf("Cents = %d, want 1", got)
	}
	if got := Cents(Usage{In: 2_000_000, Out: 1_000_000}, 300, 1500); got != 2100 {
		t.Fatalf("Cents = %d, want 2100", got)
	}
	if got := Cents(Usage{}, 300, 1500); got != 0 {
		t.Fatalf("no use: %d, want 0", got)
	}
}
