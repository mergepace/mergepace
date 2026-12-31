package main

// Saving a run's edits as it goes, for agents that have no hooks (no work
// lost, docs/design/resume/README.md, section 1): when the task's claim
// names a saved branch, mergepace work runs the saving script
// (internal/savework) every 5 minutes while the agent works, and once more
// when it stops, with why. Agents that have hooks run the same script from
// them (docs/saved-work.md); both at once is safe, the script saves one
// at a time.

import (
	"context"
	"flag"
	"time"

	"github.com/mergepace/mergepace/internal/savework"
)

type saveClaimKey struct{}

// lastSaveWait is how long a stopped runner may take to save the run's last
// edits before it is killed: the script waits up to two and a half minutes
// for a save on its way, and its push has two.
const lastSaveWait = 5 * time.Minute

// withSaveClaim keeps the claim's saved branch and files for the run;
// nothing when Mergepace named no saved branch (saving is off).
func withSaveClaim(ctx context.Context, branch string, paths []string) context.Context {
	if branch == "" {
		return ctx
	}
	return context.WithValue(ctx, saveClaimKey{}, savework.Claim{Branch: branch, Paths: paths})
}

// saveArgs are the runner's arguments for the saved branch and files ctx
// keeps (withSaveClaim), for a run a worker starts as a separate agent user:
// the folder is that user's, so the runner saves it (#1481). None when saving
// is off. Neither is a secret.
func saveArgs(ctx context.Context) []string {
	c, ok := ctx.Value(saveClaimKey{}).(savework.Claim)
	if !ok {
		return nil
	}
	args := []string{"--save-branch=" + c.Branch}
	for _, p := range c.Paths {
		args = append(args, "--save-path="+p)
	}
	return args
}

// saveFlags defines saveArgs' flags on the runner's fs; once fs is parsed,
// the answer keeps what they named (withSaveClaim).
func saveFlags(fs *flag.FlagSet) func(context.Context) context.Context {
	branch := fs.String("save-branch", "", "the branch the run's edits are saved to as it goes")
	var paths []string
	fs.Func("save-path", "a file or glob of the claim that may be saved (one each)", func(p string) error {
		paths = append(paths, p)
		return nil
	})
	return func(ctx context.Context) context.Context { return withSaveClaim(ctx, *branch, paths) }
}

// saving reports whether the run's edits are saved as it goes.
func saving(ctx context.Context) bool { return ctx.Value(saveClaimKey{}) != nil }

// startSaving starts saving the run in the clone at dir, with the agent's
// environment env (its git access included), and returns what ends it:
// the last save, with why the run stopped (from the run's context and its
// error). Without a saved branch, a clone, or a claim the script can use,
// it saves nothing and the end does nothing.
func startSaving(ctx context.Context, dir, startID string, env []string) func(runCtx context.Context, err error) {
	c, ok := ctx.Value(saveClaimKey{}).(savework.Claim)
	if !ok || dir == "" || savework.WriteClaim(dir, startID, c) != nil {
		return func(context.Context, error) {}
	}
	stop := savework.Start(ctx, savework.Every, func(ctx context.Context, args ...string) {
		// Any failure is the script's to say in its log: it never stops
		// the agent.
		_ = savework.RunScript(ctx, dir, env, args...)
	})
	return func(runCtx context.Context, err error) { stop(savework.Reason(runCtx, err)) }
}
