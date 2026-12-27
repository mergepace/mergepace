package web

import (
	"context"
	"net/http"
)

// asSaveAnswer is r marked as the answer to a save of a setting
// (afterSaveAnswer); other actions, such as marking a check not run, show
// what they changed from a fresh read.
func asSaveAnswer(r *http.Request) *http.Request {
	if fresh, _ := r.Context().Value(rulesFreshKey{}).(bool); fresh {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), rulesPressKey{}, true))
}

// afterSaveAnswer says r is the answer to a save of a setting: the
// "Set for you" controls (renderSet), or the Rules page a save's redirect
// is read as (rulesBodyWriter).
func afterSaveAnswer(r *http.Request) bool {
	pressed, _ := r.Context().Value(rulesPressKey{}).(bool)
	return pressed
}

// rulesPressKey marks the Rules page a save's answer is drawn as.
type rulesPressKey struct{}

// rulesFreshKey marks an action whose answer shows the list of pull
// requests as it just changed it, so it is read again, not kept.
type rulesFreshKey struct{}

// freshListAnswer is r marked so a Rules answer reads the list again.
func freshListAnswer(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), rulesFreshKey{}, true))
}
