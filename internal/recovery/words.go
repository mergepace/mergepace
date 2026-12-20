package recovery

// Words is a stuck kind or watchdog invariant in the case's fixed words
// ("tests fail on main"), for people: the Needs-you item's Why shows the
// case's stuck things with them (#140).
func Words(kind string) string { return kindText(kind) }
