package web

// The Rules page's one Save (#1286; ui design, "Saving is the same
// everywhere": "A form with several fields uses one Save/Discard bar at the
// bottom, never two Saves on one page").
//
// The page's typed fields, the rule lines (merge.html's #rules-form) and
// "How work is handed out" (settings.html, whose fields belong to
// #rules-form through their form attribute), go out in one post to
// POST …/settings with action save_all. Both parts are saved in one step
// (settings.Store.Update), each checked against the version it was shown
// with, or neither is: a part that changed since the page was shown saves
// nothing and comes back as it is now, with the other part kept as typed.
// Whatever either part loosens is listed in one "Looser:" confirmation
// (answered 409, as the brake's own "Looser:" is: nothing was saved), and
// nothing is saved until it comes back confirmed with those same lines.
// Discard reloads the page, which undoes both parts.
//
// The two forms' own addresses (POST …/settings/merge, and …/settings with
// action save or reset) keep working for their own callers.
