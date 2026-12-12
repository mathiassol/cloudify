#!/bin/bash
# Continuous replication and automatic failover on three fresh Ubuntu VMs:
# a database's volume is copied to another server every minute (only changes
# travel), then its server is switched off and the database is back on the
# server holding the copy within a minute, with its data; a pod without
# volumes restarts elsewhere. A server cut off from the others stops its
# failover pods (fencing) before anyone replaces them, and cleans up when it
# returns.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/failover-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-failover-e2e
NET=192.168.87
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
ip link show brfo >/dev/null 2>&1 || ip link add brfo type bridge
ip addr show brfo | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brfo
ip link set brfo up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyfo
delete table ip cfyfo
table ip cfyfo {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brfo" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brfo" accept; oifname "brfo" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brfo -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brfo -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brfo -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brfo -j ACCEPT 2>/dev/null || true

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
hostname: cfy-fo-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-fo-%s-%s\nlocal-hostname: cfy-fo-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:87:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
}
start() { # start <n>: power on (again)
  local n=$1 dir="$WORK/vm$1" tap="tapfo$1"
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brfo up
  qemu-system-x86_64 -name "cfy-fo-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 2560 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:87:00:0$n" \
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
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name fo >/dev/null 2>&1 && break; sleep 2; done
for n in 2 3; do
  JOIN=$($CLI nodes add --json | jq -r .command)
  $SSH root@$NET.1$n "$JOIN" >/dev/null || fail "join $n"
done
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 3 ] && break; sleep 2; done
N1=cfy-fo-1; N2=cfy-fo-2; N3=cfy-fo-3 # servers are named after their hostnames
$CLI nodes ls
# The CLI talks to server 3 from here on: server 1 is switched off later.
for i in $(seq 1 30); do $CLI login "http://$NET.13:7080" --token "$TOKEN" --name fo3 >/dev/null 2>&1 && break; sleep 2; done
nodeof() { $CLI pods get "$1" --json | jq -r '.pod.nodeName // .nodeName // empty'; }
phase() { $CLI pods get "$1" --json | jq -r '.pod.status.phase // .status.phase // empty'; }
err() { "$@" 2>&1 || true; }
psql() { $CLI exec db -- psql -U postgres -tAc "$1"; }
rows() { psql 'select count(*) from t' 2>/dev/null | tr -d '[:space:]'; }

log "a database and a web server on $N1"
$CLI pods create db --image postgres:16-alpine --node "$N1" -e POSTGRES_PASSWORD=pw12345678 -v pgdata:/var/lib/postgresql/data >/dev/null || fail "create db"
$CLI pods create web --image nginx:alpine --node "$N1" -p 80 >/dev/null || fail "create web"
for p in db web; do $CLI pods wait $p --timeout 5m >/dev/null || fail "$p did not start"; done
for i in $(seq 1 40); do psql "create table if not exists t(i int); insert into t select generate_series(1,5000)" >/dev/null 2>&1 && break; sleep 3; done
[ "$(rows)" = 5000 ] || fail "db rows"

log "replication and failover settings"
err $CLI replication set db --to "$N1" | grep -qi "another server" || fail "copy onto the pod's own server accepted"
$CLI replication set db --to "$N2" --every 1 --failover || fail "replication set db"
$CLI replication set web --failover | grep -qi "nothing to copy" || fail "replication set web"
for i in $(seq 1 30); do
  last=$($CLI replication ls --json | jq -r '.replication[]|select(.pod=="db")|.syncedAt // ""')
  [ -n "$last" ] && [ "$last" != "0001-01-01T00:00:00Z" ] && break; sleep 3
done
$CLI replication ls
$CLI replication ls --json | jq -e --arg n "$N2" '.replication[]|select(.pod=="db")|.holder' >/dev/null || fail "no first copy"
$SSH root@$NET.12 'test -d /var/lib/cloudify/replication/held/db/current/volumes/pgdata' || fail "copy not on $N2"

log "only changes travel"
psql "insert into t select generate_series(1,100)" >/dev/null || fail "insert"
out=$($CLI replication sync db --json) || fail "sync"
echo "$out" | jq -c '.replication | {sent, size, pauseMs, tookMs}'
sent=$(echo "$out" | jq '.replication.sent'); size=$(echo "$out" | jq '.replication.size')
[ "$sent" -lt $((size / 2)) ] || fail "a small change sent $sent of $size bytes"
[ "$(echo "$out" | jq '.replication.pauseMs')" -lt 5000 ] || fail "paused too long"
for i in $(seq 1 30); do $SSH root@$NET.12 'ctr -n cloudify images ls -q | grep -q postgres' && break; sleep 3; done
$SSH root@$NET.12 'ctr -n cloudify images ls -q | grep -q postgres' || fail "image not prefetched on the copy's server"

log "pull the plug on $N1"
plug 1
t0=$(date +%s)
for i in $(seq 1 60); do
  [ "$(nodeof db)" = "$N2" ] && [ "$(phase db)" = running ] && [ "$(phase web)" = running ] && [ "$(nodeof web)" != "$N1" ] && break
  sleep 2
done
took=$(( $(date +%s) - t0 ))
$CLI pods ls
[ "$(nodeof db)" = "$N2" ] && [ "$(phase db)" = running ] || fail "db not back on $N2 after ${took}s"
[ "$(nodeof web)" != "$N1" ] && [ "$(phase web)" = running ] || fail "web not back after ${took}s"
echo "db and web back after ${took}s"
[ "$took" -le 60 ] || fail "failover took ${took}s (more than a minute)"
for i in $(seq 1 30); do [ -n "$(rows)" ] && break; sleep 2; done
[ "$(rows)" = 5100 ] || fail "db has $(rows) rows after failover, want 5100"
$CLI notify history --json 2>/dev/null | jq -e '[.. | .kind? // empty] | index("pod.failover")' >/dev/null || echo "(no pod.failover in the notification history; is a channel set up?)"

log "$N1 comes back and drops its stale copies"
start 1; wait_ssh $NET.11
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 3 ] && break; sleep 3; done
for i in $(seq 1 40); do $SSH root@$NET.11 'test -d /var/lib/cloudify/pods/db' || break; sleep 3; done
$SSH root@$NET.11 'test -d /var/lib/cloudify/pods/db' && fail "stale db data left on $N1"
$SSH root@$NET.11 'ctr -n cloudify tasks ls 2>/dev/null | grep -qw db' && fail "stale db running on $N1"
[ "$(nodeof db)" = "$N2" ] || fail "db moved back"
log "replication continues from $N2"
for i in $(seq 1 40); do
  h=$($CLI replication ls --json | jq -r '.replication[]|select(.pod=="db")|.holder // ""')
  [ -n "$h" ] && [ "$h" != "$($CLI nodes ls --json | jq -r --arg n "$N2" '.nodes[]|select(.name==$n)|.id')" ] && break; sleep 3
done
$CLI replication ls

log "a server cut off from the others stops its failover pods (fencing)"
# Isolate server 2 (running db) from 1 and 3; the host still reaches it.
$SSH root@$NET.12 "nft add table inet cut; nft add chain inet cut in '{ type filter hook input priority -5; }'; nft add chain inet cut out '{ type filter hook output priority -5; }'; nft add rule inet cut in ip saddr { $NET.11, $NET.13 } drop; nft add rule inet cut out ip daddr { $NET.11, $NET.13 } drop"
t0=$(date +%s)
for i in $(seq 1 30); do $SSH root@$NET.12 'ctr -n cloudify tasks ls 2>/dev/null | grep -w db | grep -q RUNNING' || break; sleep 1; done
fenced=$(( $(date +%s) - t0 ))
$SSH root@$NET.12 'ctr -n cloudify tasks ls 2>/dev/null | grep -w db | grep -q RUNNING' && fail "db still running on the cut-off server"
echo "fenced after ${fenced}s"
[ "$fenced" -lt 25 ] || fail "fencing took ${fenced}s, longer than the failover delay"
for i in $(seq 1 45); do [ "$(nodeof db)" != "$N2" ] && [ "$(phase db)" = running ] && break; sleep 2; done
[ "$(nodeof db)" != "$N2" ] && [ "$(phase db)" = running ] || fail "db not started elsewhere while $N2 was cut off"
for i in $(seq 1 30); do [ -n "$(rows)" ] && break; sleep 2; done
[ "$(rows)" -ge 5000 ] || fail "db lost its data in the second failover"
$SSH root@$NET.12 "nft delete table inet cut"
for i in $(seq 1 40); do $SSH root@$NET.12 'test -d /var/lib/cloudify/pods/db' || break; sleep 3; done
$SSH root@$NET.12 'test -d /var/lib/cloudify/pods/db' && fail "stale db data left on $N2 after it rejoined"

log "failover off: nothing happens when the server goes"
$CLI replication set web --off >/dev/null
W=$(nodeof web)
WN=${W##*-}
plug $WN
sleep 45
[ "$(nodeof web)" = "$W" ] || fail "web moved although failover is off"
start $WN

printf '\n\033[1;32mfailover e2e passed\033[0m\n'
