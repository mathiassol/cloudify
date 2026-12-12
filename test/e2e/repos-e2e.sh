#!/bin/bash
# Git deploys on two fresh Ubuntu VMs: a Dockerfile app, a compose file with build:,
# and an app without a Dockerfile (Railpack), from public repositories; images copied between servers.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/repos-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-repos-e2e
NET=192.168.85
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"; $SSH root@$NET.11 'journalctl -u cloudifyd --no-pager -n 40' 2>/dev/null || true; exit 1; }

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
[ -e /dev/kvm ] || fail "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh; do command -v $b >/dev/null || NEED=1; done
[ -z "${NEED:-}" ] || apt-get install -y -qq qemu-system-x86 qemu-utils genisoimage python3 jq openssh-client >/dev/null
for n in 1 2; do [ -f "$WORK/vm$n/qemu.pid" ] && kill -9 "$(cat "$WORK/vm$n/qemu.pid")" 2>/dev/null || true; done
[ -f "$WORK/http.pid" ] && kill "$(cat "$WORK/http.pid")" 2>/dev/null || true
sleep 1
ip link show brrep >/dev/null 2>&1 || ip link add brrep type bridge
ip addr show brrep | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brrep
ip link set brrep up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyrep
delete table ip cfyrep
table ip cfyrep {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brrep" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brrep" accept; oifname "brrep" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brrep -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brrep -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brrep -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brrep -j ACCEPT 2>/dev/null || true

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
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="taprep$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 40G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-rep-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-rep-%s-%s\nlocal-hostname: cfy-rep-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:85:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brrep up
  qemu-system-x86_64 -name "cfy-rep-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 6144 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:85:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }

log "booting two servers"
boot 1; boot 2
wait_ssh $NET.11; wait_ssh $NET.12
$SSH root@$NET.11 'cloud-init status --wait >/dev/null 2>&1 || true'
$SSH root@$NET.12 'cloud-init status --wait >/dev/null 2>&1 || true'

log "install and join"
$SSH root@$NET.11 "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install 1"
$SSH root@$NET.11 "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup"
TOKEN=$($SSH root@$NET.11 cat /root/token)
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name rep >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self)|.name')
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')
$CLI nodes ls

SSH2="$SSH root@$NET.12"
live() { $CLI repos deploys "$1" --json | jq -r '.deploys[0].state'; }

log "a Dockerfile app: docker/welcome-to-docker"
$CLI repos add web https://github.com/docker/welcome-to-docker --port 3000 --health-path / --node "$N1" --follow || fail "web did not go live"
$CLI exec web-app -- wget -qO- http://127.0.0.1:3000/ | grep -qi "<html" || fail "web does not serve its page"
D1=$($CLI repos deploys web --json | jq -r '.deploys[0].id')
IMG=$($CLI repos deploys web --json | jq -r '.deploys[0].images.app')
echo "image $IMG"

log "the image is copied to the second server"
for i in $(seq 1 60); do $SSH2 "ctr -n cloudify images ls -q | grep -qx '$IMG'" && break; sleep 5; done
$SSH2 "ctr -n cloudify images ls -q | grep -qx '$IMG'" || fail "image not on server 2"

log "a server without the image fetches it from a peer"
$SSH2 "ctr -n cloudify images rm '$IMG' >/dev/null"
$CLI pods create web-copy --image "$IMG" --node "$N2" -p 3000 >/dev/null || fail "create web-copy"
$CLI pods wait web-copy --timeout 10m >/dev/null || { $CLI pods get web-copy; fail "web-copy did not start"; }
$CLI exec web-copy -- wget -qO- http://127.0.0.1:3000/ | grep -qi "<html" || fail "web-copy does not serve"
$CLI -y pods rm web-copy >/dev/null

log "deploy again with no downtime: a client in the project keeps reaching the app"
$CLI pods create web-probe --image busybox:1.36 --project web --node "$N1" --command 'while true; do if wget -qO- -T 2 http://app:3000/ >/dev/null 2>&1; then echo ok; else echo FAIL; fi; sleep 0.5; done' >/dev/null || fail "create probe"
$CLI pods wait web-probe --timeout 5m >/dev/null || fail "probe did not start"
sleep 5
$CLI repos deploy web --follow >/dev/null || fail "second deploy"
sleep 5
probe() { $CLI logs web-probe -n 5000 2>/dev/null | grep -c "$1" || true; }
echo "probe: $(probe ok) ok, $(probe FAIL) failed"
[ "$(probe FAIL)" = 0 ] && [ "$(probe ok)" -gt 20 ] || fail "requests failed during the deploy"
$CLI pods get web-app-b >/dev/null 2>&1 || fail "the new version is not in the second slot"
$CLI pods get web-app >/dev/null 2>&1 && fail "the old version is still there"
[ "$($CLI repos deploys web --json | jq -r --arg d "$D1" '.deploys[] | select(.id == $d) | .state')" = superseded ] || fail "first deploy not superseded"

log "roll back to the first deploy: no rebuild, no downtime"
$CLI repos rollback web "$D1" --follow >/dev/null || fail "rollback"
$CLI repos deploys web --json | jq -e '.deploys[0].trigger == "rollback" and .deploys[0].state == "live"' >/dev/null || fail "rollback not recorded"
$CLI repos logs web | grep -q "#1 \[internal\]" && fail "the rollback rebuilt the image"
$CLI pods get web-app >/dev/null 2>&1 || fail "the rollback is not in the first slot"
sleep 5
echo "probe: $(probe ok) ok, $(probe FAIL) failed"
[ "$(probe FAIL)" = 0 ] || fail "requests failed during the rollback"
$CLI repos deploys web
$CLI -y pods rm web-probe >/dev/null

log "pull request previews (webhooks signed like GitHub's)"
$CLI repos set web --previews on >/dev/null || fail "previews on"
HOOK=$($CLI api GET /repos/web/hook)
HURL="http://$NET.11:7080$(echo "$HOOK" | jq -r .hook.url | sed 's#^https\?://[^/]*##')"
HSECRET=$(echo "$HOOK" | jq -r .hook.secret)
hook() { # hook <event> <json>
  sig=$(printf '%s' "$2" | openssl dgst -sha256 -hmac "$HSECRET" | sed 's/^.* //')
  curl -s -X POST "$HURL" -H "Content-Type: application/json" -H "X-GitHub-Event: $1" -H "X-Hub-Signature-256: sha256=$sig" --data "$2"
}
PR='{"action":"opened","number":1,"pull_request":{"number":1,"head":{"ref":"main","repo":{"full_name":"docker/welcome-to-docker"}},"base":{"repo":{"full_name":"docker/welcome-to-docker"}}}}'
hook pull_request "$PR" | tee /dev/stderr | grep -q "deploying pr-1" || fail "preview not started"
curl -s -X POST "$HURL" -H "X-GitHub-Event: pull_request" -H "X-Hub-Signature-256: sha256=00" --data "$PR" | grep -q bad_signature || fail "unsigned webhook accepted"
FORK='{"action":"opened","number":2,"pull_request":{"number":2,"head":{"ref":"main","repo":{"full_name":"someone/fork"}},"base":{"repo":{"full_name":"docker/welcome-to-docker"}}}}'
hook pull_request "$FORK" | grep -q "fork" || fail "fork pull request deployed"
for i in $(seq 1 120); do
  st=$($CLI repos deploys web --json | jq -r '[.deploys[] | select(.environment == "pr-1")][0].state // ""')
  [ "$st" = live ] && break
  [ "$st" = failed ] && { $CLI repos logs web | tail -20; fail "preview failed"; }
  sleep 5
done
[ "$st" = live ] || fail "preview not live"
$CLI pods ls | grep -q "^web-app-pr-1 " || fail "no preview pod"
$CLI projects show web | grep -q "pr-1" || fail "no pr-1 environment"
$CLI pods get web-app >/dev/null 2>&1 || fail "production was touched by the preview"
CLOSED=$(echo "$PR" | sed 's/"opened"/"closed"/')
hook pull_request "$CLOSED" | grep -q "removing pr-1" || fail "close not handled"
for i in $(seq 1 30); do $CLI pods ls | grep -q "^web-app-pr-1 " || break; sleep 3; done
$CLI pods ls | grep -q "^web-app-pr-1 " && fail "preview pod left after close"
$CLI projects show web | grep -q "\[pr-1\]" && fail "pr-1 environment left after close"
$CLI pods get web-app >/dev/null 2>&1 || fail "production removed with the preview"

log "a compose file with build: (docker/awesome-compose flask-redis)"
$CLI repos add counter https://github.com/docker/awesome-compose --path flask-redis/compose.yaml --node "$N1" --follow || fail "counter did not go live"
out=$($CLI exec counter-web -- sh -c 'wget -qO- http://127.0.0.1:8000/ || python3 -c "import urllib.request;print(urllib.request.urlopen(\"http://127.0.0.1:8000/\").read().decode())"')
echo "$out"
echo "$out" | grep -q "viewed" || fail "the built web service does not reach redis"

log "no Dockerfile: Railpack detects a Python app"
$CLI repos add pyapp https://github.com/railwayapp/railpack --branch v0.43.1 --context examples/python-flask --port 8000 --env-var PORT=8000 --health-path / --node "$N1" --follow || fail "pyapp did not go live"
$CLI repos deploys pyapp --json | jq -e '.deploys[0].kind == "railpack"' >/dev/null || fail "not built with railpack"
$CLI exec pyapp-app -- sh -c 'wget -qO- http://127.0.0.1:8000/ 2>/dev/null || curl -s http://127.0.0.1:8000/ || python3 -c "import urllib.request;print(urllib.request.urlopen(\"http://127.0.0.1:8000/\").read().decode())"' | grep -q "Welcome to Flask" || fail "pyapp does not answer"

log "a broken setting fails clearly"
$CLI repos add broken https://github.com/docker/welcome-to-docker --kind dockerfile --path nope/Dockerfile --node "$N1" --follow && fail "broken deploy went live"
$CLI repos deploys broken --json | jq -r '.deploys[0].error' | tee /dev/stderr | grep -q "no Dockerfile" || fail "unclear error"

log "disconnect and delete"
for r in web counter pyapp broken; do $CLI -y repos rm $r --delete-pods >/dev/null || fail "rm $r"; done
sleep 20
$CLI pods ls | grep -qE '^(web|counter|pyapp)-' && fail "pods left"

log "PASS: Git deploys build from a Dockerfile, a compose file and Railpack, and images move between servers"
