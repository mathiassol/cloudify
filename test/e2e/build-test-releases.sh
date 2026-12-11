#!/bin/bash
# Builds a local release channel for update tests, signed with a throwaway
# test key (never the real release key):
#   0.1.0, 0.1.1  healthy releases
#   0.1.2         starts but fails health checks   (probation rollback)
#   0.1.3         crashes on start                 (guard rollback)
# CLOUDIFY_TEST_TARGETS="linux-amd64,linux-arm64" also builds arm64.
# Output: <out>/releases/{index.json,<version>/...}, <out>/dl/ (0.1.0), <out>/test-key.pub
set -euo pipefail
REPO="$(cd "$(dirname "$0")/../.." && pwd)"
OUT="${1:-$REPO/dist/test-channel}"
cd "$REPO"
rm -rf "$OUT"; mkdir -p "$OUT/releases" "$OUT/dl"
KEY="$OUT/test-key"
go run ./tools/release keygen "$KEY" > "$OUT/test-key.pub"
export CLOUDIFY_TARGETS="${CLOUDIFY_TEST_TARGETS:-linux-amd64}" CLOUDIFY_RELEASE_KEY_FILE="$KEY"
build() { # build <version> <fault> <priority> <summary>
  local v=$1 fault=$2
  cat > "$OUT/notes.yaml" <<EOF
priority: $3
security: false
summary: "$4"
impact:
  pods: none
EOF
  rm -rf dist/cloudify*-linux-* dist/manifest.json*
  CLOUDIFY_TEST_FAULT="$fault" go run ./tools/release build "v$v" >/dev/null
  go run ./tools/release manifest "v$v" "$OUT/notes.yaml"
  # Sign with the test key (verification against embedded keys is skipped here).
  CLOUDIFY_SKIP_EMBEDDED_CHECK=1 go run ./tools/release sign
  mkdir -p "$OUT/releases/$v"
  cp dist/manifest.json dist/manifest.json.sig dist/cloudify*-linux-* "$OUT/releases/$v/"
  echo "built $v ${fault:+(fault: $fault)}"
}
build 0.1.0 "" normal "Baseline test release"
cp "$OUT"/releases/0.1.0/cloudify*-linux-* "$OUT/releases/0.1.0/manifest.json" "$OUT/releases/0.1.0/manifest.json.sig" "$OUT/dl/"
build 0.1.1 "" high "Healthy update"
build 0.1.2 unhealthy normal "Broken: fails health checks"
build 0.1.3 crash critical "Broken: crashes on start"
echo '{"releases":["0.1.0","0.1.1","0.1.2","0.1.3"]}' > "$OUT/releases/index.json"
rm -f "$OUT/notes.yaml"
echo "channel ready in $OUT"
