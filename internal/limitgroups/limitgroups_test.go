package limitgroups

import (
	"reflect"
	"testing"
)

func TestOf(t *testing.T) {
	t.Parallel()
	got := Of([]Row{
		{Key: "new_limit", Name: "New limit", Text: "5 things", Value: 5},
		{Key: "plan_limit", Name: "Plan limits", Text: "95%"},
		{Key: "run_minutes", Name: "Longest run", Text: "180 minutes", Value: 180},
		{Key: "merges_per_hour", Name: "Merges an hour", Text: "1000 an hour", Value: 1000},
		{Key: "claim_minutes", Name: "How long a task is held", Text: "60 minutes without news", Value: 60},
	})
	want := []Group{
		{ID: "pace", Title: "How fast", Now: "Merges an hour: 1,000", Keys: []string{"merges_per_hour"}},
		{ID: "time", Title: "How long one task may take", Now: "How long a task is held: 60 minutes · Longest run: 180 minutes", Keys: []string{"claim_minutes", "run_minutes"}},
		{ID: "tokens", Title: "Tokens and your plan", Now: "Plan limits: 95%", Keys: []string{"plan_limit"}},
		{ID: "other", Title: "Other", Now: "New limit: 5", Keys: []string{"new_limit"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if Of(nil) != nil {
		t.Error("no limits make groups")
	}
}
