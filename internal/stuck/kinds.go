package stuck

// Kinds are every kind of stuck item Find lists, for readers that need
// each one (recovery's fixed words). TestKindsListsEveryKind keeps it
// complete.
var Kinds = []string{
	ReviewWaiting, ReviewNotStarted, ChangesNotFixed, ChangesUnchecked,
	FailingNotFixed, ApprovedNotMerged, MergeFailed, StartBlocked, MergeConflict,
	ClaimQuiet, NoAgent, WaitingDone, MainRed, NoMerges, Held,
	CINotStarted, CIStopped, FlakyTest, ReviewNotCounted, NoChanges,
	NeedsAnswer, QuestionSettled, PathsUnread, WaitingNotTask, SendBackRounds,
	TaskDoneElsewhere, IssueDoneElsewhere, AbandonedDraft, PullBlocksTasks,
	ChecksMissing, BehindMain, HandoffPending, CINotItsOwn, NoCI, CIBlocked,
	PausedWork,
}
