package stats

import (
	"strings"
	"testing"
	"time"
)

func flowWith(edit func(*FlowInput)) SuggestInput {
	var in SuggestInput
	edit(&in.Flow)
	return in
}

func findSuggestion(list []Suggestion, id string) (Suggestion, bool) {
	for _, s := range list {
		if s.ID == id {
			return s, true
		}
	}
	return Suggestion{}, false
}

// Each flow rule is shown at its threshold and not just under it.
func TestFlowRulesThresholds(t *testing.T) {
	t.Parallel()
	catch := func(merged, runs int) SuggestInput {
		return flowWith(func(f *FlowInput) { f.MergedAgentPulls, f.CatchUpRuns, f.CatchUpsByMergepace = merged, runs, runs })
	}
	folder := func(times int, avg time.Duration) SuggestInput {
		return flowWith(func(f *FlowInput) {
			f.FolderWaits = Wait{Times: times, Total: time.Duration(times) * avg, Longest: avg}
		})
	}
	main := func(merges, runs, deploys int) SuggestInput {
		return flowWith(func(f *FlowInput) {
			f.Merges, f.MergesWithMainRun, f.MergesWithDeploy, f.MainRuns, f.Deploys = merges, runs, deploys, runs, deploys
		})
	}
	full := func(share int, ready int) SuggestInput {
		return flowWith(func(f *FlowInput) {
			f.OpenLimit, f.Period, f.LimitFull, f.ReadyTasks = 18, 100*time.Hour, time.Duration(share)*time.Hour, ready
			f.OpenApproved = 3
		})
	}
	cases := []struct {
		name string
		in   SuggestInput
		id   string
		want bool
	}{
		{"catch_up at threshold", catch(10, 20), SuggestCatchUp, true},
		{"catch_up, 9 merged", catch(9, 40), SuggestCatchUp, false},
		{"catch_up, under 2 runs each", catch(10, 19), SuggestCatchUp, false},
		{"folder_queue at threshold", folder(5, 20*time.Minute), SuggestFolderQueue, true},
		{"folder_queue, 4 times", folder(4, time.Hour), SuggestFolderQueue, false},
		{"folder_queue, average 19 min", folder(5, 19*time.Minute), SuggestFolderQueue, false},
		{"main_per_merge, runs at 80%", main(10, 8, 0), SuggestMainPerMerge, true},
		{"main_per_merge, deploys at 80%", main(10, 0, 8), SuggestMainPerMerge, true},
		{"main_per_merge, 79%", main(100, 79, 79), SuggestMainPerMerge, false},
		{"main_per_merge, 9 merges", main(9, 9, 9), SuggestMainPerMerge, false},
		{"open_limit_full at 30%", full(30, 1), SuggestOpenLimitFull, true},
		{"open_limit_full, 29%", full(29, 5), SuggestOpenLimitFull, false},
		{"open_limit_full, no ready task", full(60, 0), SuggestOpenLimitFull, false},
	}
	for _, c := range cases {
		_, got := findSuggestion(Suggest(c.in), c.id)
		if got != c.want {
			t.Errorf("%s: shown = %v, want %v", c.name, got, c.want)
		}
	}
}

// Each sentence variant, with its numbers, kind and action.
func TestFlowRulesSentences(t *testing.T) {
	t.Parallel()
	catchBase := func(f *FlowInput) {
		f.MergedAgentPulls, f.CatchUpsByMergepace, f.CatchUpsByOthers, f.CatchUpRuns = 10, 25, 6, 21
		f.CatchUpMachine, f.CatchUpMost = 41*time.Hour, 7
	}
	limit := func(a, r, o int) SuggestInput {
		return flowWith(func(f *FlowInput) {
			f.OpenLimit, f.Period, f.LimitFull, f.ReadyTasks = 18, 100*time.Hour, 64*time.Hour, 12
			f.OpenApproved, f.OpenReview, f.OpenOther = a, r, o
		})
	}
	cases := []struct {
		name   string
		in     SuggestInput
		id     string
		kind   Kind
		action Action
		anchor string
		has    []string
	}{
		{"catch_up, train off", flowWith(catchBase), SuggestCatchUp, KindAsk, ActionOpen, AnchorTrain,
			[]string{"caught up with main 3.1 times each", "(41 h of test machine time)", "test approved pull requests together"}},
		{"catch_up, train forming", flowWith(func(f *FlowInput) {
			catchBase(f)
			f.TrainOn, f.TrainForming = true, true
			f.Folders = map[string]int{"internal/web": 9, "docs": 2}
		}), SuggestCatchUp, KindDone, ActionNone, AnchorTrain,
			[]string{"3.1 times each", "while internal/web had other pull requests ahead", "rule 21"}},
		{"folder_queue", flowWith(func(f *FlowInput) {
			f.FolderWaits = Wait{Times: 12, Total: 12 * 52 * time.Minute, Longest: 3 * time.Hour}
			f.Folders = map[string]int{"internal/web": 8, "cmd": 4}
			f.OpenPerFolder = map[string]int{"internal/web": 5}
		}), SuggestFolderQueue, KindAsk, ActionOpen, AnchorPace,
			[]string{"12 pull requests waited 52 min on average", "mostly internal/web", "fewer tasks open per folder"}},
		{"main_per_merge, both", flowWith(func(f *FlowInput) {
			f.Merges, f.MergesWithMainRun, f.MergesWithDeploy, f.MainRuns, f.Deploys = 183, 183, 150, 183, 150
		}), SuggestMainPerMerge, KindAsk, ActionDoc, "",
			[]string{"183 merges ran the tests on main 183 times and deployed 150 times", "deploy at most every 30 min"}},
		{"main_per_merge, runs only", flowWith(func(f *FlowInput) {
			f.Merges, f.MergesWithMainRun, f.MainRuns, f.Deploys = 20, 18, 18, 3
		}), SuggestMainPerMerge, KindAsk, ActionDoc, "",
			[]string{"20 merges ran the tests on main 18 times: let a newer merge cancel"}},
		{"main_per_merge, deploys only", flowWith(func(f *FlowInput) {
			f.Merges, f.MergesWithDeploy, f.Deploys = 20, 18, 18
		}), SuggestMainPerMerge, KindAsk, ActionDoc, "",
			[]string{"20 merges deployed 18 times: deploy at most every 30 min"}},
		{"open_limit_full, approved", limit(7, 2, 1), SuggestOpenLimitFull, KindAsk, ActionOpen, AnchorPace,
			[]string{"limit (18) was full 64% of the time while 12 tasks were ready", "7 of the open ones were already approved: merging them first frees room"}},
		{"open_limit_full, review", limit(1, 9, 2), SuggestOpenLimitFull, KindAsk, ActionOpen, AnchorYours,
			[]string{"9 were waiting for review: add a reviewer"}},
		{"open_limit_full, other", limit(1, 1, 6), SuggestOpenLimitFull, KindAsk, ActionOpen, AnchorPace,
			[]string{"was full 64% of the time", "allow more open pull requests"}},
	}
	for _, c := range cases {
		s, ok := findSuggestion(Suggest(c.in), c.id)
		if !ok {
			t.Errorf("%s: not shown", c.name)
			continue
		}
		for _, h := range c.has {
			if !strings.Contains(s.Sentence, h) {
				t.Errorf("%s: sentence %q lacks %q", c.name, s.Sentence, h)
			}
		}
		if s.Kind != c.kind || s.Action() != c.action || s.Anchor != c.anchor {
			t.Errorf("%s: kind %q action %q anchor %q, want %q %q %q", c.name, s.Kind, s.Action(), s.Anchor, c.kind, c.action, c.anchor)
		}
		if s.Why == "" || len(s.Numbers) == 0 {
			t.Errorf("%s: needs its numbers and a Why this?", c.name)
		}
	}
}

// The flow rules follow the common order: most time involved first.
func TestFlowRulesOrder(t *testing.T) {
	t.Parallel()
	in := flowWith(func(f *FlowInput) {
		f.MergedAgentPulls, f.CatchUpRuns, f.CatchUpMachine = 10, 20, 2*time.Hour
		f.FolderWaits = Wait{Times: 5, Total: 5 * time.Hour, Longest: time.Hour}
		f.Merges, f.MergesWithMainRun, f.MainRuns, f.MainMachine = 10, 10, 10, 30*time.Minute
		f.OpenLimit, f.Period, f.LimitFull, f.ReadyTasks, f.OpenOther = 5, 10*time.Hour, 4*time.Hour, 1, 5
	})
	var ids []string
	for _, s := range Suggest(in) {
		ids = append(ids, s.ID)
	}
	want := SuggestFolderQueue + "," + SuggestOpenLimitFull + "," + SuggestCatchUp + "," + SuggestMainPerMerge
	if got := strings.Join(ids, ","); got != want {
		t.Errorf("order = %s, want %s", got, want)
	}
}

// Rules 22 and 23: thresholds, sentences, kinds and one action each.
func TestFlowRulesTrainIdleAndRunnerWait(t *testing.T) {
	t.Parallel()
	idle := func(on, forming bool, times int, skipped map[string]int) SuggestInput {
		return flowWith(func(f *FlowInput) {
			f.TrainOn, f.TrainForming, f.WaitedTogether, f.TrainSkipped = on, forming, times, skipped
		})
	}
	runs := func(n int, avg time.Duration, replaced int) SuggestInput {
		return flowWith(func(f *FlowInput) {
			f.TestRuns, f.QueuedTotal, f.QueuedLongest, f.QueuedMost, f.ReplacedRuns = n, time.Duration(n)*avg, 2*avg, 32, replaced
		})
	}
	cases := []struct {
		name   string
		in     SuggestInput
		id     string
		shown  bool
		has    []string
		action Action
	}{
		{"train_idle at threshold", idle(true, false, 3, map[string]int{"host": 4, "ci": 1}), SuggestTrainIdle, true,
			[]string{"never happened", "can't build the branch for testing together", "plan may not allow it on private repositories"}, ActionHost},
		{"train_idle, ci reason", idle(true, false, 3, map[string]int{"ci": 2}), SuggestTrainIdle, true,
			[]string{"tests don't run on the branches for testing together"}, ActionDoc},
		{"train_idle, setup reason", idle(true, false, 5, map[string]int{"unread": 1}), SuggestTrainIdle, true,
			[]string{"couldn't read the base branch", "Check Setup"}, ActionOpen},
		{"train_idle, unknown reason", idle(true, false, 8, nil), SuggestTrainIdle, true,
			[]string{"never happened while 8 times approved pull requests waited together. Check Setup."}, ActionOpen},
		{"train_idle, 2 times", idle(true, false, 2, nil), SuggestTrainIdle, false, nil, ""},
		{"train_idle, train off", idle(false, false, 9, nil), SuggestTrainIdle, false, nil, ""},
		{"train_idle, train formed", idle(true, true, 9, nil), SuggestTrainIdle, false, nil, ""},
		{"runner_wait, replaced", runs(100, 18*time.Minute, 30), SuggestRunnerWait, true,
			[]string{"waited 18 min for a free test machine", "30% of runs were replaced", "cancel replaced runs"}, ActionPullRequest},
		{"runner_wait, not replaced", runs(40, 18*time.Minute, 4), SuggestRunnerWait, true,
			[]string{"waited 18 min", "(32 queued at the busiest)", "add a test machine"}, ActionHost},
		{"runner_wait at threshold", runs(10, 10*time.Minute, 0), SuggestRunnerWait, true, []string{"waited 10 min"}, ActionHost},
		{"runner_wait, 9 runs", runs(9, time.Hour, 9), SuggestRunnerWait, false, nil, ""},
		{"runner_wait, 9 min", runs(50, 9*time.Minute, 50), SuggestRunnerWait, false, nil, ""},
	}
	for _, c := range cases {
		s, ok := findSuggestion(Suggest(c.in), c.id)
		if ok != c.shown {
			t.Errorf("%s: shown = %v, want %v", c.name, ok, c.shown)
			continue
		}
		if !ok {
			continue
		}
		for _, h := range c.has {
			if !strings.Contains(s.Sentence, h) {
				t.Errorf("%s: sentence %q lacks %q", c.name, s.Sentence, h)
			}
		}
		if s.Kind != KindAsk || s.Action() != c.action {
			t.Errorf("%s: kind %q action %q, want ask %q", c.name, s.Kind, s.Action(), c.action)
		}
		if s.Why == "" || len(s.Numbers) == 0 {
			t.Errorf("%s: needs its numbers and a Why this?", c.name)
		}
	}
}

// Rule 21 follows routing.folders_first: off turns it back on (auto), on
// shows done with the per-folder ask, and not read stays an ask.
func TestFolderQueueKinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		read, off bool
		kind      Kind
		action    Action
		has       string
	}{
		{"off", true, true, KindAuto, ActionOpen, "Mergepace turns that back on"},
		{"on", true, false, KindDone, ActionNone, "Mergepace already hands out tasks in free folders first. 12 pull requests waited 52 min"},
		{"not read", false, true, KindAsk, ActionOpen, "fewer tasks open per folder"},
	} {
		in := flowWith(func(f *FlowInput) {
			f.FolderWaits = Wait{Times: 12, Total: 12 * 52 * time.Minute, Longest: 3 * time.Hour}
			f.FoldersFirstRead, f.FoldersFirstOff = tc.read, tc.off
		})
		s, ok := folderQueue(in)
		if !ok || s.Kind != tc.kind || s.Action() != tc.action || !strings.Contains(s.Sentence, tc.has) {
			t.Errorf("%s: %+v (%v), want %s, %q, %q", tc.name, s, ok, tc.kind, tc.action, tc.has)
		}
		if tc.kind == KindDone && !strings.Contains(s.Sentence, "Keep fewer tasks open per folder") {
			t.Errorf("%s: done lost the per-folder ask: %q", tc.name, s.Sentence)
		}
	}
}
