package groupconnect

// Offered is whether the host with this config ID can have its groups
// connected here, so its repositories can be opened: the handler is on and
// lists the host. False for a nil handler.
func (h *Handler) Offered(host string) bool {
	if !h.on() {
		return false
	}
	for _, x := range h.Hosts {
		if x.ID == host {
			return true
		}
	}
	return false
}
