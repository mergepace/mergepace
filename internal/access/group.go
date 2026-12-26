package access

// GroupWay is one way a person may group a workspace's repositories: may is
// its answer, and err says it couldn't be read.
type GroupWay func() (may bool, err error)

// MayGroup is whether someone not allowed by the workspace's settings may
// group its repositories, by a role given in Mergepace (given) or by write
// access to one of them on the code host (writes). fresh, for a change, asks
// the given role first; a page (not fresh) asks write access first, which
// it reads from answers kept before. The first way that says yes allows it;
// otherwise failed says a way couldn't be read, so the refusal says so
// (fail closed).
func MayGroup(fresh bool, given, writes GroupWay) (ok, failed bool) {
	ways := []GroupWay{writes, given}
	if fresh {
		ways = []GroupWay{given, writes}
	}
	for _, way := range ways {
		yes, err := way()
		failed = failed || err != nil
		if yes {
			return true, false
		}
	}
	return false, failed
}
