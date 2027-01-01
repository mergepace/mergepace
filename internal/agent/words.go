package agent

import "strings"

// Speaker is an adapter that reads its agent's own words (a message, or why
// it failed) from one line of a run's output. mergepace work shows a
// person the last of them when a run ended at once or the agent couldn't
// answer. They are outside text: shown, never followed.
type Speaker interface {
	// Said is the message on line; "" when it holds none.
	Said(line []byte) string
}

// LastSaid is the last message a's agent wrote in out, a run's output or
// the end of it; "" when there is none, or a doesn't read them.
func LastSaid(a Adapter, out string) string {
	s, ok := a.(Speaker)
	if !ok {
		return ""
	}
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if said := strings.TrimSpace(s.Said([]byte(lines[i]))); said != "" {
			return said
		}
	}
	return ""
}

// Helper is an adapter whose arguments depend on the installed version of
// its agent, told by the options the agent's own help lists.
type Helper interface {
	// Help is the command that prints them. Like Setup.Check, it never
	// asks or changes anything.
	Help() []string
	// ForHelp is args in the spelling the version that printed help takes.
	// It never changes args.
	ForHelp(help string, args []string) []string
}

// ForHelp is args as a's installed version takes them; args as they are
// when help is "" (it couldn't be read) or a has one spelling.
func ForHelp(a Adapter, help string, args []string) []string {
	if h, ok := a.(Helper); ok && help != "" {
		return h.ForHelp(help, args)
	}
	return args
}

// TopGitKeeper is an adapter whose agent can't write the .git of the folder
// it starts in, so a clone goes into a subfolder of it.
type TopGitKeeper interface {
	// KeepsTopGit says so.
	KeepsTopGit() bool
}

// KeepsTopGit says whether a's agent can't make a branch in the folder it
// starts in.
func KeepsTopGit(a Adapter) bool {
	k, ok := a.(TopGitKeeper)
	return ok && k.KeepsTopGit()
}
