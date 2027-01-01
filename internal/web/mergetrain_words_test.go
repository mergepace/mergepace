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
	} {
		if strings.Contains(strings.ToLower(strings.ReplaceAll(s, r.Branch, "")), "train") {
			t.Errorf("%s says train: %q", name, s)
		}
	}
}
