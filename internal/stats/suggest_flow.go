package stats

// Flow suggestions, parts 2 and 3: rules 20 catch_up, 21 folder_queue, 22
// train_idle, 23 runner_wait, 24 main_per_merge and 25 open_limit_full
// (docs/design/stats/README.md, "Flow suggestions (amendment,
// 2026-12-12)"; #6465, #6466). Fixed rules over
// stored numbers, as the others: no AI, one sentence, its numbers, "Why
// this?" and one action.

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/wording"
)

// Flow suggestion ids.
const (
	SuggestCatchUp       = "catch_up"        // rule 20
	SuggestFolderQueue   = "folder_queue"    // rule 21
	SuggestTrainIdle     = "train_idle"      // rule 22
	SuggestRunnerWait    = "runner_wait"     // rule 23
	SuggestMainPerMerge  = "main_per_merge"  // rule 24
	SuggestOpenLimitFull = "open_limit_full" // rule 25
)

// AnchorTrain is Rules › Merge train.
const AnchorTrain = "#train"

// DocCI is the docs page on sharing main runs, spacing deploys and
// cancelling replaced runs.
const DocCI = "docs/ci.md"

// The most time a rule's numbers need: thresholds fixed in code.
const (
	catchUpMinMerged     = 10  // rule 20: merged agent pull requests
	catchUpMinRuns       = 2.0 // rule 20: catch-up test runs per merged pull request
	folderQueueMinTimes  = 5   // rule 21
	folderQueueMinAvg    = 20 * time.Minute
	trainIdleMinTimes    = 3  // rule 22: times 2 or more approved pull requests waited together
	runnerWaitMinRuns    = 10 // rule 23
	runnerWaitMinAvg     = 10 * time.Minute
	runnerWaitReplacePct = 20 // rule 23: share of replaced runs that picks the first sentence
	mainPerMergeMinMerge = 10 // rule 24
	mainPerMergeSharePct = 80 // rule 24: share of merges
	openLimitFullPct     = 30 // rule 25: share of the time
)

// FlowInput holds what the flow rules read, for one period and one group
// of repositories (see FlowDays for the saved facts behind it).
type FlowInput struct {
	// MergedAgentPulls is how many agent pull requests merged.
	MergedAgentPulls int

	// Rule 20. CatchUpsByMergepace and CatchUpsByOthers count branch
	// updates; CatchUpMost is the most on one pull request; CatchUpRuns are
	// the test runs that came from catching up and CatchUpMachine the time
	// they ran. TrainOn is true when the merge train is on (or auto),
	// TrainForming when trains formed in the period. TopFolder is the
	// folder most waits were behind ("" if none) and is also rule 21's.
	CatchUpsByMergepace int
	CatchUpsByOthers    int
	CatchUpMost         int
	CatchUpRuns         int
	CatchUpMachine      time.Duration
	TrainOn             bool
	TrainForming        bool

	// Rule 21. FolderWaits are the waits behind another pull request in
	// the same folder; Folders counts them by folder; OpenPerFolder is the
	// open pull requests per folder now.
	FolderWaits   Wait
	Folders       map[string]int
	OpenPerFolder map[string]int
	// FoldersFirstRead is true when routing.folders_first in force was
	// read; FoldersFirstOff is then true when it is off. Not read (the
	// zero value) leaves rule 21 as an ask: a person decides (fail
	// closed).
	FoldersFirstRead bool
	FoldersFirstOff  bool

	// Rule 22 (also reads TrainOn and TrainForming). WaitedTogether is how
	// many times 2 or more approved pull requests waited at once;
	// TrainSkipped counts, by reason code (events.TrainSkipCodes), the
	// times no train formed.
	WaitedTogether int
	TrainSkipped   map[string]int

	// Rule 23. TestRuns are the test runs whose first job started;
	// QueuedTotal and QueuedLongest the time they waited for a test
	// machine; QueuedMost the most waiting at once; ReplacedRuns those a
	// newer push replaced before they finished.
	TestRuns      int
	QueuedTotal   time.Duration
	QueuedLongest time.Duration
	QueuedMost    int
	ReplacedRuns  int

	// Rule 24. Merges are the merges in the period; MainRuns the test runs
	// on main, MainRunsCancelled those a newer merge cancelled, Deploys
	// the deploys, MainMachine the test machine time on main. MainRunsOf
	// counts merges with a main run of their own, DeploysOf merges with a
	// deploy of their own (0 when deploys aren't recorded).
	Merges            int
	MainRuns          int
	MainRunsCancelled int
	Deploys           int
	MainMachine       time.Duration
	MergesWithMainRun int
	MergesWithDeploy  int

	// Rule 25. OpenLimit is the open pull request limit; LimitFull is how
	// long it was full and Period how long the period was; ReadyTasks how
	// many tasks were ready meanwhile; OpenApproved, OpenReview and
	// OpenOther the open pull requests by step.
	OpenLimit    int
	LimitFull    time.Duration
	Period       time.Duration
	ReadyTasks   int
	OpenApproved int
	OpenReview   int
	OpenOther    int
}

// topFolder is the folder with the most waits (then by name) and its count.
func topFolder(folders map[string]int) (string, int) {
	best, n := "", 0
	for f, c := range folders {
		if c > n || (c == n && c > 0 && f < best) {
			best, n = f, c
		}
	}
	return best, n
}

func share(part, whole int) bool { return whole > 0 && part*100 >= mainPerMergeSharePct*whole }

// Rule 20: 10 or more merged agent pull requests, and on average 2 or more
// test runs each came from catching up with main.
func catchUp(in SuggestInput) (Suggestion, bool) {
	f := in.Flow
	if f.MergedAgentPulls < catchUpMinMerged || float64(f.CatchUpRuns) < catchUpMinRuns*float64(f.MergedAgentPulls) {
		return Suggestion{}, false
	}
	ups := f.CatchUpsByMergepace + f.CatchUpsByOthers
	each := fmt.Sprintf("%.1f", float64(ups)/float64(f.MergedAgentPulls))
	s := Suggestion{
		ID: SuggestCatchUp,
		Numbers: []Number{
			{"Merged agent pull requests", strconv.Itoa(f.MergedAgentPulls)},
			{"Catch-ups by Mergepace", strconv.Itoa(f.CatchUpsByMergepace)},
			{"Catch-ups by others", strconv.Itoa(f.CatchUpsByOthers)},
			{"Most on one pull request", strconv.Itoa(f.CatchUpMost)},
			{"Test runs from catching up", strconv.Itoa(f.CatchUpRuns)},
			{"Time those runs ran", Duration(f.CatchUpMachine)},
		},
		Why: "Shown when 10 or more agent pull requests merged and, on average, 2 or more test runs each came from " +
			"catching up with main.",
		Anchor:       AnchorTrain,
		TimeInvolved: f.CatchUpMachine,
	}
	if f.TrainOn && f.TrainForming {
		folder, _ := topFolder(f.Folders)
		if folder == "" {
			folder = "one folder"
		}
		s.Kind = KindDone
		s.Sentence = fmt.Sprintf("Pull requests caught up with main %s times each: most catch-ups came while %s had other pull requests "+
			"ahead of them; spread work across folders (rule 21).", each, folder)
		return s, true
	}
	s.Kind = KindAsk
	s.Sentence = fmt.Sprintf("Pull requests caught up with main %s times each, and each catch-up ran the tests again (%s of test machine time): "+
		"test approved pull requests together.", each, Duration(f.CatchUpMachine))
	return s, true
}

// Rule 21: 5 or more times a pull request waited behind another one in
// the same folder, 20 min or more on average.
func folderQueue(in SuggestInput) (Suggestion, bool) {
	f := in.Flow
	if f.FolderWaits.Times < folderQueueMinTimes {
		return Suggestion{}, false
	}
	avg := f.FolderWaits.Total / time.Duration(f.FolderWaits.Times)
	if avg < folderQueueMinAvg {
		return Suggestion{}, false
	}
	folder, _ := topFolder(f.Folders)
	most := "the same folder"
	if folder != "" && folder != "-" {
		most = folder
	}
	nums := []Number{
		{"Times waited", strconv.Itoa(f.FolderWaits.Times)},
		{"Usual wait", Duration(avg)},
		{"Longest wait", Duration(f.FolderWaits.Longest)},
	}
	if folder != "" {
		nums = append(nums, Number{"Folder with the most waits", fmt.Sprintf("%s (%d)", folder, f.Folders[folder])})
		if open, ok := f.OpenPerFolder[folder]; ok {
			nums = append(nums, Number{"Open pull requests in it", strconv.Itoa(open)})
		}
	}
	sg := Suggestion{
		ID:           SuggestFolderQueue,
		Numbers:      nums,
		Why:          "Shown when 5 or more times an approved or tested pull request waited behind another one in the same folder, 20 min or more on average.",
		Anchor:       AnchorPace,
		TimeInvolved: f.FolderWaits.Total,
	}
	waited := fmt.Sprintf("%d pull requests waited %s on average behind another one in the same folder, mostly %s",
		f.FolderWaits.Times, Duration(avg), most)
	switch {
	case f.FoldersFirstRead && f.FoldersFirstOff:
		// Mergepace turns it back on, with a notice and Undo (apply.go).
		sg.Kind = KindAuto
		sg.Sentence = waited + ": tasks aren't handed out in free folders first here. Mergepace turns that back on."
	case f.FoldersFirstRead:
		sg.Kind = KindDone
		sg.Sentence = "Mergepace already hands out tasks in free folders first. " + waited +
			": Mergepace merges one pull request per folder per test run. Keep fewer tasks open per folder."
	default:
		sg.Kind = KindAsk
		sg.Sentence = waited + ": Mergepace merges one pull request per folder per test run. Keep fewer tasks open per folder."
	}
	return sg, true
}

// Rule 24: 10 or more merges, and 80% or more of them got their own test
// run on main, or their own deploy.
func mainPerMerge(in SuggestInput) (Suggestion, bool) {
	f := in.Flow
	if f.Merges < mainPerMergeMinMerge {
		return Suggestion{}, false
	}
	runs := share(f.MergesWithMainRun, f.Merges)
	deploys := share(f.MergesWithDeploy, f.Merges)
	if !runs && !deploys {
		return Suggestion{}, false
	}
	var sentence string
	switch {
	case runs && deploys:
		sentence = fmt.Sprintf("%d merges ran the tests on main %d times and deployed %d times: let a newer merge cancel a main run that "+
			"hasn't started, and deploy at most every 30 min.", f.Merges, f.MainRuns, f.Deploys)
	case runs:
		sentence = fmt.Sprintf("%d merges ran the tests on main %d times: let a newer merge cancel a main run that hasn't started.",
			f.Merges, f.MainRuns)
	default:
		sentence = fmt.Sprintf("%d merges deployed %d times: deploy at most every 30 min.", f.Merges, f.Deploys)
	}
	return Suggestion{
		ID:       SuggestMainPerMerge,
		Sentence: sentence,
		Numbers: []Number{
			{"Merges", strconv.Itoa(f.Merges)},
			{"Test runs on main", strconv.Itoa(f.MainRuns)},
			{"Main runs cancelled", strconv.Itoa(f.MainRunsCancelled)},
			{"Deploys", strconv.Itoa(f.Deploys)},
			{"Test machine time on main", Duration(f.MainMachine)},
		},
		Why:          "Shown when 10 or more merges happened and 80% or more of them got their own test run on main, or their own deploy.",
		DocLink:      DocCI,
		TimeInvolved: f.MainMachine,
	}, true
}

// Rule 25: the open pull request limit was full 30% or more of the time
// while ready tasks waited. The biggest step among the open ones names the
// action; approved pull requests win a tie, then review.
func openLimitFull(in SuggestInput) (Suggestion, bool) {
	f := in.Flow
	if f.OpenLimit <= 0 || f.Period <= 0 || f.ReadyTasks <= 0 || f.LimitFull*100 < openLimitFullPct*f.Period {
		return Suggestion{}, false
	}
	pct := int(100 * f.LimitFull / f.Period)
	head := fmt.Sprintf("The open pull request limit (%d) was full %d%% of the time while %s were ready, and ",
		f.OpenLimit, pct, wording.Count(f.ReadyTasks, "task", "tasks"))
	s := Suggestion{
		ID: SuggestOpenLimitFull,
		Numbers: []Number{
			{"Open pull request limit", strconv.Itoa(f.OpenLimit)},
			{"Share of time full", strconv.Itoa(pct) + "%"},
			{"Ready tasks", strconv.Itoa(f.ReadyTasks)},
			{"Open and approved", strconv.Itoa(f.OpenApproved)},
			{"Open and waiting for review", strconv.Itoa(f.OpenReview)},
			{"Open, other steps", strconv.Itoa(f.OpenOther)},
		},
		Why:  "Shown when the open pull request limit was full 30% or more of the time while ready tasks waited.",
		Kind: KindAsk, TimeInvolved: f.LimitFull,
	}
	switch {
	case f.OpenApproved > 0 && f.OpenApproved >= f.OpenReview && f.OpenApproved >= f.OpenOther:
		s.Sentence = head + fmt.Sprintf("%d of the open ones were already approved: merging them first frees room.", f.OpenApproved)
		s.Anchor = AnchorPace
	case f.OpenReview > 0 && f.OpenReview >= f.OpenOther:
		s.Sentence = head + fmt.Sprintf("%d were waiting for review: add a reviewer.", f.OpenReview)
		s.Anchor = AnchorYours
	default:
		s.Sentence = head + "allow more open pull requests."
		s.Anchor = AnchorPace
	}
	return s, true
}

// trainSkipWhy says, per reason code, why no train formed and what to do;
// it is also the action's page. A code not listed reads as unknown.
var trainSkipWhy = map[string]struct{ Why, Do, Host, Anchor, Doc string }{
	events.TrainSkipCI:       {"tests don't run on the branches for testing together", "make the CI file run on them", "", "", DocCI},
	events.TrainSkipUpToDate: {"the code host wants branches up to date before merging", "turn that rule off for the default branch, or leave testing together off", HostBranchSettings, "", ""},
	events.TrainSkipHost:     {"the code host can't build the branch for testing together (its plan may not allow it on private repositories)", "check the code host's plan and the branch settings", HostBranchSettings, "", ""},
	events.TrainSkipUnread:   {"Mergepace couldn't read the base branch", "check Setup", "", AnchorTrain, ""},
	events.TrainSkipNotBuilt: {"the branch for testing together couldn't be built", "check Setup", "", AnchorTrain, ""},
	events.TrainSkipUnsaved:  {"the group tested together couldn't be saved, so it ended", "check Setup", "", AnchorTrain, ""},
}

// Rule 22: the merge train is on, 3 or more times 2 or more approved pull
// requests waited together, and no train formed. The most common recorded
// reason (then by code order) picks the sentence.
func trainIdle(in SuggestInput) (Suggestion, bool) {
	f := in.Flow
	if !f.TrainOn || f.TrainForming || f.WaitedTogether < trainIdleMinTimes {
		return Suggestion{}, false
	}
	best, n := events.TrainSkipUnknown, 0
	nums := []Number{
		{"Times pull requests waited together", strconv.Itoa(f.WaitedTogether)},
		{"Groups tested together", "0"},
	}
	for _, code := range events.TrainSkipCodes() {
		c := f.TrainSkipped[code]
		if c <= 0 {
			continue
		}
		if c > n {
			best, n = code, c
		}
		nums = append(nums, Number{"Not tested together: " + strings.ReplaceAll(code, "_", " "), strconv.Itoa(c)})
	}
	s := Suggestion{
		ID: SuggestTrainIdle, Kind: KindAsk, Numbers: nums, Anchor: AnchorTrain,
		Why: "Shown when testing together is on, 3 or more times 2 or more approved pull requests waited together, and none were tested together.",
	}
	if why, ok := trainSkipWhy[best]; ok && n > 0 {
		s.Sentence = fmt.Sprintf("Testing together is on but never happened: %s. %s%s.", why.Why, strings.ToUpper(why.Do[:1]), why.Do[1:])
		if why.Anchor == "" {
			s.Anchor = ""
		}
		s.HostLink, s.DocLink = why.Host, why.Doc
	} else {
		s.Sentence = fmt.Sprintf("Testing together is on but never happened while %d times approved pull requests waited together. Check Setup.", f.WaitedTogether)
	}
	return s, true
}

// Rule 23: 10 or more test runs that waited 10 min or more on average for
// a test machine. When 20% or more of the runs were replaced by a newer
// push, the fix is cancelling replaced runs; otherwise a machine.
func runnerWait(in SuggestInput) (Suggestion, bool) {
	f := in.Flow
	if f.TestRuns < runnerWaitMinRuns {
		return Suggestion{}, false
	}
	avg := f.QueuedTotal / time.Duration(f.TestRuns)
	if avg < runnerWaitMinAvg {
		return Suggestion{}, false
	}
	pct := 100 * f.ReplacedRuns / f.TestRuns
	s := Suggestion{
		ID: SuggestRunnerWait, Kind: KindAsk,
		Numbers: []Number{
			{"Test runs", strconv.Itoa(f.TestRuns)},
			{"Usual wait for a test machine", Duration(avg)},
			{"Longest wait", Duration(f.QueuedLongest)},
			{"Most waiting at once", strconv.Itoa(f.QueuedMost)},
			{"Runs replaced by a newer push", strconv.Itoa(f.ReplacedRuns)},
		},
		Why:          "Shown when 10 or more test runs happened and they waited 10 min or more on average for a test machine.",
		TimeInvolved: f.QueuedTotal,
	}
	if pct >= runnerWaitReplacePct {
		s.Sentence = fmt.Sprintf("Test runs waited %s for a free test machine, and %d%% of runs were replaced by a newer push before they finished: "+
			"cancel replaced runs, so the machines test only the newest commit.", Duration(avg), pct)
		s.DocLink, s.OpenPullRequest = DocCI, true
	} else {
		busiest := ""
		if f.QueuedMost > 0 { // not every source saves it
			busiest = fmt.Sprintf(" (%d queued at the busiest)", f.QueuedMost)
		}
		s.Sentence = fmt.Sprintf("Test runs waited %s for a free test machine%s: "+
			"add a test machine, or run fewer test jobs per pull request.", Duration(avg), busiest)
		s.HostLink = HostTestRuns
	}
	return s, true
}
