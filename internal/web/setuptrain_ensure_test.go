package web

import (
	"context"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// trainCISetup is queueCISetup that also keeps the train's CI fact known;
// it records what it was asked.
type trainCISetup struct {
	queueCISetup
	ensured []string
	carried [][]string
	commit  string // the commit the CI fact is known at
	changed bool   // a push changed a CI file: nothing carried
}

func (c *trainCISetup) CICommit(context.Context, string, string) string { return c.commit }

func (c *trainCISetup) EnsureCI(_ context.Context, repo, event string) {
	c.ensured = append(c.ensured, repo+" "+event)
}

func (c *trainCISetup) CarryCI(_ context.Context, repo, event, before, after string, files []string) bool {
	c.carried = append(c.carried, append([]string{repo, event, before, after}, files...))
	return !c.changed
}

// A merge decision that finds the CI fact not known at main's head starts
// its read, so the train doesn't wait for someone to open Setup; a known
// one, or a train that can't run, reads nothing.
func TestTrainAllowedReadsCIItself(t *testing.T) {
	t.Parallel()
	repo := trainRepo("ci-unread")
	saveUpToDate(t, repo, false, true)
	for _, c := range []struct {
		name, train string
		ci          setupcheck.Check
		reads       int
	}{
		{"not read", "", setupcheck.NotRead, 1},
		{"runs", "", setupcheck.Yes, 0},
		{"doesn't run", "", setupcheck.No, 0},
		{"train off", config.TrainOff, setupcheck.NotRead, 0},
	} {
		s := trainServer(c.train, "")
		src := &trainCISetup{queueCISetup: queueCISetup{ci: c.ci}}
		s.Setup = src
		s.TrainAllowed(context.Background(), repo)
		if len(src.ensured) != c.reads || (c.reads == 1 && src.ensured[0] != repo+" "+mergequeue.TrainCIEvent) {
			t.Errorf("%s: read %v, want %d", c.name, src.ensured, c.reads)
		}
	}
}

// A push to main hands on every file it changed; one that may list too
// little (forced, or as many commits as the host lists) hands on nothing.
func TestTrainCIAfterPush(t *testing.T) {
	t.Parallel()
	push := webhookPayload{Before: "c1", After: "c2", Commits: []webhookCommit{
		{Added: []string{"a.go"}, Modified: []string{"b.go"}}, {Removed: []string{"c.go"}},
	}}
	forced, long, none := push, push, push
	forced.Forced = true
	long.Commits = make([]webhookCommit, webhookCommitsCap)
	none.Commits = nil
	for _, c := range []struct {
		name, train string
		push        webhookPayload
		carries     bool
	}{
		{"push", "", push, true},
		{"forced", "", forced, false},
		{"list may be cut short", "", long, false},
		{"no commits listed", "", none, false},
		{"train off", config.TrainOff, push, false},
	} {
		s := trainServer(c.train, "")
		src := &trainCISetup{}
		s.Setup = src
		s.trainCIAfterPush(context.Background(), "acme/app", &c.push)
		if !c.carries {
			if len(src.carried) != 0 {
				t.Errorf("%s: carried %v", c.name, src.carried)
			}
			continue
		}
		want := []string{"acme/app", mergequeue.TrainCIEvent, "c1", "c2", "a.go", "b.go", "c.go"}
		if len(src.carried) != 1 || !slices.Equal(src.carried[0], want) {
			t.Errorf("%s: carried %v, want %v", c.name, src.carried, want)
		}
	}
}
