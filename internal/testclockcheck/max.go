package testclockcheck

// maxAllowed is the most lines the allow files may have in all: the list can only shrink.
// A pull request that removes lines lowers this number in the same change, so
// the freed room can't be taken by a new real-time test later. Raising it lets
// more tests run on real time, a rule change a person approves: that is why
// it sits in a file of its own, one a repository's risky files can name.
const maxAllowed = 29
