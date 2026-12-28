package hostsignin

// MarkedButton is a Button with whether Mergepace can't open that host's
// repositories yet, and whether the host isn't open to everyone yet: then
// the page has a link for who signed in with it before, and no button.
type MarkedButton struct {
	Button
	NoRepos bool
	Early   bool
}

// MarkedButtons are the hosts' buttons (as Buttons), each marked NoRepos when
// opened says its host's repositories can't be opened yet. opened is given the
// host's config ID, so no host is named here.
func (h *Handler) MarkedButtons(next string, opened func(host string) bool) []MarkedButton {
	if h == nil {
		return nil
	}
	buttons := h.Buttons(next)
	if len(buttons) != len(h.Hosts) {
		return nil
	}
	out := make([]MarkedButton, len(buttons))
	for i, b := range buttons {
		out[i] = MarkedButton{Button: b, NoRepos: !opened(h.Hosts[i].ID), Early: h.Hosts[i].Early}
	}
	return out
}
