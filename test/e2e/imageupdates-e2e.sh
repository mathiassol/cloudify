#!/bin/bash
# Image updates on two fresh Ubuntu VMs: a newer image is detected, updates keep
# data, a broken image is rolled back with its data, and automatic updates run.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/imageupdates-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-images-e2e
NET=192.168.82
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
ip link show brimg >/dev/null 2>&1 || ip link add brimg type bridge
ip addr show brimg | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brimg
ip link set brimg up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyimg
delete table ip cfyimg
table ip cfyimg {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brimg" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brimg" accept; oifname "brimg" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brimg -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brimg -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brimg -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brimg -j ACCEPT 2>/dev/null || true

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
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapimg$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-img-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-img-%s-%s\nlocal-hostname: cfy-img-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:82:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brimg up
  qemu-system-x86_64 -name "cfy-img-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 4096 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:82:00:0$n" \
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
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name img >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self)|.name')
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')
$CLI nodes ls

log "a registry on the local network, and an app image in it"
RV=2.8.3
[ -x "$WORK/registry" ] || { curl -fsSL "https://github.com/distribution/distribution/releases/download/v$RV/registry_${RV}_linux_amd64.tar.gz" | tar -xz -C "$WORK" registry; }
rm -rf "$WORK/registry-data"
cat > "$WORK/registry.yml" <<YAML
version: 0.1
storage: {filesystem: {rootdirectory: $WORK/registry-data}, delete: {enabled: true}}
http: {addr: "$NET.1:5000"}
YAML
[ -f "$WORK/registry.pid" ] && kill "$(cat "$WORK/registry.pid")" 2>/dev/null || true
(setsid "$WORK/registry" serve "$WORK/registry.yml" >"$WORK/registry.log" 2>&1 & echo $! > "$WORK/registry.pid")
REG="$NET.1:5000"; IMG="$REG/app/web:stable"
for i in $(seq 1 20); do curl -s -o /dev/null "http://$REG/v2/" && break; sleep 1; done
$SSH root@$NET.11 'command -v skopeo >/dev/null || (apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq skopeo >/dev/null)' || fail "install skopeo"
publish() { # publish <source image>: makes it the app's :stable tag, prints its digest
  $SSH root@$NET.11 "skopeo copy -q --dest-tls-verify=false docker://$1 docker://$IMG && skopeo inspect --tls-verify=false --format '{{.Digest}}' docker://$IMG"
}
D1=$(publish docker.io/library/busybox:1.36) || fail "push 1.36"
$CLI -y registries add "$REG" --insecure >/dev/null || fail "registry"

log "a pod on the second server runs the app; it is up to date"
$CLI pods create web --image "$IMG" --node "$N2" -v data:/data --command 'date >> /data/boots; exec sleep 1d' >/dev/null || fail "create web"
$CLI pods wait web --timeout 5m >/dev/null || fail "web did not start"
$CLI images check web | tee /dev/stderr | grep -q "up to date" || fail "expected up to date"

log "a newer image appears in the registry"
D2=$(publish docker.io/library/busybox:1.37) || fail "push 1.37"
[ "$D1" != "$D2" ] || fail "test images have the same digest"
$CLI images check web | tee /dev/stderr | grep -q "UPDATE AVAILABLE" || fail "new image not detected"
$CLI images ls --updates | grep -q '^web ' || fail "images ls --updates does not list web"

log "update: snapshot, pull, restart; data stays"
$CLI exec web -- sh -c 'echo kept > /data/marker'
$CLI -y images update web || fail "update"
$CLI exec web -- busybox | head -1 | tee /dev/stderr | grep -q "v1.37" || fail "not running 1.37 after the update"
$CLI exec web -- cat /data/marker | grep -q kept || fail "data lost in the update"
[ "$($CLI exec web -- sh -c 'wc -l < /data/boots' | tr -d ' \r')" = 2 ] || fail "expected two boots"
$CLI snapshots ls web | grep -q "before image update" || fail "no snapshot before the update"

log "a broken image is rolled back, with its data"
$CLI exec web -- sh -c 'echo before-broken > /data/marker'
publish docker.io/library/hello-world:latest >/dev/null || fail "push broken"
$CLI images check web >/dev/null
out=$($CLI -y images update web 2>&1) && fail "broken update reported success: $out"
echo "$out"
echo "$out" | grep -q "rolled back" || fail "no rollback: $out"
$CLI pods wait web --timeout 5m >/dev/null || fail "web not running after the rollback"
$CLI exec web -- busybox | head -1 | grep -q "v1.37" || fail "not back on 1.37"
$CLI exec web -- cat /data/marker | grep -q before-broken || fail "data not restored to before the update"
$CLI images ls --json | jq -e '.images[] | select(.pod=="web") | .lastUpdate.rolledBack == true and .available == true' >/dev/null || fail "rollback not recorded"

log "switch back to the image from before the last good update"
$CLI -y images rollback web || fail "manual rollback"
for i in $(seq 1 60); do $CLI exec web -- busybox 2>/dev/null | head -1 | grep -q "v1.36" && break; sleep 3; done
$CLI exec web -- busybox | head -1 | grep -q "v1.36" || fail "not on 1.36 after the rollback"

log "automatic updates"
publish docker.io/library/busybox:1.37 >/dev/null || fail "push 1.37 again"
$CLI images policy web --auto || fail "policy auto"
$CLI images check web >/dev/null
auto='.images[] | select(.pod=="web") | (.updating | not) and .lastUpdate.trigger == "auto" and .lastUpdate.ok'
for i in $(seq 1 60); do $CLI images ls --json | jq -e "$auto" >/dev/null && break; sleep 5; done
$CLI images ls --json | jq -e "$auto" >/dev/null || { $CLI images ls; fail "no automatic update within 5 minutes"; }
$CLI exec web -- busybox | head -1 | grep -q "v1.37" || fail "not on 1.37 after the automatic update"
$CLI images policy web --off >/dev/null && $CLI images ls | grep '^web ' | grep -q "checks off" || fail "policy off"

kill "$(cat "$WORK/registry.pid")" 2>/dev/null || true
log "PASS: image updates detect new images, keep data, roll back broken images and run automatically"
