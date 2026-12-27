package savework

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/safe"
)

// scriptTime is the longest one run of the script may take: the last save
// waits up to two and a half minutes for another one, and a push has two.
const scriptTime = 5 * time.Minute

// RunScript runs the script once in the clone at dir, with env as its
// environment, and waits for it: args are "save", or "stop" with why the
// run stopped. The script never fails a run; RunScript's error says only
// that sh couldn't run it.
func RunScript(ctx context.Context, dir string, env []string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, scriptTime)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", Script, "mergepace-save"}, args...)...)
	cmd.Dir = dir
	// In the foreground: whoever runs it waits, so the folder stays until
	// the save is done.
	cmd.Env = append(append([]string(nil), env...), "MERGEPACE_SAVE_FOREGROUND=1")
	cmd.WaitDelay = 10 * time.Second
	return cmd.Run()
}

// Runner runs the script once with args (RunScript, or a fake in tests).
type Runner func(ctx context.Context, args ...string)

// Start runs the script every while ctx lasts (a save when something
// changed), until the returned stop is called: stop ends the loop, waits
// for a save on its way (neither stop nor the end of ctx cuts it off: the
// script, killed, would leave its lock behind), then makes the last save with why the run
// stopped (Credits, TimeLimit, Error, or "" when it ended by itself). The
// last save runs even when ctx has ended. Call stop once.
func Start(ctx context.Context, every time.Duration, run Runner) (stop func(reason string)) {
	lctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	safe.Go("savework.loop", func() {
		defer wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-lctx.Done():
				return
			case <-t.C:
				run(context.WithoutCancel(ctx), "save")
			}
		}
	})
	return func(reason string) {
		cancel()
		wg.Wait()
		args := []string{"stop"}
		if reason != "" {
			args = append(args, reason)
		}
		run(context.WithoutCancel(ctx), args...)
	}
}

// Reason is why a run stopped, from what ended it: its time limit (ctx's
// deadline), an error, or nothing (it ended by itself: "").
func Reason(ctx context.Context, err error) string {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return TimeLimit
	case err != nil:
		return Error
	}
	return ""
}
