#!/bin/bash
# Update-system end-to-end test on two fresh Ubuntu VMs (run as root with KVM):
#   bash test/e2e/build-test-releases.sh && bash test/e2e/update-e2e.sh
# Installs 0.1.0, then while continuously probing a pod endpoint and the API:
#   - rolling update to 0.1.1                     -> both servers updated, pod never interrupted
#   - update to 0.1.2 (fails health checks)       -> first server rolled back automatically, plan stops
#   - update to 0.1.3 (crashes on start)          -> guard rolls back automatically
#   - rollback                                    -> previous version restored instantly
set -euo pipefail
REPO="$(cd "$(dirname "$0")/../.." && pwd)"
CH="$REPO/dist/test-channel"
WORK=/root/cfy-upd
NET=192.168.78
mkdir -p "$WORK"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"; exit 1; }
[ -f "$CH/releases/index.json" ] || fail "run test/e2e/build-test-releases.sh first"

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
ip link show brupd >/dev/null 2>&1 || ip link add brupd type bridge
ip addr show brupd | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brupd
ip link set brupd up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyupd
delete table ip cfyupd
table ip cfyupd {
  chain p { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brupd" masquerade; }
  chain f { type filter hook forward priority filter - 10; policy accept; iifname "brupd" accept; oifname "brupd" ct state established,related accept; }
}
EOF
rm -rf "$WORK/www"; mkdir -p "$WORK/www"
cp -r "$CH/releases" "$CH/dl" "$WORK/www/"
cp "$REPO/scripts/install.sh" "$WORK/www/install.sh"
pkill -f "http.server 8001" 2>/dev/null || true
(cd "$WORK/www" && setsid python3 -m http.server 8001 --bind "$NET.1" >/dev/null 2>&1 &)
IMG=/root/cfy-e2e/noble.img
[ -f "$IMG" ] || { mkdir -p /root/cfy-e2e; curl -fsSL -o "$IMG" https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img; }
[ -f "$WORK/id" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/id"
SSH="ssh -i $WORK/id -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5"
CLI="$CH/releases/0.1.0/cloudify-linux-amd64"; chmod +x "$CLI"
TESTPUB=$(cat "$CH/test-key.pub")

boot() {
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapupd$1"
  pkill -f "cfy-upd-$n " 2>/dev/null || true; sleep 1
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$IMG" "$dir/disk.qcow2" 25G
  printf '#cloud-config\nhostname: cfy-upd-%s\ndisable_root: false\nusers:\n  - name: root\n    ssh_authorized_keys: ["%s"]\n' "$n" "$(cat $WORK/id.pub)" > "$dir/user-data"
  printf 'instance-id: cfy-upd-%s-%s\nlocal-hostname: cfy-upd-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  printf 'version: 2\nethernets:\n  eth0:\n    match: {macaddress: "52:54:00:78:00:0%s"}\n    set-name: eth0\n    addresses: [%s/24]\n    routes: [{to: default, via: %s.1}]\n    nameservers: {addresses: [1.1.1.1]}\n' "$n" "$ip" "$NET" > "$dir/network-config"
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brupd up
  qemu-system-x86_64 -name "cfy-upd-$n" -machine q35,accel=kvm -cpu host -smp 4 -m 4096 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:78:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh $1"; }
# Point a node at the test channel, trust the test key, short probation.
use_channel() {
  $SSH root@"$1" "python3 - <<'PY'
import json
p='/etc/cloudify/cloudifyd.json'; c=json.load(open(p))
c['updateUrl']='http://$NET.1:8001/releases'; c['updateKeys']=['$TESTPUB']; c['updateProbationSeconds']=45
json.dump(c,open(p,'w'),indent=2)
PY
systemctl restart cloudifyd"
}
versions() { $CLI system status --json | jq -r '[.nodes[]|.name+"="+.version]|join(" ")'; }

log "booting two fresh servers"
boot 1; boot 2
wait_ssh "$NET.11"; wait_ssh "$NET.12"
for ip in "$NET.11" "$NET.12"; do $SSH root@$ip 'cloud-init status --wait >/dev/null 2>&1 || true'; done

log "install 0.1.0 on server 1"
$SSH root@$NET.11 "curl -fsSL http://$NET.1:8001/install.sh | CLOUDIFY_URL=http://$NET.1:8001 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" || fail install
$SSH root@$NET.11 "cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" || fail setup
use_channel "$NET.11"
TOKEN=$($SSH root@$NET.11 cat /root/token)
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name n1 >/dev/null 2>&1 && break; sleep 2; done
$SSH root@$NET.11 'readlink /usr/local/bin/cloudifyd'

log "workload: nginx pod with a TCP endpoint (kernel forwarding)"
$CLI pods create web --image nginx:alpine -p 80 -v /usr/share/nginx/html >/dev/null
$CLI pods wait web --timeout 5m >/dev/null
echo 'still serving' | $CLI files write web:/usr/share/nginx/html/index.html
$CLI endpoints add web.local.test --pod web --port 80 --kind tcp --public-port 8081 >/dev/null
sleep 3
curl -fsS "http://$NET.11:8081/" | grep -q "still serving" || fail "endpoint not serving"

log "join server 2"
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail join
use_channel "$NET.12"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
sleep 5
echo "versions: $(versions)"

log "start probes (pod endpoint + API, every 200ms)"
rm -f "$WORK"/probe-*.log
( while true; do if curl -fsS -m 2 "http://$NET.11:8081/" >/dev/null 2>&1; then echo "$(date +%s.%N) ok"; else echo "$(date +%s.%N) FAIL"; fi; sleep 0.2; done ) > "$WORK/probe-pod.log" 2>&1 &
PPOD=$!
( while true; do if curl -fsS -m 2 "http://$NET.12:7080/api/v1/healthz" >/dev/null 2>&1 || curl -fsS -m 2 "http://$NET.11:7080/api/v1/healthz" >/dev/null 2>&1; then echo "$(date +%s.%N) ok"; else echo "$(date +%s.%N) FAIL"; fi; sleep 0.2; done ) > "$WORK/probe-api.log" 2>&1 &
PAPI=$!
lab_on_exit 'kill $PPOD $PAPI 2>/dev/null || true'

log "check: what does Cloudify tell the user?"
$CLI system check

log "rolling update 0.1.0 -> 0.1.1"
$CLI system update 0.1.1 --yes || fail "update to 0.1.1"
V=$(versions); echo "versions: $V"
echo "$V" | grep -q "cfy-upd-1=0.1.1" && echo "$V" | grep -q "cfy-upd-2=0.1.1" || fail "not all servers on 0.1.1"
$SSH root@$NET.11 'readlink /usr/local/bin/cloudifyd; ls /var/lib/cloudify/versions; systemctl is-active cloudify-tunnel 2>/dev/null || true'

log "update to 0.1.2 (unhealthy build) -> must roll back automatically"
if $CLI system update 0.1.2 --yes; then fail "unhealthy update reported success"; fi
V=$(versions); echo "versions: $V"
echo "$V" | grep -q "0.1.2" && fail "a server stayed on the unhealthy version"
$CLI system status --json | jq -r '.history[0] | "history: \(.nodeName) \(.from)->\(.to) \(.result): \(.reason)"'

log "update to 0.1.3 (crashes on start) -> guard must roll back"
if $CLI system update 0.1.3 --yes; then fail "crashing update reported success"; fi
V=$(versions); echo "versions: $V"
echo "$V" | grep -q "0.1.3" && fail "a server stayed on the crashing version"
$CLI system status --json | jq -r '.history[0] | "history: \(.nodeName) \(.from)->\(.to) \(.result): \(.reason)"'

log "rollback to the previous version (0.1.0, kept on standby)"
$CLI system rollback --yes || fail rollback
V=$(versions); echo "versions: $V"
echo "$V" | grep -q "cfy-upd-1=0.1.0" || fail "rollback did not restore 0.1.0"

log "pod and data survived everything"
curl -fsS "http://$NET.11:8081/" | grep -q "still serving" || fail "pod not serving after updates"
$CLI pods ls

kill $PPOD $PAPI 2>/dev/null || true
sleep 1
count() { grep -c "$2" "$WORK/$1" || true; }
log "measured downtime during all updates and rollbacks"
echo "pod endpoint:  $(count probe-pod.log FAIL) failed of $(wc -l < $WORK/probe-pod.log) probes"
echo "console/API:   $(count probe-api.log FAIL) failed of $(wc -l < $WORK/probe-api.log) probes (either server answering)"
[ "$(count probe-pod.log FAIL)" -le 1 ] || fail "pod endpoint was interrupted during updates"
log "PASS — rolling update, automatic rollbacks (unhealthy + crash), manual rollback, workload uninterrupted"
