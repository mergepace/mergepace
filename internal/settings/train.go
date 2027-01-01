package settings

import "github.com/mergepace/mergepace/internal/config"

// TrainLooser is the "Looser:" line for a save that turns the merge train
// on (merge.train, auto) where it was off: Mergepace then tests ready pull
// requests together and merges them itself. Turning it off, and a new
// size, are never looser. Nil when nothing gets looser.
func TrainLooser(was, now config.Config) []string {
	if now.TrainOn() && !was.TrainOn() {
		return []string{"Looser: Mergepace may test ready pull requests together and merge them, instead of each one merging on its own."}
	}
	return nil
}
