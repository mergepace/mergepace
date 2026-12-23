# internal/web: the areas and what each one needs

A map of `internal/web` for whoever splits it into packages (#6337). It says which files make each area, what each area takes from the rest of the package, what to pull out first, and an order for the moves. It is a developer note, not a design: the planner turns each step into a task.

## Where new code goes

`internal/web` holds routes, pages and wiring, and it only gets smaller. A test (`internal/archcheck`) fails a pull request that takes it, `Server`, the package variables that are a `sync.Map`, or the number of functions over 150 lines past the limits in `internal/archcheck/max.go`.

| You are adding | Put it in |
|---|---|
| A rule or a decision from facts | The package that owns the rule (`dispatch`, `mergerule`, `stuck`, `recovery`, …), as a function of those facts |
| Logic that needs a few things from the server | Its own package, with a small interface for them, as `internal/recovery/askwho` has |
| Something a page shows, worked out from saved facts | Its own package; the page only draws it |
| State kept between calls | A field of the value it is about, in the package that uses it, never a package variable |
| A route, a template, or the call that joins the two | `internal/web` |

A pull request that moves code out may lower the limits, but doesn't have to. Raising one is a rule change a person approves.

## How it was made

- Files: every non-test `.go` file in `internal/web` is in exactly one area below (312 files). The check is at the end of this note.
- Needs: each area's files were copied alone into a scratch package with the same templates and static files, and built with `go build -gcflags=-e`. Every name the compiler reports as undefined is a need. Each need is then matched to the area whose file declares it. The counts are distinct names, not uses.
- Test files: a test file belongs to the area its name matches, or else the area that declares most of the names it uses.
- Lines touching `Server` is a rough count of lines that name `*Server` or use an `s.` receiver. It is an estimate of how much of each area changes when it stops using `*Server`, not a diff.

## Shared pieces to pull out first

These are used by most areas, so they move before any area does. Each is one task.

- **UI building blocks** (`components.go`, `layout.go`, and the `ui*` types: rows, actions, fields, notices, pills, stepper). Account, Stuck work and others take them by name (`uiRow`, `uiAction`, `uiField`). #6342 makes `internal/web/ui`; this map assumes areas import the blocks from there.
- **Page wait** (`pagewait.go`: `pageWait`, `pageWaitFor`): small, and every page that waits uses it, as AGENTS.md says. It moves first, so areas import it rather than each keeping a copy.
- **Snapshot helpers** (`pagesnap.go`, `homesnap.go`, `reportsnap.go`, `rulessnap.go`, `teamsnap.go`): several areas read them (Reports and stats takes `snapPage`, `snapCache` and `MemoryPageSnaps` from here). Move them into one package that takes the cache and the store as parameters.
- **Test server builder** (`helpers_test.go` and the area helpers such as `webhook_helpers_test.go`, `org_helpers_test.go`): the tests build a `Server` through these. Move the shared setup into a test package the areas import, so each area's tests keep one setup.
- **Templates** (`templates/*.html` and `static/`, embedded by `server.go` with `go:embed`): the embed stays in `server.go` until the last step, so the templates of a moved area must be reachable from it (or move with the area).

`Server` itself stays where it is until the last step. It is the wiring: its fields and methods are needed by every area (see the table), and each area takes a small set of its own parts instead of `*Server`.

## Areas

Sorted by the number of distinct names an area needs from other areas (not counting the shared pieces), which is the order of the moves below. Tests are the test files that belong to the area; lines are the lines of its non-test files.

| Area | Files | Lines | Test files | Tests | Names from other areas | Names from shared pieces | Lines touching `Server` (rough) |
|---|---:|---:|---:|---:|---:|---:|---:|
| Account and sign-in | 7 | 4120 | 9 | 115 | 11 | 25 | 588 |
| Webhooks | 9 | 4701 | 34 | 139 | 17 | 6 | 508 |
| Checks | 11 | 4441 | 27 | 136 | 32 | 6 | 557 |
| Stuck work and people needed | 9 | 2260 | 9 | 53 | 36 | 15 | 247 |
| Reports and stats | 4 | 4031 | 10 | 98 | 40 | 12 | 301 |
| Decisions and proposals | 7 | 3160 | 7 | 56 | 44 | 15 | 352 |
| Tasks and suggestions | 11 | 3717 | 13 | 84 | 48 | 11 | 345 |
| Usage | 7 | 3799 | 7 | 68 | 68 | 17 | 285 |
| Digest and notifications | 11 | 4503 | 18 | 114 | 69 | 26 | 626 |
| Rules pages | 15 | 9918 | 23 | 284 | 86 | 19 | 694 |
| API and MCP | 10 | 7235 | 42 | 174 | 87 | 17 | 983 |
| Org, projects and people | 20 | 9461 | 29 | 210 | 101 | 30 | 899 |
| Dispatch | 25 | 11172 | 56 | 378 | 108 | 18 | 1103 |
| Setup | 21 | 11769 | 44 | 299 | 109 | 33 | 1216 |
| Launchers and agents | 25 | 14956 | 60 | 408 | 144 | 27 | 1497 |
| Settings and levels | 31 | 17463 | 50 | 354 | 146 | 41 | 1563 |
| Merge and can_merge | 36 | 16747 | 79 | 547 | 150 | 34 | 1921 |
| Repository pages | 13 | 9352 | 41 | 285 | 153 | 44 | 828 |
| Shared pieces | 40 | 16420 | 88 | 639 | n/a (is the shared list) | n/a | 1964 |

## What each area needs

The names an area takes from others, with the area that declares them (the first six of each are shown). These are what its interface must carry. Re-running the method in "How it was made" gives the full lists.

**Account and sign-in** needs from:
- Shared pieces (25: Bad, Feature, Notice, Server, SignInStore, Warn, …)
- API and MCP (4: keyClaims, msgOnlyComputerKey, writeErr, writeJSON)
- Launchers and agents (3: andList, removedDetail, urlHost)
- Org, projects and people (2: companyPending, removalsCounting)
- Repository pages (1: takeOnWait)
- Setup (1: make32)

**Webhooks** needs from:
- Shared pieces (6: Server, hostName, hostOrgNoun, newRepoBy, pageWait, validRepo)
- Merge and can_merge (6: CheckName, head12, mainTurns, onQueueBranch, pullRequestTasks, webhookMergeGroup)
- API and MCP (5: AccessFactKinds, factApprovers, factPerm, factRequire, ownerOf)
- Launchers and agents (2: ErrNoDatabase, RepoLaunchersByIDReader)
- Settings and levels (1: settingsStop)
- Dispatch (1: mergedByMark)
- Setup (1: webhookCommit)
- Repository pages (1: takeOnWait)

**Checks** needs from:
- Merge and can_merge (16: CheckName, brakeRecheckEvery, brakeState, changesAskedWhy, ciStopped, errClosed, …)
- Shared pieces (6: Server, leadElsewhere, leadHere, validRepo, watchCheck, watchSweepEvery)
- Rules pages (6: PrinciplePatternStore, PrincipleResultStore, applyPrinciples, principleReport, principleSig, repoVisibility)
- Settings and levels (3: levelsCheckEvery, repoIDRead, settingsStop)
- Dispatch (3: dispatchCache, keptSendBack, whyPRPath)
- API and MCP (1: ownerOf)
- Repository pages (1: repoPath)
- Launchers and agents (1: startEventRead)
- Reports and stats (1: statusIssueFresh)

**Stuck work and people needed** needs from:
- Shared pieces (15: Server, branchName, isHX, toneOK, toneWarn, uiAction, …)
- Settings and levels (11: accessProblem, agentCall, followRiskyCopies, followsRefused, formTooLarge, heldRefused, …)
- Repository pages (5: issueURL, liveData, repoPath, seenInclude, stuckLine)
- Tasks and suggestions (3: issueTime, setupField, setupRepoFilesTask)
- Dispatch (3: startsUsedUpText, whyPRPath, whyTaskPath)
- Launchers and agents (3: ErrNoDatabase, pagePauseBy, seenView)
- Webhooks (3: outsideAuthor, webhookLabel, webhookPayload)
- Decisions and proposals (2: decisionsPath, proposalRow)
- Setup (1: repoFileLabelOf)
- Rules pages (1: plural)
- Reports and stats (1: overviewPull)
- Digest and notifications (1: noteUIRows)
- not in package (other file/library) (1: liveResult)
- Merge and can_merge (1: mergeAnswer)

**Reports and stats** needs from:
- Shared pieces (12: MemoryPageSnaps, Server, hostName, reportFacts, savedUpdated, snapCache, …)
- Setup (8: editLink, hiddenPutOff, hostWeb, installOr, newFileLink, setupCheck, …)
- API and MCP (8: heldFileRow, inScope, ownerOf, ruleRe, scope, validStartID, …)
- Repository pages (7: idleRunsIn, issueURL, limitHold, liveData, pullURL, repoPath, …)
- Merge and can_merge (5: mergeAnswer, mergeFail, prWho, soloAgentWhy, undecidable)
- Decisions and proposals (4: applySplitRow, followUpRow, repeatedFindingsData, setAsideRow)
- Launchers and agents (3: ErrNoDatabase, LauncherStore, callInServer)
- Rules pages (1: noTestsJump)
- Org, projects and people (1: heldWaits)
- Checks (1: background)
- Settings and levels (1: settingsChangeAction)
- Webhooks (1: mainRunWait)

**Decisions and proposals** needs from:
- Shared pieces (15: Server, cellText, cells, hostName, pageData, toneOK, …)
- API and MCP (12: argString, decode, inScope, keyArgs, keyClaims, mcpUser, …)
- Settings and levels (11: formTooLarge, heldRefused, heldSaveWait, jsonProblem, levelCall, levelField, …)
- Repository pages (7: askedOf, issueURL, liveData, pullURL, repoPath, stuckLine, …)
- Dispatch (3: issueOf, questionsOf, writerChecks)
- Webhooks (3: capText, hookRecentFor, webhookPayload)
- Launchers and agents (2: ErrNoDatabase, pagePauseBy)
- Rules pages (2: plural, undoKey)
- Stuck work and people needed (1: personAct)
- Org, projects and people (1: orgReposMax)
- Checks (1: checkKey)
- Merge and can_merge (1: aRole)

**Tasks and suggestions** needs from:
- Settings and levels (16: asServer, editStop, firstAdded, formTooLarge, heldPlace, heldRefused, …)
- API and MCP (13: agentName, apiAgentOwner, apiCaller, inScope, keyClaims, keyOwner, …)
- Shared pieces (11: Server, pageData, pageWait, pickerFolder, retryAfter, toneWarn, …)
- Repository pages (6: agoText, liveData, pullURL, repoPath, suggestionGroups, suggestionView)
- Reports and stats (3: statsAnswer, statsDays, waitingLine)
- Rules pages (3: pickedList, principleFolder, principleForm)
- Merge and can_merge (2: approverName, containsFold)
- Setup (2: repoFilesView, setupLink)
- Webhooks (2: webhookPayload, webhookReadFor)
- Launchers and agents (1: pagePauseBy)

**Usage** needs from:
- Launchers and agents (31: ErrNoDatabase, addLevelLimits, asInt, keptOwn, limitBiggest, limitField, …)
- Shared pieces (17: Server, intStepper, pageData, pageWait, stepper, stepperField, …)
- Settings and levels (16: accessProblem, editStop, formTooLarge, heldRefused, heldSaveWait, keptIDsOnly, …)
- API and MCP (7: inScope, keyClaims, keyOwner, mcpUser, ownerOf, writeErr, …)
- Org, projects and people (6: goingNone, orgData, orgPageOf, orgRow, orgUsage, projectsStoreOf)
- Repository pages (3: laterOf, repoPath, upperFirst)
- Rules pages (2: plural, undoKey)
- Setup (2: aboutTokens, usageRunsShown)
- Merge and can_merge (1: mergeAnswer)

**Digest and notifications** needs from:
- Shared pieces (26: Server, cellText, cells, errRepoIDNow, hideSecrets, integrationCall, …)
- API and MCP (21: apiCaller, apiHolder, decode, errStartClosed, inScope, keyClaims, …)
- Repository pages (12: agentFiles, issueURL, launcherWords, liveData, msgAgentFile, msgUsageHidden, …)
- Launchers and agents (12: ErrNoDatabase, connBuilders, connNowCounting, connOtherReviewer, eventResumedBy, pagePauseBy, …)
- Settings and levels (5: formTooLarge, keptIDsOnly, levelCall, repoIDRead, settingsStop)
- Merge and can_merge (4: aRole, containsFold, head12, undoMergePath)
- Dispatch (3: noRunner, reviewOf, whyPRPath)
- Org, projects and people (3: buildOrgRows, orgBuilt, orgReposMax)
- Rules pages (3: letMergeName, plural, riskyChangeText)
- Tasks and suggestions (2: SuggestApplyStore, suggestUndoFor)
- Checks (2: checkKey, reviewOn)
- Webhooks (1: eventOnceWait)
- Stuck work and people needed (1: needWhy)

**Rules pages** needs from:
- Settings and levels (42: agentCall, anyMarkdown, capitalize, checkedChange, editStop, fileBoxes, …)
- Merge and can_merge (24: asksChanges, asksOpenedBy, baseChangedAfter, baseChangesRead, builders, changeMergePage, …)
- Shared pieces (19: Server, checklistJump, hostName, isHX, pageWait, pickerFolder, …)
- Repository pages (5: liveData, pullURL, repoPath, short, stuckLine)
- API and MCP (4: accessCheckFailed, keyClaimsKey, mcpUser, ownerOf)
- Setup (3: labelMissing, labelThere, reviewersFixHref)
- Checks (2: checkQueue, splitCheckLinks)
- Launchers and agents (2: pagePauseBy, usageVersion)
- Reports and stats (2: overviewMax, pullStateWords)
- Org, projects and people (1: levelProblem)
- Dispatch (1: sendBackFails)

**API and MCP** needs from:
- Merge and can_merge (30: aRole, approveFail, approverName, approversTTL, binding, canMergeRules, …)
- Settings and levels (19: accessProblem, agentCall, heldSaveWait, keptIDsOnly, levelCall, levelOrg, …)
- Shared pieces (17: Server, apiKeyID, byWords, claimOrgs, digits, makerOutage, …)
- Launchers and agents (8: ErrNoDatabase, callInServer, fileWaitHeld, mayAskStop, msgStopUnread, noteAPICallIn, …)
- Usage (8: endedRelease, notApproved, renewAnswer, runLimitError, stopOf, usageBody, …)
- Dispatch (6: canMergeReply, questionsOf, releaseProblem, reviewHandout, startsAreUsedUp, startsUsedUpText)
- Repository pages (4: liveData, pullBlockCounts, removedText, stuckLine)
- Stuck work and people needed (3: heldTaskLines, triageDismissPath, triageLabelPath)
- Decisions and proposals (3: answerPath, findingsWindow, followUpsMarkMax)
- Reports and stats (2: minTime, startData)
- Account and sign-in (1: cmpOr)
- Webhooks (1: keyedLocks)
- Checks (1: sweepBusyFor)
- Org, projects and people (1: projectsStoreOf)

**Org, projects and people** needs from:
- Settings and levels (38: LevelsStore, agentCall, editStop, formTooLarge, heldBy, heldSaveWait, …)
- Shared pieces (30: Server, backgroundSlots, cellBar, cellLink, cellText, hostName, …)
- Reports and stats (13: StatusIssueTitle, msgStatsFailed, partNames, secondsOf, statsAdvice, statsAgent, …)
- Launchers and agents (10: connCountingLines, describe, mayResume, pagePauseBy, planLine, removedDetail, …)
- Repository pages (9: changeOpened, issueURL, laterOf, pullURL, repoPath, tabAgents, …)
- Setup (7: companyAsk, companyView, hostWeb, setupUsageReport, taskLabelDescription, usageAdd, …)
- API and MCP (6: accessCheckFailed, codeHostRoles, permEntry, permTTL, roleScope, writeJSON)
- Usage (5: OrgBudgetReader, budgetPlace, clockText, tierPart, windowAdjective)
- Rules pages (4: answerOf, onlyServerRules, plural, rulesVersion)
- Merge and can_merge (3: CheckName, mergeCacheFor, noApproversSentence)
- Account and sign-in (3: msgNothingLinked, removing, signinData)
- Stuck work and people needed (2: heldRow, heldRowsWith)
- Digest and notifications (1: noteRow)

**Dispatch** needs from:
- Merge and can_merge (28: CheckName, approveLimits, approveRefusedKey, approvedLater, approverKey, approverName, …)
- Launchers and agents (25: ErrNoDatabase, addLauncherRequest, agentsSeenWait, describe, formID, formKind, …)
- Shared pieces (18: Server, agentAccount, catchUpOf, catchUpPull, healthPath, job, …)
- Settings and levels (12: agentCall, formTooLarge, keptIDsOnly, levelEdit, levelTarget, levelUnknownText, …)
- API and MCP (11: accessCheckFailed, askedVia, keyClaims, msgOnlyComputerKey, ownerOf, permTTL, …)
- Checks (9: checkDelay, checkEvery, checkJob, checkKey, checkQueue, checkQueued, …)
- Repository pages (7: checksNotReported, liveData, mostReachedText, pullURL, repoPath, stuckLine, …)
- Decisions and proposals (4: commentFollowUps, followUpSeen, followUpsFromBody, followUpsFromComments)
- Usage (3: reviewsReached, runLimitRead, runLimitUnread)
- Account and sign-in (2: accountAnswer, cmpOr)
- Webhooks (2: capText, deliveries)
- Rules pages (2: countedOnly, principleReport)
- Reports and stats (1: statusIssueFresh)
- Stuck work and people needed (1: personAct)
- not in package (other file/library) (1: SecretShownOnce)

**Setup** needs from:
- Shared pieces (33: Server, SignInStore, defaultWebBase, errModeNeedsConfirm, errRepoIDNow, fieldView, …)
- Launchers and agents (21: ErrNoDatabase, addAgentsData, agentAnyCommand, agentChoice, andList, ciFileView, …)
- Org, projects and people (17: OrgUseReader, companyCallbackPath, companyIdP, companyTimeout, countText, errNoMembersRead, …)
- Settings and levels (13: capitalize, formTooLarge, keptIDsOnly, levelSpot, levelsReadWait, looserKey, …)
- Repository pages (12: changeFailed, changeFile, changeNoWrite, changeOpened, changeStop, fileContent, …)
- Account and sign-in (12: cliStateRe, count, deviceAddrsMax, deviceFor, deviceTriesPerAddr, formRepos, …)
- Checks (7: background, checkJob, checkKey, checkNotTried, checkPostOK, checkPostRefused, …)
- Rules pages (6: agentRulesJump, applyPacks, droppedStatusHref, onlyServerRules, packLines, plural)
- Tasks and suggestions (5: repoFilesLinks, repoFilesTaskView, repoFilesWords, setupField, setupRepoFilesTask)
- Reports and stats (5: noTestsRulesLink, repoAlerts, statusIssueFresh, statusIssueView, teamUsageReader)
- API and MCP (4: accessCheckFailed, ownerOf, writeErr, writeJSON)
- Merge and can_merge (3: CheckName, bypassUnchanged, confirmBypass)
- Dispatch (2: questionsOf, seenOwner)
- Webhooks (1: checkEvent)
- Stuck work and people needed (1: optionalStep)

**Launchers and agents** needs from:
- Settings and levels (35: accessProblem, agentCall, checkedChange, editStop, errStillMoving, formTooLarge, …)
- Shared pieces (27: Server, agentRow, errRepoIDNow, hostName, isHX, modeTurnOn, …)
- API and MCP (23: agentOwnerOK, apiRequest, decode, factPerm, inScope, keyClaims, …)
- Repository pages (20: agentGroup, agentGroupTitle, agentGroupTitles, agentRowCtx, agentRowOf, agentsNeedsWait, …)
- Usage (20: budgetResult, errLauncherGone, errOwnerUnknown, errRunsAsDisputed, errRunsAsUnread, limitDef, …)
- Setup (13: editLink, hostWeb, keyReviewerNoKey, newFileLink, reviewerAccountRow, reviewerNoKeyRow, …)
- Dispatch (13: atLevelOf, baseChangeReads, dispatchDecides, dispatchMaxPulls, keptOldKey, keptOldQuery, …)
- Merge and can_merge (9: errClosed, keyHolder, mergeAnswer, needsReviewers, refusedGitHubUnanswered, reviewersShort, …)
- Org, projects and people (6: peopleAnswer, peopleSpot, roleName, teamPerson, teamState, teamView)
- Rules pages (2: plural, undoKey)
- Reports and stats (1: statusIssueFresh)
- Digest and notifications (1: runsAsNobody)
- Webhooks (1: validOwner)

**Settings and levels** needs from:
- Rules pages (42: agentRulesForm, agentRulesNoneLevel, agentRulesSave, agentRulesStarter, agentRulesView, answerNames, …)
- Shared pieces (41: Server, cellLink, cellText, cells, fileMode, hostName, …)
- Merge and can_merge (22: approverName, asksOpenedBy, choice, keepLines, keepSavedLines, keptHost, …)
- API and MCP (14: accessCheckFailed, apiCaller, inScope, keyClaimsKey, maxAgentName, mcpUser, …)
- Org, projects and people (12: accountGrants, errNoMembersRead, invitePath, noMembersReadError, noMembersReadText, orgRoleNoMembers, …)
- Digest and notifications (12: digestSettings, recentChange, recentChangeText, recentChanges, recentChangesShown, recentChangesStore, …)
- Usage (12: budgetFrom, budgetHiddenText, budgetSpec, levelUsage, limitClaim, limitDefByKey, …)
- Repository pages (11: changeBusy, changeFailed, changeFile, changeNoApp, changeNoWrite, changeStop, …)
- Launchers and agents (9: agentsView, formLimitLooser, formLimitReadable, limitForm, limitFormDefByLevel, limitFormOf, …)
- Decisions and proposals (5: decisionRecordedName, decisionStruckName, orgDecisionsAnswer, orgDecisionsView, orgTabDecisions)
- Setup (4: hostWeb, repoFileLabelOf, reviewersFixHref, rulesPageHere)
- Account and sign-in (2: cmpOr, goTo)
- Webhooks (1: webhookPayload)

**Merge and can_merge** needs from:
- Shared pieces (34: Server, checklistReset, checklistSave, checklistView, docsFacts, freshHeldRec, …)
- Settings and levels (34: adminBypassName, effectiveConfig, formTooLarge, foundBusy, foundLoad, foundLoaded, …)
- Rules pages (32: answerConfirm, answerOf, answerRules, answerTitles, answersView, approvalsKey, …)
- API and MCP (23: apiAgentOwner, factApprovers, factRequire, inScope, keyClaims, limitText, …)
- Usage (10: UsageStore, errLauncherGone, errOwnerUnknown, errRunsAsDisputed, notApproved, runLimitError, …)
- Repository pages (10: liveData, mainRedSeen, pullBlockCounts, pullURL, repoPath, short, …)
- Dispatch (9: builderMayOwn, canMergeReply, commentsMax, fixHeld, mergedByAgent, mergedByMark, …)
- Launchers and agents (7: ErrNoDatabase, callInKey, errPauseLoading, pagePauseBy, pauseWords, runsAsUnread, …)
- Webhooks (7: capText, checkEvent, closingRefs, mergePaths, repoName, webhookPR, …)
- Checks (6: builtFor, checkJob, checkKey, checkQueue, lowerFirst, rateLimited)
- Reports and stats (4: minTime, noTestsCovered, savedAnswer, soloRiskyNext)
- Setup (3: checkRefused, checkRefusedProblem, reviewersFixHref)
- Tasks and suggestions (2: isSourcesAction, taskSourcesView)
- Digest and notifications (1: recentChanges)
- Org, projects and people (1: levelProblem)
- Decisions and proposals (1: issueRefs)

**Repository pages** needs from:
- Shared pieces (44: Server, agentRow, agoMark, cellBar, cellBold, cellLink, …)
- Launchers and agents (28: ErrNoDatabase, agentPauseText, agentStatus, eventPauseUntil, eventPaused, eventResumed, …)
- Reports and stats (28: StatsStore, factsNeeds, factsYes, median, msgStatsFailed, msgStatsNoCheck, …)
- Dispatch (16: NeedsPersonLabel, cleanupStep, issueOf, keptOldKey, keptOldQuery, needsNothing, …)
- Merge and can_merge (15: aRole, accountHolderID, brakeReadFor, markInTrain, mergeAnswer, outsideRulesByOther, …)
- API and MCP (12: apiLimitNeed, inScope, keyArgs, keyClaims, mcpUser, notPlain, …)
- Stuck work and people needed (12: SetupReq, afterChange, heldForAllow, heldForPerson, heldItem, heldRow, …)
- Org, projects and people (9: idleRunsOfAgents, orgBefore, orgSinkName, orgSuggestion, orgTopMax, pillTone, …)
- Digest and notifications (6: awayStartedWords, noteRow, rolesChangeOf, runsAsChange, sinceLastView, startsRole)
- Tasks and suggestions (5: TaskProblems, fillWaitsFor, msgUndone, suggestDid, targetOf)
- not in package (other file/library) (5: Href, Label, Link, Tone, Unavailable)
- Usage (4: budgetBlock, clockText, launcherUsage, withArticle)
- Settings and levels (4: formTooLarge, looserDeliverTimeout, settingsStop, settingsUnknown)
- Rules pages (3: plural, testFilesNeed, waiveRow)
- Decisions and proposals (2: hasOptions, proposalsNeed)
- Checks (2: checkKey, lowerFirst)
- Account and sign-in (1: goTo)
- Setup (1: aboutTokens)

**Shared pieces**: needs 0 from other areas. It is `Server` itself, so it is the last step, not a move.

## Files by area

### Account and sign-in

Non-test files (7): `account.go`, `accountlink.go`, `admin.go`, `adminpage.go`, `clilogin.go`, `device.go`, `password.go`.

Test files (9): `account_signins_test.go`, `account_test.go`, `accountid_test.go`, `accountlink_test.go`, `admin_test.go`, `adminpage_test.go`, `clilogin_test.go`, `device_test.go`, `password_test.go`.

### Webhooks

Non-test files (9): `webhook.go`, `webhook_ci.go`, `webhook_install.go`, `webhook_main.go`, `webhook_record.go`, `webhook_rename.go`, `webhook_seen.go`, `webhook_types.go`, `webhookqueue.go`.

Test files (34): `webhook_accountwrites_test.go`, `webhook_approval_carry_test.go`, `webhook_branch_pushes_test.go`, `webhook_checks_test.go`, `webhook_claims_test.go`, `webhook_clock_test.go`, `webhook_delivery_test.go`, `webhook_due_test.go`, `webhook_ends_test.go`, `webhook_helpers_test.go`, `webhook_install_test.go`, `webhook_issues_test.go`, `webhook_jobs_test.go`, `webhook_kick_test.go`, `webhook_levels_test.go`, `webhook_logs_test.go`, `webhook_main_check_test.go`, `webhook_main_test.go`, `webhook_outside_paths_test.go`, `webhook_owncheck_test.go`, `webhook_owner_test.go`, `webhook_removal_test.go`, `webhook_rename_test.go`, `webhook_repoid_drops_test.go`, `webhook_rerun_test.go`, `webhook_runs_test.go`, `webhook_seen_test.go`, `webhook_setup_test.go`, `webhook_snapshot_test.go`, `webhook_stats_test.go`, `webhook_stoppedpull_test.go`, `webhook_triage_test.go`, `webhook_workflow_test.go`, `webhookqueue_test.go`.

### Checks

Non-test files (11): `check.go`, `check_kept.go`, `check_loop.go`, `check_queue.go`, `check_run.go`, `check_saved.go`, `check_stale.go`, `check_sweep.go`, `checksettle.go`, `mainredupdate.go`, `rerunmain.go`.

Test files (27): `background_callers_test.go`, `check_burst_test.go`, `check_due_test.go`, `check_force_lru_test.go`, `check_kept_test.go`, `check_may_merge_test.go`, `check_merge_test.go`, `check_not_decided_test.go`, `check_notes_test.go`, `check_post_again_test.go`, `check_queue_test.go`, `check_recheck_saved_test.go`, `check_recheck_test.go`, `check_reporter_test.go`, `check_run_test.go`, `check_sweep_lru_test.go`, `check_sweep_pulls_test.go`, `check_sweep_start_test.go`, `check_sweep_test.go`, `check_test.go`, `check_whylink_test.go`, `checklock_test.go`, `checksettle_test.go`, `checkworkers_test.go`, `mainredupdate_test.go`, `postedcheck_saved_test.go`, `rerunmain_test.go`.

### Stuck work and people needed

Non-test files (9): `needsperson.go`, `needsperson_held.go`, `needsperson_live.go`, `needsperson_risky.go`, `stuck_handoff.go`, `stuck_notmine.go`, `stuck_rerun.go`, `stuckbehind.go`, `triageneeds.go`.

Test files (9): `needsperson_rotation_test.go`, `needsperson_test.go`, `stuck_freshbase_test.go`, `stuck_handoff_test.go`, `stuck_notmine_test.go`, `stuck_othersmerge_test.go`, `stuckbehind_test.go`, `stuckunread_test.go`, `triageneeds_test.go`.

### Reports and stats

Non-test files (4): `overview.go`, `stats.go`, `statusissue.go`, `teamreport.go`.

Test files (10): `overview_due_test.go`, `overview_live_test.go`, `overview_saved_test.go`, `overview_test.go`, `stats_test.go`, `statusissue_due_test.go`, `statusissue_lru_test.go`, `statusissue_quarantine_test.go`, `statusissue_test.go`, `teamreport_test.go`.

### Decisions and proposals

Non-test files (7): `decisionanswer.go`, `decisions.go`, `decisionsuggest.go`, `followups.go`, `orgdecisions.go`, `proposals.go`, `proposalsui.go`.

Test files (7): `decisionanswer_test.go`, `decisions_test.go`, `decisionsuggest_test.go`, `followups_test.go`, `orgdecisions_test.go`, `proposals_test.go`, `proposalsui_test.go`.

### Tasks and suggestions

Non-test files (11): `repofilestask.go`, `stuckwaits.go`, `suggestapply.go`, `suggestion_rows.go`, `taskedits.go`, `taskevents.go`, `taskhook.go`, `tasklist.go`, `taskproblems.go`, `tasks.go`, `tasksources.go`.

Test files (13): `partialcard_test.go`, `repofilestask_test.go`, `stuckwaits_test.go`, `suggestapply_test.go`, `suggestionsapply_test.go`, `taskedits_test.go`, `taskevents_test.go`, `taskhook_test.go`, `tasklist_test.go`, `taskproblems_test.go`, `tasks_picker_test.go`, `tasks_test.go`, `tasksources_test.go`.

### Usage

Non-test files (7): `agentsbudget.go`, `agentsbudget_form.go`, `agentsbudget_limits.go`, `agentsbudget_state.go`, `org_usage.go`, `usage.go`, `usageui.go`.

Test files (7): `agentsbudget_test.go`, `contrast_test.go`, `csscolours_test.go`, `notifications_times_test.go`, `org_usage_test.go`, `testkey_test.go`, `usage_test.go`.

### Digest and notifications

Non-test files (11): `alertevent.go`, `alerts.go`, `away.go`, `board.go`, `changed.go`, `changednotice.go`, `digest.go`, `notify.go`, `recentchanges.go`, `sincelast.go`, `triagenotes.go`.

Test files (18): `alertevent_test.go`, `alerts_test.go`, `away_test.go`, `board_test.go`, `changed_test.go`, `changednotice_test.go`, `digest_due_test.go`, `digest_test.go`, `digest_wait_test.go`, `notify_away_test.go`, `notify_due_test.go`, `notify_heldsent_lru_test.go`, `notify_looser_self_test.go`, `notify_test.go`, `recentchanges_test.go`, `sincelast_test.go`, `statsciwords_test.go`, `triagenotes_test.go`.

### Rules pages

Non-test files (15): `principlecheck.go`, `principlecheck_answers.go`, `principlecheck_patterns.go`, `principlewaive.go`, `rules.go`, `rules_agentpulls.go`, `rules_branches.go`, `rules_ci.go`, `rules_ci_setup.go`, `rules_folds.go`, `rulesagents.go`, `rulesparts.go`, `rulesprinciples.go`, `rulesprs.go`, `rulesset.go`.

Test files (23): `principlecheck_test.go`, `principlewaive_test.go`, `rules_agentprs_test.go`, `rules_ci_setup_test.go`, `rules_ci_test.go`, `rules_cold_test.go`, `rules_flight_test.go`, `rules_givenup_test.go`, `rules_keep_test.go`, `rules_levels_test.go`, `rules_queue_test.go`, `rules_risky_test.go`, `rules_saved_test.go`, `rules_setforyou_test.go`, `rules_test.go`, `rules_undo_test.go`, `rulesagents_test.go`, `rulesmore_test.go`, `rulesorder_test.go`, `rulesparts_test.go`, `rulesprinciples_test.go`, `rulesprs_test.go`, `rulesset_test.go`.

### API and MCP

Non-test files (10): `api.go`, `api_access.go`, `api_claims.go`, `api_rules.go`, `api_start.go`, `apilimitwarn.go`, `mcp.go`, `mcp_access.go`, `mcp_status.go`, `orgsapi.go`.

Test files (42): `accesscheck_test.go`, `accessfacts_test.go`, `api_approve_test.go`, `api_brief_test.go`, `api_claims_test.go`, `api_merge_test.go`, `api_news_test.go`, `api_settings_test.go`, `api_start_setup_test.go`, `api_start_test.go`, `api_status_slim_test.go`, `api_test.go`, `api_usage_test.go`, `apianswers_test.go`, `apilimitwarn_test.go`, `mcp_access_test.go`, `mcp_addfiles_test.go`, `mcp_allow_test.go`, `mcp_approve_test.go`, `mcp_canmerge_test.go`, `mcp_consent_test.go`, `mcp_endtoend_test.go`, `mcp_followups_test.go`, `mcp_instructions_test.go`, `mcp_key_test.go`, `mcp_news_test.go`, `mcp_pace_test.go`, `mcp_pause_test.go`, `mcp_place_test.go`, `mcp_refusal_test.go`, `mcp_release_handoff_test.go`, `mcp_removed_test.go`, `mcp_rulesversion_test.go`, `mcp_session_claims_test.go`, `mcp_startcheck_test.go`, `mcp_startinfo_test.go`, `mcp_stops_test.go`, `mcp_tasks_test.go`, `mcp_test.go`, `mcpkey_test.go`, `orgsapi_test.go`, `perms_lru_test.go`.

### Org, projects and people

Non-test files (20): `companysignin.go`, `org.go`, `org_budget.go`, `org_cells.go`, `org_rows.go`, `org_stats.go`, `org_ui.go`, `org_view.go`, `people.go`, `peoplepage.go`, `projects.go`, `projects_delete.go`, `projects_move.go`, `projects_page.go`, `stopusing.go`, `stopusing_orgaccess.go`, `stopusing_orgdelete.go`, `stopusing_steps.go`, `team.go`, `teamparts.go`.

Test files (29): `companysignin_test.go`, `org_alerts_test.go`, `org_budget_test.go`, `org_conflicts_test.go`, `org_delete_owner_test.go`, `org_delete_run_test.go`, `org_delete_test.go`, `org_groups_test.go`, `org_helpers_test.go`, `org_holds_test.go`, `org_limits_test.go`, `org_needs_test.go`, `org_page_test.go`, `org_rules_test.go`, `org_stats_test.go`, `org_ui_test.go`, `orglimits_test.go`, `orgrepos_test.go`, `orgslug_links_test.go`, `people_test.go`, `peoplepage_test.go`, `projects_test.go`, `stop_label_test.go`, `stop_page_test.go`, `stopusing_helpers_test.go`, `team_people_test.go`, `team_test.go`, `team_usage_test.go`, `teamparts_test.go`.

### Dispatch

Non-test files (25): `dispatch.go`, `dispatch_base.go`, `dispatch_ci.go`, `dispatch_fixes.go`, `dispatch_notmine.go`, `dispatch_paths.go`, `dispatch_reviews.go`, `dispatch_roles.go`, `dispatch_sendback.go`, `dispatch_verdicts.go`, `handoff_pending.go`, `handout.go`, `handover.go`, `inflight.go`, `reconcile.go`, `runagain.go`, `tick.go`, `watchdog.go`, `why.go`, `workcopies.go`, `workhub.go`, `workhub_sweep.go`, `workhub_wait.go`, `workhub_workers.go`, `wouldhave.go`.

Test files (56): `betacap_test.go`, `dispatch_abandoned_test.go`, `dispatch_ci_test.go`, `dispatch_claims_test.go`, `dispatch_conflicts_test.go`, `dispatch_fixers_test.go`, `dispatch_followups_test.go`, `dispatch_lru_test.go`, `dispatch_notmine_test.go`, `dispatch_outsiders_test.go`, `dispatch_paths_test.go`, `dispatch_people_test.go`, `dispatch_personfiles_test.go`, `dispatch_plannerseen_test.go`, `dispatch_ready_test.go`, `dispatch_reviews_test.go`, `dispatch_rounds_test.go`, `dispatch_seen_lru_test.go`, `dispatch_stuck_test.go`, `dispatch_test.go`, `dispatch_verdicts_test.go`, `dispatch_waiting_test.go`, `handoff_pending_test.go`, `handout_count_test.go`, `handout_helpers_test.go`, `handout_test.go`, `handout_waiting_test.go`, `handover_level_test.go`, `handover_test.go`, `inflight_test.go`, `reconcile_test.go`, `runagain_test.go`, `startinfo_away_test.go`, `tick_test.go`, `watchdog_test.go`, `why_links_test.go`, `why_test.go`, `why_undo_test.go`, `workcopies_lru_test.go`, `workcopies_test.go`, `workhub_acked_lru_test.go`, `workhub_clash_lru_test.go`, `workhub_codehost_test.go`, `workhub_due_test.go`, `workhub_fair_test.go`, `workhub_held_test.go`, `workhub_load_test.go`, `workhub_lru_test.go`, `workhub_orglimits_test.go`, `workhub_reposlots_test.go`, `workhub_spread_test.go`, `workhub_sweep_test.go`, `workhub_test.go`, `workhub_writes_test.go`, `workslots_test.go`, `wouldhave_test.go`.

### Setup

Non-test files (21): `cioffer.go`, `cistarter.go`, `companysetup.go`, `deploy.go`, `firstrun.go`, `issuetemplates.go`, `newrepo.go`, `repos.go`, `setup.go`, `setup_actions.go`, `setup_atonce.go`, `setup_jsonedit.go`, `setup_mergequeue.go`, `setup_repofiles.go`, `setup_rows.go`, `setup_rules.go`, `setup_suggest.go`, `setup_usage.go`, `setupcode.go`, `setupdone.go`, `setuptrain.go`.

Test files (44): `cioffer_lru_test.go`, `cioffer_test.go`, `cistarter_test.go`, `companysetup_test.go`, `deploy_due_test.go`, `deploy_test.go`, `deployevents_test.go`, `firstrun_label_lru_test.go`, `firstrun_test.go`, `firstrun_watch_test.go`, `issuetemplates_test.go`, `newrepo_lru_test.go`, `newrepo_test.go`, `repos_test.go`, `setup_agents_test.go`, `setup_buttons_test.go`, `setup_events_test.go`, `setup_fixit_bypass_test.go`, `setup_jobs_test.go`, `setup_knownpulls_test.go`, `setup_lru_test.go`, `setup_mergequeue_test.go`, `setup_orgs_test.go`, `setup_outbound_test.go`, `setup_reads_lru_test.go`, `setup_repofiles_test.go`, `setup_repoid_test.go`, `setup_require_test.go`, `setup_reviewers_test.go`, `setup_rules_test.go`, `setup_suggest_test.go`, `setup_test.go`, `setup_usage_seen_test.go`, `setup_usage_test.go`, `setupask_test.go`, `setupcode_test.go`, `setupdone_test.go`, `setupfast_test.go`, `setupflow_test.go`, `setupgroup_test.go`, `setuppace_test.go`, `setuppolish_test.go`, `setuptrain_test.go`, `transferpause_test.go`.

### Launchers and agents

Non-test files (25): `agentplan.go`, `agentplan_unknown.go`, `agents.go`, `agents_launchers.go`, `agents_pause.go`, `agents_started.go`, `agents_teamview.go`, `agents_usage.go`, `agentsadd.go`, `agentsci.go`, `agentslimits.go`, `agentsseen.go`, `callin.go`, `launcheradder.go`, `launchers.go`, `launchers_add.go`, `launchers_budget.go`, `launchers_change.go`, `launchers_remove.go`, `launchers_reviewers.go`, `launchertrial.go`, `pause.go`, `startbuilder.go`, `startevent.go`, `stoprun.go`.

Test files (60): `agentplan_people_test.go`, `agentplan_test.go`, `agentplan_unknown_test.go`, `agents_cloud_test.go`, `agents_counts_test.go`, `agents_ended_test.go`, `agents_groups_test.go`, `agents_hx_test.go`, `agents_key_unread_test.go`, `agents_keys_test.go`, `agents_laststart_test.go`, `agents_launcher_pause_test.go`, `agents_launcher_remove_test.go`, `agents_launcher_row_test.go`, `agents_launcher_status_test.go`, `agents_launchers_test.go`, `agents_listing_test.go`, `agents_lru_test.go`, `agents_page_test.go`, `agents_parts_test.go`, `agents_pause_test.go`, `agents_remove_test.go`, `agents_setupagain_race_test.go`, `agents_slow_test.go`, `agents_started_test.go`, `agents_status_test.go`, `agents_team_test.go`, `agents_test.go`, `agents_tiers_test.go`, `agents_usage_fewest_test.go`, `agents_usage_preset_test.go`, `agents_usage_rows_test.go`, `agentsadd_test.go`, `agentsci_test.go`, `agentslimits_test.go`, `agentsseen_test.go`, `buttons_test.go`, `callin_due_test.go`, `callin_lru_test.go`, `callin_test.go`, `connectionrow_test.go`, `helpers_test.go`, `launcheradder_lru_test.go`, `launcheradder_test.go`, `launcherrow_test.go`, `launchers_add_test.go`, `launchers_agents_test.go`, `launchers_budget_test.go`, `launchers_lru_test.go`, `launchers_manage_test.go`, `launchers_pause_test.go`, `launchers_reviewers_test.go`, `launchers_roles_test.go`, `launchers_test.go`, `launchertrial_test.go`, `pause_test.go`, `runsas_test.go`, `startbuilder_test.go`, `startevent_test.go`, `stoprun_test.go`.

### Settings and levels

Non-test files (31): `customize.go`, `customize_lines.go`, `customize_save.go`, `levelauth.go`, `levelcoverage.go`, `levelhowmuch.go`, `levelpages.go`, `levelpages_agentrules.go`, `levelpages_changed.go`, `levelpages_orgs.go`, `levelpages_pages.go`, `levelpages_rows.go`, `levelpages_save.go`, `levelrepeated.go`, `levels.go`, `levels_changes.go`, `levels_locks.go`, `levelui.go`, `references.go`, `references_push.go`, `settings.go`, `settings_form.go`, `settings_found.go`, `settings_handout.go`, `settings_instructions.go`, `settings_levelread.go`, `settings_levelsave.go`, `settings_pending.go`, `settings_rules.go`, `settingsaved.go`, `settingschange.go`.

Test files (50): `customize_number_test.go`, `customize_test.go`, `levelauth_test.go`, `levelcoverage_test.go`, `levelhowmuch_access_test.go`, `levelhowmuch_test.go`, `levelpages_audit_test.go`, `levelpages_neworg_test.go`, `levelpages_org_test.go`, `levelpages_orgaccounts_test.go`, `levelpages_project_test.go`, `levelpages_refs_test.go`, `levelpages_rules_test.go`, `levelpages_test.go`, `levelpages_train_test.go`, `levelrepeated_test.go`, `levels_looser_test.go`, `levels_test.go`, `levelsreadwait_test.go`, `levelsstarts_test.go`, `levelui_test.go`, `references_principles_test.go`, `references_push_test.go`, `references_test.go`, `settings_docs_test.go`, `settings_foryou_test.go`, `settings_found_test.go`, `settings_kept_test.go`, `settings_labels_test.go`, `settings_levels_lru_test.go`, `settings_levels_test.go`, `settings_pending_test.go`, `settings_reset_principles_test.go`, `settings_rules_defaults_test.go`, `settings_rules_held_test.go`, `settings_rules_ideas_test.go`, `settings_rules_improver_test.go`, `settings_rules_planner_test.go`, `settings_rules_qa_test.go`, `settings_rules_save_test.go`, `settings_rules_test.go`, `settings_rulespage_test.go`, `settings_save_test.go`, `settings_test.go`, `settings_train_levels_test.go`, `settings_train_rules_test.go`, `settings_trusted_levels_test.go`, `settings_view_test.go`, `settingsaved_test.go`, `settingschange_test.go`.

### Merge and can_merge

Non-test files (36): `approvalcarry.go`, `approve.go`, `approve_binding.go`, `approve_builders.go`, `approve_claims.go`, `approve_limits.go`, `approve_refusals.go`, `approve_roles.go`, `approve_verdict.go`, `approvers.go`, `autorevert.go`, `changemerge.go`, `merge.go`, `merge_agentchecks.go`, `merge_bypass_stuck.go`, `merge_flight.go`, `merge_reads.go`, `merge_rulesform.go`, `merge_sentences.go`, `merge_verdicts.go`, `mergeaudit.go`, `mergebrake.go`, `mergeby.go`, `mergedfiles.go`, `mergedpulls.go`, `mergequeue.go`, `mergetrain.go`, `mergetrain_ended.go`, `mergetrain_files.go`, `mergetrain_fixstart.go`, `mergetrain_pace.go`, `mergetrain_split.go`, `mergetrain_stopped.go`, `mergetrain_view.go`, `undomerge.go`, `updatebranch.go`.

Test files (79): `agentrules_test.go`, `approvalcarry_test.go`, `approve_binding_test.go`, `approve_caps_test.go`, `approve_claimhistory_test.go`, `approve_connector_test.go`, `approve_keyclaims_test.go`, `approve_keys_test.go`, `approve_multirole_test.go`, `approve_otherperson_test.go`, `approve_person_test.go`, `approve_refusals_test.go`, `approve_reviewerkey_test.go`, `approve_roles_lru_test.go`, `approve_starts_test.go`, `approve_test.go`, `approve_textlinks_test.go`, `approve_tokens_test.go`, `approvekeys_test.go`, `approvers_test.go`, `autorevert_lru_test.go`, `autorevert_test.go`, `changemerge_test.go`, `merge_agentchecks_test.go`, `merge_approve_lines_test.go`, `merge_asked_lru_test.go`, `merge_base_test.go`, `merge_bypass_stuck_test.go`, `merge_bypass_test.go`, `merge_cache_test.go`, `merge_canmerge_risky_test.go`, `merge_canmerge_test.go`, `merge_check_test.go`, `merge_facts_test.go`, `merge_host_test.go`, `merge_levels_test.go`, `merge_misc_test.go`, `merge_needsnotests_test.go`, `merge_needsperson_test.go`, `merge_notask_test.go`, `merge_parallel_test.go`, `merge_phase_test.go`, `merge_phases_lru_test.go`, `merge_question_test.go`, `merge_reads_dropped_test.go`, `merge_resume_today_test.go`, `merge_reviews_test.go`, `merge_rules_page_test.go`, `merge_rules_save_test.go`, `merge_rules_test.go`, `merge_safety_test.go`, `merge_setup_test.go`, `merge_stops_test.go`, `merge_task_paths_test.go`, `merge_test.go`, `mergeaudit_test.go`, `mergebrake_helpers_test.go`, `mergebrake_lines_test.go`, `mergebrake_lru_test.go`, `mergebrake_main_test.go`, `mergebrake_rate_test.go`, `mergebrake_recheck_test.go`, `mergebrake_stop_test.go`, `mergeby_test.go`, `mergeby_unclaimed_test.go`, `mergedfiles_test.go`, `mergedpulls_test.go`, `mergequeue_test.go`, `mergetrain_ended_test.go`, `mergetrain_files_test.go`, `mergetrain_fixstart_test.go`, `mergetrain_split_test.go`, `mergetrain_test.go`, `mergetrain_view_test.go`, `needsnotests_act_test.go`, `undomerge_test.go`, `updatebranch_lru_test.go`, `updatebranch_test.go`, `usagelink_test.go`.

### Repository pages

Non-test files (13): `pathsuggest.go`, `repo.go`, `repo_eventtext.go`, `repo_orgrepos.go`, `repo_removed.go`, `repochange.go`, `report.go`, `report_activity.go`, `report_stats.go`, `report_usage.go`, `riskycount.go`, `securityfindings.go`, `securitypage.go`.

Test files (41): `activity_test.go`, `live_apply_more_test.go`, `pathsuggest_test.go`, `removedtab_test.go`, `repo_checks_missing_test.go`, `repo_events_test.go`, `repo_eventtext_test.go`, `repo_grouped_test.go`, `repo_live_test.go`, `repo_orgrepos_test.go`, `repo_overview_test.go`, `repo_personpulls_test.go`, `repo_pullblocks_test.go`, `repo_red_lru_test.go`, `repo_running_test.go`, `repo_stuck_rerun_test.go`, `repo_stuck_test.go`, `repo_test.go`, `repochange_test.go`, `repofilestask_auto_test.go`, `repohead_test.go`, `repoid_test.go`, `repolive_test.go`, `report_agents_test.go`, `report_changes_test.go`, `report_firstmerge_test.go`, `report_githubcalls_test.go`, `report_layout_test.go`, `report_main_test.go`, `report_numbers_test.go`, `report_quarantine_test.go`, `report_refresh_test.go`, `report_test.go`, `report_usage_test.go`, `report_view_test.go`, `report_weekly_test.go`, `repos_visit_test.go`, `riskycount_test.go`, `securityfindings_test.go`, `securitypage_test.go`, `today_test.go`.

### Shared pieces

Non-test files (40): `bellviewer.go`, `canonicalhost.go`, `ciLogin.go`, `components.go`, `docs.go`, `editblocked.go`, `errcount.go`, `export.go`, `features.go`, `freshbase.go`, `health.go`, `homesnap.go`, `hoststate.go`, `howitworks.go`, `hx.go`, `install.go`, `integrations.go`, `layout.go`, `leader.go`, `legal.go`, `loaded.go`, `maker.go`, `mode.go`, `pagesnap.go`, `pagewait.go`, `pickers.go`, `pprof.go`, `prchecklist_view.go`, `ratelimit.go`, `reportsnap.go`, `rulessnap.go`, `server.go`, `serverjobs.go`, `serverkeys.go`, `sitefiles.go`, `slicewait.go`, `staticfiles.go`, `stepper.go`, `support.go`, `teamsnap.go`.

Test files (88): `a11y_pages_test.go`, `agentdetect_test.go`, `background_test.go`, `bellviewer_test.go`, `byperson_test.go`, `canonicalhost_test.go`, `ciLogin_test.go`, `components_pages_test.go`, `components_test.go`, `connect_test.go`, `copies_test.go`, `csp_eval_test.go`, `docs_reference_test.go`, `docs_test.go`, `editblocked_test.go`, `errcount_test.go`, `export_test.go`, `features_test.go`, `fresh_test.go`, `freshbase_prdirs_test.go`, `freshbase_restart_test.go`, `freshbase_test.go`, `health_test.go`, `homesnap_test.go`, `hoststate_health_test.go`, `hoststate_test.go`, `howitworks_test.go`, `hx_test.go`, `install_test.go`, `instructions_test.go`, `integrations_test.go`, `integrations_use_test.go`, `keycancel_event_test.go`, `keymaker_test.go`, `layout_test.go`, `leader_test.go`, `legal_test.go`, `limitbanner_test.go`, `listedkey_test.go`, `live_apply_test.go`, `loaded_test.go`, `localtimes_test.go`, `maker_test.go`, `mode_followups_test.go`, `mode_test.go`, `needsnotests_picker_test.go`, `newkeys_seal_test.go`, `notfound_test.go`, `notifications_fold_test.go`, `pageframe_cold_test.go`, `pagesnap_test.go`, `pagewait_test.go`, `pickers_lru_test.go`, `pickers_test.go`, `pprof_test.go`, `prchecklist_view_test.go`, `prtasks_test.go`, `queuepill_test.go`, `ratelimit_test.go`, `removed_test.go`, `replay_cap_test.go`, `replayfiles_test.go`, `replaylists_test.go`, `reportsnap_test.go`, `routes_test.go`, `rulessnap_test.go`, `sameorigin_test.go`, `sendback_saved_test.go`, `sendback_test.go`, `server_test.go`, `signin_test.go`, `signins_shared_test.go`, `sitefiles_clock_test.go`, `slicewait_test.go`, `stalls_test.go`, `startsusedup_test.go`, `staticfiles_test.go`, `stop_removal_test.go`, `stop_using_test.go`, `styles_test.go`, `support_test.go`, `teamsnap_test.go`, `templates_hx_test.go`, `tokens_test.go`, `webtest_test.go`, `work_test.go`, `workerhomes_test.go`, `workerkey_test.go`.

## Order of the moves

Each move takes the area's files out of `Server` and gives the area one small parameter type (an interface, or a struct of functions) with the names in its list above, instead of `*Server`. The first steps are the areas that need the least from others. Three of them (Account, Webhooks, Checks) touch more lines than one pull request should, so each is split in two first; the split follows the file names.

| Step | Area | Files / lines | Tests (CI time saved) | Names from other areas | Lines touching `Server` | Plan |
|---|---|---:|---:|---:|---:|---|
| 1 | Account and sign-in | 7 / 4120 | 115 in 9 files | 11 | 588 | Split: sign-in files first, then account and admin pages |
| 2 | Webhooks | 9 / 4701 | 139 in 34 files | 17 | 508 | Split: webhook intake, then webhook records and checks |
| 3 | Checks | 11 / 4441 | 136 in 27 files | 32 | 557 | Split: check queue and check runs, then merge-facing checks |
| 4 | Stuck work and people needed | 9 / 2260 | 53 in 9 files | 36 | 247 | One task. Fits about 300 lines |
| 5 | Reports and stats | 4 / 4031 | 98 in 10 files | 40 | 301 | One task. Fits about 300 lines |
| 6 | Decisions and proposals | 7 / 3160 | 56 in 7 files | 44 | 352 | One task. About 350 lines |
| 7 | Tasks and suggestions | 11 / 3717 | 84 in 13 files | 48 | 345 | One task. About 350 lines |
| 8 | Usage | 7 / 3799 | 68 in 7 files | 68 | 285 | One task |

The rest follow in the order of the table in "Areas" (Usage, Digest and notifications, Rules pages, API and MCP, Org, projects and people, Dispatch, Setup, Launchers and agents, Settings and levels, Merge and can_merge, Repository pages). Shared pieces is last: `Server` becomes wiring that builds each area's parameters. Later areas need more from `Server` and from each other, which is why they come later.

## Check

Every non-test `.go` file in `internal/web` is listed once above. Count: 312 files, `Shared pieces` 40, the other 18 areas 272 (40 + 272 = 312), and no file is in two areas. Each file is given the first area whose name rule it matches; the method stops if a file matches none.


## How an area moves

The admin page (`internal/web/admin`, #6369) was the first area moved, so it sets the pattern. Every later move does the same:

1. **One package per area**, in `internal/web/<area>/`. It never imports `internal/web`; `go list -deps -test ./internal/web/<area>` must not list it. It may import the shared packages (`internal/web/ui`, `internal/web/pagewait`, `internal/web/snap`) and the non-web packages (`store`, `orglimits`, …).
2. **No `*Server`.** The package declares a `Deps` struct with only what it uses: functions (`IsAdmin`, `Login`, `Now`, …) and small interfaces it defines itself (`ListStore`, `DeleteStore`, …), so a store that has more methods still fits. A store is a `func() Store` asked on each request and returning a true `nil` when there is none, so a setting changed after start is seen. A function is wrapped (`func() T { return s.x() }`) rather than a method value taken early.
3. **One `Register(mux, deps)`.** `server.go` calls one small `s.register<Area>(mux)` in place of the area's route lines; the wiring (the `Deps` built from the `Server`) lives in the area's old file in `internal/web` (for admin: `adminpage.go`), which stays as the one place that knows both sides. Protection (`s.ui`, `s.accountUI`, …) is passed in as `Wrap`.
4. **The template stays embedded by `server.go`.** The package builds a view and calls `Deps.Render(w, r, view)`; the server's function puts it into `pageData` and renders it. The view type is exported from the package (`admin.View`) and `pageData` holds it. Helpers the whole server also needs (`isHX`, `serverAdmin`) stay in `internal/web` and are passed in, never copied.
5. **Names other code in `internal/web` needs are exported from the package** (`admin.Removing`), and an exported type that other packages already use gets an alias in `internal/web` (`type OrgListStore = admin.ListStore`), so `cmd/` doesn't change.
6. **Tests move with the package** and run against fakes of `Deps`, with a fake `Render` that records the view: `go test ./internal/web/<area>/` builds without `internal/web`. A test that needs the whole server (the page's HTML from the embedded template, the header link, sign-in, origin checks) stays in `internal/web` and is listed in the pull request.
7. **No behaviour change**: same routes, same access checks, same text. The existing tests that stay must still pass unchanged.
