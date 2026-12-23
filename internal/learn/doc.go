// Package learn is the arithmetic behind "Mergepace tries changes and keeps
// what helps" (docs/design/learning/README.md). It is pure: it reads and saves
// nothing and knows no server, page or vendor. It picks which side of a trial
// a day or a start is on, compares the two sides and says whether a change
// stays. A model never takes part: facts and fixed arithmetic decide.
//
// A value that is zero, missing or not a number never gives Kept, and anything
// the package can't read counts as the strictest answer (Dropped).
package learn
