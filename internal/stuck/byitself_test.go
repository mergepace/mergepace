package stuck

import (
	"testing"
	"time"
)

func TestByItself(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)
	const nothing = "Nothing to do: Mergepace starts it by itself."
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for name, c := range map[string]struct {
		it   Item
		want bool
	}{
		"held, ends by itself":         {Item{Kind: Held, Since: ago(time.Hour), Fix: nothing}, true},
		"held through the night":       {Item{Kind: Held, Since: ago(14 * time.Hour), Fix: nothing}, true},
		"held for a day":               {Item{Kind: Held, Since: ago(24 * time.Hour), Fix: nothing}, false},
		"held, a person's fix":         {Item{Kind: Held, Since: ago(time.Hour), Fix: "Raise “Agent starts a day”."}, false},
		"draft, a builder is on it":    {Item{Kind: AbandonedDraft, Since: ago(3 * time.Hour), Fix: nothing}, true},
		"draft, builders didn't help":  {Item{Kind: AbandonedDraft, Since: ago(4 * time.Hour), Fix: nothing}, false},
		"flaky, has a task":            {Item{Kind: FlakyTest, Since: ago(72 * time.Hour), Fix: beingFixedFix + "#42"}, true},
		"flaky, a task to copy":        {Item{Kind: FlakyTest, Since: ago(time.Hour), Fix: copyTaskFix + "\"Fix it.\""}, false},
		"main is red":                  {Item{Kind: MainRed, Since: ago(time.Minute), Fix: nothing}, false},
		"a question":                   {Item{Kind: NeedsAnswer, Since: ago(time.Minute), Fix: nothing}, false},
		"since when is not known":      {Item{Kind: Held, Fix: nothing}, false},
		"the words are not at the top": {Item{Kind: Held, Since: ago(time.Hour), Fix: "Close it. " + nothing}, false},
	} {
		if got := c.it.ByItself(now); got != c.want {
			t.Errorf("%s: ByItself = %v, want %v", name, got, c.want)
		}
	}
}
