package web

import (
	"context"
	"sync/atomic"
	"testing"
)

// A Rules page read that panics ends as a failed read: the viewers waiting
// on it are let go, it shows as not checked, and the server goes on
// (#424).
func TestRulesPageReadThatPanics(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	settleBackground(t, app) // before the switch is set
	var broken atomic.Bool
	var tried atomic.Int32
	app.LevelsDB = func() LevelsStore { return nil }
	app.LevelsOn = func(context.Context) bool {
		if !broken.Load() {
			return false
		}
		tried.Add(1)
		panic("test: the settings switch broke")
	}
	ctx := context.Background()
	e, mine := app.startRulesFacts(ctx, "acme/app", 42, "")
	if !mine {
		t.Fatal("the read isn't this view's")
	}
	broken.Store(true)
	if _, ok := app.finishRulesFacts(ctx, "acme/app", 42, e); ok {
		t.Fatal("a read that panicked counted as read")
	}
	if tried.Load() == 0 {
		t.Fatal("the read never reached the settings switch: the test proves nothing")
	}
	select {
	case <-e.done:
	default:
		t.Fatal("the viewers waiting on the read weren't let go")
	}
	if _, ok := waitRulesFacts(ctx, e); ok {
		t.Fatal("a viewer waiting on it got a read that panicked as fine")
	}
}
