#!/bin/bash
# Advanced container options on fresh Ubuntu VMs: capabilities, sysctls, ulimits,
# hosts, read-only root, init, devices, host network and privileged mode.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/advanced-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-advanced-e2e
NET=192.168.83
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
ip link show bradv >/dev/null 2>&1 || ip link add bradv type bridge
ip addr show bradv | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev bradv
ip link set bradv up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyadv
delete table ip cfyadv
table ip cfyadv {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "bradv" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "bradv" accept; oifname "bradv" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i bradv -j ACCEPT 2>/dev/null || iptables -I FORWARD -i bradv -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o bradv -j ACCEPT 2>/dev/null || iptables -I FORWARD -o bradv -j ACCEPT 2>/dev/null || true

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
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapadv$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-adv-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-adv-%s-%s\nlocal-hostname: cfy-adv-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:83:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master bradv up
  qemu-system-x86_64 -name "cfy-adv-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 4096 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:83:00:0$n" \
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
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name adv >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self)|.name')
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')
$CLI nodes ls

BB=busybox:1.36
ex() { $CLI exec "$@"; }
pod() { # pod <name> <flags...>: create on server 1 and wait
  local n=$1; shift
  $CLI pods create "$n" --image $BB --node "$N1" "$@" >/dev/null || fail "create $n"
  $CLI pods wait "$n" --timeout 5m >/dev/null || { $CLI pods get "$n"; fail "$n did not start"; }
}

log "a plain pod for comparison"
pod plain --command 'exec sleep 1d'
ex plain -- ip link add d0 type dummy 2>/dev/null && fail "plain pod can add links without NET_ADMIN"
ex plain -- test -c /dev/net/tun 2>/dev/null && fail "plain pod sees /dev/net/tun"

log "capabilities, sysctls, ulimits, extra hosts, devices"
pod opts --command 'exec sleep 1d' --cap-add NET_ADMIN --sysctl net.core.somaxconn=1024 --ulimit nofile=1024:2048 \
  --add-host db.lan:10.1.2.3 --device /dev/net/tun
ex opts -- ip link add d0 type dummy || fail "NET_ADMIN not added"
[ "$(ex opts -- cat /proc/sys/net/core/somaxconn | tr -d '\r')" = 1024 ] || fail "sysctl not applied"
[ "$(ex opts -- sh -c 'ulimit -n' | tr -d '\r')" = 1024 ] || fail "soft nofile"
[ "$(ex opts -- sh -c 'ulimit -Hn' | tr -d '\r')" = 2048 ] || fail "hard nofile"
ex opts -- grep -q "10.1.2.3.*db.lan" /etc/hosts || fail "extra host missing"
ex opts -- test -c /dev/net/tun || fail "device not passed"
$CLI pods get opts --json | jq -e '.advanced.capAdd == ["NET_ADMIN"]' >/dev/null || fail "options not stored"

log "editing other settings keeps the options"
$CLI pods edit opts --memory 256 >/dev/null || fail "edit"
$CLI pods wait opts --timeout 5m >/dev/null || fail "opts after edit"
ex opts -- ip link add d1 type dummy || fail "NET_ADMIN lost on edit"

log "read-only root, volumes stay writable"
pod ro --command 'exec sleep 1d' --read-only -v data:/data
ex ro -- touch /x 2>/dev/null && fail "root is writable"
ex ro -- touch /data/x || fail "volume not writable"

log "init reaps zombies"
zombies() { ex "$1" -- sh -c '(sleep 0.2 & exec true) ; (sleep 0.2 & exec true) ; sleep 1; ps -o stat | grep -c "^Z" || true' | tr -d '\r'; }
pod noinit --command 'exec sleep 1d'
pod withinit --command 'exec sleep 1d' --init
[ "$(zombies noinit)" -ge 1 ] || echo "note: no zombies without init either (runtime reaps)"
[ "$(zombies withinit)" = 0 ] || fail "zombies left with init"
ex withinit -- cat /proc/1/cmdline | tr '\0' ' ' | grep -q "pod-init" || fail "process 1 is not the init"

log "host network"
pod hostnet --command 'exec httpd -f -p 18080 -h /etc' --host-network
$SSH root@$NET.11 'curl -sf -m 5 http://127.0.0.1:18080/hosts' >/dev/null || fail "host-network pod not reachable on the server"
ex hostnet -- ip -o link | grep -q eth0 || fail "host-network pod does not see the server's eth0"
$CLI pods create hn2 --image $BB --host-network --project p1 >/dev/null 2>&1 && fail "host network accepted in a project"

log "privileged"
pod priv --command 'exec sleep 1d' --privileged
ex priv -- sh -c 'mkdir -p /tmp/m && mount -t tmpfs none /tmp/m' || fail "privileged pod cannot mount"
ex plain -- sh -c 'mkdir -p /tmp/m && mount -t tmpfs none /tmp/m' 2>/dev/null && fail "plain pod can mount"

log "compose: a home-automation style service with host network and a device"
mkdir -p "$WORK/apps/ha"
cat > "$WORK/apps/ha/compose.yaml" <<YAML
services:
  hub:
    image: $BB
    command: ["sh", "-c", "exec httpd -f -p 18123 -h /etc"]
    network_mode: host
    devices: ["/dev/net/tun:/dev/net/tun"]
    cap_add: [NET_ADMIN]
    init: true
YAML
out=$($CLI -y compose up -f "$WORK/apps/ha/compose.yaml" -p ha --node "$N1" 2>&1) || fail "compose up: $out"
echo "$out" | grep -q "advanced container options" || fail "no warning about advanced options: $out"
$CLI pods wait ha-hub --timeout 5m >/dev/null || fail "ha-hub did not start"
$SSH root@$NET.11 'curl -sf -m 5 http://127.0.0.1:18123/hosts' >/dev/null || fail "compose host-network service not reachable"
ex ha-hub -- test -c /dev/net/tun || fail "compose device missing"

log "PASS: advanced container options work and are kept"
