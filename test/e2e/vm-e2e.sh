#!/bin/bash
# Fresh-server end-to-end test: boots two Ubuntu 24.04 VMs with KVM, installs
# Cloudify with the one-line installer, joins the second server, exercises
# pods across nodes, then kills the first server and checks the cluster keeps
# working (including restoring a pod from a snapshot on the survivor).
#
# Run as root on a Linux host with KVM (e.g. WSL2):  bash test/e2e/vm-e2e.sh <repo-dir>
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-e2e
NET=192.168.77
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"; exit 1; }

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
[ -e /dev/kvm ] || fail "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh; do command -v $b >/dev/null || NEED=1; done; [ -z "${NEED:-}" ] || apt-get install -y -qq qemu-system-x86 qemu-utils genisoimage python3 jq openssh-client >/dev/null
ip link show bre2e >/dev/null 2>&1 || ip link add bre2e type bridge
ip addr show bre2e | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev bre2e
ip link set bre2e up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfye2e
delete table ip cfye2e
table ip cfye2e {
  chain e2epost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "bre2e" masquerade; }
  chain e2efwd { type filter hook forward priority filter - 10; policy accept; iifname "bre2e" accept; oifname "bre2e" ct state established,related accept; }
}
EOF

log "artifacts (signed test channel: bash test/e2e/build-test-releases.sh)"
CH="$REPO/dist/test-channel"
[ -f "$CH/dl/manifest.json" ] || fail "run test/e2e/build-test-releases.sh first"
cp "$REPO/scripts/install.sh" "$WORK/www/install.sh"
cp "$CH"/dl/* "$WORK/www/dl/"
CLI="$CH/dl/cloudify-linux-amd64"; chmod +x "$CLI"
TESTPUB=$(cat "$CH/test-key.pub")
pkill -f "http.server 8000" 2>/dev/null || true
(cd "$WORK/www" && setsid python3 -m http.server 8000 --bind "$NET.1" >/dev/null 2>&1 &)
[ -f "$WORK/noble.img" ] || curl -fsSL -o "$WORK/noble.img" https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img
[ -f "$WORK/id_ed25519" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_ed25519"
SSH="ssh -i $WORK/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5"

boot() { # boot <n>
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tape2e$1"
  pkill -f "cfy-e2e-$n " 2>/dev/null || true; sleep 1
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-e2e-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-e2e-%s-%s\nlocal-hostname: cfy-e2e-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:77:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master bre2e up
  qemu-system-x86_64 -name "cfy-e2e-$n" -machine q35,accel=kvm -cpu host -smp 4 -m 4096 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:77:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }

log "booting two fresh Ubuntu 24.04 servers"
boot 1; boot 2
wait_ssh "$NET.11"; wait_ssh "$NET.12"
$SSH root@$NET.11 'cloud-init status --wait >/dev/null 2>&1 || true'
$SSH root@$NET.12 'cloud-init status --wait >/dev/null 2>&1 || true'

log "server 1: one-line install"
$SSH root@$NET.11 "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" || fail "install on server 1"
$SSH root@$NET.11 "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" || fail "setup"
TOKEN=$($SSH root@$NET.11 cat /root/token)
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name n1 >/dev/null 2>&1 && break; sleep 2; done
$CLI whoami || fail "login"

log "pods on server 1 (container + gVisor sandbox)"
$CLI pods create web --image nginx:alpine -p 80 -v /usr/share/nginx/html
$CLI pods wait web --timeout 5m
echo '<h1>hello from cloudify</h1>' | $CLI files write web:/usr/share/nginx/html/index.html
$CLI exec web -- wget -qO- http://127.0.0.1/ | grep -q "hello from cloudify" || fail "web content"
$CLI pods create sb --isolation sandbox --image nginx:alpine -p 80
$CLI pods wait sb --timeout 3m || fail "sandbox pod did not start"
sleep 3
KERNEL=$($CLI exec sb -- sh -c 'dmesg 2>/dev/null | head -1') || fail "exec in gVisor sandbox"
echo "$KERNEL" | grep -qi gvisor || fail "sandbox is not running under gVisor: $KERNEL"
$CLI exec sb -- wget -qO- http://127.0.0.1/ | grep -qi nginx || fail "nginx in sandbox"
$CLI logs sb -n 20 | grep -qi "start worker" || fail "sandbox logs not captured"
echo "gVisor sandbox: OK ($KERNEL)"
$CLI snapshots schedule web --every 1 --keep 3 --copies 1 >/dev/null

log "server 2: join with the generated one-liner"
JOIN=$($CLI nodes add --json | jq -r .command)
echo "$JOIN"
$SSH root@$NET.12 "$JOIN" || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
$CLI nodes ls
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')

log "pod on server 2, driven through server 1 (forwarding)"
$CLI pods create web2 --image nginx:alpine -p 80 --node "$N2"
$CLI pods wait web2 --timeout 5m
$CLI exec web2 -- hostname | grep -q web2 || fail "exec forwarding"
echo 'served by server 2' | $CLI files write web2:/usr/share/nginx/html/index.html
$CLI endpoints add web2.local.test --pod web2 --port 80 --kind tcp --public-port 8081
sleep 3
curl -fsS "http://$NET.11:8081/" | grep -q "served by server 2" || fail "TCP endpoint via server 1 -> pod on server 2"
echo "TCP endpoint on server 1 reaches the pod on server 2: OK"

log "snapshot of web (server 1) copied to server 2"
$CLI snapshots take web
$CLI snapshots ls web

log "PULL THE PLUG on server 1"
kill -9 "$(cat $WORK/vm1/qemu.pid)"
sleep 5
$CLI login "http://$NET.12:7080" --token "$TOKEN" --name n2 >/dev/null || fail "login to survivor with replicated token"
for i in $(seq 1 30); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 1 ] && break; sleep 2; done
[ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 1 ] || fail "dead server still reported online"
echo "dead server detected as offline: OK"
$CLI nodes ls
$CLI pods ls
$CLI exec web2 -- wget -qO- http://127.0.0.1/ | grep -q "served by server 2" || fail "pod on survivor"
$CLI users ls >/dev/null || fail "users on survivor"

log "restore web onto server 2 from its snapshot"
$CLI snapshots restore web --node "$N2" --yes
$CLI pods wait web --timeout 5m
$CLI exec web -- wget -qO- http://127.0.0.1/ | grep -q "hello from cloudify" || fail "restored data"
echo "web restored on server 2 with its data: OK"

log "PASS — fresh install, join, cross-node forwarding, node loss and restore all work"
