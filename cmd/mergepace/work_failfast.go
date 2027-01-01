package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	mpusage "github.com/mergepace/mergepace/internal/usage"
)

// A run whose agent ends within agentFailFast of its start, with its claim
// still held, says the agent is broken on this machine (a tool it needs is
// refused, no git access, no sign-in), not that the task is. The worker
// then gives the claim back saying so (release with ended_fast: it doesn't
// set the task aside), reports the end "ended_fast", prints what it can of
// why, and takes no new work for a backoff that doubles (#6509).

const (
	// agentFailFast is how soon an agent's end counts as "at once". The
	// server believes the same time (internal/web/agent_failfast.go).
	agentFailFast = 2 * time.Minute
	// failBackoffMin and failBackoffMax bound the wait after fast ends.
	failBackoffMin = 5 * time.Minute
	failBackoffMax = 2 * time.Hour
	// failTailMax is how much of the agent's output is kept to say why.
	failTailMax = 64 << 10
	// failTextMax is how much of the agent's last message is printed.
	failTextMax = 400
	// failToolsMax is how many denied tool names are printed.
	failToolsMax = 10
)

// failFast is the backoff of one worker process, shared by its slots. A nil
// *failFast never waits (tests that build a workCmd by hand).
type failFast struct {
	mu     sync.Mutex
	streak int
	until  time.Time
	now    func() time.Time // time.Now, a fake in tests
}

func newFailFast() *failFast { return &failFast{now: time.Now} }

// note counts one fast end and returns how long the worker now waits:
// failBackoffMin, then double each time in a row, up to failBackoffMax.
func (f *failFast) note() time.Duration {
	if f == nil {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	d := failBackoffMin
	for i := 0; i < f.streak && d < failBackoffMax; i++ {
		d *= 2
	}
	d = min(d, failBackoffMax)
	f.streak++
	f.until = f.now().Add(d)
	return d
}

// worked ends the streak: a run that didn't end at once.
func (f *failFast) worked() {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.streak, f.until = 0, time.Time{}
	f.mu.Unlock()
}

// left is how long the worker still takes no new work.
func (f *failFast) left() time.Duration {
	if f == nil {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return max(f.until.Sub(f.now()), 0)
}

// pause waits out the backoff; false when ctx ended first. It says once
// that it waits (when it starts to). A worker with a preflight waits with
// its state instead, so the Agents page says why, and tries the agent before
// it takes work again.
func (f *failFast) pause(ctx context.Context, out io.Writer) bool {
	d := f.left()
	if d <= 0 {
		return true
	}
	fmt.Fprintf(out, "The agent ended as soon as it started, so this worker takes no new work for %s. Check the agent on this machine; it tries again after that.\n", d.Round(time.Second))
	return sleepCtx(ctx, d)
}

// tailBuf keeps the last max bytes written to it.
type tailBuf struct {
	mu  sync.Mutex
	b   []byte
	max int
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// agentWhy is what the agent's own output says of its end: its last
// message and the tools it was refused (Claude Code's JSON result:
// "result" and "permission_denials"), as far as the output has them.
func agentWhy(tail string) (last string, denied []string) {
	seen := map[string]bool{}
	for _, line := range strings.Split(tail, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var m struct {
			Result  json.RawMessage `json:"result"`
			Denials []struct {
				Tool string `json:"tool_name"`
			} `json:"permission_denials"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		// The last message itself, or an object that holds it.
		var said string
		var in struct {
			Response string `json:"response"`
		}
		if json.Unmarshal(m.Result, &said) != nil && json.Unmarshal(m.Result, &in) == nil {
			said = in.Response
		}
		if said != "" {
			last = said
		}
		for _, d := range m.Denials {
			if n := plainToolName(d.Tool); n != "" && !seen[n] && len(denied) < failToolsMax {
				seen[n] = true
				denied = append(denied, n)
			}
		}
	}
	return last, denied
}

// plainToolName is name when it is only a tool's name (letters, digits and
// _ - . : up to 64), else "": nothing else from the agent's output is
// printed as a tool name.
func plainToolName(name string) string {
	if name == "" || len(name) > 64 {
		return ""
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.', r == ':':
		default:
			return ""
		}
	}
	return name
}

// fastEndLine is what the worker prints on the machine for a fast end: how
// the agent ended, its last message and the tools it was refused. exit is
// the agent's exit error (nil: a normal end).
func fastEndLine(ran time.Duration, exit error, last string, denied []string, backoff time.Duration) string {
	var b bytes.Buffer
	how := "ended normally"
	if exit != nil {
		how = "ended with an error (" + serverText(exit.Error()) + ")"
	}
	fmt.Fprintf(&b, "The agent %s after %s with its task still claimed and nothing done.", how, ran.Round(time.Second))
	if last = strings.TrimSpace(serverText(last)); last != "" {
		if len(last) > failTextMax {
			last = last[:failTextMax] + "…"
		}
		fmt.Fprintf(&b, " Its last message: %q.", last)
	}
	if len(denied) > 0 {
		fmt.Fprintf(&b, " Tools it was refused: %s. Allow them in the agent's settings (--agent-args).", strings.Join(denied, ", "))
	}
	fmt.Fprintf(&b, " The task goes back to the queue; this worker takes no new work for %s.\n", backoff.Round(time.Second))
	return b.String()
}

// claimHeld asks Mergepace whether the claim lease is still held (renewing
// it answers 404 once it was given back). A call that can't be answered
// says false: nothing is counted on a guess.
func (w *workCmd) claimHeld(ctx context.Context, token, lease string) bool {
	if lease == "" {
		return false
	}
	var ans struct {
		Renewed bool `json:"renewed"`
	}
	code, err := w.call(ctx, "/api/v1/renew", token, map[string]string{"lease_id": lease}, &ans)
	return err == nil && code != http.StatusNotFound && ans.Renewed
}

// endFast is the end of a run whose agent ended within agentFailFast with
// its claim held (see runOne).
const endFast = mpusage.EndEndedFast

// leaseKey carries the claim of a builder run that took its task first, so
// runOne can tell whether it is still held when the agent ends.
type leaseKey struct{}

type heldClaim struct{ id string }

func withClaim(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, leaseKey{}, &heldClaim{id: id})
}

func claimOf(ctx context.Context) string {
	if c, _ := ctx.Value(leaseKey{}).(*heldClaim); c != nil {
		return c.id
	}
	return ""
}

// errorsKey carries where a run's error output is kept too (runAgent).
type errorsKey struct{}

// withErrors keeps what the agent writes to its error output in to, beside
// the terminal.
func withErrors(ctx context.Context, to io.Writer) context.Context {
	return context.WithValue(ctx, errorsKey{}, to)
}

// errorOutput is where the agent's error output goes.
func errorOutput(ctx context.Context) io.Writer {
	if to, ok := ctx.Value(errorsKey{}).(io.Writer); ok {
		return io.MultiWriter(os.Stderr, to)
	}
	return os.Stderr
}

// terminalCodes are the colour and cursor codes of a terminal.
var terminalCodes = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// said is the agent's last words in a run's output: its last message, or,
// when the run failed without one, the last line of its error output.
func (w *workCmd) said(tail, errs string, exit error) string {
	last, _ := agentWhy(tail)
	if last == "" {
		last = agentpkg.LastSaid(w.adapter(), tail)
	}
	if last != "" || exit == nil {
		return last
	}
	lines := strings.Split(strings.TrimSpace(terminalCodes.ReplaceAllString(errs, "")), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// fastEnded decides at the agent's end whether it ended at once with its
// claim held: it says so on the machine, starts the backoff and sets
// w.fastEnd, so the run gives its claim back as such. ran is how long the
// agent ran, tail the end of its output and said its last words.
func (w *workCmd) fastEnded(ctx context.Context, token string, ran time.Duration, exit error, tail, said string) bool {
	lease := claimOf(ctx)
	if w.ff == nil || lease == "" || ran >= agentFailFast || ctx.Err() != nil {
		w.ff.worked()
		return false
	}
	if !w.claimHeld(ctx, token, lease) {
		w.ff.worked()
		return false
	}
	d := w.ff.note()
	w.fastEnd, w.fastLease = true, lease
	_, denied := agentWhy(tail)
	fmt.Fprint(w.out, fastEndLine(ran, exit, said, denied, d))
	w.pre.stopped(said, d)
	return true
}

// releaseFast gives the claim back as one from an agent that ended at once:
// the server doesn't count it toward setting the task aside. A refusal is
// no problem: the claim then ends with the start.
func (w *workCmd) releaseFast(token, why string) {
	if !w.fastEnd || w.fastLease == "" {
		return
	}
	body := map[string]any{"lease_id": w.fastLease, "ended_fast": true}
	if why != "" {
		body["why"] = why // the agent's last words (#82)
	}
	w.call(context.Background(), "/api/v1/release", token, body, nil)
}
