// Package clienterr checks and bounds a report of an error that happened in
// a person's browser (POST /client-error). A report is data from outside: of
// it only a script this server serves, a whole line number and an error type
// from a fixed list are kept. The message, the address, the query and the
// browser's stack are never read, kept or logged.
//
// It holds no Server and no vendor name: the web package gives it the check
// "does this server serve that script" and the route pattern it worked out.
package clienterr

import (
	"bytes"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// MaxBody is the most bytes of a report that are read.
	MaxBody = 1 << 10
	// PerPerson is how many reports one person may send a minute.
	PerPerson = 10
	// PerServer is how many reports all people together may send a minute.
	PerServer = 100
	// Window is what the two limits count over.
	Window = time.Minute
	// maxKeys bounds how many people are remembered at once.
	maxKeys = 4096
	// maxLine is the largest line number kept: a bigger one is not a line
	// of a script of ours.
	maxLine = 1_000_000
	// Message is the log line of one report.
	Message = "error in the browser"
)

// Types is the fixed list of error types a report may name. ScriptLoad is a
// script that the browser refused or couldn't load.
var Types = []string{"Error", "EvalError", "RangeError", "ReferenceError", "SyntaxError", "TypeError", "URIError", "ScriptLoad"}

// ErrBad is returned for a report that is not one of ours.
var ErrBad = errors.New("not a report")

// Report is what is kept of one browser error.
type Report struct {
	Script string `json:"script"` // file name of a script the server serves
	Line   int    `json:"line"`   // 0 when the browser gave none
	Type   string `json:"type"`   // one of Types
}

// Parse reads body (at most MaxBody bytes) and keeps only the script, the
// line and the type. served says whether the server serves a script of that
// name; an unknown field is ignored and never kept. A report from a browser
// extension names a script that isn't ours, so it is refused here.
func Parse(body []byte, served func(name string) bool) (Report, error) {
	if len(body) == 0 || len(body) > MaxBody {
		return Report{}, ErrBad
	}
	var in struct {
		Script string  `json:"script"`
		Line   float64 `json:"line"`
		Type   string  `json:"type"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&in); err != nil {
		return Report{}, ErrBad
	}
	name := path.Base(in.Script)
	if in.Script == "" || strings.ContainsAny(in.Script, "/\\:?#") || name != in.Script || !served(name) {
		return Report{}, ErrBad
	}
	if !slices.Contains(Types, in.Type) {
		return Report{}, ErrBad
	}
	line := int(in.Line)
	if in.Line != float64(line) || line < 0 || line > maxLine {
		return Report{}, ErrBad
	}
	return Report{Script: name, Line: line, Type: in.Type}, nil
}

// Limits counts reports a minute for each person and for the server, at
// most maxKeys people at once (memory stays bounded; past that, reports from
// people not yet counted are dropped until room comes back). The zero value
// is ready and safe for concurrent use.
type Limits struct {
	mu     sync.Mutex
	server []time.Time
	people map[string][]time.Time
}

// Allow counts one report from person at now and says whether it may go on.
// A refused report isn't counted.
func (l *Limits) Allow(person string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.server = recent(l.server, now)
	if len(l.server) >= PerServer {
		return false
	}
	times, known := l.people[person]
	times = recent(times, now)
	if len(times) >= PerPerson {
		l.people[person] = times
		return false
	}
	if !known {
		if l.people == nil {
			l.people = map[string][]time.Time{}
		}
		if len(l.people) >= maxKeys {
			for k, v := range l.people {
				if len(recent(v, now)) == 0 {
					delete(l.people, k)
				}
			}
			if len(l.people) >= maxKeys {
				return false
			}
		}
	}
	l.people[person] = append(times, now)
	l.server = append(l.server, now)
	return true
}

// recent drops the times that left the window.
func recent(ts []time.Time, now time.Time) []time.Time {
	i := 0
	for i < len(ts) && !now.Before(ts[i].Add(Window)) {
		i++
	}
	return ts[i:]
}
