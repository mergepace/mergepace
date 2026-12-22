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

// A slow answer isn't cut off at the shared client's shorter default.
func TestOneAttemptMayTakeTheWholeTimeout(t *testing.T) {
	t.Parallel()
	c := NewClient("a-model", "A model")
	if c.Timeout != Timeout || c.HTTP == nil || c.HTTP.Timeout != Timeout {
		t.Fatalf("the call may take %v and one attempt %+v, want %v for both", c.Timeout, c.HTTP, Timeout)
	}
}
