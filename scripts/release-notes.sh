#!/usr/bin/env bash
# Prints a release's notes (#47; .github/workflows/release.yml): how to get
# it, an "Upgrade notes" line when its database migrations change saved data,
# and the pull requests merged since the previous release.
#
# Usage: REPO=owner/name IMAGE=registry/name scripts/release-notes.sh <tag>
# Needs git (with the tags fetched) and, when there is a previous release, gh.
set -euo pipefail

tag=${1:?usage: scripts/release-notes.sh <tag>}
: "${REPO:?set REPO to owner/name}" "${IMAGE:?set IMAGE to the image name, without a tag}"
# GitHub refuses notes over 125,000 characters. A cut list says so and links
# the whole one.
max=${MAX_NOTES:-100000}
release='^v[0-9]+\.[0-9]+\.[0-9]+$'
migrations=internal/store/migrations

# The newest release before this one that this commit holds; empty for the first.
prev=$(git tag --merged "$tag^{commit}" --sort=-v:refname | grep -E "$release" | awk -v t="$tag" 'found && !done {print; done=1} $0 == t {found=1}')

# Whether migration file $1, as of the tag, changes or removes saved data or
# what a table or column is called: the older version then can't run on the
# database afterwards. Comments don't count. In doubt it says yes.
changes_data() {
	local sql
	sql=$(git show "$tag:$1" | sed 's/--.*//' | tr '\n' ' ')
	grep -Eiq \
		'\bUPDATE[[:space:]]+[^[:space:]]+([[:space:]]+(AS[[:space:]]+)?[a-z_]+)?[[:space:]]+SET\b|\bDELETE[[:space:]]+FROM\b|\bINSERT[[:space:]]+INTO\b|\bTRUNCATE\b|\bDROP[[:space:]]+(TABLE|COLUMN|SCHEMA)\b|\bRENAME[[:space:]]+(TO|COLUMN)\b|\bTYPE[[:space:]]+[a-z]' <<<"$sql"
}

echo "**Run it:** \`docker run -p 8080:8080 -e MERGEPACE_UI_TOKEN=<a password you pick> -e GITHUB_TOKEN=<a token that can read your repositories> $IMAGE:$tag\`, then open http://localhost:8080. [Hosting](https://github.com/$REPO/blob/$tag/docs/hosting.md) has the full setup."
echo
echo "**Download it:** pick the file for your machine below and check it against \`SHA256SUMS\` ([how](https://github.com/$REPO/blob/$tag/docs/releases.md))."
echo

if [ -z "$prev" ]; then
	echo "This is the first release."
	exit 0
fi

changing=()
while IFS= read -r f; do
	[ -n "$f" ] || continue
	if changes_data "$f"; then changing+=("\`$(basename "$f" .sql)\`"); fi
done < <(git diff --name-only --diff-filter=AM "$prev" "$tag" -- "$migrations/*.sql")
if [ "${#changing[@]}" -gt 0 ]; then
	list=$(printf '%s, ' "${changing[@]}")
	echo "**Upgrade notes:** the first start changes data in your database, so $prev can't run on it afterwards. Back up the database and stop every old server copy first ([how](https://github.com/$REPO/blob/$tag/docs/hosting.md#upgrade-notes)). Migrations: ${list%, }."
	echo
fi

merged=$(gh api -X POST "repos/$REPO/releases/generate-notes" -f "tag_name=$tag" -f "previous_tag_name=$prev" --jq .body)
if [ "${#merged}" -gt "$max" ]; then
	merged=${merged:0:$max}
	echo "${merged%$'\n'*}"
	echo
	echo "The list is cut here. All changes: https://github.com/$REPO/compare/$prev...$tag"
else
	echo "$merged"
fi
