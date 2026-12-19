package dispatch

import (
	"strings"
	"testing"
	"time"
)

// recoveryFixFacts is a pull request whose CI fails at head "ccc", with n
// builders already tried for that head (the base hasn't moved: LastMerge
// is zero, so every try counts).
func recoveryFixFacts(n int) Facts {
	f := base()
	f.CIFailing = []CIFailure{{PR: 10, Head: "ccc", Task: "#4"}}
	for i := 0; i < n; i++ {
		f.Starts = append(f.Starts, Start{Role: RoleBuilder, Rule: RuleCIFailing, PR: 10, Head: "ccc", Task: "#4",
			At: ago(time.Duration(50-i) * time.Minute), CalledIn: true, LastSeen: ago(30 * time.Minute), ClaimGranted: true})
	}
	return f
}

func ciFailingStarts(f Facts) []StartRequest {
	var got []StartRequest
	for _, s := range Decide(f).Starts {
		if s.Rule == RuleCIFailing {
			got = append(got, s)
		}
	}
	return got
}

func TestRecoveryFixUsesARemainingTry(t *testing.T) {
	t.Parallel()
	f := recoveryFixFacts(CIFailingTries)
	if got := ciFailingStarts(f); len(got) != 0 {
		t.Fatalf("without the ask, a head tried %d times got %d starts", CIFailingTries, len(got))
	}
	f.RecoveryFix = map[int]string{10: "ccc"}
	got := ciFailingStarts(f)
	if len(got) != 1 {
		t.Fatalf("with the ask got %d starts, want 1", len(got))
	}
	if !strings.Contains(got[0].Reason, RecoveryFixMark) {
		t.Fatalf("reason %q lacks %q", got[0].Reason, RecoveryFixMark)
	}
}

// Three claimed tries leave one of the four: the ask starts a fixer.
func TestRecoveryFixAtThreeTriesStarts(t *testing.T) {
	t.Parallel()
	f := recoveryFixFacts(MaxFixTriesPerHead - 1)
	if got := ciFailingStarts(f); len(got) != 0 {
		t.Fatalf("without the ask got %d starts", len(got))
	}
	f.RecoveryFix = map[int]string{10: "ccc"}
	if got := ciFailingStarts(f); len(got) != 1 {
		t.Fatalf("3 tries and the ask got %d starts, want 1", len(got))
	}
}

func TestRecoveryFixNeverAddsATry(t *testing.T) {
	t.Parallel()
	f := recoveryFixFacts(MaxFixTriesPerHead)
	f.RecoveryFix = map[int]string{10: "ccc"}
	if got := ciFailingStarts(f); len(got) != 0 {
		t.Fatalf("a head with %d tries got %d starts from the ask", MaxFixTriesPerHead, len(got))
	}
}

func TestRecoveryFixKeepsOtherHolds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		edit func(f *Facts)
	}{
		{"files held", func(f *Facts) { f.FilesHeld = map[int]string{10: "PR #20"} }},
		{"waits for an answer", func(f *Facts) {
			f.QuestionLabel = "question"
			f.Asked = map[string]bool{"#4": true}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := recoveryFixFacts(CIFailingTries)
			f.RecoveryFix = map[int]string{10: "ccc"}
			tc.edit(&f)
			if got := ciFailingStarts(f); len(got) != 0 {
				t.Fatalf("got %d starts, want none while held", len(got))
			}
		})
	}
}

func TestRecoveryFixOtherHead(t *testing.T) {
	t.Parallel()
	f := recoveryFixFacts(CIFailingTries)
	f.RecoveryFix = map[int]string{10: "old"}
	if got := ciFailingStarts(f); len(got) != 0 {
		t.Fatalf("an ask for another head started %d builders", len(got))
	}
}
