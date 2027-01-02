package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/reqid"
	"github.com/mergepace/mergepace/internal/safe"
)

func jsonLines(t *testing.T, b *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		m := map[string]any{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not JSON: %q: %v", l, err)
		}
		out = append(out, m)
	}
	return out
}

func TestJSONLogSeverities(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	log, err := newLogger(&b, "json", "v9")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, lv := range []slog.Level{slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
		log.Log(ctx, lv, "hello", "repo", "a/b")
	}
	want := []string{"INFO", "WARNING", "ERROR"}
	got := jsonLines(t, &b)
	if len(got) != 3 {
		t.Fatalf("lines = %d", len(got))
	}
	for i, m := range got {
		if m["severity"] != want[i] || m["message"] != "hello" || m["version"] != "v9" || m["repo"] != "a/b" || m["time"] == nil {
			t.Errorf("line %d = %v", i, m)
		}
		if _, ok := m["level"]; ok {
			t.Errorf("line %d still has level", i)
		}
	}
}

func TestJSONLogDebugSeverity(t *testing.T) {
	t.Parallel()
	a := jsonLogKeys(nil, slog.Any(slog.LevelKey, slog.LevelDebug))
	if a.Key != "severity" || a.Value.String() != "DEBUG" {
		t.Errorf("got %v", a)
	}
}

func TestJSONLogBareSlogAndCrash(t *testing.T) {
	var b bytes.Buffer
	log, err := newLogger(&b, "JSON", "v9")
	if err != nil {
		t.Fatal(err)
	}
	old := slog.Default()
	slog.SetDefault(log)
	t.Cleanup(func() { slog.SetDefault(old) })

	slog.Warn("bare line")
	g := &safe.Guard{Sleep: func(context.Context, time.Duration) {}}
	g.Step(context.Background(), "job", func() { panic("boom") })

	got := jsonLines(t, &b)
	if len(got) < 2 {
		t.Fatalf("lines = %v", got)
	}
	if got[0]["severity"] != "WARNING" || got[0]["message"] != "bare line" {
		t.Errorf("bare = %v", got[0])
	}
	crash := got[1]
	tr, _ := crash["stack_trace"].(string)
	if crash["severity"] != "ERROR" || tr == "" || tr != crash["stack"] {
		t.Errorf("crash = %v", crash)
	}
}

func TestLoggerText(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"", "text"} {
		var b bytes.Buffer
		log, err := newLogger(&b, v, "x")
		if err != nil {
			t.Fatal(err)
		}
		log.Warn("hi")
		if !strings.Contains(b.String(), "level=WARN msg=hi") {
			t.Errorf("%q: %q", v, b.String())
		}
	}
}

func TestLoggerBadValue(t *testing.T) {
	t.Parallel()
	_, err := newLogger(&bytes.Buffer{}, "yaml", "x")
	if err == nil || !strings.Contains(err.Error(), "write json") || !strings.Contains(err.Error(), "MERGEPACE_LOG") {
		t.Fatalf("err = %v", err)
	}
}

func TestLogRequestID(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	log, err := newLogger(&b, "json", "v9")
	if err != nil {
		t.Fatal(err)
	}
	const id = "4bf92f3577b34da6a3ce929d0e0e4736"
	log.WarnContext(reqid.With(context.Background(), id), "in a request")
	log.Warn("from a timer")
	got := jsonLines(t, &b)
	if got[0]["request_id"] != id {
		t.Fatalf("request line: %v, want request_id %s", got[0], id)
	}
	if _, ok := got[1]["request_id"]; ok {
		t.Fatalf("timer line has a request_id: %v", got[1])
	}
}
