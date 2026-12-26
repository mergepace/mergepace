package config

import (
	"bytes"
	"errors"
	"io"
	"strings"

	"gopkg.in/yaml.v3"
)

// Flaky says what Mergepace does about tests that fail and then pass on
// the same commit (docs/design/launch, "Flaky tests don't stop the team").
type Flaky struct {
	// Issues opens one task issue per flaky test, and adds at most one
	// comment a day to it. It writes to the repository, so it is off
	// unless set, and like Alerts it is accepted in the server's file but
	// only a repository's own .mergepace.yml on its default branch turns
	// it on there (RepoFlakyIssues).
	Issues bool `yaml:"issues"`
	// Saved is the repository's own saved choice of the same
	// (settings.Settings.FlakyIssues). It is apart from Issues, which the
	// server's file may hold without turning anything on.
	Saved bool `yaml:"-"`
}

// FlakyIssuesLines are the lines that turn flaky.issues on.
const FlakyIssuesLines = "flaky:\n  issues: true\n"

// RepoFlakyIssues reads only flaky.issues from a repository's own
// .mergepace.yml (b); other keys are left alone, as RepoStartEvent does.
// A file that can't be parsed, is larger than a .mergepace.yml may be, or
// has a value that isn't true counts as off (fail closed).
func RepoFlakyIssues(b []byte) bool {
	if len(b) > maxRepoFile {
		return false
	}
	var f struct {
		Flaky struct {
			Issues yaml.Node `yaml:"issues"`
		} `yaml:"flaky"`
	}
	if err := yaml.NewDecoder(bytes.NewReader(b)).Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	n := f.Flaky.Issues
	return n.Kind == yaml.ScalarNode && n.Tag == "!!bool" && strings.EqualFold(n.Value, "true")
}
