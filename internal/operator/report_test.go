package operator

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A report's text is 1 to 4,000 characters, spaces around it not counted,
// and a refusal never quotes it (#860).
func TestCheckReportAndMessage(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", TextMax)
	for _, c := range []struct {
		happened, expected string
		want               error
	}{
		{"it broke", "it works", nil},
		{long, long, nil},
		{"  ", "it works", ErrNoHappened},
		{"it broke", "\n", ErrNoExpected},
		{long + "x", "it works", ErrTooLong},
		{"it broke", long + "x", ErrTooLong},
		{"it broke \xff", "it works", ErrNotUTF8Text},
	} {
		if err := CheckReport(c.happened, c.expected); !errors.Is(err, c.want) {
			t.Errorf("CheckReport(%.20q, %.20q) = %v, want %v", c.happened, c.expected, err, c.want)
		}
	}
	for _, c := range []struct {
		text string
		want error
	}{
		{"thanks", nil},
		{" " + long + " ", nil},
		{"", ErrNoMessage},
		{long + "x", ErrTooLong},
	} {
		if err := CheckMessage(c.text); !errors.Is(err, c.want) {
			t.Errorf("CheckMessage(%.20q) = %v, want %v", c.text, err, c.want)
		}
	}
	secret := "my-private-repo " + strings.Repeat("x", TextMax)
	for _, err := range []error{CheckReport(secret, "x"), CheckMessage(secret), CheckReport("\xffmy-private-repo", "x")} {
		if err == nil || strings.Contains(err.Error(), "my-private-repo") {
			t.Errorf("refusal %v quotes the text", err)
		}
	}
}

// The turn is the team's after the sender's message (or none yet), the
// sender's after the team's.
func TestTurnAfter(t *testing.T) {
	t.Parallel()
	if TurnAfter(false) != OursTurn || TurnAfter(true) != TheirsTurn {
		t.Errorf("TurnAfter: %q %q", TurnAfter(false), TurnAfter(true))
	}
}

// One more fits while fewer than max were sent in the last day; past that,
// again is when the oldest that counts leaves the day.
func TestSendAgain(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	if again, ok := SendAgain(nil, 2, now); !ok || !again.Equal(now) {
		t.Errorf("none sent: %v %v", again, ok)
	}
	// Out of order; the one a day and more ago doesn't count.
	sent := []time.Time{ago(time.Hour), ago(SendDay), ago(3 * time.Hour)}
	if _, ok := SendAgain(sent, 3, now); !ok {
		t.Error("two in the day, max 3: refused")
	}
	again, ok := SendAgain(sent, 2, now)
	if ok || !again.Equal(ago(3*time.Hour).Add(SendDay)) {
		t.Errorf("two in the day, max 2: %v %v", again, ok)
	}
	again, ok = SendAgain(append(sent, ago(2*time.Hour)), 2, now)
	if ok || !again.Equal(ago(2*time.Hour).Add(SendDay)) {
		t.Errorf("three in the day, max 2: %v %v", again, ok)
	}
	msg := (&TooMany{Again: again}).Error()
	if !strings.Contains(msg, "5 reports") || !strings.Contains(msg, "10:00 UTC on 25 December") {
		t.Errorf("refusal %q", msg)
	}
	if msg := (&TooMany{Message: true, Again: again}).Error(); !strings.Contains(msg, "20 messages on this report") {
		t.Errorf("message refusal %q", msg)
	}
}
