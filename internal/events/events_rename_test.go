package events

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// #1905: RenameAgent renames a person's page events wherever this copy
// holds them (recent, kept longer, not written yet, the shared reads and a
// read running at the time), once each, and leaves other kinds and other
// people alone.
func TestRenameAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		gone := "a deleted account"
		kinds := []string{PausedEverything, AgentPaused}

		var l Log
		paused := Event{Repo: "acme/app", Kind: PausedEverything, Agent: "Octo", Detail: "until a person resumes", At: now.Add(-time.Minute)}
		byKey := Event{Repo: "acme/app", Kind: AgentPaused, Agent: "octo (access key)", At: now.Add(-50 * time.Second)}
		claim := Event{Repo: "acme/app", Kind: ClaimGranted, Agent: "octo", At: now.Add(-40 * time.Second)} // an agent's bare name
		hubot := Event{Repo: "acme/app", Kind: AgentPaused, Agent: "hubot", At: now.Add(-30 * time.Second)}
		for _, e := range []Event{paused, byKey, claim, hubot} {
			l.Add(e)
		}
		// What the database holds: paused already renamed there, and hubot's.
		written := paused
		written.Agent = gone
		f := &fakeShared{recent: []Event{hubot, written}, longer: []Event{written}, hold: make(chan struct{})}
		l.UseBackend(f)
		l.Recent("acme/app", 10) // a read starts and waits, as if begun before the database's rename
		l.KeptLonger("acme/app")
		for f.reads.Load() < 2 { // both reads have asked the database
			time.Sleep(time.Millisecond)
		}

		mark := l.RenameAgent(kinds, "octo", gone)
		if mark != 4 {
			t.Errorf("mark %d, want 4 (every event recorded before the rename)", mark)
		}
		// The read that started before the rename ends with the old name.
		f.recent = []Event{hubot, paused}
		f.longer = []Event{paused}
		close(f.hold)
		settle(t, &l)

		check := func(where string, list []Event) {
			t.Helper()
			seen := map[string]int{}
			for _, e := range list {
				seen[e.Kind+" "+e.Agent]++
			}
			for k, n := range seen {
				if n > 1 {
					t.Errorf("%s: %q %d times", where, k, n)
				}
			}
			for _, bad := range []string{PausedEverything + " Octo", PausedEverything + " octo", AgentPaused + " octo (access key)"} {
				if seen[bad] > 0 {
					t.Errorf("%s: still %q: %+v", where, bad, list)
				}
			}
		}
		got := l.Recent("acme/app", 10)
		check("recent", got)
		want := map[string]bool{PausedEverything + " " + gone: true, AgentPaused + " " + gone + " (access key)": true,
			ClaimGranted + " octo": true, AgentPaused + " hubot": true}
		for _, e := range got {
			delete(want, e.Kind+" "+e.Agent)
		}
		if len(want) > 0 {
			t.Errorf("recent: missing %v in %+v", want, got)
		}
		check("kept longer", l.KeptLonger("acme/app"))
		es, _ := l.Pending()
		check("pending", es)
		l.Add(Event{Repo: "acme/app", Kind: ClaimGranted, Agent: "hubot/b"}) // newer than the mark: not waited for

		// Waiting for the write: done once Written passes mark.
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if l.WaitWritten(ctx, mark) {
			t.Error("WaitWritten: done before anything was written")
		}
		l.Written(mark)
		if es, _ := l.Pending(); len(es) != 1 { // hubot/b, newer than the mark
			t.Fatalf("pending after writing up to the mark: %+v", es)
		}
		if !l.WaitWritten(context.Background(), mark) {
			t.Error("WaitWritten: not done after Written")
		}
		if m := l.RenameAgent(kinds, "octo", gone); m != 5 {
			t.Errorf("second rename: mark %d, want 5 (every event recorded before it)", m)
		}
		var alone Log
		alone.Add(paused)
		if m := alone.RenameAgent(kinds, "octo", gone); !alone.WaitWritten(context.Background(), m) {
			t.Error("no database: WaitWritten waits")
		}
	})
}

// An event the writer took before a person's login was renamed in the
// database may be written, and Written called, before RenameAgent runs:
// RenameAgent's mark covers every event recorded before it, whoever by,
// so waiting for it covers that one too (#2286, #2315).
func TestRenameAgentMark(t *testing.T) {
	t.Parallel()
	kinds := []string{PausedEverything, AgentPaused}
	var l Log
	if m := l.RenameAgent(kinds, "octo", "a deleted account"); m != 0 {
		t.Errorf("nothing recorded: mark %d, want 0", m)
	}
	l.Add(Event{Repo: "acme/app", Kind: AgentPaused, Agent: "Octo (access key)"})
	l.Add(Event{Repo: "acme/app", Kind: ClaimGranted, Agent: "octo"}) // not a page kind
	_, taken := l.Pending()                                           // the writer takes them
	l.Add(Event{Repo: "acme/app", Kind: AgentPaused, Agent: "octo"})  // after the writer took the others
	l.Written(taken)                                                  // written before the rename
	if m := l.RenameAgent(kinds, "octo", "a deleted account"); m != 3 {
		t.Errorf("RenameAgent: mark %d, want 3 (every event recorded before it)", m)
	}
	if e, _ := l.Pending(); len(e) != 1 || e[0].Agent != "a deleted account" {
		t.Errorf("pending after the rename: %+v", e)
	}
	var nilLog *Log
	if nilLog.RenameAgent(kinds, "octo", "x") != 0 || l.RenameAgent(kinds, "", "x") != 0 {
		t.Error("a nil log or no agent: mark not 0")
	}
}

// RenameAccount matches by account ID (#2335): an event with the deleted
// account's ID is renamed whatever its agent reads, one with another
// account's ID and the same login (someone who signed in again as a new
// account) is not, and one with no ID is renamed by login, as
// RenameAgent does. That holds for the events held and for those recorded
// after it; RenameAgent (no ID) still renames by login alone.
func TestRenameAccount(t *testing.T) {
	t.Parallel()
	gone := "a deleted account"
	kinds := []string{PausedEverything, AgentPaused}
	ev := func(agent string, id int64) Event {
		return Event{Repo: "acme/app", Kind: AgentPaused, Agent: agent, AccountID: id}
	}
	cases := []struct {
		e    Event
		want string
	}{
		{ev("octo", 1), gone},
		{ev("Octo (access key)", 1), gone + " (access key)"},
		{ev("octo-later", 1), gone}, // the account's, under a login it had later
		{ev("octo", 0), gone},
		{ev("octo (access key)", 0), gone + " (access key)"},
		{ev("octo", 2), "octo"}, // a new account with the same login
		{ev("octo (access key)", 2), "octo (access key)"},
		{ev("hubot", 0), "hubot"},
		{Event{Repo: "acme/app", Kind: ClaimGranted, Agent: "octo", AccountID: 1}, "octo"}, // not a page kind
	}
	check := func(where string, list []Event) {
		t.Helper()
		if len(list) != len(cases) {
			t.Fatalf("%s: %d events, want %d: %+v", where, len(list), len(cases), list)
		}
		for i, c := range cases {
			if list[i].Agent != c.want || list[i].AccountID != c.e.AccountID {
				t.Errorf("%s: %+v became %q (account %d), want %q", where, c.e, list[i].Agent, list[i].AccountID, c.want)
			}
		}
	}

	var held Log
	for _, c := range cases {
		held.Add(c.e)
	}
	if m := held.RenameAccount(kinds, 1, "octo", gone); m != uint64(len(cases)) {
		t.Errorf("mark %d, want %d", m, len(cases))
	}
	es, _ := held.Pending()
	check("held", es)

	var later Log
	later.RenameAccount(kinds, 1, "octo", gone)
	for _, c := range cases {
		later.Add(c.e)
	}
	es, _ = later.Pending()
	check("recorded after", es)

	// Without an ID, by login: the new account's events with the login go
	// too, as before, and the ID-only one stays.
	var byLogin Log
	for _, c := range cases {
		byLogin.Add(c.e)
	}
	byLogin.RenameAgent(kinds, "octo", gone)
	es, _ = byLogin.Pending()
	for i, e := range es {
		want := cases[i].want
		switch i {
		case 2:
			want = "octo-later"
		case 5:
			want = gone
		case 6:
			want = gone + " (access key)"
		}
		if e.Agent != want {
			t.Errorf("by login: %+v became %q, want %q", cases[i].e, e.Agent, want)
		}
	}

	// The same deletion's later rename with the ID replaces its first;
	// one by login alone for the same name is a different rename.
	var l Log
	l.RenameAccount(kinds, 1, "octo", gone)
	l.RenameAccount(kinds, 1, "Octo", gone)
	l.RenameAgent(kinds, "octo", gone)
	if len(l.renames) != 2 {
		t.Errorf("%d renames held, want 2", len(l.renames))
	}
}

// Events recorded after RenameAgent (a request that started before the
// account was deleted) are renamed as they are recorded, by Add and
// AddOnce, and OnAdd sees them renamed: the old name never reaches the
// database afterwards (#2315). Other kinds and people stay as they are.
func TestRenameAgentLaterEvents(t *testing.T) {
	t.Parallel()
	gone := "a deleted account"
	kinds := []string{PausedEverything, AgentPaused}
	var seen []string
	l := Log{OnAdd: func(e Event) { seen = append(seen, e.Agent) }}
	l.RenameAgent(kinds, "octo", gone)
	l.Add(Event{Repo: "acme/app", Kind: AgentPaused, Agent: "Octo (access key)", Detail: "octo/b"})
	l.Add(Event{Repo: "acme/app", Kind: ClaimGranted, Agent: "octo"}) // not a page kind
	l.Add(Event{Repo: "acme/app", Kind: AgentPaused, Agent: "hubot"})
	paused := Event{Repo: "acme/app", Kind: PausedEverything, Agent: "octo", Detail: "until a person resumes"}
	if !l.AddOnce(paused, "pause-1", time.Time{}) {
		t.Fatal("AddOnce: not recorded")
	}
	if l.AddOnce(paused, "pause-2", time.Time{}) { // the same pause, found among the kept events
		t.Error("AddOnce: the renamed pause recorded twice")
	}
	want := []string{gone + " (access key)", "octo", "hubot", gone}
	es, _ := l.Pending()
	if len(es) != len(want) {
		t.Fatalf("pending: %+v", es)
	}
	for i, e := range es {
		if e.Agent != want[i] || seen[i] != want[i] {
			t.Errorf("event %d: recorded %q, OnAdd %q, want %q", i, e.Agent, seen[i], want[i])
		}
	}
	for _, e := range l.Recent("acme/app", 10) {
		if e.Kind != ClaimGranted && strings.Contains(e.Agent, "octo") {
			t.Errorf("recent: %+v still names octo", e)
		}
	}

	// Renames are bounded: the oldest goes past renamesHeld.
	for i := range renamesHeld + 5 {
		l.RenameAgent(kinds, fmt.Sprintf("p%d", i), gone)
	}
	l.mu.Lock()
	n := len(l.renames)
	l.mu.Unlock()
	if n != renamesHeld {
		t.Errorf("renames kept: %d, want %d", n, renamesHeld)
	}
}

// #2327: each account deletion keeps one rename however often it renames
// again, so renamesHeld counts deletions, and the list stays bounded.
func TestRenamesHeldCountsDeletions(t *testing.T) {
	t.Parallel()
	kinds := []string{PausedEverything}
	gone := "a deleted account"
	var l Log
	n := renamesHeld - 1
	for i := range n {
		l.RenameAgent(kinds, fmt.Sprintf("user%d", i), gone)
		l.RenameAgent(kinds, fmt.Sprintf("User%d", i), gone) // the same deletion's second rename
	}
	if got := len(l.renames); got != n {
		t.Errorf("%d renames held for %d deletions, want %d", got, n, n)
	}
	l.Add(Event{Repo: "acme/app", Kind: PausedEverything, Agent: "user0"})
	if es, _ := l.Pending(); es[len(es)-1].Agent != gone {
		t.Errorf("the first deletion's rename was dropped: %q", es[len(es)-1].Agent)
	}
	for i := range 2 * renamesHeld {
		l.RenameAgent(kinds, fmt.Sprintf("other%d", i), gone)
	}
	if got := len(l.renames); got > renamesHeld {
		t.Errorf("%d renames held, want at most %d", got, renamesHeld)
	}
	// A different kind list is a different rename.
	l.RenameAgent([]string{AgentPaused}, "other0", gone)
	l.RenameAgent(kinds, "other0", gone)
	if !l.renames[len(l.renames)-1].same(agentRename{kinds: map[string]bool{PausedEverything: true}, old: "OTHER0", new: gone}) ||
		l.renames[len(l.renames)-2].kinds[PausedEverything] {
		t.Errorf("renames with other kinds merged: %+v", l.renames[len(l.renames)-2:])
	}
}

// A rename made at the same instant a read of the database started (a
// coarse clock, or a fake one) still reaches that read: the read may have
// asked before the database renamed. It was missed, and TestRenameAgent
// failed on main when its read and rename shared a tick.
func TestRenameSameInstantAsRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Microsecond)
		paused := Event{Repo: "acme/app", Kind: PausedEverything, Agent: "Octo", At: now.Add(-time.Minute)}
		var l Log
		f := &fakeShared{recent: []Event{paused}, longer: []Event{paused}, hold: make(chan struct{})}
		l.UseBackend(f)
		l.Recent("acme/app", 10)
		synctest.Wait() // the read asked the database; no time passed
		l.RenameAgent([]string{PausedEverything}, "octo", "a deleted account")
		close(f.hold)
		settle(t, &l)
		for _, e := range l.Recent("acme/app", 10) {
			if e.Agent == "Octo" {
				t.Fatalf("a read that started at the rename's instant kept the old name: %+v", e)
			}
		}
	})
}
