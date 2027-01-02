package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	mpusage "github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/workerstate"
)

func (w *workCmd) renew(ctx context.Context, token, lease string, every time.Duration) (released bool) {
	return w.renewUntilStopped(ctx, token, lease, every, func(renewStop) {})
}

// renewStop is why renewUntilStopped stopped renewing a claim it still
// holds.
type renewStop int

const (
	// renewStopped: a person stopped the run; its claims were given back.
	renewStopped renewStop = iota + 1
	// renewRunLimit: the run reached its limit (renewed: false, why
	// run_limit); the claim ends at its time.
	renewRunLimit
	// renewNoLongerNeeded: the claim ended while the run still worked (its
	// pull request merged or closed, its task closed, or another session
	// took it over: renewed false, why stop).
	renewNoLongerNeeded
)

// renewUntilStopped is renew, calling stopped with why when Mergepace
// answers that a person stopped the run, or that the run reached its limit
// (the claim isn't renewed), or that the work is no longer needed (why
// stop): then it renews no more.
func (w *workCmd) renewUntilStopped(ctx context.Context, token, lease string, every time.Duration, stopped func(why renewStop)) (released bool) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			w.sendUsage(ctx, "snapshot", "")
			var ans struct {
				Renewed bool   `json:"renewed"`
				Why     string `json:"why"`
			}
			code, err := w.call(ctx, "/api/v1/renew", token, map[string]string{"lease_id": lease}, &ans)
			if code == http.StatusNotFound {
				return true
			}
			if code == http.StatusForbidden && err != nil && strings.HasPrefix(err.Error(), "Stopped by a person") {
				stopped(renewStopped) // ends the agent, says so once, and renews no more
				return false
			}
			if err == nil && !ans.Renewed && ans.Why == "run_limit" {
				stopped(renewRunLimit) // ends the agent, says so once, and renews no more
				return false
			}
			if err == nil && !ans.Renewed && ans.Why == "stop" {
				stopped(renewNoLongerNeeded) // the same: each further renewal would get this answer again
				return false
			}
			if err != nil && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "mergepace: renewing the claim:", err)
			}
		}
	}
}

// runUsage is what the running agent has used so far (claude and codex
// presets only).
type runUsage struct {
	col   mpusage.Collector
	token string
	base  mpusage.Report
	ended bool // the final report was sent: no snapshot after it (under mu)
	// id starts each of the run's report IDs: the start ID and a random
	// part made once per run (<start>-<random>-final, -snap-N), so nobody
	// can send a report under the run's ID first (#1644). Set by
	// sendUsage when empty.
	id string
}

// usageRunID is a run's report ID start: startID (when there is one) and
// 64 random bits.
func usageRunID(startID string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported systems
	}
	if startID == "" {
		return hex.EncodeToString(b)
	}
	return startID + "-" + hex.EncodeToString(b)
}

// errUsageTryAgain: a usage report couldn't reach Mergepace, or it
// answered it can't take it just now. sendUsage sends it once more, under
// the same report ID, so a report that did arrive counts once.
var errUsageTryAgain = errors.New("try again")

// errUsageRefused: Mergepace refused a usage report as it was written (a
// 4xx other than a key problem or "slow down"). sendUsage sends the final
// report once more without its task, so the start still ends.
var errUsageRefused = errors.New("report refused")

// usageRetryWait is how long sendUsage waits before sending a report again
// (shorter in tests).
var usageRetryWait = 5 * time.Second

// collector reads the preset's output; nil for other commands (their
// runs stay "not known").
func (w *workCmd) collector() mpusage.Collector {
	if a := w.adapter(); a != nil {
		return a.Collector()
	}
	return nil
}

// sendUsage sends the run's usage so far as kind ("snapshot" before a
// Mergepace call, "final" once the agent ended with end). Nothing known,
// nothing sent. Reports go out one at a time, and nothing follows the final
// one: the claim's renewal keeps running until the work returns, after the
// final report. A report that can't be sent never stops the work. It
// returns the report it made (ok false: none).
func (w *workCmd) sendUsage(ctx context.Context, kind, end string) (_ mpusage.Report, ok bool) {
	w.sendMu.Lock()
	defer w.sendMu.Unlock()
	w.mu.Lock()
	ru := w.cur
	if ru != nil && ru.ended {
		ru = nil // the run is over: its final report went out
	}
	if kind == "snapshot" && ru != nil {
		w.snaps++
	}
	if kind == "final" && ru != nil {
		ru.ended = true
	}
	snap := w.snaps
	var id string
	if ru != nil {
		if ru.id == "" {
			ru.id = usageRunID(ru.base.StartID)
		}
		id = ru.id
	}
	w.mu.Unlock()
	if ru == nil {
		return mpusage.Report{}, false
	}
	got, ok := ru.col.Report(kind == "final")
	if !ok {
		return mpusage.Report{}, false
	}
	r := ru.base
	r.Tokens, r.Models, r.Cost, r.Steps, r.Run, r.Source = got.Tokens, got.Models, got.Cost, got.Steps, got.Run, got.Source
	r.Kind = kind
	if kind == "final" {
		r.ReportID = id + "-final"
		r.End = end
		if got.End != "" {
			r.End = got.End
		}
		if got.End == mpusage.EndPlanLimit {
			// Its provider refused for credits (#1624): Mergepace holds the
			// account's starts until the reset, and hands the task to
			// another connection meanwhile. Only the provider's fixed name
			// and the reset time go, never its words.
			r.ResetsAt, r.Provider = got.ResetsAt, got.Provider
		}
		r.EndedAt = time.Now().UTC().Format(time.RFC3339)
	} else {
		r.ReportID = fmt.Sprintf("%s-snap-%d", id, snap)
	}
	send := w.report
	if send == nil {
		send = func(ctx context.Context, token string, r mpusage.Report) error {
			code, err := w.call(ctx, "/api/v1/usage", token, r, nil)
			if err != nil && (code == 0 || code >= 500) {
				return fmt.Errorf("%w: %w", errUsageTryAgain, err)
			}
			if err != nil && code >= 400 && code != http.StatusUnauthorized && code != http.StatusForbidden && code != http.StatusTooManyRequests {
				return fmt.Errorf("%w: %w", errUsageRefused, err)
			}
			return err
		}
	}
	err := send(ctx, ru.token, r)
	if errors.Is(err, errUsageTryAgain) {
		select {
		case <-ctx.Done():
		case <-time.After(usageRetryWait):
			err = send(ctx, ru.token, r) // the same report, the same ID
		}
	}
	if errors.Is(err, errUsageRefused) && kind == "final" && r.Task != "" {
		r.Task = "" // the task wasn't taken: the start must still end
		err = send(ctx, ru.token, r)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mergepace: sending a usage report:", err)
	}
	return r, true
}

// creditLine says on the machine that the agent's provider refused for
// credits (#1624), what Mergepace does about it, and what the person can
// do; "" for any other end.
func creditLine(r mpusage.Report) string {
	if r.End != mpusage.EndPlanLimit {
		return ""
	}
	when := "tries again in 30 minutes, then every hour"
	if t, err := time.Parse(time.RFC3339, r.ResetsAt); err == nil {
		when = "tries again at " + t.Local().Format("Jan 2 15:04")
	}
	return "The agent's AI provider refused to run it: this account is out of credits or of its allowance for now. " +
		"Mergepace starts no more runs of this account and " + when + "; another connected agent can take the task meanwhile. " +
		"To go on sooner, add credits with the provider.\n"
}

// errNoWaits: the server has no /api/v1/work/wait (an older server);
// errTooManyWaits: it holds as many waits as it takes just now (429).
var (
	errNoWaits      = errors.New("the server has no waits")
	errTooManyWaits = errors.New("too many workers are waiting")
	// errUpgrade: the server says this worker is too old; running again
	// won't help until it is updated.
	errUpgrade = errors.New("this worker is too old for this server")
)

// retryLater is a wait's answer that says when to ask again (Retry-After).
// err is what to print, once until it changes (nil: nothing to print);
// grow keeps the reconnect backoff growing across such answers.
type retryLater struct {
	d    time.Duration
	err  error
	grow bool
}

func (r *retryLater) Error() string {
	if r.err == nil {
		return "the server asked this worker to wait"
	}
	return r.err.Error()
}
func (r *retryLater) Unwrap() error { return r.err }

// retryAfterWait reads a Retry-After in seconds, up to 5 minutes.
func retryAfterWait(v string) (time.Duration, bool) {
	secs, err := strconv.Atoi(v)
	if err != nil || secs < 0 || secs > 300 {
		return 0, false
	}
	return time.Duration(secs) * time.Second, true
}

// jitter is a random time from 0 to d ("full jitter").
func jitter(d time.Duration) time.Duration {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(d)+1))
	if err != nil {
		return d
	}
	return time.Duration(n.Int64())
}

// offer is a start this worker acknowledged: it holds a slot, which the
// caller releases when the start ends.
type offer struct {
	repo, token, startID, tier string
	why                        startWhy
}

// waitOnce waits once and runs the starts it is offered, if any.
func (w *workCmd) waitOnce(ctx context.Context) error {
	if !w.slots.waitFree(ctx) {
		return ctx.Err()
	}
	offers, err := w.waitOffers(ctx)
	var wg sync.WaitGroup
	errs := make([]error, len(offers))
	for i, o := range offers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer w.slots.release()
			errs[i] = w.fork().runStartWhy(ctx, o.repo, o.token, o.startID, o.tier, o.why)
		}()
	}
	wg.Wait()
	return errors.Join(append(errs, err)...)
}

// waitOffer is waitOffers for a caller that runs one start: the first
// offer taken, if any.
func (w *workCmd) waitOffer(ctx context.Context) (*offer, error) {
	offers, err := w.waitOffers(ctx)
	if len(offers) == 0 {
		return nil, err
	}
	for range offers[1:] {
		w.slots.release() // only the first is run here
	}
	return offers[0], err
}

// startOffer is one start Mergepace offers a waiting worker.
type startOffer struct {
	StartID string `json:"start_id"`
	Repo    string `json:"repo"`
	Tier    string `json:"tier"`
	PR      int    `json:"pr"`
	// PRTasks: the tasks the pull request of a review start
	// closes; nil when the offer doesn't say.
	PRTasks *[]string `json:"pr_tasks"`
}

// notReadyPause is how long a worker whose agent isn't ready waits after
// a server that doesn't know agent_state offered it starts anyway.
var notReadyPause = 30 * time.Second

// waitOffers keeps one wait open, asking for as many offers as there are
// free slots; when Mergepace offers starts and slots are free, it
// acknowledges them (which makes the start keys) and returns them. An offer
// with no free slot is left unacknowledged, so Mergepace gives it to the
// next waiting worker.
func (w *workCmd) waitOffers(ctx context.Context) ([]*offer, error) {
	// After an agent that ended at once, no new work for a while (#6509);
	// with a preflight the waits go on and say so (below).
	if w.pre == nil && !w.ff.pause(ctx, w.out) {
		return nil, ctx.Err()
	}
	q := url.Values{"tiers": {strings.Join(w.served(), ",")}}
	// One offer for each free slot, so several slots fill at once.
	q.Set("slots", strconv.Itoa(w.slots.freeCount()))
	// Whether this worker's agents can read its keys (#654): "separate"
	// only when every role runs as an agent user, checked at start.
	q.Set("agents", "same")
	if w.separate {
		q.Set("agents", "separate")
	}
	if w.only != "" {
		q.Set("repo", w.only) // offers only for that repository
	}
	if w.version != "" {
		q.Set("version", w.version) // an older server ignores it
	}
	// An agent that isn't installed or signed in: Mergepace offers this
	// wait nothing and the Agents screen says what to run (#1071).
	// The agent's name goes along always: whoever runs the server may have
	// turned it off (#1721).
	notReady := w.ready.current(ctx)
	var hold agentHold
	if notReady == "" {
		// Not tried yet, or it couldn't work (#6579): no work until it can.
		hold = w.pre.hold(ctx)
		notReady = hold.state
	}
	if w.machine != "" {
		q.Set(workerstate.MachineParam, w.machine)
	}
	if hold.next > 0 {
		q.Set(workerstate.NextParam, strconv.Itoa(int(hold.next/time.Second)+1))
	}
	if a := w.adapter(); a != nil {
		q.Set("agent_name", a.Name())
	}
	if notReady != "" {
		q.Set("agent_state", notReady)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(w.key.Server, "/")+"/api/v1/work/wait?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+w.key.Token)
	if hold.why != "" {
		req.Header.Set(workerstate.WhyHeader, workerstate.Why(hold.why))
	}
	client := *w.client
	client.Timeout = 2 * time.Minute // the server answers within its wait length
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("couldn't reach Mergepace at %s", w.key.Server)
	}
	defer resp.Body.Close()
	var got struct {
		Start   *startOffer  `json:"start"`
		Starts  []startOffer `json:"starts"`
		Problem string       `json:"problem"`
		Error   string       `json:"error"`
		Upgrade *struct {
			Line    string `json:"line"`
			Version string `json:"version"`
		} `json:"upgrade"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&got)
	switch {
	case resp.StatusCode == http.StatusOK && got.Upgrade != nil:
		return nil, upgradeError(w.version, got.Upgrade.Version, got.Upgrade.Line)
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		return nil, errNoWaits
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, fmt.Errorf("%w: %s", errKeyStopped, strings.TrimSpace(serverText(got.Error)+" Run mergepace login again"))
	case resp.StatusCode == http.StatusTooManyRequests:
		if d, ok := retryAfterWait(resp.Header.Get("Retry-After")); ok {
			return nil, &retryLater{d: d, err: errTooManyWaits}
		}
		return nil, errTooManyWaits
	case resp.StatusCode == http.StatusConflict:
		// This key already waits on another machine: ask again when the
		// server says, and say it once (#6582).
		msg := cmpOrStr(serverText(got.Error), resp.Status)
		if d, ok := retryAfterWait(resp.Header.Get("Retry-After")); ok {
			return nil, &retryLater{d: d + spreadUpTo(5*time.Second), err: fmt.Errorf("waiting: %s", msg)}
		}
		return nil, fmt.Errorf("waiting: %s", msg)
	case resp.StatusCode == http.StatusServiceUnavailable:
		if d, ok := retryAfterWait(resp.Header.Get("Retry-After")); ok {
			// The server restarted: wait again, but never sooner than a
			// second, and keep the backoff growing so it can't loop.
			return nil, &retryLater{d: max(d, time.Second), grow: true}
		}
		return nil, fmt.Errorf("waiting: %s", cmpOrStr(serverText(got.Error), resp.Status))
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("waiting: %s", cmpOrStr(serverText(got.Error), resp.Status))
	case got.Problem != "":
		// A hold with a known end (the key's runs hit GitHub's limits):
		// say it once and wait until then, rather than ask again and print
		// the same line each try.
		problem := cmpOrStr(serverText(got.Problem), "Mergepace can't give this worker work right now")
		if d, ok := problemWait(resp.Header.Get("Retry-After")); ok {
			fmt.Fprintln(w.out, problem)
			w.sleepFor(ctx, d)
			return nil, nil
		}
		return nil, errors.New(problem)
	case got.Start == nil && len(got.Starts) == 0:
		return nil, nil // the wait ended with nothing: wait again
	case notReady != "":
		// A server that doesn't know agent_state: leave its offers
		// unacknowledged, so they go to another worker, and pause before
		// waiting again rather than be offered the same start at once.
		w.sleepFor(ctx, notReadyPause)
		return nil, nil
	}
	offers := got.Starts
	if len(offers) == 0 {
		offers = []startOffer{*got.Start}
	}
	var out []*offer
	for i := range offers {
		o, err := w.takeOffer(ctx, &offers[i])
		if err != nil {
			if len(out) > 0 {
				fmt.Fprintln(os.Stderr, "mergepace:", err)
				return out, nil
			}
			return nil, err
		}
		if o != nil {
			out = append(out, o)
		}
	}
	return out, nil
}

// upgradeError is what a too-old worker prints: what is wrong and the one
// thing to do. Text from the server is shown only as plain text.
func upgradeError(have, server, line string) error {
	msg := "This worker"
	if have != "" {
		msg += " (" + serverText(have) + ")"
	}
	msg += " is too old for this server"
	if server != "" {
		msg += " (" + serverText(server) + ")"
	}
	msg += ". "
	if line = strings.TrimSpace(line); updateLineOK(line) {
		msg += "Update it by running this on this machine, then start it again:\n" + line
	} else {
		msg += "Install the newest mergepace on this machine, then start it again."
	}
	return upgradeErr(msg)
}

// updateLineOK reports whether the server's update line is one printable
// line from the install script (the whole line is shown: it carries hashes).
func updateLineOK(line string) bool {
	return strings.HasPrefix(line, "curl -fsSL ") && len(line) <= 4000 &&
		!strings.ContainsFunc(line, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// upgradeErr is the message of a too-old worker; it counts as errUpgrade.
type upgradeErr string

func (e upgradeErr) Error() string        { return string(e) }
func (e upgradeErr) Is(target error) bool { return target == errUpgrade }

// problemWait is how long to wait after a wait's problem answer whose
// Retry-After (seconds) says when it ends: until then, plus up to 30 s so
// keys held until the same moment don't all come back at once. Not ok
// without one, or with one beyond MaxCodeHostWait (then it is retried
// with backoff, as before).
func problemWait(retryAfter string) (time.Duration, bool) {
	secs, err := strconv.Atoi(retryAfter)
	if err != nil || secs < 0 || time.Duration(secs)*time.Second > mpusage.MaxCodeHostWait {
		return 0, false
	}
	return time.Duration(secs)*time.Second + spreadUpTo(30*time.Second), true
}

// spreadUpTo is a random duration from 0 to d.
func spreadUpTo(d time.Duration) time.Duration {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(d)+1))
	if err != nil {
		return 0
	}
	return time.Duration(n.Int64())
}

// takeOffer acknowledges one offered start when it is for this worker and
// a slot is free: nil when it is left for another worker.
func (w *workCmd) takeOffer(ctx context.Context, st *startOffer) (*offer, error) {
	got := struct{ Start *startOffer }{st}
	if w.only != "" && !strings.EqualFold(w.only, got.Start.Repo) {
		return nil, nil // can't happen (the wait names the repository); not acknowledged
	}
	if w.key.Role == "reviewer" && w.own.skipReview(got.Start.Repo, got.Start.PR, got.Start.PRTasks, time.Now()) {
		// One of this process's builder slots worked on it or took one of
		// its tasks (or, when the offer doesn't say its tasks, took a task
		// there recently): never review it here, whatever keys the server
		// sees. Not acknowledged, so Mergepace offers it to another worker.
		fmt.Fprint(w.out, leftReviewLine(got.Start.Repo, got.Start.PR, got.Start.PRTasks))
		// Give Mergepace time to offer it to someone else before waiting
		// again, so the same offer doesn't come straight back.
		sleepCtx(ctx, ownSkipPause)
		return nil, nil
	}
	if !w.slots.tryAcquire() {
		return nil, nil // no slot free: leave the offer for another worker
	}
	var ack struct {
		Token  string `json:"token"`
		Tier   string `json:"tier"`
		PR     int    `json:"pr"`
		Reason string `json:"reason"`
		Task   string `json:"task"`
		Rule   string `json:"rule"`
		Role   string `json:"role"`
	}
	if _, err := w.call(ctx, "/api/v1/work/ack", w.key.Token, w.ackBody(got.Start.StartID), &ack); err != nil {
		w.slots.release()
		return nil, err
	}
	var prs []int
	if ack.PR > 0 {
		prs = []int{ack.PR}
	}
	// rule: why the start was made, so the start goes the right way even
	// when start_info can't be asked; start_info still gives the role text.
	why := startWhy{rule: ack.Rule, prs: prs, reason: ack.Reason, task: ack.Task, lookup: true}
	if ack.Role == recoveryRole {
		// A recovery start (#171) on a worker of any role: never run as
		// that role's work, even when start_info can't be asked.
		why.rule = recoveryRole
	}
	if ack.PR == got.Start.PR {
		why.prTasks = got.Start.PRTasks
	}
	return &offer{got.Start.Repo, ack.Token, got.Start.StartID, cmpOrStr(ack.Tier, "standard"), why}, nil
}

// ackBody is what confirming start startID sends: the start, the agent
// this worker runs as people read it (its adapter's title, #1800) and the
// machine it runs on (as its waits say it), so pages can say which agent
// did the work, and where. A command that isn't a known agent sends no
// name, and a machine whose name isn't known sends none.
func (w *workCmd) ackBody(startID string) map[string]string {
	body := map[string]string{"start_id": startID}
	if a := w.adapter(); a != nil {
		body["agent"] = a.Spec().Title
	}
	if w.machine != "" {
		body["machine"] = w.machine
	}
	return body
}

func cmpOrStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// agentUserList is the agent users of roles, in order (nil without agent
// users).
func agentUserList(au *agentUsers, roles []string) []string {
	if au == nil {
		return nil
	}
	var out []string
	for _, r := range roles {
		out = append(out, au.forRole(r))
	}
	return out
}
