#!/bin/bash
# Git host accounts on one fresh Ubuntu VM, against a real Forgejo on the LAN (the lab host):
# add the account, pick the repository from its list, the webhook appears in Forgejo, a push
# deploys, a pull request gets a preview and a comment with its address, and a pull request
# from a fork waits for approval, then builds exactly the approved commit.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/gitaccounts-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-gitaccounts-e2e
NET=192.168.98
FORGEJO_VERSION=17.0.2
FORGEJO_SHA256=760cf8c6da9fb344908eebd1ebf920b79620fce6ebb22efa8f8c1e483652c1ee
FJDIR=/var/lib/cfy-gac-forgejo # outside /root: Forgejo runs as nobody
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"; $SSH root@$NET.11 'journalctl -u cloudifyd --no-pager -n 40' 2>/dev/null || true; exit 1; }

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
[ -e /dev/kvm ] || fail "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh curl base64; do command -v $b >/dev/null || NEED=1; done
[ -z "${NEED:-}" ] || apt-get install -y -qq qemu-system-x86 qemu-utils genisoimage python3 jq openssh-client curl coreutils >/dev/null
[ -f "$WORK/vm1/qemu.pid" ] && kill -9 "$(cat "$WORK/vm1/qemu.pid")" 2>/dev/null || true
[ -f "$WORK/http.pid" ] && kill "$(cat "$WORK/http.pid")" 2>/dev/null || true
[ -f "$WORK/forgejo.pid" ] && kill "$(cat "$WORK/forgejo.pid")" 2>/dev/null || true
pkill -f "^$FJDIR/forgejo " 2>/dev/null || true # a Forgejo left by an interrupted run
command -v git >/dev/null || apt-get install -y -qq git >/dev/null # Forgejo needs git on the host
sleep 1
ip link show brgac >/dev/null 2>&1 || ip link add brgac type bridge
ip addr show brgac | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brgac
ip link set brgac up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfygac
delete table ip cfygac
table ip cfygac {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brgac" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brgac" accept; oifname "brgac" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brgac -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brgac -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brgac -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brgac -j ACCEPT 2>/dev/null || true

CH="$REPO/dist/test-channel"
[ -f "$CH/dl/manifest.json" ] || fail "run test/e2e/build-test-releases.sh first"
cp "$REPO/scripts/install.sh" "$WORK/www/install.sh"
cp "$CH"/dl/* "$WORK/www/dl/"
CLI="$CH/dl/cloudify-linux-amd64"; chmod +x "$CLI"
TESTPUB=$(cat "$CH/test-key.pub")
(cd "$WORK/www" && setsid python3 -m http.server 8000 --bind $NET.1 >/dev/null 2>&1 & echo $! > "$WORK/http.pid")
[ -f "$WORK/noble.img" ] || curl -fsSL -o "$WORK/noble.img" https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img
[ -f "$WORK/id_ed25519" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_ed25519"
SSH="ssh -i $WORK/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -o ServerAliveInterval=5 -o ServerAliveCountMax=3"

boot() { # boot <n>
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapgac$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 40G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-gac-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-gac-%s-%s\nlocal-hostname: cfy-gac-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:98:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brgac up
  qemu-system-x86_64 -name "cfy-gac-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 6144 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:98:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }

log "booting one server"
boot 1
wait_ssh $NET.11
$SSH root@$NET.11 'cloud-init status --wait >/dev/null 2>&1 || true'

log "install"
$SSH root@$NET.11 "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install"
$SSH root@$NET.11 "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup"
TOKEN=$($SSH root@$NET.11 cat /root/token)
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name gac >/dev/null 2>&1 && break; sleep 2; done
$CLI nodes ls >/dev/null || fail "login"

# Forgejo runs on the lab host, like a Git server elsewhere on the LAN. (As a pod on the same
# server it could not deliver webhooks: pods cannot connect to their own server, by design.)
log "Forgejo $FORGEJO_VERSION on the LAN"
FJ="http://$NET.1:3000"
FJBIN="$WORK/forgejo-$FORGEJO_VERSION"
if [ ! -x "$FJBIN" ]; then
  curl -fsSL -o "$FJBIN.tmp" "https://codeberg.org/forgejo/forgejo/releases/download/v$FORGEJO_VERSION/forgejo-$FORGEJO_VERSION-linux-amd64" || fail "download forgejo"
  echo "$FORGEJO_SHA256  $FJBIN.tmp" | sha256sum -c --quiet || fail "forgejo checksum"
  chmod 755 "$FJBIN.tmp"; mv "$FJBIN.tmp" "$FJBIN"
fi
rm -rf "$FJDIR"; mkdir -p "$FJDIR"; install -m 755 "$FJBIN" "$FJDIR/forgejo"
cat > "$FJDIR/app.ini" <<EOF
APP_NAME = cfy-e2e
RUN_USER = nobody
WORK_PATH = $FJDIR
[server]
HTTP_ADDR = $NET.1
HTTP_PORT = 3000
ROOT_URL = $FJ/
DISABLE_SSH = true
[database]
DB_TYPE = sqlite3
PATH = $FJDIR/data/forgejo.db
[repository]
ROOT = $FJDIR/repos
DEFAULT_BRANCH = main
[security]
INSTALL_LOCK = true
[service]
DISABLE_REGISTRATION = true
[webhook]
ALLOWED_HOST_LIST = *
DELIVER_TIMEOUT = 10
[log]
ROOT_PATH = $FJDIR/log
EOF
chown -R nobody:nogroup "$FJDIR"
# setpriv and env exec into Forgejo, so $! is Forgejo's own pid; env -C runs it from its folder
# (git, which Forgejo calls, fails in a working directory under /root that nobody cannot read).
fjrun() { setpriv --reuid=nobody --regid=nogroup --clear-groups env -C "$FJDIR" HOME="$FJDIR" USER=nobody "$FJDIR/forgejo" --config "$FJDIR/app.ini" --work-path "$FJDIR" "$@"; }
setpriv --reuid=nobody --regid=nogroup --clear-groups env -C "$FJDIR" HOME="$FJDIR" USER=nobody "$FJDIR/forgejo" --config "$FJDIR/app.ini" --work-path "$FJDIR" web >"$WORK/forgejo.log" 2>&1 &
echo $! > "$WORK/forgejo.pid"
lab_on_exit 'kill "$(cat "$WORK/forgejo.pid")" 2>/dev/null; rm -rf "$FJDIR"'
for i in $(seq 1 60); do curl -sf -m 5 "$FJ/api/v1/version" >/dev/null && break; sleep 2; done
curl -sf "$FJ/api/v1/version" | jq -e .version >/dev/null || { tail -20 "$WORK/forgejo.log"; fail "forgejo does not answer"; }

fjuser() { # fjuser <name>: a Forgejo user (password = name + "-pass-123")
  fjrun admin user create --username "$1" --password "$1-pass-123" --email "$1@example.test" --must-change-password=false >/dev/null ||
    fail "forgejo user $1"
}
fjtoken() { # fjtoken <user>: an access token for the API
  curl -sf -u "$1:$1-pass-123" -H 'Content-Type: application/json' -X POST "$FJ/api/v1/users/$1/tokens" \
    --data "{\"name\":\"cfy-$RANDOM\",\"scopes\":[\"write:repository\",\"write:user\",\"write:issue\"]}" | jq -r .sha1
}
fj() { # fj <token> <method> <path> [json]: prints the body; on an HTTP error shows it on stderr and fails
  local out code
  out=$(curl -s -w '\n%{http_code}' -H "Authorization: token $1" -H 'Content-Type: application/json' -X "$2" "$FJ/api/v1$3" ${4:+--data "$4"})
  code=${out##*$'\n'}; out=${out%$'\n'*}
  if [ "${code:-0}" -ge 400 ] || [ "${code:-0}" = 000 ]; then echo "forgejo $2 $3: HTTP $code $out" >&2; return 1; fi
  printf '%s' "$out"
}
b64() { printf '%s' "$1" | base64 -w0; }
# put <token> <owner/repo> <branch> <new-branch or ""> <file> <content>: one commit changing one file
put() {
  local sha body
  sha=$(fj "$1" GET "/repos/$2/contents/$5?ref=$3" 2>/dev/null | jq -r '.sha // empty' || true)
  if [ -n "$sha" ]; then
    body="{\"branch\":\"$3\",\"message\":\"change $5\",\"files\":[{\"operation\":\"update\",\"path\":\"$5\",\"sha\":\"$sha\",\"content\":\"$(b64 "$6")\"}]"
  else
    body="{\"branch\":\"$3\",\"message\":\"add $5\",\"files\":[{\"operation\":\"create\",\"path\":\"$5\",\"content\":\"$(b64 "$6")\"}]"
  fi
  [ -n "$4" ] && body="$body,\"new_branch\":\"$4\""
  fj "$1" POST "/repos/$2/contents" "$body}" | jq -r '.commit.sha'
}

fjuser alice; fjuser mallory
ALICE=$(fjtoken alice); MALLORY=$(fjtoken mallory)
[ -n "$ALICE" ] && [ "$ALICE" != null ] && [ -n "$MALLORY" ] && [ "$MALLORY" != null ] || fail "forgejo tokens"
fj "$ALICE" POST /user/repos '{"name":"app","auto_init":true,"default_branch":"main","private":true}' >/dev/null || fail "create repository"
DOCKERFILE='FROM busybox:1.36
COPY index.html /www/index.html
EXPOSE 8080
CMD ["httpd", "-f", "-p", "8080", "-h", "/www"]'
put "$ALICE" alice/app main "" Dockerfile "$DOCKERFILE" >/dev/null || fail "commit Dockerfile"
put "$ALICE" alice/app main "" index.html "hello v1" >/dev/null || fail "commit index.html"

log "connect the Forgejo account"
ACC=$(printf '%s' "$ALICE" | $CLI repos accounts add --provider forgejo --url "$FJ" --token-stdin --hook-url "http://$NET.11:7080" --json | jq -r .account.id)
[ -n "$ACC" ] && [ "$ACC" != null ] || fail "account not added"
OUT=$(printf '%s' "wrong-token" | $CLI repos accounts add --provider forgejo --url "$FJ" --token-stdin 2>&1 || true)
echo "$OUT" | grep -q "refused the token" || fail "a wrong token was accepted: $OUT"
$CLI repos accounts ls
$CLI api GET /git-accounts | grep -q "$ALICE" && fail "the account's token is returned by the API"
$CLI repos accounts repos "$ACC" --json | jq -e '.repos[] | select(.fullName == "alice/app" and .private)' >/dev/null || fail "alice/app not in the account's list"

log "add the repository from the list: the webhook appears in Forgejo"
$CLI repos add shop --account "$ACC" --repo alice/app --port 8080 --health-path / --auto-deploy --previews --preview-host "pr-{n}.shop.test" --follow ||
  { $CLI repos logs shop | tail -20; fail "shop did not go live"; }
$CLI repos show shop --json | jq -e '.repo.auth == "account" and .repo.remote == "alice/app" and .repo.remoteHook > 0' >/dev/null || fail "repository not added from the account"
fj "$ALICE" GET /repos/alice/app/hooks | jq -e --arg u "http://$NET.11:7080/api/v1/hooks/repos/shop" '[.[] | select(.config.url == $u and .active)] | length == 1' >/dev/null ||
  fail "no webhook in Forgejo"
$CLI exec shop-app -- wget -qO- http://127.0.0.1:8080/ | grep "hello v1" >/dev/null || fail "shop does not serve v1"
COMMIT=$($CLI repos deploys shop --json | jq -r '.deploys[0].commit')
for i in $(seq 1 30); do
  [ "$(fj "$ALICE" GET "/repos/alice/app/commits/$COMMIT/status" | jq -r .state)" = success ] && break; sleep 2
done
[ "$(fj "$ALICE" GET "/repos/alice/app/commits/$COMMIT/status" | jq -r .state)" = success ] || fail "commit status not reported"

wait_deploy() { # wait_deploy <jq filter on a deploy> <state> : the newest matching deploy reaches state
  local st=""
  for i in $(seq 1 120); do
    st=$($CLI repos deploys shop --json | jq -r "[.deploys[] | select($1)][0].state // \"\"")
    [ "$st" = "$2" ] && return 0
    [ "$st" = failed ] && { $CLI repos logs shop | tail -20; fail "deploy ($1) failed"; }
    sleep 5
  done
  fail "deploy ($1) is $st, not $2"
}

log "a push deploys"
V2=$(put "$ALICE" alice/app main "" index.html "hello v2") || fail "push v2"
wait_deploy ".trigger == \"push\" and .commit == \"$V2\"" live
$CLI exec shop-app-b -- wget -qO- http://127.0.0.1:8080/ 2>/dev/null | grep "hello v2" >/dev/null ||
  $CLI exec shop-app -- wget -qO- http://127.0.0.1:8080/ | grep "hello v2" >/dev/null || fail "the push was not deployed"

log "a pull request gets a preview, and its address as one comment"
put "$ALICE" alice/app main feature index.html "hello feature" >/dev/null || fail "feature branch"
PR=$(fj "$ALICE" POST /repos/alice/app/pulls '{"head":"feature","base":"main","title":"A feature"}' | jq -r .number)
[ -n "$PR" ] && [ "$PR" != null ] || fail "open the pull request"
wait_deploy ".environment == \"pr-$PR\"" live
URL=$($CLI repos deploys shop --json | jq -r "[.deploys[] | select(.environment == \"pr-$PR\")][0].url")
[ "$URL" = "https://pr-$PR.shop.test" ] || fail "preview address: $URL"
$CLI exec "shop-app-pr-$PR" -- wget -qO- http://127.0.0.1:8080/ | grep "hello feature" >/dev/null || fail "preview does not serve the branch"
comments() { fj "$ALICE" GET "/repos/alice/app/issues/$PR/comments" | jq '[.[] | select(.body | contains("cloudify-preview:shop"))]'; }
for i in $(seq 1 30); do [ "$(comments | jq length)" = 1 ] && break; sleep 2; done
comments | jq -e --arg u "$URL" 'length == 1 and (.[0].body | contains($u))' >/dev/null || fail "no comment with the preview's address"
F2=$(put "$ALICE" alice/app feature "" index.html "hello feature 2") || fail "push to the pull request"
wait_deploy ".environment == \"pr-$PR\" and .commit == \"$F2\"" live
for i in $(seq 1 30); do comments | jq -e --arg c "${F2:0:8}" '.[0].body | contains($c)' >/dev/null && break; sleep 2; done
comments | jq -e --arg c "${F2:0:8}" 'length == 1 and (.[0].body | contains($c))' >/dev/null || fail "the comment was not updated in place"

log "a pull request from a fork waits for approval"
fj "$ALICE" PUT /repos/alice/app/collaborators/mallory '{"permission":"read"}' >/dev/null || fail "mallory may read alice/app" # a private repo: forks come from collaborators
fj "$MALLORY" POST /repos/alice/app/forks '{}' >/dev/null || fail "fork"
for i in $(seq 1 30); do fj "$MALLORY" GET /repos/mallory/app >/dev/null 2>&1 && break; sleep 2; done
EVIL=$(put "$MALLORY" mallory/app main evil index.html "hello from a fork") || fail "commit in the fork"
FPR=$(fj "$MALLORY" POST /repos/alice/app/pulls '{"head":"mallory:evil","base":"main","title":"From a fork"}' | jq -r .number)
[ -n "$FPR" ] && [ "$FPR" != null ] || fail "open the fork's pull request"
wait_deploy ".environment == \"pr-$FPR\"" awaiting-approval
sleep 10
$CLI pods ls | grep -q "^shop-app-pr-$FPR " && fail "the fork's code runs without approval"
OUT=$($CLI repos deploys shop)
echo "$OUT" | grep -q "awaits approval" || fail "the CLI does not say a deploy awaits approval"
D=$($CLI repos deploys shop --json | jq -r "[.deploys[] | select(.environment == \"pr-$FPR\")][0] | .id + \" \" + .commit")
[ "${D#* }" = "$EVIL" ] || fail "the deploy waits for $D, not $EVIL"
$CLI repos approve "${D%% *}" --follow >/dev/null || { $CLI repos logs shop "${D%% *}" | tail -20; fail "the approved fork pull request did not go live"; }
$CLI exec "shop-app-pr-$FPR" -- wget -qO- http://127.0.0.1:8080/ | grep "hello from a fork" >/dev/null || fail "the preview does not run the approved commit"
OUT=$($CLI api GET /audit)
echo "$OUT" | grep -q "repo.approve" || fail "approval not audited"
echo "$OUT" | grep -q "git-account.add" || fail "account not audited"
EVIL2=$(put "$MALLORY" mallory/app evil "" index.html "hello from a fork, again") || fail "second fork commit"
wait_deploy ".environment == \"pr-$FPR\" and .commit == \"$EVIL2\"" awaiting-approval

log "disconnect: the webhook goes, then the account"
OUT=$($CLI -y repos accounts rm "$ACC" 2>&1 || true)
echo "$OUT" | grep -q "disconnect them first" || fail "an account in use was removed: $OUT"
$CLI -y repos rm shop --delete-pods >/dev/null || fail "rm shop"
fj "$ALICE" GET /repos/alice/app/hooks | jq -e 'length == 0' >/dev/null || fail "the webhook was left in Forgejo"
$CLI -y repos accounts rm "$ACC" >/dev/null || fail "rm account"
[ "$($CLI repos accounts ls --json | jq '.accounts | length')" = 0 ] || fail "account left"

log "PASS: a Forgejo account picks repositories, sets up webhooks, comments previews and gates fork pull requests"
