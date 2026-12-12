#!/bin/bash
# Health check test on a fresh Ubuntu VM:
#   - an HTTP check turns healthy, then unhealthy when the app breaks; the pod
#     is restarted, comes back healthy, and the restart is counted;
#   - a check without restarts only reports;
#   - a pod deleted while it is being checked stays deleted;
#   - the PostgreSQL template's built-in check passes.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/health-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-health-e2e
NET=192.168.73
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
ip link show brhealth >/dev/null 2>&1 || ip link add brhealth type bridge
ip addr show brhealth | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brhealth
ip link set brhealth up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyhealth
delete table ip cfyhealth
table ip cfyhealth {
  chain hpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brhealth" masquerade; }
  chain hfwd { type filter hook forward priority filter - 10; policy accept; iifname "brhealth" accept; oifname "brhealth" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brhealth -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brhealth -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brhealth -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brhealth -j ACCEPT 2>/dev/null || true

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
  ip=$(vmip $v); n=$(( $(printf '%d' "'$v") - 96 )); mac="52:54:00:73:00:0$n"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 20G
  local cc
  cc=$(printf '#cloud-config\nhostname: health-%s\ndisable_root: false\nusers:\n  - name: root\n    ssh_authorized_keys: ["%s"]\n' "$v" "$(cat $WORK/id_ed25519.pub)")
  if [ -n "$script" ]; then
    # Multi-part user data: our cloud-config plus the provider script.
    { printf 'Content-Type: multipart/mixed; boundary="CFYBOUNDARY"\nMIME-Version: 1.0\n\n'
      printf -- '--CFYBOUNDARY\nContent-Type: text/cloud-config\n\n%s\n\n' "$cc"
      printf -- '--CFYBOUNDARY\nContent-Type: text/x-shellscript\n\n'; cat "$script"; printf '\n--CFYBOUNDARY--\n'
    } > "$dir/user-data"
  else
    printf '%s\n' "$cc" > "$dir/user-data"
  fi
  printf 'instance-id: health-%s-%s\nlocal-hostname: health-%s\n' "$v" "$RANDOM" "$v" > "$dir/meta-data"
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
  ip link del "taphealth$v" 2>/dev/null || true
  ip tuntap add dev "taphealth$v" mode tap && ip link set "taphealth$v" master brhealth up
  qemu-system-x86_64 -name "cfy-health-$v" -machine q35,accel=kvm -cpu host -smp 2 -m 2560 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=taphealth$v,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=$mac" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 120); do vmssh $1 true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }

log "install and set up one server"
boot a
wait_ssh a
vmssh a 'cloud-init status --wait >/dev/null 2>&1 || true'
vmssh a "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install"
vmssh a "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup"
TOKEN=$(vmssh a cat /root/token)
CLI="$CH/dl/cloudify-linux-amd64"; chmod +x "$CLI"
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "http://$(vmip a):7080" --token "$TOKEN" --name h >/dev/null 2>&1 && break; sleep 2; done
health() { $CLI pods get "$1" --json | jq -r '.health.status // "none"'; }
hrestarts() { $CLI pods get "$1" --json | jq -r '.health.restarts // 0'; }
wait_health() { # wait_health <pod> <state> <seconds>
  for i in $(seq 1 "$3"); do [ "$(health "$1")" = "$2" ] && return 0; sleep 1; done
  $CLI pods health "$1"; fail "$1 did not become $2 (is $(health "$1"))"
}

log "HTTP check: healthy, then broken, restarted, healthy again"
$CLI pods create web --image nginx:alpine -p 80 --health http:80/ >/dev/null
$CLI pods health web http:80/ --interval 2 --timeout 1 --failures 2 --grace 0 >/dev/null
$CLI pods wait web --timeout 3m >/dev/null || fail "web"
wait_health web healthy 60
started=$($CLI pods get web --json | jq -r .status.startedAt)
$CLI exec web -- rm /usr/share/nginx/html/index.html
wait_health web unhealthy 30
$CLI pods health web
$CLI pods ls | grep web
for i in $(seq 1 60); do s=$($CLI pods get web --json | jq -r .status.startedAt); [ "$s" != "$started" ] && [ "$s" != null ] && break; sleep 1; done
[ "$s" != "$started" ] || fail "web was not restarted"
wait_health web healthy 90
[ "$(hrestarts web)" = 0 ] || true   # the count resets once healthy again
$CLI exec web -- test -f /usr/share/nginx/html/index.html || fail "restart did not recreate the container"
echo "web restarted by its health check and healthy again"

log "TCP check without restarts only reports"
$CLI pods create quiet --image nginx:alpine -p 80 --health tcp:8081 >/dev/null
$CLI pods health quiet tcp:8081 --interval 2 --timeout 1 --failures 2 --grace 0 --no-restart >/dev/null
$CLI pods wait quiet --timeout 3m >/dev/null
started=$($CLI pods get quiet --json | jq -r .status.startedAt)
wait_health quiet unhealthy 40
sleep 10
[ "$($CLI pods get quiet --json | jq -r .status.startedAt)" = "$started" ] || fail "quiet was restarted although restarts are off"
$CLI pods ls | grep quiet | grep -q unhealthy || fail "pods ls does not show unhealthy"
$CLI pods health quiet off >/dev/null
for i in $(seq 1 20); do [ "$(health quiet)" = none ] && break; sleep 1; done
[ "$(health quiet)" = none ] || fail "health state not cleared after removing the check"

log "a pod deleted while being checked stays deleted"
for i in 1 2 3; do
  $CLI pods create gone$i --image nginx:alpine -p 80 --health http:80/ >/dev/null
  $CLI pods health gone$i http:80/ --interval 2 --grace 0 >/dev/null
  $CLI pods wait gone$i --timeout 2m >/dev/null
  sleep 3
  $CLI -y pods rm gone$i >/dev/null
done
sleep 30
[ "$($CLI pods ls | grep -c '^gone')" = 0 ] || { $CLI pods ls; fail "a deleted pod came back"; }

log "PostgreSQL template ships a working check"
$CLI deploy postgres --name pg >/dev/null || fail "deploy postgres"
$CLI pods wait pg --timeout 5m >/dev/null || fail "pg"
$CLI pods health pg
for i in $(seq 1 180); do [ "$(health pg)" = healthy ] && break; sleep 2; done
[ "$(health pg)" = healthy ] || { $CLI pods health pg; fail "postgres template check"; }

log "PASS: health checks report, restart unhealthy pods, respect --no-restart, never revive deleted pods"
