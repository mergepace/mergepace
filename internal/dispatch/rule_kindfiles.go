package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// RuleKindFiles is the rule of the improver start an admin's "Ask one of
// your agents which files" makes when adding a kind of work (#1521,
// docs/design/kinds/README.md, "Which files, in any language"): one run that
// reads the default branch and proposes the kind's files. As for RuleSetup,
// Mergepace never makes this start on its own. It is the same word as
// prompts.KindFilesRule (TestRuleKindFilesIsThePromptsRule).
const RuleKindFiles Rule = "kind_files"

// KindFilesWorking reports whether one of starts is a kind-files run still
// working at now, as SetupWorking says for setup runs.
func KindFilesWorking(starts []Start, now time.Time) bool {
	return oneWorking(starts, now, RoleImprover, RuleKindFiles, "")
}

// StartKindFiles is an admin's press of "Ask one of your agents which
// files" for the kind of work called kind: one improver run with rule
// kind_files, through StartSetup's own start path and answers. It starts
// nothing while another kind-files run of repo works. The kind's name goes
// in the start's reason, where the run reads which kind to propose files
// for; it is a name Mergepace or the repository's admins gave.
func (r *Runner) StartKindFiles(ctx context.Context, repo, kind string) (SetupResult, error) {
	kind = strings.TrimSpace(kind)
	if kind == "" || utf8.RuneCountInString(kind) > reviewkinds.MaxNameLen || strings.ContainsFunc(kind, func(c rune) bool { return c < ' ' || c == 0x7f }) {
		return SetupResult{}, errors.New("a kind-files start needs the kind's name, on one line and at most 60 characters")
	}
	reason := fmt.Sprintf("Mergepace started you: an admin of %s asked which files the kind of work %q reads. Propose them with propose_change, kind kind_files, kind_name %q.", repo, kind, kind)
	return r.startOne(ctx, repo, oneStart{Role: RoleImprover, Rule: RuleKindFiles, Reason: reason})
}
