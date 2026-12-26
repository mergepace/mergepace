#!/usr/bin/env bash
# Opens the standing task for known vulnerabilities on main (#28) when there
# are some, and closes it when there are none. The task's text is a person's
# and never changes, so agents may take it (docs/design/trust); what was
# found goes in a comment, as data. Labels aren't touched.
#
# A run for a commit that is no longer main's newest changes nothing: a later
# run says what is true now. It fails when something was found and the task
# can't be opened, so a vulnerability is never only a warning in a log.
#
# Usage: scripts/vulntask.sh <found file>   (scripts/vulncheck.sh writes it)
#   with GH_TOKEN, REPO (owner/name), ISSUE, SHA and BRANCH set.
set -euo pipefail

issue="repos/$REPO/issues/$ISSUE"
# Only lines of the shape vulncheck.sh writes ("?" is a version it wasn't
# told), at most 50.
shape='^GO-[0-9]+-[0-9]+ [A-Za-z0-9./_~+-]+ (\?|[A-Za-z0-9./_~+-]+) [A-Za-z0-9./_~+-]+$'
found=$(grep -E "$shape" "$1" | head -50 || true)
if [ -s "$1" ] && [ -z "$found" ]; then
	echo "::error::The list of what was found can't be read."
	exit 1
fi
left=$(grep -cvE "$shape" "$1" || true)
[ "$left" = 0 ] || echo "::warning::$left lines of what was found can't be read, so the task leaves them out."

try() { # gh's calls, three times: an outage shouldn't lose the task
	local n out
	for n in 1 2 3; do
		# A failed call prints its error as an answer: that isn't passed on.
		if out=$(gh api "$@"); then
			printf '%s\n' "$out"
			return 0
		fi
		[ "$n" = 3 ] || sleep "${RETRY_SECONDS:-10}"
	done
	return 1
}

if [ -z "$found" ]; then
	state=$(try "$issue" --jq .state) && tip=$(try "repos/$REPO/commits/$BRANCH" --jq .sha) || {
		echo "::warning::Nothing was found, but #$ISSUE couldn't be read."
		exit 0
	}
	if [ "$state" = open ] && [ "$tip" = "$SHA" ]; then
		try -X PATCH "$issue" -f state=closed -f state_reason=completed --silent ||
			echo "::warning::Nothing is left, but #$ISSUE couldn't be closed."
	fi
	exit 0
fi

tip=$(try "repos/$REPO/commits/$BRANCH" --jq .sha)
if [ "$tip" != "$SHA" ]; then
	echo "$BRANCH has moved on: its next run says what is left."
	exit 0
fi
body="Found on \`${SHA:0:7}\` (ID, module, version, first fixed version):

\`\`\`
$found
\`\`\`"
state=$(try "$issue" --jq .state)
# The newest comment is at the end of the last page.
page=$(try "$issue" --jq '[(.comments / 100 | ceil), 1] | max')
last=$(try "$issue/comments?per_page=100&page=$page" --jq 'last | .body // ""')
# Said once: a run for each merge would repeat the same list.
if [ "$state" != open ] || [ "${last#*$'\n'}" != "${body#*$'\n'}" ]; then
	try -X POST "$issue/comments" -f body="$body" --silent
fi
[ "$state" = open ] || try -X PATCH "$issue" -f state=open --silent
echo "#$ISSUE is open with what was found."
