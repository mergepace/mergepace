package route

// WaitCounts is how many open tasks haven't started, by the one reason each
// waits for. It counts every task, past the ones Queue.Tasks lists.
type WaitCounts struct {
	// Ready is Queue.Ready: free tasks that could all be claimed at once.
	Ready int
	// AfterTask waits for another task, Folder for a folder at its most
	// open pull requests, Files for a file someone else changes (or a free
	// task before it), Person for a person to act on it.
	AfterTask, Folder, Files, Person int
	// Other is every other reason (its claim was just given back, it needs
	// a stronger agent or its files aren't written down yet).
	Other int
}

// Total is how many tasks haven't started.
func (w WaitCounts) Total() int {
	return w.Ready + w.AfterTask + w.Folder + w.Files + w.Person + w.Other
}

// add counts a task held by h. A task a merged pull request already did
// waits for nothing.
func (w *WaitCounts) add(h hold) {
	switch {
	case h.class == heldDone:
	case h.class == heldPerson, h.class == heldForPerson, h.class == heldUnread, h.class == heldAside:
		w.Person++
	case h.class == heldAfter:
		w.AfterTask++
	case h.skip.Kind == SkipFolderBusy:
		w.Folder++
	case h.class == heldFiles:
		w.Files++
	default:
		w.Other++
	}
}
