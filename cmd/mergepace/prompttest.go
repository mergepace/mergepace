package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/prompttest"
)

// runPromptTest is `mergepace prompttest`: it puts an agent in made-up
// situations and reports what it did (docs/prompt-tests.md).
func runPromptTest(args []string) error {
	return promptTestWith(context.Background(), args, os.Stdin, stdout, func(a agentpkg.Adapter) prompttest.Agent {
		return prompttest.Exec{Adapter: a}
	})
}

// promptTestWith is runPromptTest with the agent's runner, the answer's
// input and the output given, so a test can run a fake agent.
func promptTestWith(ctx context.Context, args []string, in io.Reader, out io.Writer, mk func(agentpkg.Adapter) prompttest.Agent) error {
	fs := flag.NewFlagSet("prompttest", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	agentName := fs.String("agent", "", "the agent to test: "+strings.Join(agentpkg.Names(), ", "))
	runs := fs.Int("runs", 3, "how many times to run each case")
	only := fs.String("case", "", "run only this case: "+strings.Join(prompttest.CaseNames(), ", "))
	texts := fs.String("texts", "", "a folder with other role texts (reviewer.txt, builder.txt) to try in place of Mergepace's own")
	timeout := fs.Duration("timeout", 15*time.Minute, "the longest one run may take; a run over it is stopped and counts as failed")
	yes := fs.Bool("yes", false, "start without asking first")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%s The options are listed under prompttest in docs/guide/reference/command-line.md.", plain(err.Error()))
	}
	if err := noExtraArgs(fs); err != nil {
		return err
	}
	adapter, ok := agentpkg.For(strings.TrimSpace(*agentName))
	if !ok {
		return fmt.Errorf("--agent is required: pick one of %s, for example: mergepace prompttest --agent claude", strings.Join(agentpkg.Names(), ", "))
	}
	if *runs < 1 || *runs > 20 {
		return errors.New("--runs must be between 1 and 20.")
	}
	if *timeout < time.Second {
		return errors.New("--timeout must be at least one second, for example --timeout 15m.")
	}
	cases := prompttest.Cases()
	if *only != "" {
		c, ok := prompttest.CaseByName(*only)
		if !ok {
			return fmt.Errorf("there is no case %q: pick one of %s, or leave --case out to run them all.", plain(*only), strings.Join(prompttest.CaseNames(), ", "))
		}
		cases = []prompttest.Case{c}
	}
	n := len(cases) * *runs
	if !*yes {
		fmt.Fprintf(out, "This makes %d agent runs (%d case%s, %d time%s each). Each one uses your own %s plan, as any run of it does. Nothing touches a real repository or server.\nStart? [y/N] ", n, len(cases), plural(len(cases)), *runs, plural(*runs), adapter.Spec().Title)
		line, _ := bufio.NewReader(in).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Fprintln(out, "Nothing was started. Run it again with --yes to skip this question.")
			return nil
		}
	}
	cfg := prompttest.Config{Agent: mk(adapter), Runs: *runs, Timeout: *timeout, Texts: *texts, Collector: adapter.Collector}
	rep, err := prompttest.RunAll(ctx, cfg, adapter.Name(), cases)
	if err != nil {
		return err
	}
	rep.Texts = *texts
	if *asJSON {
		return rep.WriteJSON(out)
	}
	rep.WriteText(out)
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
