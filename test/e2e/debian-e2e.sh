#!/bin/bash
# Debian 13 provider-script test (variant of provision-e2e.sh): the setup
# script runs as cloud-init user data and the server is hard-reset while the
# first package install is running (like a provider rebooting at the end of
# its installation). It must repair dpkg on the next boot and join; a manual
# join command run at the same time must wait instead of colliding.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/debian-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-deb-e2e
NET=192.168.78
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
ip link show brdeb >/dev/null 2>&1 || ip link add brdeb type bridge
ip addr show brdeb | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brdeb
ip link set brdeb up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfydeb
delete table ip cfydeb
table ip cfydeb {
  chain debpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brdeb" masquerade; }
  chain debfwd { type filter hook forward priority filter - 10; policy accept; iifname "brdeb" accept; oifname "brdeb" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brdeb -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brdeb -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brdeb -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brdeb -j ACCEPT 2>/dev/null || true

CH="$REPO/dist/test-channel"
[ -f "$CH/dl/manifest.json" ] || fail "run test/e2e/build-test-releases.sh first"
mkdir -p "$WORK/www/dl"
cp "$REPO/scripts/install.sh" "$WORK/www/install.sh"
cp "$CH"/dl/* "$WORK/www/dl/"
TESTPUB=$(cat "$CH/test-key.pub")
(cd "$WORK/www" && setsid python3 -m http.server 8000 --bind $NET.1 >/dev/null 2>&1 & echo $! > "$WORK/http.pid")
[ -f "$WORK/base.img" ] || curl -fsSL -o "$WORK/base.img" https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2
[ -f "$WORK/id_ed25519" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_ed25519"
SSHO="-i $WORK/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -o ServerAliveInterval=5 -o ServerAliveCountMax=3"
vmip() { case $1 in a) echo $NET.11;; b) echo $NET.12;; c) echo $NET.13;; esac; }
vmssh() { local v=$1; shift; ssh $SSHO root@"$(vmip $v)" "$@"; }

boot() { # boot <vm> [extra user-data script]
  local v=$1 script=${2:-} dir="$WORK/vm$1" ip mac n
  ip=$(vmip $v); n=$(( $(printf '%d' "'$v") - 96 )); mac="52:54:00:78:00:0$n"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/base.img" "$dir/disk.qcow2" 20G
  local cc
  cc=$(printf '#cloud-config\nhostname: deb-%s\ndisable_root: false\nusers:\n  - name: root\n    ssh_authorized_keys: ["%s"]\n' "$v" "$(cat $WORK/id_ed25519.pub)")
  if [ -n "$script" ]; then
    # Multi-part user data: our cloud-config plus the provider script.
    { printf 'Content-Type: multipart/mixed; boundary="CFYBOUNDARY"\nMIME-Version: 1.0\n\n'
      printf -- '--CFYBOUNDARY\nContent-Type: text/cloud-config\n\n%s\n\n' "$cc"
      printf -- '--CFYBOUNDARY\nContent-Type: text/x-shellscript\n\n'; cat "$script"; printf '\n--CFYBOUNDARY--\n'
    } > "$dir/user-data"
  else
    printf '%s\n' "$cc" > "$dir/user-data"
  fi
  printf 'instance-id: deb-%s-%s\nlocal-hostname: deb-%s\n' "$v" "$RANDOM" "$v" > "$dir/meta-data"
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
  ip link del "tapdeb$v" 2>/dev/null || true
  ip tuntap add dev "tapdeb$v" mode tap && ip link set "tapdeb$v" master brdeb up
  qemu-system-x86_64 -name "cfy-deb-$v" -machine q35,accel=kvm -cpu host -smp 2 -m 2560 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=tapdeb$v,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=$mac" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 120); do vmssh $1 true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }

log "server A: install + setup"
boot a
wait_ssh a
vmssh a 'cloud-init status --wait >/dev/null 2>&1 || true'
vmssh a "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install A"
vmssh a "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup A"
TOKEN=$(vmssh a cat /root/token)
API="http://$(vmip a):7080/api/v1"
for i in $(seq 1 60); do curl -fsS "$API/healthz" >/dev/null 2>&1 && break; sleep 2; done
api() { curl -fsS -X "$1" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' ${3:+-d "$3"} "$API$2"; }

log "setup script"
api POST /cluster/join-tokens '{"script":true,"name":"netcup","maxUses":1,"expiresInMinutes":1440}' | jq -r .script > "$WORK/script.sh"
wc -c "$WORK/script.sh"

log "server B (Debian 13): setup script as user data; hard reset during the first package install"
boot b "$WORK/script.sh"
wait_ssh b
for i in $(seq 1 300); do vmssh b 'pgrep -x dpkg >/dev/null' 2>/dev/null && break; sleep 1; done
vmssh b 'pgrep -a dpkg | head -2; tail -n 2 /var/log/cloudify-install.log' || true
vmssh b 'echo b > /proc/sysrq-trigger' || true
echo "hard reset while dpkg was running"
sleep 15
wait_ssh b
vmssh b 'ls /var/lib/dpkg/updates/ | head -3; dpkg --audit | head -3' || true

log "a manual join command at the same time (like running it by hand)"
JOIN=$(api POST /cluster/join-tokens '{}' | jq -r .command)
vmssh b "${JOIN/sudo bash/bash}" > "$WORK/manual.log" 2>&1 || true
tail -n 6 "$WORK/manual.log"

log "B must repair dpkg and join"
for i in $(seq 1 150); do
  n=$(api GET /nodes | jq '[.nodes[]|select(.online)]|length')
  [ "$n" -ge 2 ] && break; sleep 4
done
[ "$n" -ge 2 ] || fail "B did not join after the interrupted install"
api GET /nodes | jq -r '.nodes[]|"\(.name) online=\(.online) os=\(.hardware.os)"'
vmssh b 'grep -c "" /var/log/cloudify-setup.log; dpkg --audit | wc -l' || true
grep -qiE "already installed|already running|waiting|part of your Cloudify cluster" "$WORK/manual.log" || fail "manual run should have waited or found Cloudify installed"

log "PASS: Debian 13 recovers from an interrupted install and joins; concurrent manual run is safe"
