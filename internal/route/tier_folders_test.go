package route

import "testing"

// A risky folder makes a task on its files one for a strong agent, however
// the folder is typed (#1770).
func TestTaskTierReadsATypedFolder(t *testing.T) {
	t.Parallel()
	for _, typed := range []string{"internal/ledger", "internal/ledger/", "./internal/ledger/**", "/internal/ledger/**"} {
		risky := []string{typed}
		for _, path := range []string{"internal/ledger/post.go", "internal/ledger/deep/", "internal/ledger", "internal/**", "internal/l*/post.go"} {
			if got := TaskTier(nil, []string{path}, risky, "", ""); got != TierStrong {
				t.Errorf("risky %q: a task on %s is %q, want %q", typed, path, got, TierStrong)
			}
		}
		if got := TaskTier(nil, []string{"internal/other/post.go"}, risky, "", ""); got != TierStandard {
			t.Errorf("risky %q: a task on internal/other/post.go is %q, want %q", typed, got, TierStandard)
		}
	}
	if got := TaskTier(nil, []string{"app/[tenant]/ledger/route.ts"}, []string{"app/[tenant]/ledger"}, "", ""); got != TierStrong {
		t.Errorf("a task in a risky folder with brackets is %q", got)
	}
}
