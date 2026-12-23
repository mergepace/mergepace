#!/usr/bin/env bash
# Fails on unused code and likely bugs that go vet doesn't see (staticcheck's
# U1000 and SA checks), so what #403 removed doesn't come back.
#
# internal/web is left out until its own findings are fixed; every other
# package has none.
#
# Usage: scripts/staticcheck.sh
set -euo pipefail

STATICCHECK_VERSION=v0.8.2
cd "$(git rev-parse --show-toplevel)"

list=$(go list ./...)
pkgs=$(grep -v -x -e "$(go list -m)/internal/web" <<<"$list")
# shellcheck disable=SC2086 # one argument for each package
go run "honnef.co/go/tools/cmd/staticcheck@$STATICCHECK_VERSION" -checks 'SA*,U1000' $pkgs
