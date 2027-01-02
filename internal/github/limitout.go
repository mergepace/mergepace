package github

import (
	"sort"
	"time"

	"github.com/mergepace/mergepace/internal/safe"
)

// LimitOut is an installation's hourly limit running out: GitHub refused a
// call for it and none is made until Until. It carries numbers and names
// only, never a token or any text from GitHub, so it can be told to people
// while the limit is out.
type LimitOut struct {
	// Host is the code host's name, "GitHub".
	Host string
	// Installation is the installation's account (the owner), "token" for
	// a plain token or "app" for the App's own calls.
	Installation string
	// Until is when the limit resets.
	Until time.Time
	// Top is the caller that made most of this server copy's calls this
	// hour ("" when none were counted), TopCalls how many, and Calls all
	// of them.
	Top      string
	TopCalls int
	Calls    int
}

// OnLimitOut sets fn to be called once each time an installation's hourly
// limit runs out on this server copy: when GitHub's refusal starts a
// limit, never for the short "too many calls at once" refusal (which is
// over in a minute) and not again for the calls that follow it. fn runs in
// its own goroutine, so it may take its time; it must not call GitHub
// with the installation's token, which is refused until Until. Set it
// before the server starts; nil turns it off.
func (c *Client) OnLimitOut(fn func(LimitOut)) {
	c.st.mu.Lock()
	c.st.onOut = fn
	c.st.mu.Unlock()
}

// limitOut is the event for e, whose limit just started. Called with
// s.mu held; the caller sends it with sendLimitOut after unlocking.
func (e *keyState) limitOut(key string, now time.Time) LimitOut {
	o := LimitOut{Host: "GitHub", Installation: displayKey(key), Until: e.until}
	if !e.hour.Equal(now.UTC().Truncate(time.Hour)) {
		return o
	}
	callers := make([]string, 0, len(e.calls))
	for name, n := range e.calls {
		o.Calls += n
		callers = append(callers, name)
	}
	// Most calls first; the name breaks a tie, so the answer is the same
	// on every run.
	sort.Slice(callers, func(i, j int) bool {
		if a, b := e.calls[callers[i]], e.calls[callers[j]]; a != b {
			return a > b
		}
		return callers[i] < callers[j]
	})
	if len(callers) > 0 {
		o.Top, o.TopCalls = callers[0], e.calls[callers[0]]
	}
	return o
}

// sendLimitOut hands o to the hook, if one is set, in a goroutine that a
// panic can't take down.
func sendLimitOut(fn func(LimitOut), o LimitOut) {
	if fn == nil {
		return
	}
	safe.Go("github limit out", func() { fn(o) })
}
