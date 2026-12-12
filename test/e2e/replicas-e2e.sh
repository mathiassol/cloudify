#!/bin/bash
# Replicas and load balancing on three fresh Ubuntu VMs: a pod with three
# copies spread over the servers, an endpoint balances over them, an update
# rolls one copy at a time with no failed request, losing a server fails only
# the requests in flight to it and its copy starts elsewhere, and a compose service without
# volumes updates without downtime (a temporary copy serves meanwhile).
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/replicas-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-replicas-e2e
NET=192.168.88
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() {
  printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"
  for h in 11 12 13; do echo "--- $NET.$h"; $SSH root@$NET.$h 'journalctl -u cloudifyd --no-pager -n 25 | grep -v mesh' 2>/dev/null || true; done
  exit 1
}

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
[ -e /dev/kvm ] || fail "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh; do command -v $b >/dev/null || NEED=1; done
[ -z "${NEED:-}" ] || apt-get install -y -qq qemu-system-x86 qemu-utils genisoimage python3 jq openssh-client >/dev/null
for n in 1 2 3; do [ -f "$WORK/vm$n/qemu.pid" ] && kill -9 "$(cat "$WORK/vm$n/qemu.pid")" 2>/dev/null || true; done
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

create() { # create <n>: a fresh disk and cloud-init seed
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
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
    match: {macaddress: "52:54:00:88:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
}
start() { # start <n>: power on (again)
  local n=$1 dir="$WORK/vm$1" tap="taprep$1"
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brrep up
  qemu-system-x86_64 -name "cfy-rep-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 2560 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:88:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
plug() { kill -9 "$(cat "$WORK/vm$1/qemu.pid")"; } # pull the plug on <n>
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }

log "booting three servers"
for n in 1 2 3; do create $n; start $n; done
for n in 1 2 3; do wait_ssh $NET.1$n; $SSH root@$NET.1$n 'cloud-init status --wait >/dev/null 2>&1 || true'; done

log "install and join"
$SSH root@$NET.11 "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install 1"
$SSH root@$NET.11 "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup"
TOKEN=$($SSH root@$NET.11 cat /root/token)
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name rep >/dev/null 2>&1 && break; sleep 2; done
for n in 2 3; do
  JOIN=$($CLI nodes add --json | jq -r .command)
  $SSH root@$NET.1$n "$JOIN" >/dev/null || fail "join $n"
done
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 3 ] && break; sleep 2; done
N1=cfy-rep-1; N2=cfy-rep-2; N3=cfy-rep-3 # servers are named after their hostnames
$CLI nodes ls
# The CLI talks to server 3 from here on: server 1 is switched off later.
for i in $(seq 1 30); do $CLI login "http://$NET.13:7080" --token "$TOKEN" --name rep3 >/dev/null 2>&1 && break; sleep 2; done
nodeof() { $CLI pods get "$1" --json | jq -r '.pod.nodeName // .nodeName // empty'; }
phase() { $CLI pods get "$1" --json | jq -r '.pod.status.phase // .status.phase // empty'; }
err() { "$@" 2>&1 || true; }
# get <server n> <host>: one request through a server's ingress; prints the answering copy.
get() { curl -s -m 8 -H "Host: $2" "http://$NET.1$1:7080/" | sed -n 's/^Hostname: //p' || true; }
# load <host> <file> [servers]: requests through the servers (default 2 and 3) until
# stopload; logs ok/fail lines.
load() {
  touch "$WORK/load.on"; : > "$2"
  local via="${3:-2 3}"
  ( set +e
    while [ -f "$WORK/load.on" ]; do
      for n in $via; do
        h=$(get $n "$1"); if [ -n "$h" ]; then echo "ok $h $(date +%s)" >> "$2"; else echo "fail $n $(date +%s)" >> "$2"; fi
      done
    done ) &
  LOADPID=$!
}
stopload() {
  rm -f "$WORK/load.on"; wait $LOADPID 2>/dev/null || true
  [ "$(grep -c . "$1")" -gt 10 ] || fail "the load test sent almost no requests ($1)"
}

log "a pod with three copies"
$CLI pods create api --image traefik/whoami:v1.10.3 --replicas 3 -p 80 >/dev/null || fail "create api"
for i in $(seq 1 60); do
  n=$($CLI pods ls --json | jq '[.pods[] | select((.name=="api" or .replicaOf=="api") and .status.phase=="running")] | length')
  [ "$n" = 3 ] && break; sleep 3
done
$CLI pods ls
[ "$n" = 3 ] || fail "3 copies not running ($n)"
servers=$($CLI pods ls --json | jq -r '[.pods[] | select(.name=="api" or .replicaOf=="api") | .nodeName] | unique | length')
[ "$servers" = 3 ] || fail "copies not spread over the servers ($servers servers)"
err $CLI pods edit api-r2 --memory 64 | grep -qi "copy of api" || fail "editing a copy accepted"

log "an endpoint balances over the copies"
$CLI endpoints add api.local.test --pod api --port 80 >/dev/null || fail "endpoint"
for i in $(seq 1 30); do [ -n "$(get 2 api.local.test)" ] && break; sleep 2; done
seen=$(for i in $(seq 1 30); do get 2 api.local.test; done | sort -u)
echo "$seen"
[ "$(echo "$seen" | grep -c .)" -ge 3 ] || fail "requests did not reach every copy"

log "an update rolls one copy at a time, with no failed request"
load api.local.test "$WORK/roll.log"
$CLI pods edit api -e VERSION=2 >/dev/null || fail "edit api"
for i in $(seq 1 90); do
  stale=$($CLI api GET /pods | jq '[.pods[] | select(.name=="api" or .replicaOf=="api") | select((.env.VERSION // "") != "2" or .status.phase != "running")] | length')
  [ "$stale" = 0 ] && break; sleep 3
done
sleep 5; stopload "$WORK/roll.log"
echo "requests: $(grep -c '^ok' "$WORK/roll.log") ok, $(grep -c '^fail' "$WORK/roll.log") failed"
[ "$stale" = 0 ] || fail "copies did not all take the update"
grep -q '^fail' "$WORK/roll.log" && fail "requests failed during the rolling update"

log "losing a server: only requests in flight to it fail; its copy starts elsewhere"
# Copies spread out again after servers come back.
for i in $(seq 1 60); do
  spread=$($CLI pods ls --json | jq -r '[.pods[] | select(.name=="api" or .replicaOf=="api") | .nodeName] | unique | length')
  [ "$spread" = 3 ] && break; sleep 3
done
[ "$spread" = 3 ] || fail "copies did not spread out again ($spread servers)"
# Switch off a server running a copy (not server 3, which the CLI talks to);
# the load goes through the other two.
victim=$($CLI pods ls --json | jq -r '.pods[] | select(.name=="api" or .replicaOf=="api") | .nodeName' | grep -v "$N3" | head -1)
VN=${victim##*-}
via=$(for n in 1 2 3; do [ "$n" != "$VN" ] && printf '%s ' $n; done)
load api.local.test "$WORK/loss.log" "$via"
sleep 3; plug $VN; t0=$(date +%s)
sleep 30; stopload "$WORK/loss.log"
echo "requests: $(grep -c '^ok' "$WORK/loss.log") ok, $(grep -c '^fail' "$WORK/loss.log") failed (through servers $via)"
# Requests in flight to the lost copy at the moment it goes cannot be saved;
# within a few seconds it is out of the rotation and nothing fails any more.
late=$(awk -v t=$((t0 + 8)) '$1=="fail" && $3 > t' "$WORK/loss.log" | wc -l)
early=$(grep -c '^fail' "$WORK/loss.log" || true)
[ "$late" = 0 ] || fail "$late requests failed more than 8 s after the server went"
[ "$early" -le 4 ] || fail "$early requests failed when the server went"
for i in $(seq 1 60); do
  n=$($CLI pods ls --json | jq --arg v "$victim" '[.pods[] | select((.name=="api" or .replicaOf=="api") and .status.phase=="running" and .nodeName != $v)] | length')
  [ "$n" = 3 ] && break; sleep 5
done
[ "$n" = 3 ] || fail "the lost copy was not started elsewhere"
start $VN; wait_ssh $NET.1$VN

log "the server that was switched off catches up, even on writes it lost in the power cut"
# Each server's own database must end up with the same pod state.
gens() {
  $SSH root@$NET.1$1 python3 - <<'PY'
import sqlite3
c = sqlite3.connect("file:/var/lib/cloudify/state.db?mode=ro", uri=True)
print(sorted(c.execute("SELECT id, value FROM fields WHERE col='pods' AND field IN ('generation','node')").fetchall()))
PY
}
for i in $(seq 1 40); do
  a=$(gens 1 2>/dev/null); b=$(gens 2 2>/dev/null); c=$(gens 3 2>/dev/null)
  [ -n "$a" ] && [ "$a" = "$b" ] && [ "$b" = "$c" ] && break; sleep 3
done
[ -n "$a" ] && [ "$a" = "$b" ] && [ "$b" = "$c" ] || { echo "1: $a"; echo "2: $b"; echo "3: $c"; fail "servers disagree on pod state after the power cut"; }

log "a compose service without volumes updates without downtime"
cat > "$WORK/web.yaml" <<'YAML'
services:
  web:
    image: traefik/whoami:v1.10.3
    environment: {VERSION: "1"}
YAML
$CLI -y compose up -f "$WORK/web.yaml" -p site >/dev/null || fail "compose up"
$CLI pods wait site-web --timeout 3m >/dev/null || fail "site-web did not start"
$CLI endpoints add web.local.test --pod site-web --port 80 >/dev/null || fail "endpoint web"
for i in $(seq 1 30); do [ -n "$(get 3 web.local.test)" ] && break; sleep 2; done
sed -i 's/VERSION: "1"/VERSION: "2"/' "$WORK/web.yaml"
load web.local.test "$WORK/surge.log"
$CLI -y compose up -f "$WORK/web.yaml" -p site >/dev/null || fail "compose up 2"
for i in $(seq 1 90); do
  st=$($CLI api GET /pods/site-web | jq -r '[.pod.env.VERSION, .pod.surge // false, .pod.status.phase] | @tsv')
  [ "$st" = "$(printf '2\tfalse\trunning')" ] && ! $CLI pods ls | grep -q '^site-web-r2 ' && break; sleep 3
done
sleep 3; stopload "$WORK/surge.log"
echo "requests: $(grep -c '^ok' "$WORK/surge.log") ok, $(grep -c '^fail' "$WORK/surge.log") failed"
[ "$st" = "$(printf '2\tfalse\trunning')" ] || fail "update not finished ($st)"
$CLI pods ls | grep -q '^site-web-r2 ' && fail "temporary copy left behind"
grep -q '^fail' "$WORK/surge.log" && fail "requests failed during the compose update"
grep -q "site-web-r2" "$WORK/surge.log" || echo "(the temporary copy answered no request)"

printf '\n\033[1;32mreplicas e2e passed\033[0m\n'
