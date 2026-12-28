package setupcheck

import "strings"

// KeyTrain is the row "Ready pull requests merge in a train" (launch design,
// "Merge train when the code host has no queue"; #5869). Like the merge
// queue's row it isn't one of Rows' rows: the Setup page adds it from facts
// kept where they are read. It shows only while a train could run: merge.train
// isn't off and the code host's queue isn't on.
const KeyTrain = "merge_train"

// The train row's Problem names.
const (
	// ProblemTrainCI: CI doesn't run on pushes to the train's branches (or
	// Mergepace couldn't read the workflow files).
	ProblemTrainCI = "merge_train_ci"
	// ProblemTrainUpToDate: the code host makes pull requests be up to date
	// before they merge, so a train couldn't save a run.
	ProblemTrainUpToDate = "merge_train_up_to_date"
	// ProblemTrainPaused: a required check never ran on the last train
	// (#418), so none is built for now.
	ProblemTrainPaused = "merge_train_paused"
)

// Train are the facts about one repository's merge train. A fact nobody
// filled in is NotRead, and never counts as done.
type Train struct {
	// Host is the code host's name ("" reads "the code host").
	Host string
	// Branch is the default branch ("" reads "the default branch").
	Branch string
	// Prefix is the start of every train branch, e.g. "mergepace/train/".
	Prefix string
	// Example is a short example of making CI run on those pushes, in the
	// CI's own words; "" when there is none.
	Example string
	// CI is Yes when the repository's CI runs on pushes to Prefix branches,
	// No when it doesn't, NotRead when that isn't known.
	CI Check
	// UpToDate is Yes when the code host requires branches to be up to date
	// before merging, No when it doesn't, NotRead when that isn't known.
	UpToDate Check
	// Paused is why trains are paused, in words; "" when they aren't.
	Paused string
}

func (f Train) vars() []string {
	prefix := strings.TrimSpace(f.Prefix)
	if prefix == "" {
		prefix = "mergepace/train/"
	}
	example := ""
	if e := strings.TrimSpace(f.Example); e != "" {
		example = " (for example " + e + ")"
	}
	return with(vars(Facts{Host: f.Host, Branch: f.Branch}), "{prefix}", prefix, "{glob}", prefix+"**", "{example}", example)
}

// optionalTrain is why the train is off, as an optional step: nothing waits
// for it, since each pull request merges on its own meanwhile.
func optionalTrain(name string, v []string) Row {
	row := problem(KeyTrain, name, v, name+".detail")
	row.State = Optional
	return row
}

// TrainRow is the train's Setup row, for a repository where a train could
// run (the caller decides that). The rule that makes every merge need a new
// run is named first; then CI. A fact that couldn't be read is unknown, never
// done, and keeps the train off the same way.
func TrainRow(f Train) Row {
	v := f.vars()
	switch {
	case f.UpToDate == Yes:
		return optionalTrain(ProblemTrainUpToDate, v)
	case f.CI == No:
		return optionalTrain(ProblemTrainCI, v)
	case f.UpToDate != No || f.CI != Yes:
		return unknown(KeyTrain, v)
	case f.Paused != "":
		row := optionalTrain(ProblemTrainPaused, v)
		row.Detail = f.Paused // names checks: never read as our own placeholders
		return row
	}
	return done(KeyTrain, v, say("merge_train.detail", v...))
}
