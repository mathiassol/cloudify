#!/bin/bash
# Moving pods between servers and draining a server, on two fresh Ubuntu VMs:
# data, logs and metrics history move along, pods sharing volumes move
# together, a stopped pod stays stopped, the old server drops its copy, and a
# drained server ends up empty and cordoned.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/move-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-move-e2e
NET=192.168.86
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() {
  printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"
  for h in 11 12; do echo "--- $NET.$h"; $SSH root@$NET.$h 'journalctl -u cloudifyd --no-pager -n 30' 2>/dev/null || true; done
  exit 1
}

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
ip link show brmov >/dev/null 2>&1 || ip link add brmov type bridge
ip addr show brmov | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brmov
ip link set brmov up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfymov
delete table ip cfymov
table ip cfymov {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brmov" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brmov" accept; oifname "brmov" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brmov -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brmov -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brmov -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brmov -j ACCEPT 2>/dev/null || true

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
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapmov$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-mov-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-mov-%s-%s\nlocal-hostname: cfy-mov-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:86:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brmov up
  qemu-system-x86_64 -name "cfy-mov-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 3072 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:86:00:0$n" \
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
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name mov >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self)|.name')
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')
IP() { [ "$1" = "$N1" ] && echo $NET.11 || echo $NET.12; }
$CLI nodes ls
nodeof() { $CLI pods get "$1" --json | jq -r '.pod.nodeName // .nodeName // empty'; }
phase() { $CLI pods get "$1" --json | jq -r '.pod.status.phase // .status.phase // empty'; }
err() { "$@" 2>&1 || true; } # output of a command expected to fail

log "pods with data on $N1"
$CLI pods create db --image postgres:16-alpine --node "$N1" -e POSTGRES_PASSWORD=pw12345678 -v pgdata:/var/lib/postgresql/data >/dev/null || fail "create db"
$CLI pods create chatter --image busybox:1.36 --node "$N1" -v data:/data \
  --command 'sh -c "echo marker-before-move; i=0; while true; do i=$((i+1)); echo tick $i; sleep 5; done"' >/dev/null || fail "create chatter"
cat > "$WORK/share.yaml" <<'EOF'
services:
  writer:
    image: busybox:1.36
    command: sh -c "echo written-before-move >> /shared/file; sleep 1d"
    volumes: [shared:/shared]
  reader:
    image: busybox:1.36
    command: sleep 1d
    volumes: [shared:/shared]
volumes:
  shared: {}
EOF
$CLI -y compose up -f "$WORK/share.yaml" -p share --node "$N1" >/dev/null || fail "compose up share"
for p in db chatter share-writer share-reader; do $CLI pods wait $p --timeout 5m >/dev/null || fail "$p did not start"; done
psql() { $CLI exec db -- psql -U postgres -tAc "$1"; }
# The image's first start runs a temporary server, then restarts: retry.
for i in $(seq 1 40); do psql "create table if not exists t(i int); insert into t select generate_series(1,5000)" >/dev/null 2>&1 && break; sleep 3; done
[ "$(psql 'select count(*) from t' | tr -d '[:space:]')" = 5000 ] || fail "db rows"
$CLI exec share-writer -- sh -c 'echo second-line >> /shared/file'

log "letting metrics collect a few minutes of history"
for i in $(seq 1 60); do
  n=$($CLI api GET "/metrics/pods/chatter?range=1h" | jq '[.series[][]?] | length')
  [ "${n:-0}" -ge 2 ] && break; sleep 5
done
[ "${n:-0}" -ge 2 ] || fail "no metrics for chatter"
T0=$($CLI api GET "/metrics/pods/chatter?range=1h" | jq '[.series[][]?.t] | min')

log "dry run"
$CLI pods move db "$N2" --dry-run | tee /dev/stderr | grep -q "Would move db from $N1 to $N2" || fail "dry run"
[ "$(nodeof db)" = "$N1" ] || fail "dry run moved the pod"
err $CLI pods move db "$N1" --dry-run | grep -qi "already runs" || fail "move to the same server accepted"
err $CLI pods move db nosuchserver --dry-run | grep -qi "unknown server" || fail "unknown server accepted"

log "move db (postgres) to $N2"
start=$(date +%s)
$CLI pods move db "$N2" || fail "move db"
echo "move took $(( $(date +%s) - start ))s"
[ "$(nodeof db)" = "$N2" ] || fail "db not on $N2"
$CLI pods wait db --timeout 3m >/dev/null || fail "db did not start on $N2"
for i in $(seq 1 30); do psql "select 1" >/dev/null 2>&1 && break; sleep 2; done
[ "$(psql 'select count(*) from t' | tr -d '[:space:]')" = 5000 ] || fail "rows lost in the move"
$CLI moves | tee /dev/stderr | grep -q "^db .*done" || fail "move not listed as done"

log "move chatter: logs and metrics come along"
$CLI pods move chatter "$N2" || fail "move chatter"
$CLI pods wait chatter --timeout 3m >/dev/null || fail "chatter did not start"
$CLI logs chatter --grep marker-before-move --since 1h | grep -q marker-before-move || fail "logs from before the move missing"
for i in $(seq 1 20); do $CLI logs chatter -n 50 | grep -q "tick" && break; sleep 3; done
T1=$($CLI api GET "/metrics/pods/chatter?range=1h" | jq '[.series[][]?.t] | min')
[ "$T1" = "$T0" ] || fail "metrics history not moved (oldest point $T1, was $T0)"

log "the old server drops its copy"
for i in $(seq 1 30); do $SSH root@$NET.11 'test -d /var/lib/cloudify/pods/db || test -d /var/lib/cloudify/pods/chatter' || break; sleep 2; done
$SSH root@$NET.11 'test -d /var/lib/cloudify/pods/db' && fail "db data left on $N1"
$SSH root@$NET.11 'ls /var/lib/cloudify/snapshots/db 2>/dev/null | grep -q .' && fail "move snapshot left on $N1"
$SSH root@$NET.12 'ls /var/lib/cloudify/snapshots/db 2>/dev/null | grep -q .' && fail "move snapshot left on $N2"
$CLI api GET /pods/db/snapshots | jq -e '.snapshots | length == 0' >/dev/null || fail "move snapshot record left"

log "pods sharing a volume move together"
$CLI pods move share-reader "$N2" --dry-run | grep -q "share-writer" || fail "group not shown in dry run"
$CLI pods move share-reader "$N2" || fail "move share group"
[ "$(nodeof share-writer)" = "$N2" ] && [ "$(nodeof share-reader)" = "$N2" ] || fail "group split"
for p in share-writer share-reader; do $CLI pods wait $p --timeout 3m >/dev/null || fail "$p did not start"; done
$CLI exec share-reader -- cat /shared/file | grep -q second-line || fail "shared volume data lost"

log "copy an environment with its data"
$CLI projects env add share staging --from production --with-data || fail "env add --with-data"
for p in share-writer-staging share-reader-staging; do $CLI pods wait $p --timeout 3m >/dev/null || { $CLI pods get $p; fail "$p did not start"; }; done
[ "$(nodeof share-writer-staging)" = "$(nodeof share-writer)" ] || fail "data copy not on its source's server"
froms=$(for p in share-writer-staging share-reader-staging; do $CLI api GET /pods/$p | jq -r '.pod.volumes[]? | .from // empty'; done)
[ -n "$froms" ] && ! echo "$froms" | grep -qv -- '-staging$' || fail "copied pod borrows the original's volume ($froms)"
$CLI exec share-reader-staging -- cat /shared/file | grep -q second-line || fail "environment copy has no data"
$CLI exec share-writer-staging -- sh -c 'echo staging-only >> /shared/file'
$CLI exec share-reader -- cat /shared/file | grep -q staging-only && fail "staging writes reached production"

log "a stopped pod moves and stays stopped"
$CLI pods stop chatter >/dev/null
for i in $(seq 1 30); do [ "$(phase chatter)" = stopped ] && break; sleep 2; done
$CLI pods move chatter "$N1" || fail "move stopped chatter"
[ "$(nodeof chatter)" = "$N1" ] || fail "chatter not back on $N1"
sleep 8
[ "$(phase chatter)" = stopped ] || fail "stopped pod started by the move ($(phase chatter))"
$CLI pods start chatter >/dev/null
$CLI pods wait chatter --timeout 3m >/dev/null || fail "chatter did not start again"
$CLI logs chatter --grep marker-before-move --since 1h | grep -q marker-before-move || fail "logs lost on the way back"

log "drain $N2"
$CLI nodes drain "$N2" --dry-run | tee /dev/stderr | grep -q "$N1" || fail "drain dry run"
$CLI nodes drain "$N2" || fail "drain"
for p in db share-writer share-reader chatter; do [ "$(nodeof $p)" = "$N1" ] || fail "$p still on $N2"; done
for p in db share-writer share-reader; do $CLI pods wait $p --timeout 3m >/dev/null || fail "$p did not start after the drain"; done
for i in $(seq 1 30); do psql "select 1" >/dev/null 2>&1 && break; sleep 2; done
[ "$(psql 'select count(*) from t' | tr -d '[:space:]')" = 5000 ] || fail "rows lost in the drain"
$CLI nodes ls --json | jq -e --arg n "$N2" '.nodes[]|select(.name==$n)|.cordoned' >/dev/null || fail "$N2 not cordoned"
$CLI pods create fresh --image busybox:1.36 --command "sleep 1d" >/dev/null || fail "create fresh"
[ "$(nodeof fresh)" = "$N1" ] || fail "new pod placed on the cordoned server"
err $CLI pods move fresh "$N2" --dry-run | grep -qi cordoned || fail "move to a cordoned server accepted"
$CLI nodes uncordon "$N2" >/dev/null || fail "uncordon"
$CLI nodes ls --json | jq -e --arg n "$N2" '.nodes[]|select(.name==$n)|.cordoned|not' >/dev/null || fail "$N2 still cordoned"

printf '\n\033[1;32mmove e2e passed\033[0m\n'
