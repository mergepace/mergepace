package clienterr

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func served(n string) bool { return n == "app.js" }

func TestParseKeepsOnlyScriptLineType(t *testing.T) {
	t.Parallel()
	r, err := Parse([]byte(`{"script":"app.js","line":42,"type":"TypeError","message":"secret","stack":"x","url":"/r/a/b?token=1"}`), served)
	if err != nil || r != (Report{Script: "app.js", Line: 42, Type: "TypeError"}) {
		t.Fatalf("got %+v, %v", r, err)
	}
}

func TestParseRefuses(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"extension":     `{"script":"chrome-extension://x/c.js","line":1,"type":"Error"}`,
		"other script":  `{"script":"evil.js","line":1,"type":"Error"}`,
		"path":          `{"script":"../app.js","line":1,"type":"Error"}`,
		"url":           `{"script":"https://x/app.js","line":1,"type":"Error"}`,
		"query":         `{"script":"app.js?x=1","line":1,"type":"Error"}`,
		"unknown type":  `{"script":"app.js","line":1,"type":"Please click here"}`,
		"fraction line": `{"script":"app.js","line":1.5,"type":"Error"}`,
		"negative line": `{"script":"app.js","line":-1,"type":"Error"}`,
		"huge line":     `{"script":"app.js","line":99999999,"type":"Error"}`,
		"not json":      `hello`,
		"empty":         ``,
		"too big":       `{"script":"app.js","line":1,"type":"Error","message":"` + strings.Repeat("a", MaxBody) + `"}`,
	} {
		if _, err := Parse([]byte(body), served); err == nil {
			t.Errorf("%s: kept", name)
		}
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	var l Limits
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	for i := 0; i < PerPerson; i++ {
		if !l.Allow("a", now) {
			t.Fatalf("report %d refused", i)
		}
	}
	if l.Allow("a", now) {
		t.Fatal("11th report in a minute allowed")
	}
	if !l.Allow("a", now.Add(Window)) {
		t.Fatal("not allowed again after the window")
	}
	// The server limit: many people, each under their own limit.
	var s Limits
	n := 0
	for i := 0; i < 50; i++ {
		for j := 0; j < 5; j++ {
			if s.Allow(fmt.Sprint("p", i), now) {
				n++
			}
		}
	}
	if n != PerServer {
		t.Fatalf("server allowed %d, want %d", n, PerServer)
	}
}

func TestLimitsBoundsPeople(t *testing.T) {
	t.Parallel()
	var l Limits
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	for i := 0; i < maxKeys*2; i++ {
		l.Allow(fmt.Sprint("p", i), now.Add(time.Duration(i/PerServer)*Window))
	}
	if len(l.people) > maxKeys {
		t.Fatalf("%d people kept", len(l.people))
	}
}
