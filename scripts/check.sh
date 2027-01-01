#!/usr/bin/env bash
# The quick checks of the whole repository, the ones pull requests fail most
# (24 Dec 2026: 33 of 36 failed jobs): format, vet, unused code, copied code
# and the tests that hold the house rules (sizes, clocks, vendor names, what
# must be connected). Run it before every push; CI runs the same and more.
#
# It runs every check and lists the failed ones at the end. It needs no
# database.
#
# Usage: scripts/check.sh
#        DUPCHECK_BASE=<ref> scripts/check.sh   (compares with origin/main)
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 1

failed=()
step() {
	local name=$1
	shift
	echo "== $name"
	"$@" || failed+=("$name")
}

format() {
	local out
	out=$("$(go env GOROOT)/bin/gofmt" -l .) || return 1
	[ -z "$out" ] || { echo "Not formatted:"; echo "$out"; return 1; }
}

# The tests that hold a rule for the whole repository, by package.
rules() {
	go test ./internal/archcheck ./internal/clockcheck ./internal/testclockcheck || return 1
	go test ./internal/codehost -run '^TestNoVendorNameOutsideAdapters$' || return 1
	go test ./internal/web -run '^(TestUsageReadersListsEveryReader|TestComponentsUseScales)$' || return 1
	go test ./cmd/mergepace -run '^TestLauncherDBHasEveryStorePartWebLooksFor$'
}

# Added lines the merge rule "No secrets in the code" would block (a made-up
# value in a test counts): same pattern, compared with the same base.
secrets() {
	go run ./internal/agentrules/secretscan "${DUPCHECK_BASE:-origin/main}"
}

step "format" format
step "vet" go vet ./...
step "house rules" rules
step "secret-looking text" secrets
step "copied code" scripts/dupcheck.sh
step "unused code" scripts/staticcheck.sh

if [ "${#failed[@]}" -gt 0 ]; then
	printf 'Failed: %s\n' "${failed[@]}"
	exit 1
fi
echo "All quick checks pass."
