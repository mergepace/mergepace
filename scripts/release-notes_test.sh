#!/usr/bin/env bash
# Tests scripts/release-notes.sh (#47) on a throwaway git repository, with a
# stand-in for gh: it reads nothing from GitHub.
#
# Usage: scripts/release-notes_test.sh
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/release-notes.sh"
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
mkdir "$dir/bin" "$dir/repo"
cat > "$dir/bin/gh" <<'GH'
#!/usr/bin/env bash
echo "$*" >> "$GH_LOG"
for i in $(seq "${PULLS:-2}"); do echo "* change number $i"; done
GH
chmod +x "$dir/bin/gh"
export PATH="$dir/bin:$PATH" GH_LOG="$dir/gh.log" REPO=acme/app IMAGE=registry.example/acme/app
cd "$dir/repo"
git init -q -b main
git config user.email test@example.com
git config user.name test
git config commit.gpgsign false
git config tag.gpgsign false
m=internal/store/migrations
mkdir -p "$m"

fails=0
# has WHAT TEXT / lacks WHAT TEXT: whether $out holds TEXT.
has() { grep -qF -- "$2" <<<"$out" || { echo "FAIL: $1: no \"$2\" in:"; echo "$out"; fails=$((fails + 1)); }; }
lacks() { ! grep -qF -- "$2" <<<"$out" || { echo "FAIL: $1: \"$2\" in:"; echo "$out"; fails=$((fails + 1)); }; }
# release TAG FILE SQL: commits a migration and tags it.
release() {
	printf '%s\n' "$3" > "$m/$2"
	git add -A
	git commit -qm "$2"
	git tag -a "$1" -m "$1"
	out=$("$script" "$1")
}

: > "$GH_LOG"
release v0.1.0 0001_a.sql 'CREATE TABLE a (id int);'
has first "This is the first release."
has first "registry.example/acme/app:v0.1.0"
lacks first "Upgrade notes"
[ ! -s "$GH_LOG" ] || { echo "FAIL: the first release asked GitHub for a list"; fails=$((fails + 1)); }

release v0.2.0 0002_b.sql $'-- UPDATE a SET id = 1; only a comment\nALTER TABLE a ADD COLUMN b text NOT NULL DEFAULT \'\';\nCREATE INDEX a_b ON a (b);'
lacks "adds only" "Upgrade notes"
has "adds only" "* change number 2"
grep -q 'previous_tag_name=v0.1.0' "$GH_LOG" || { echo "FAIL: the list doesn't start at v0.1.0"; fails=$((fails + 1)); }

n=3
while IFS= read -r sql; do
	release "v0.$n.0" "000${n}_c.sql" "$sql"
	has "$sql" "**Upgrade notes:**"
	has "$sql" "000${n}_c"
	lacks "$sql" "0002_b"
	n=$((n + 1))
done <<'SQL'
UPDATE a SET b = 'x' WHERE id = 1;
update a as t set b = 'x';
DELETE FROM a;
INSERT INTO a (id) SELECT 1;
ALTER TABLE a DROP COLUMN b;
ALTER TABLE a RENAME TO c;
ALTER TABLE a ALTER COLUMN id TYPE bigint;
SQL

# v0.10.0 comes after v0.9.0, not after v0.1.0; other tags don't count.
git tag -a nightly -m nightly
git commit -qm more --allow-empty
git tag -a v0.10.0 -m v0.10.0
: > "$GH_LOG"
out=$("$script" v0.10.0)
grep -q 'previous_tag_name=v0.9.0' "$GH_LOG" || { echo "FAIL: v0.10.0 doesn't follow v0.9.0: $(cat "$GH_LOG")"; fails=$((fails + 1)); }

out=$(PULLS=50 MAX_NOTES=200 "$script" v0.10.0)
has "long list" "The list is cut here. All changes: https://github.com/acme/app/compare/v0.9.0...v0.10.0"
lacks "long list" "change number 50"

[ "$fails" = 0 ] || { echo "release-notes_test: $fails failed"; exit 1; }
echo "release-notes_test: all passed"
