package lease

import "time"

// EndStalled is the End reason of a claim given back because its run
// stopped calling Mergepace (ReleaseStalled, #62).
const EndStalled = "stalled"

// StalledKind is the OnEvent kind of a claim ended by ReleaseStalled.
const StalledKind = "stalled"

// ReleaseStalled ends every active claim in repo whose agent hasn't been
// heard from after quietSince (its LastNews isn't after it), whoever made
// it. Each leaves an end record EndStalled, in the same change, so its run
// is told at its next renew_claim or can_merge that the claim was given
// back. A claim whose agent called in meanwhile is kept: the check is made
// again inside the change. It returns the claims it ended.
func (s *Store) ReleaseStalled(repo string, quietSince time.Time) ([]Lease, error) {
	now := s.now()
	var ended []Lease
	err := s.change(repo, func(list []Lease) (Changes, error) {
		ended = nil
		var ends []End
		claims, _ := splitReleased(list)
		for _, l := range claims {
			if l.Expires.After(now) && !l.LastNews().After(quietSince) {
				ended = append(ended, l)
				ends = append(ends, endOf(l, EndStalled, now))
			}
		}
		return Changes{Delete: ids(ended), End: ends}, nil
	})
	if err != nil {
		return nil, err
	}
	s.events(StalledKind, ended)
	return ended, nil
}
