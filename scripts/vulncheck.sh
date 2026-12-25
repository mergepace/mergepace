#!/usr/bin/env bash
# Fails on a known vulnerability the code can reach (#28): govulncheck, which
# follows the calls, over every package and the Go version in use.
#
# Three things don't fail it, so that a report published elsewhere never stops
# work nobody here can do anything about:
#   - one with no fixed version yet: it is a warning;
#   - with VULNCHECK_BASE set (pull requests), one the base has too: it is a
#     warning there, and main's own run makes it a task;
#   - with VULNCHECK_FOUND set (main): each is a warning and one line in that
#     file, "<ID> <module> <version> <fixed version>", for
#     scripts/vulntask.sh, so main stays green while an agent fixes it.
# A scan that can't be made or read fails.
#
# Usage: scripts/vulncheck.sh
#        VULNCHECK_BASE=<ref> scripts/vulncheck.sh
#        VULNCHECK_FOUND=<file> scripts/vulncheck.sh
#
# The scan is of the Go version that runs it. A newer one than go.mod names
# can say "none" when there are some.
set -euo pipefail

GOVULNCHECK_VERSION=v1.11.0
cd "$(git rev-parse --show-toplevel)"

tmp=$(mktemp -d)
trap 'git worktree remove --force "$tmp/base" >/dev/null 2>&1 || true; rm -rf "$tmp"' EXIT

# scan DIR: one line for each vulnerability its code reaches:
# "<ID> <module> <version> <fixed version, or none>".
scan() {
	(
		cd "$1"
		# VULNCHECK_CMD is for scripts/vulncheck_test.sh only.
		if [ -n "${VULNCHECK_CMD:-}" ]; then
			"$VULNCHECK_CMD"
		else
			go run "golang.org/x/vuln/cmd/govulncheck@$GOVULNCHECK_VERSION" -format json ./...
		fi
	) >"$tmp/scan.json"
	# A finding whose first frame names a function is one the code calls. No
	# config message means this isn't a scan's output.
	jq -e -s 'any(.[]; .config)' "$tmp/scan.json" >/dev/null || { echo "govulncheck gave no result." >&2; return 1; }
	jq -r 'select(.finding.trace[0].function) | .finding
		| "\(.osv) \(.trace[0].module) \(.trace[0].version // "?") \(.fixed_version // "none")"' "$tmp/scan.json" | sort -u
}

[ -z "${VULNCHECK_FOUND:-}" ] || : >"$VULNCHECK_FOUND"
scan . >"$tmp/found"
if [ ! -s "$tmp/found" ]; then
	echo "No known vulnerability that the code reaches."
	exit 0
fi

: >"$tmp/known"
if [ -n "${VULNCHECK_BASE:-}" ]; then
	git worktree add -q --detach "$tmp/base" "$VULNCHECK_BASE"
	scan "$tmp/base" | cut -d' ' -f1 >"$tmp/known"
fi

failed=0
while read -r id module version fixed; do
	what="$id in $module $version (https://pkg.go.dev/vuln/$id)"
	if grep -qxF "$id" "$tmp/known"; then
		echo "::warning::$what is on the base branch too, so it doesn't hold this pull request."
	elif [ "$fixed" = none ]; then
		echo "::warning::$what has no fixed version yet."
	elif [ -n "${VULNCHECK_FOUND:-}" ]; then
		echo "::warning::$what: the code reaches it. Update to $fixed or later."
		echo "$id $module $version $fixed" >>"$VULNCHECK_FOUND"
	else
		echo "::error::$what: the code reaches it. Update to $fixed or later."
		failed=1
	fi
done <"$tmp/found"
exit $failed
