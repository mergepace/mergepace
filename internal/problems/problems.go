// Package problems turns the server's own errors into issues on the code host, so an
// agent can fix one without a person reading the log first (#544).
//
// Watch wraps the server's log handler: every line still goes to the log,
// and the lines that say something is broken (Error lines, crashes, 5xx
// answers and the few warnings in Warnings) are counted here per kind. A
// Filer opens one issue for each kind (filer.go).
//
// Only words from the source code ever leave this package: a line's fixed
// text, a few attributes whose values come from the code (kept), and the
// files and functions it came from. An error's text, an address, a
// repository, a person's name or a panic's value can hold outside text or a
// secret, so none of them is even kept in memory.
package problems

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/faults"
)

const (
	// Window, Often: the counting rules are in internal/faults, shared
	// with every tool that sends errors.
	Window = faults.Window
	Often  = faults.Often
	// maxKinds bounds the kinds kept in memory; past it a new kind waits
	// until an old one leaves Window.
	maxKinds = 200
	// maxFrames is the most lines of a crash's stack an issue shows.
	maxFrames = 10
)

// Warnings are the log lines below Error that still mean something is
// broken: a 5xx answer, and an update from the code host that was lost.
var Warnings = []string{
	"server error",
	"webhook: couldn't keep a delivery to try again; it is dropped",
	"webhook: too much work waiting; dropped the oldest, the next event about it tries again",
}

// module starts the name of every function of this repository in a stack.
const module = "github.com/mergepace/mergepace/"

// kept are the attributes an issue may show: their values are written in
// the source code (a route's pattern, a job's name), never outside text.
// plainValue still refuses a value that doesn't look like one.
var kept = map[string]bool{"route": true, "status": true, "job": true, "page": true, "block": true, "tool": true, "section": true}

// funcName is a function's name as the runtime writes it, within its
// package: "web.(*Server).digest-fm", "main.jobs.func3".
var funcName = regexp.MustCompile(`^[A-Za-z0-9_.()*\[\],-]{1,200}$`)

var plainValue = regexp.MustCompile(`^[A-Za-z0-9 _.,:{}/$'()-]{1,100}$`)

// Problem is one kind of error, as an issue tells it.
type Problem struct {
	Text   string   // the log line's fixed text
	Where  string   // "GET /r/{owner}/{name}", "digest": what it happened in, "" when not known
	Status string   // the answer's status, for a 5xx
	File   string   // the source file it comes from, from the repository's root ("" when not known)
	Func   string   // the function
	Kind   string   // the Go type of the error, never its text
	Cause  Cause    // what the error comes from, from its type ("": no error on the line)
	Job    string   // the background job the line is about ("" for none)
	Stack  []string // a crash's own frames, "internal/web/x.go:12 web.(*Server).page"
	Crash  bool
	Cut    bool // something that looked like outside text was cut from Text
	Count  int  // sightings in Window
	First  time.Time
	// JobFile and JobFunc are where the job's own code is (from where it
	// is registered, duework), so its issue names them rather than the
	// scheduler that logged the line. They are not part of Key, so a
	// job's issue keeps its title.
	JobFile, JobFunc string
}

// Key names the kind: the same error keeps it across versions, so it holds
// no line number.
func (p Problem) Key() string {
	return strings.Join([]string{p.Text, p.Where, p.Status, p.File, p.Func}, "|")
}

// Collector counts problems. Make one with New; it is safe to use from
// many goroutines.
type Collector struct {
	now func() time.Time

	mu    sync.Mutex
	kinds map[string]*kind
	wake  chan struct{}
}

type kind struct {
	p    Problem
	seen faults.Sightings
}

// New makes a Collector with the server's clock.
func New(now func() time.Time) *Collector {
	return &Collector{now: now, kinds: map[string]*kind{}, wake: make(chan struct{}, 1)}
}

// Ready says when a problem became worth an issue: at most one signal
// waits, however many came.
func (c *Collector) Ready() <-chan struct{} { return c.wake }

func (c *Collector) add(p Problem) {
	now := c.now()
	key := p.Key()
	c.mu.Lock()
	defer c.mu.Unlock()
	k := c.kinds[key]
	if k == nil {
		if len(c.kinds) >= maxKinds {
			c.dropOldLocked(now)
		}
		if len(c.kinds) >= maxKinds {
			return
		}
		p.First = now
		k = &kind{p: p}
		c.kinds[key] = k
	}
	if k.seen.Add(now) {
		k.p.Count, k.p.First = 0, now
	}
	k.p.Count++
	k.p.Stack, k.p.Kind, k.p.Cause, k.p.Cut = p.Stack, p.Kind, p.Cause, k.p.Cut || p.Cut
	k.p.JobFile, k.p.JobFunc = p.JobFile, p.JobFunc
	if k.due(now) {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
}

// due says whether the kind is worth an issue now.
func (k *kind) due(now time.Time) bool {
	return k.seen.Due(now, k.p.Crash)
}

func (c *Collector) dropOldLocked(now time.Time) {
	for key, k := range c.kinds {
		if k.seen.Stale(now) {
			delete(c.kinds, key)
		}
	}
}

// Due takes the problems worth an issue now, with crashes first; their
// counts start again. Give one back with Return when its issue couldn't be
// written.
func (c *Collector) Due() []Problem {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var crashes, rest []Problem
	for key, k := range c.kinds {
		if !k.due(now) {
			continue
		}
		if k.p.Crash {
			crashes = append(crashes, k.p)
		} else {
			rest = append(rest, k.p)
		}
		delete(c.kinds, key)
	}
	return append(sorted(crashes), sorted(rest)...)
}

// Return puts back a problem whose issue couldn't be written, still due.
func (c *Collector) Return(p Problem) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if k := c.kinds[p.Key()]; k != nil { // it was seen again meanwhile
		p.Count += k.p.Count
	} else if len(c.kinds) >= maxKinds {
		return
	}
	c.kinds[p.Key()] = &kind{p: p, seen: faults.Full(now)}
}

// Watch returns a handler that passes every record on to next and tells c
// about the ones that are problems.
func (c *Collector) Watch(next slog.Handler) slog.Handler { return handler{next: next, c: c} }

type handler struct {
	next  slog.Handler
	c     *Collector
	attrs []slog.Attr
	group bool // attributes now go under a group: not the ones kept
}

func (h handler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h handler) WithGroup(name string) slog.Handler {
	h.next, h.group = h.next.WithGroup(name), h.group || name != ""
	return h
}

func (h handler) WithAttrs(as []slog.Attr) slog.Handler {
	h.next = h.next.WithAttrs(as)
	if !h.group {
		h.attrs = append(h.attrs[:len(h.attrs):len(h.attrs)], as...)
	}
	return h
}

func (h handler) Handle(ctx context.Context, r slog.Record) error {
	if p, ok := h.problem(r); ok {
		h.c.add(p)
	}
	return h.next.Handle(ctx, r)
}

// problem reads what may be kept of r, and says whether r is a problem.
func (h handler) problem(r slog.Record) (Problem, bool) {
	if r.Level < slog.LevelError && (r.Level < slog.LevelWarn || !isWarning(r.Message)) {
		return Problem{}, false
	}
	p := Problem{Text: plain(r.Message), Cut: outside.MatchString(r.Message)}
	ends := false
	var jobFunc, jobFile string
	read := func(a slog.Attr) bool {
		switch v := a.Value.Resolve(); a.Key {
		case "stack":
			p.Stack, p.Crash = frames(v.String()), true
		case "err":
			if err, ok := v.Any().(error); ok {
				ends = ends || errors.Is(err, context.Canceled)
				p.Kind, p.Cause = fmt.Sprintf("%T", err), causeOf(err)
			}
		case "status":
			p.Status = plainAttr(v.String())
		case JobFuncKey:
			jobFunc = v.String()
		case JobFileKey:
			jobFile = v.String()
		default:
			if kept[a.Key] {
				p.Where = cmp.Or(p.Where, plainAttr(v.String()))
			}
			if a.Key == "job" {
				p.Job = cmp.Or(p.Job, plainAttr(v.String()))
			}
		}
		return true
	}
	for _, a := range h.attrs {
		read(a)
	}
	if !h.group {
		r.Attrs(read)
	}
	// Someone went away or the server is stopping; and a 503 says "not
	// now", which the health check and its alert cover.
	if ends || p.Status == "503" {
		return Problem{}, false
	}
	p.File, p.Func = source(r.PC)
	if p.Job != "" {
		p.JobFile, p.JobFunc = jobSource(jobFunc, jobFile)
	}
	if len(p.Stack) > 0 { // where it crashed, not where that was logged
		p.File, p.Func = splitFrame(p.Stack[0])
	}
	return p, true
}

func isWarning(msg string) bool {
	for _, w := range Warnings {
		if msg == w {
			return true
		}
	}
	return false
}

// plainAttr is v when it looks like a name from the source code, else "".
func plainAttr(v string) string {
	if plainValue.MatchString(v) {
		return v
	}
	return ""
}

// outside finds what a fixed text would never hold: an address, an email or
// owner/name, a long ID. A few lines are built from pieces, so this is the
// second lock on the door.
var outside = regexp.MustCompile(`\S*(://|@)\S*|\b[\w.-]+/[\w.-]+\b|\b[0-9a-fA-F]{7,}\b|\d{3,}`)

// plain is a log line's text with anything that may come from outside taken
// out, on one line and short enough for a title's use.
func plain(msg string) string {
	msg = strings.Join(strings.Fields(outside.ReplaceAllString(msg, "…")), " ")
	if r := []rune(msg); len(r) > 200 {
		msg = string(r[:200]) + "…"
	}
	return msg
}

// JobFuncKey and JobFileKey are the attributes a background job's log line
// names its code with: the function's full name and its file, as the
// runtime tells them (duework). Only a function of this repository is
// kept, as a file from the repository's root.
const (
	JobFuncKey = "job_func"
	JobFileKey = "job_file"
)

// jobSource is a job's file and function, or "" for both when they aren't
// this repository's or don't look like names from the source code.
func jobSource(fn, file string) (string, string) {
	f, n := splitFrame(frame(fn, file, 0))
	if !strings.HasSuffix(f, ".go") || plainAttr(f) != f || outside.MatchString(path.Base(f)) || !funcName.MatchString(n) || outside.MatchString(n) {
		return "", ""
	}
	return f, n
}

// source is the file and function that wrote the log line.
func source(pc uintptr) (file, fn string) {
	if pc == 0 {
		return "", ""
	}
	f, _ := runtime.CallersFrames([]uintptr{pc}).Next()
	return splitFrame(frame(f.Function, f.File, 0))
}
