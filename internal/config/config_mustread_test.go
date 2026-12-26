package config

import (
	"strings"
	"testing"
)

// must_read.not_received (#1226): send_back when left out, block_merge for
// anything Mergepace can't read (fail closed), and read from the server's
// file.
func TestMustReadNotReceived(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"": "send_back", "  ": "send_back", "warn": "warn", " Block_Merge ": "block_merge",
		"send_back": "send_back", "ignore": "block_merge", "advise": "block_merge",
	}
	for in, want := range cases {
		if got := CleanMustReadNotReceived(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	c, err := parse(Default(), "x.yml", []byte("must_read:\n  not_received: warn\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.MustReadNotReceivedIn(); got != "warn" {
		t.Errorf("from the file: %q", got)
	}
	if got := Default().MustReadNotReceivedIn(); got != "send_back" {
		t.Errorf("default: %q", got)
	}
	_, err = parse(Default(), "x.yml", []byte("must_read:\n  not_received: maybe\n"))
	if err == nil || !strings.Contains(err.Error(), "must_read.not_received must be one of block_merge, send_back, warn") {
		t.Errorf("unreadable value: %v", err)
	}
}

// Any move towards warn asks "Looser:" first; a move the other way, or
// none, doesn't.
func TestMustReadNotReceivedLooser(t *testing.T) {
	t.Parallel()
	// Each move, was → now, and whether it is looser.
	moves := map[[2]string]bool{
		{"block_merge", "send_back"}: true, {"block_merge", "warn"}: true, {"send_back", "warn"}: true,
		{"", "warn"}: true, {"garbled", "send_back"}: true,
		{"warn", "send_back"}: false, {"send_back", "block_merge"}: false, {"warn", "garbled"}: false,
		{"", "send_back"}: false, {"warn", "warn"}: false,
	}
	for m, looser := range moves {
		lines := MustReadNotReceivedLooser(m[0], m[1])
		if (len(lines) > 0) != looser {
			t.Errorf("%q → %q: %q, want looser %v", m[0], m[1], lines, looser)
		}
		for _, l := range lines {
			if !strings.HasPrefix(l, "Looser: ") {
				t.Errorf("%q → %q: %q", m[0], m[1], l)
			}
		}
	}
	if got := MustReadNotReceivedLooser("send_back", "warn"); len(got) != 1 || !strings.Contains(got[0], `was "Send it back", now "Warn"`) {
		t.Errorf("line: %q", got)
	}
}
