package agentspage

import "testing"

// The first block says who works, who was last here and how the connections
// are, in plain words.
func TestNowBlock(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		in          NowIn
		title, line string
	}{
		{"nobody", NowIn{Last: "bot-1", LastAgo: "5 minutes ago", Read: true, Connected: 2}, "Nobody is working", "Last: bot-1, 5 minutes ago. 2 connections, both on."},
		{"nobody, none known", NowIn{Read: true, Connected: 1}, "Nobody is working", "1 connection, on."},
		{"one works", NowIn{Agents: 1, Last: "bot-1", LastAgo: "now", Read: true, Connected: 3}, "1 agent working", "3 connections, all on."},
		{"two work", NowIn{Agents: 2}, "2 agents working", ""},
		{"one paused", NowIn{Read: true, Connected: 3, Paused: 1}, "Nobody is working", "3 connections, 1 paused."},
		{"all paused", NowIn{Read: true, Connected: 2, Paused: 2}, "Nobody is working", "2 connections, both paused."},
		{"unread", NowIn{Connected: 2}, "Nobody is working", ""},
	} {
		got := c.in.Block()
		if got.Title != c.title || got.Line != c.line {
			t.Errorf("%s: got %q / %q, want %q / %q", c.name, got.Title, got.Line, c.title, c.line)
		}
	}
}

// Only a job that is off is folded away.
func TestOffJobs(t *testing.T) {
	t.Parallel()
	if OffJobs(0) != "" || OffJobs(6) != "6 more jobs you can turn on" || OffJobs(1) != "1 more job you can turn on" {
		t.Errorf("fold titles: %q %q %q", OffJobs(0), OffJobs(1), OffJobs(6))
	}
	if !IsOff("qa", "Off") || IsOff("qa", "On") || IsOff("budget", "Off") {
		t.Error("IsOff: only a job that is Off is folded")
	}
}
