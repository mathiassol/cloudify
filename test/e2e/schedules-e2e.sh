#!/bin/bash
# Scheduled tasks on two fresh Ubuntu VMs: commands, restarts and snapshots run
# on the server that hosts the pod, with history and alerts.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/schedules-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-schedules-e2e
NET=192.168.81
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
ip link show brsch >/dev/null 2>&1 || ip link add brsch type bridge
ip addr show brsch | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brsch
ip link set brsch up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfysch
delete table ip cfysch
table ip cfysch {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brsch" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brsch" accept; oifname "brsch" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brsch -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brsch -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brsch -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brsch -j ACCEPT 2>/dev/null || true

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
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapsch$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-sch-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-sch-%s-%s\nlocal-hostname: cfy-sch-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:81:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brsch up
  qemu-system-x86_64 -name "cfy-sch-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 4096 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:81:00:0$n" \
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
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name sch >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self)|.name')
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')
$CLI nodes ls

log "a pod on the second server, with tasks managed through the first"
$CLI pods create ticker --image busybox:1.36 --node "$N2" -v data:/data --command "sleep 1d" >/dev/null || fail "create ticker"
$CLI pods wait ticker --timeout 5m >/dev/null || fail "ticker did not start"

log "a command every minute runs on its own"
$CLI schedules add ticker --name tick --cron "* * * * *" --command 'date >> /data/ticks; echo tick' || fail "add tick"
$CLI schedules add ticker --name tick --cron "@hourly" --restart 2>/dev/null && fail "duplicate task name accepted"
n=0
for i in $(seq 1 30); do
  n=$($CLI exec ticker -- sh -c 'wc -l < /data/ticks' 2>/dev/null | tr -d ' \r' || echo 0)
  [ "${n:-0}" -ge 2 ] && break; sleep 10
done
[ "${n:-0}" -ge 2 ] || fail "the minute task ran ${n:-0} times in 5 minutes"
$CLI schedules history ticker/tick
$CLI schedules history ticker/tick --json | jq -e '[.runs[] | select(.trigger=="schedule" and .ok)] | length >= 2' >/dev/null || fail "history has no scheduled runs"
$CLI schedules ls

log "run now, from the other server: output comes back"
out=$($CLI schedules run ticker/tick) || fail "run now"
echo "$out" | grep -q tick || fail "no output: $out"

log "a failing command is reported with its exit code"
$CLI schedules add ticker --name broken --cron "@daily" --command 'echo about to fail; exit 3' || fail "add broken"
$CLI schedules run ticker/broken && fail "failing task reported success"
$CLI schedules history ticker/broken --json | jq -e '.runs[0].exitCode == 3 and (.runs[0].output | test("about to fail"))' >/dev/null || fail "exit code or output missing"
$CLI schedules ls --json | jq -e '.schedules[] | select(.name=="broken") | .last.ok == false' >/dev/null || fail "last result not shown"

log "restart and snapshot tasks"
before=$($CLI pods get ticker --json | jq -r .status.startedAt)
$CLI schedules add ticker --name nightly-restart --cron "CRON_TZ=Europe/Oslo 0 5 * * *" --restart || fail "add restart"
$CLI schedules run ticker/nightly-restart || fail "run restart"
for i in $(seq 1 30); do
  after=$($CLI pods get ticker --json | jq -r '.status.startedAt // ""')
  [ -n "$after" ] && [ "$after" != "$before" ] && [ "$($CLI pods get ticker --json | jq -r .status.phase)" = running ] && break; sleep 3
done
[ "$after" != "$before" ] || fail "restart task did not restart the pod"
$CLI exec ticker -- test -s /data/ticks || fail "volume lost on restart"
$CLI schedules add ticker --name snap --cron "@weekly" --snapshot || fail "add snapshot"
$CLI schedules run ticker/snap || fail "run snapshot"
$CLI snapshots ls ticker | grep -q "scheduled: snap" || { $CLI snapshots ls ticker; fail "snapshot not taken"; }

log "a backup task without a backup plan explains what is missing"
$CLI schedules add ticker --name offsite --cron "@daily" --backup || fail "add backup"
out=$($CLI schedules run ticker/offsite 2>&1) && fail "backup without a plan succeeded"
echo "$out" | grep -q "backup plan" || fail "unclear error: $out"

log "switching off and removing"
$CLI schedules disable ticker/tick || fail "disable"
$CLI schedules ls --json | jq -e '.schedules[] | select(.name=="tick") | (.enabled == false and .next == null)' >/dev/null || fail "disabled task still has a next run"
c1=$($CLI exec ticker -- sh -c 'wc -l < /data/ticks' | tr -d ' \r'); sleep 75
c2=$($CLI exec ticker -- sh -c 'wc -l < /data/ticks' | tr -d ' \r')
[ "$c1" = "$c2" ] || fail "disabled task kept running ($c1 -> $c2)"
for t in tick broken nightly-restart snap offsite; do $CLI -y schedules rm ticker/$t >/dev/null || fail "rm $t"; done
[ "$($CLI schedules ls --json | jq '.schedules | length')" = 0 ] || fail "tasks left"

log "PASS: scheduled tasks run on the pod's server, report results and can be managed from any server"
