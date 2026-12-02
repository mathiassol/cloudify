#!/bin/sh
# Publish a Cloudify release:  scripts/release.sh 0.2.0
# 1. Write release/notes/v0.2.0.yaml (copy release/notes/TEMPLATE.yaml).
# 2. Commit everything, then run this script. CI builds, signs and publishes;
#    every running cluster sees the update within a few hours (or on "Check now").
set -eu
[ $# -eq 1 ] || { echo "usage: $0 <version>"; exit 2; }
V="v${1#v}"
NOTES="release/notes/$V.yaml"
if [ ! -f "$NOTES" ]; then
  cp release/notes/TEMPLATE.yaml "$NOTES"
  echo "Created $NOTES — fill it in, commit, and run this again."
  exit 1
fi
git diff --quiet && git diff --cached --quiet || { echo "Commit your changes first."; exit 1; }
git rev-parse "$V" >/dev/null 2>&1 && { echo "Tag $V already exists."; exit 1; }
go vet ./... && go test -short ./...
git tag -a "$V" -m "Cloudify $V"
git push origin HEAD "$V"
echo "Tag $V pushed. Watch the build:  gh run watch \$(gh run list --workflow release -L1 --json databaseId -q '.[0].databaseId')"
