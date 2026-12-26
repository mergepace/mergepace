#!/usr/bin/env bash
# Tests scripts/vulncheck.sh (#28) with a stand-in for govulncheck, which
# prints what the file "scan" in the folder it runs in says.
#
#   - nothing found, or only in code nobody calls: passes;
#   - a reachable one with a fix: fails, and names the version to take;
#   - a reachable one with no fix, or that the base has too: warns;
#   - a new one beside a known one: fails;
#   - on main (VULNCHECK_FOUND): warns, and lists those with a fix;
#   - no result, or a scan that breaks: fails.
#
# Usage: scripts/vulncheck_test.sh   (needs git and jq)
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/vulncheck.sh"
repo=$(mktemp -d)
trap 'rm -rf "$repo"' EXIT
cd "$repo"

git init -q -b main
git config user.email test@example.com
git config user.name test
git config commit.gpgsign false

cat >fake <<'EOF'
#!/usr/bin/env bash
[ "$(cat scan)" != broken ] || exit 1
cat scan
EOF
chmod +x fake
export VULNCHECK_CMD="$repo/fake"

config='{"config":{"scanner_name":"govulncheck"}}'
# found ID FIXED: a finding the code reaches; FIXED may be empty.
found() {
	local fixed=""
	[ -z "$2" ] || fixed="\"fixed_version\":\"$2\","
	echo "{\"finding\":{\"osv\":\"$1\",$fixed\"trace\":[{\"module\":\"example.com/m\",\"version\":\"v1.0.0\",\"package\":\"p\",\"function\":\"F\"}]}}"
}

# expect NAME WANT TEXT [BASE]: runs the script on the folder as it is.
expect() {
	local name=$1 want=$2 text=$3 got=0 out
	out=$(VULNCHECK_BASE="${4:-}" "$script" 2>&1) || got=$?
	[ "$got" -eq 0 ] || got=1
	if [ "$got" != "$want" ] || ! grep -qF -- "$text" <<<"$out"; then
		echo "FAIL: $name: exit $got, want $want and \"$text\":"
		echo "$out"
		exit 1
	fi
	echo "ok: $name"
}

echo "$config" >scan
git add -A
git commit -qm clean
expect "nothing found" 0 "No known vulnerability"

{ echo "$config"; echo '{"finding":{"osv":"GO-1","fixed_version":"v1.0.1","trace":[{"module":"example.com/m","version":"v1.0.0"}]}}'; } >scan
expect "only in code nobody calls" 0 "No known vulnerability"

{ echo "$config"; found GO-1 v1.0.1; } >scan
expect "reachable, with a fix" 1 "Update to v1.0.1 or later"
expect "new to the base" 1 "::error::GO-1" HEAD

{ echo "$config"; found GO-2 ""; } >scan
expect "reachable, no fix yet" 0 "::warning::GO-2 in example.com/m v1.0.0"

{ echo "$config"; found GO-1 v1.0.1; } >scan
git commit -qam "known on the base"
expect "on the base too" 0 "::warning::GO-1" HEAD
expect "main's own run" 1 "::error::GO-1"

{ echo "$config"; found GO-1 v1.0.1; found GO-3 v2.0.0; } >scan
expect "a new one beside a known one" 1 "::error::GO-3" HEAD

export VULNCHECK_FOUND="$repo/found"
echo old >found
{ echo "$config"; found GO-1 v1.0.1; found GO-2 ""; } >scan
expect "on main, one with a fix" 0 "::warning::GO-1"
[ "$(cat found)" = "GO-1 example.com/m v1.0.0 v1.0.1" ] || { echo "FAIL: the list for the task: $(cat found)"; exit 1; }
echo "$config" >scan
expect "on main, nothing found" 0 "No known vulnerability"
[ ! -s found ] || { echo "FAIL: the list isn't empty: $(cat found)"; exit 1; }
echo broken >scan
expect "on main, a scan that breaks" 1 ""
unset VULNCHECK_FOUND

: >scan
expect "no result" 1 "gave no result"
echo broken >scan
expect "a scan that breaks" 1 ""
echo "All pass."
