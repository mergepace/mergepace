package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/mergequeue"
)

// The words a group tested together puts on a pull request say how many
// others it is tested with, and never say "train" to a person.
func TestTestedTogetherWords(t *testing.T) {
	t.Parallel()
	if got := checkmsg.Train(1, "main", true).What; got != "being tested together with 1 other" {
		t.Errorf("one other: %q", got)
	}
	if got := checkmsg.Train(3, "main", true).What; got != "being tested together with 3 others" {
		t.Errorf("three others: %q", got)
	}
	r := mergequeue.Running{Number: 7, Branch: "mergepace/train/7"}
	for name, s := range map[string]string{
		"failed":  trainFailedWhy(7),
		"failed0": trainFailedWhy(0),
		"left":    trainLeftWhy("conflicts with #12"),
		"ready":   readyTrainWhy(),
		"waits":   waitsTrainWhy(r),
		"stacked": stackedTrainWhy(r),
		"in":      inTrainWhy(r),
		"half":    halfWaitsWhy(r),
	} {
		if strings.Contains(strings.ToLower(strings.ReplaceAll(s, r.Branch, "")), "train") {
			t.Errorf("%s says train: %q", name, s)
		}
	}
}

// A pull request waiting in the split's later group says so in plain words.
func TestHalfWaitsWhyWords(t *testing.T) {
	t.Parallel()
	r := mergequeue.Running{Number: 7, Branch: "mergepace/train/7"}
	got := halfWaitsWhy(r)
	if !strings.HasPrefix(got, "Its group failed its tests and was split: Mergepace tests it in a later, smaller group, after the one with ") {
		t.Errorf("words: %q", got)
	}
}
