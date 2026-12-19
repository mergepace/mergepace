package route

import "strings"

// PeekGiveBackWhy is the one line noted for the next claim on task in repo
// given back at about now (NoteGiveBackWhy), "" for none. Unlike the save
// that follows a give-back, it leaves the note, so the event log can show
// the why before the give-back is saved (#82). It is the agent's own
// words: outside text, to show, never to act on.
func (r *Router) PeekGiveBackWhy(repo, task string) string {
	if task == "" {
		return ""
	}
	k := releaseNoteKey{r, strings.ToLower(repo), task}
	releaseNotes.mu.Lock()
	n, ok := releaseNotes.at[k]
	releaseNotes.mu.Unlock()
	if !ok || r.now().Sub(n.at) > releaseNoteFor {
		return ""
	}
	return n.why
}

// GiveBackWhyPrefix starts a claim_released event's Detail that carries
// the agent's why.
const GiveBackWhyPrefix = "why: "
