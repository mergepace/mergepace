#!/usr/bin/env bash
# Tests scripts/vulntask.sh (#28) with a stand-in for gh, which answers from
# files and writes down each call that changes something.
#
# Usage: scripts/vulntask_test.sh
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/vulntask.sh"
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cd "$dir"
mkdir bin
cat >bin/gh <<'EOF'
#!/usr/bin/env bash
if [ -e down ]; then echo '{"message":"Server Error"}'; exit 1; fi
if [ -e once ]; then rm once; echo '{"message":"Server Error"}'; exit 1; fi
case "$*" in
*"-X POST"*) echo comment >>calls; printf '%s' "$*" >posted ;;
*"state=open"*) echo open >>calls ;;
*"state=closed"*) echo close >>calls ;;
*"/comments?per_page=100&page=$(cat page) "*) cat last ;;
*/comments*) echo "an older comment" ;;
*/commits/*) cat tip ;;
*ceil*) cat page ;;
*) cat state ;;
esac
EOF
chmod +x bin/gh
export PATH="$dir/bin:$PATH" REPO=acme/app ISSUE=7 SHA=abc1234def BRANCH=main RETRY_SECONDS=0

# expect NAME EXIT "CALLS": runs it on the files as they are.
expect() {
	local got=0 calls
	rm -f calls posted
	"$script" found >out 2>&1 || got=$?
	calls=$( [ ! -e calls ] || paste -sd' ' calls)
	if [ "$got" != "$2" ] || [ "$calls" != "$3" ]; then
		echo "FAIL: $1: exit $got, want $2; did \"$calls\", want \"$3\""
		cat out
		exit 1
	fi
	echo "ok: $1"
}

echo "$SHA" >tip
echo closed >state
echo 1 >page
: >last
echo "GO-2026-1 stdlib v1.27.4 v1.27.5" >found
expect "found: says it, and opens the task" 0 "comment open"
grep -qF "GO-2026-1 stdlib v1.27.4 v1.27.5" posted

echo open >state
cat >last <<'EOF'
Found on `0000000` (ID, module, version, first fixed version):

```
GO-2026-1 stdlib v1.27.4 v1.27.5
```
EOF
expect "the same list again: nothing" 0 ""
echo "GO-2026-2 example.com/m v1.0.0 v1.0.1" >>found
expect "one more: says it" 0 "comment"
echo "GO-2026-1 stdlib v1.27.4 v1.27.5" >found
echo 3 >page
expect "the same list on the third page of comments: nothing" 0 ""
echo 1 >page
echo "GO-2026-3 example.com/m ? v1.0.1" >>found
expect "a version that isn't known: says it" 0 "comment"
grep -qF "GO-2026-3 example.com/m ? v1.0.1" posted
echo "GO-2026-4 no" >>found
expect "a line that can't be read beside others: says the rest" 0 "comment"
grep -qF "::warning::1 lines" out

echo other >tip
expect "main moved on: nothing" 0 ""
echo "$SHA" >tip
echo closed >state
echo 'GO-2026-1 stdlib v1 v2 `@everyone`' >found
expect "a line of another shape: fails" 1 ""

echo "GO-2026-1 stdlib v1.27.4 v1.27.5" >found
touch once
expect "one call that fails is made again" 0 "comment open"
touch down
expect "found, and the task can't be opened: fails" 1 ""
: >found
expect "nothing found, and no answer: passes" 0 ""
rm down
echo open >state
expect "nothing left: closes it" 0 "close"
echo closed >state
expect "nothing found, task closed: nothing" 0 ""
echo open >state
echo other >tip
expect "nothing found on an older commit: nothing" 0 ""
echo "All pass."
