package lease

import "time"

// EndStalled is the End reason of a claim given back because its run
// stopped calling Mergepace (ReleaseStalled, #62).
const EndStalled = "stalled"

// EndComputerQuiet is the End reason of a claim given back because the
// computer its run was on went quiet (ReleaseComputerQuiet, #1861).
const EndComputerQuiet = "computer_quiet"

// The OnEvent kinds of a claim ended by ReleaseStalled and by
// ReleaseComputerQuiet.
const (
	StalledKind       = "stalled"
	ComputerQuietKind = "computer_quiet"
)

// StoppedRun reports whether a claim's End reason says that it was given
// back because its run stopped (EndStalled, EndComputerQuiet).
func StoppedRun(reason string) bool { return reason == EndStalled || reason == EndComputerQuiet }

// ReleaseStalled ends every active claim in repo whose agent hasn't been
// heard from after quietSince (its LastNews isn't after it), whoever made
// it. Each leaves an end record EndStalled, in the same change, so its run
// is told at its next renew_claim or can_merge that the claim was given
// back. A claim whose agent called in meanwhile is kept: the check is made
// again inside the change. It returns the claims it ended.
func (s *Store) ReleaseStalled(repo string, quietSince time.Time) ([]Lease, error) {
	return s.releaseStopped(repo, EndStalled, StalledKind, func(l Lease) bool { return !l.LastNews().After(quietSince) })
}

// ReleaseComputerQuiet is ReleaseStalled for the active claims in repo that
// pick chooses, those of runs whose computer went quiet
// (route.Router.ReleaseQuiet): each leaves an end record EndComputerQuiet.
func (s *Store) ReleaseComputerQuiet(repo string, pick func(Lease) bool) ([]Lease, error) {
	return s.releaseStopped(repo, EndComputerQuiet, ComputerQuietKind, pick)
}

// releaseStopped ends the active claims in repo that pick chooses, each as
// saved inside the change (so a claim given back or taken meanwhile isn't
// ended twice, also by another server copy), with the End reason and the
// OnEvent kind given.
func (s *Store) releaseStopped(repo, reason, kind string, pick func(Lease) bool) ([]Lease, error) {
	now := s.now()
	var ended []Lease
	err := s.change(repo, func(list []Lease) (Changes, error) {
		ended = nil
		var ends []End
		claims, _ := splitReleased(list)
		for _, l := range claims {
			if l.Expires.After(now) && pick(l) {
				ended = append(ended, l)
				ends = append(ends, endOf(l, reason, now))
			}
		}
		return Changes{Delete: ids(ended), End: ends}, nil
	})
	if err != nil {
		return nil, err
	}
	s.events(kind, ended)
	return ended, nil
}
