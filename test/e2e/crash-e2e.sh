#!/bin/bash
# Crash durability test: a fresh server finishes setup and is hard-reset
# immediately, without flushing disks (like a power cut or a provider reboot).
# After the reboot its configuration, keys and service must be intact and
# Cloudify must be running.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/provision-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-crash-e2e
NET=192.168.75
mkdir -p "$WORK/www"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"; for v in b c; do echo "--- $v setup log"; vmssh $v 'tail -n 30 /var/log/cloudify-setup.log' 2>/dev/null || true; done; exit 1; }

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
[ -e /dev/kvm ] || fail "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh; do command -v $b >/dev/null || NEED=1; done
[ -z "${NEED:-}" ] || apt-get install -y -qq qemu-system-x86 qemu-utils genisoimage python3 jq openssh-client >/dev/null
for v in a b c; do [ -f "$WORK/vm$v/qemu.pid" ] && kill -9 "$(cat "$WORK/vm$v/qemu.pid")" 2>/dev/null || true; done
[ -f "$WORK/http.pid" ] && kill "$(cat "$WORK/http.pid")" 2>/dev/null || true
sleep 1
ip link show brcrash >/dev/null 2>&1 || ip link add brcrash type bridge
ip addr show brcrash | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brcrash
ip link set brcrash up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfycrash
delete table ip cfycrash
table ip cfycrash {
  chain crashpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brcrash" masquerade; }
  chain crashfwd { type filter hook forward priority filter - 10; policy accept; iifname "brcrash" accept; oifname "brcrash" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brcrash -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brcrash -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brcrash -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brcrash -j ACCEPT 2>/dev/null || true

CH="$REPO/dist/test-channel"
[ -f "$CH/dl/manifest.json" ] || fail "run test/e2e/build-test-releases.sh first"
mkdir -p "$WORK/www/dl"
cp "$REPO/scripts/install.sh" "$WORK/www/install.sh"
cp "$CH"/dl/* "$WORK/www/dl/"
TESTPUB=$(cat "$CH/test-key.pub")
(cd "$WORK/www" && setsid python3 -m http.server 8000 --bind $NET.1 >/dev/null 2>&1 & echo $! > "$WORK/http.pid")
[ -f "$WORK/noble.img" ] || cp /root/cfy-prov-e2e/noble.img "$WORK/noble.img" 2>/dev/null || curl -fsSL -o "$WORK/noble.img" https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img
[ -f "$WORK/id_ed25519" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_ed25519"
SSHO="-i $WORK/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -o ServerAliveInterval=5 -o ServerAliveCountMax=3"
vmip() { case $1 in a) echo $NET.11;; b) echo $NET.12;; c) echo $NET.13;; esac; }
vmssh() { local v=$1; shift; ssh $SSHO root@"$(vmip $v)" "$@"; }

boot() { # boot <vm> [extra user-data script]
  local v=$1 script=${2:-} dir="$WORK/vm$1" ip mac n
  ip=$(vmip $v); n=$(( $(printf '%d' "'$v") - 96 )); mac="52:54:00:75:00:0$n"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 20G
  local cc
  cc=$(printf '#cloud-config\nhostname: crash-%s\ndisable_root: false\nusers:\n  - name: root\n    ssh_authorized_keys: ["%s"]\n' "$v" "$(cat $WORK/id_ed25519.pub)")
  if [ -n "$script" ]; then
    # Multi-part user data: our cloud-config plus the provider script.
    { printf 'Content-Type: multipart/mixed; boundary="CFYBOUNDARY"\nMIME-Version: 1.0\n\n'
      printf -- '--CFYBOUNDARY\nContent-Type: text/cloud-config\n\n%s\n\n' "$cc"
      printf -- '--CFYBOUNDARY\nContent-Type: text/x-shellscript\n\n'; cat "$script"; printf '\n--CFYBOUNDARY--\n'
    } > "$dir/user-data"
  else
    printf '%s\n' "$cc" > "$dir/user-data"
  fi
  printf 'instance-id: crash-%s-%s\nlocal-hostname: crash-%s\n' "$v" "$RANDOM" "$v" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "$mac"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "tapcrash$v" 2>/dev/null || true
  ip tuntap add dev "tapcrash$v" mode tap && ip link set "tapcrash$v" master brcrash up
  qemu-system-x86_64 -name "cfy-crash-$v" -machine q35,accel=kvm -cpu host -smp 2 -m 2560 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=tapcrash$v,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=$mac" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 120); do vmssh $1 true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }

log "install, setup, then an immediate hard reset (no disk flush)"
boot a
wait_ssh a
vmssh a 'cloud-init status --wait >/dev/null 2>&1 || true'
vmssh a "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install"
vmssh a "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token >/dev/null && echo b > /proc/sysrq-trigger" || true
echo "hard reset right after setup"
sleep 15
wait_ssh a
vmssh a 'ls -la /etc/cloudify/cloudifyd.json /var/lib/cloudify/keys/ /etc/systemd/system/cloudifyd.service | head -12'
vmssh a '[ -s /etc/cloudify/cloudifyd.json ]' || fail "config is empty after the crash"
vmssh a 'for f in /var/lib/cloudify/keys/*; do [ -s "$f" ] || { echo "empty: $f"; exit 1; }; done' || fail "a key file is empty after the crash"
vmssh a '[ -s /etc/systemd/system/cloudifyd.service ]' || fail "unit file is empty after the crash"
for i in $(seq 1 60); do curl -fsS "http://$(vmip a):7080/api/v1/healthz" >/dev/null 2>&1 && break; sleep 2; done
curl -fsS "http://$(vmip a):7080/api/v1/healthz" >/dev/null || fail "Cloudify not running after the crash"
vmssh a 'systemctl is-active cloudifyd'
log "PASS: setup survives a hard reset right after finishing"
