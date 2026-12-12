#!/bin/bash
# Provider setup script test: three fresh Ubuntu VMs.
#   A: installed and set up normally (LAN mode).
#   B: gets a setup script as cloud-init user data (how most cloud providers
#      run "custom scripts"): it must install Cloudify and join by itself.
#   C: runs an approval-required setup script without starting it (like an
#      installer chroot), then reboots: it must set itself up on first boot,
#      wait for approval, and join once approved.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/provision-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-prov-e2e
NET=192.168.79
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
ip link show brprov >/dev/null 2>&1 || ip link add brprov type bridge
ip addr show brprov | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brprov
ip link set brprov up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyprov
delete table ip cfyprov
table ip cfyprov {
  chain provpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brprov" masquerade; }
  chain provfwd { type filter hook forward priority filter - 10; policy accept; iifname "brprov" accept; oifname "brprov" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brprov -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brprov -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brprov -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brprov -j ACCEPT 2>/dev/null || true

CH="$REPO/dist/test-channel"
[ -f "$CH/dl/manifest.json" ] || fail "run test/e2e/build-test-releases.sh first"
mkdir -p "$WORK/www/dl"
cp "$REPO/scripts/install.sh" "$WORK/www/install.sh"
cp "$CH"/dl/* "$WORK/www/dl/"
TESTPUB=$(cat "$CH/test-key.pub")
(cd "$WORK/www" && setsid python3 -m http.server 8000 --bind $NET.1 >/dev/null 2>&1 & echo $! > "$WORK/http.pid")
[ -f "$WORK/noble.img" ] || curl -fsSL -o "$WORK/noble.img" https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img
[ -f "$WORK/id_ed25519" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_ed25519"
SSHO="-i $WORK/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -o ServerAliveInterval=5 -o ServerAliveCountMax=3"
vmip() { case $1 in a) echo $NET.11;; b) echo $NET.12;; c) echo $NET.13;; esac; }
vmssh() { local v=$1; shift; ssh $SSHO root@"$(vmip $v)" "$@"; }

boot() { # boot <vm> [extra user-data script]
  local v=$1 script=${2:-} dir="$WORK/vm$1" ip mac n
  ip=$(vmip $v); n=$(( $(printf '%d' "'$v") - 96 )); mac="52:54:00:79:00:0$n"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 20G
  local cc
  cc=$(printf '#cloud-config\nhostname: prov-%s\ndisable_root: false\nusers:\n  - name: root\n    ssh_authorized_keys: ["%s"]\n' "$v" "$(cat $WORK/id_ed25519.pub)")
  if [ -n "$script" ]; then
    # Multi-part user data: our cloud-config plus the provider script.
    { printf 'Content-Type: multipart/mixed; boundary="CFYBOUNDARY"\nMIME-Version: 1.0\n\n'
      printf -- '--CFYBOUNDARY\nContent-Type: text/cloud-config\n\n%s\n\n' "$cc"
      printf -- '--CFYBOUNDARY\nContent-Type: text/x-shellscript\n\n'; cat "$script"; printf '\n--CFYBOUNDARY--\n'
    } > "$dir/user-data"
  else
    printf '%s\n' "$cc" > "$dir/user-data"
  fi
  printf 'instance-id: prov-%s-%s\nlocal-hostname: prov-%s\n' "$v" "$RANDOM" "$v" > "$dir/meta-data"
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
  ip link del "tapprov$v" 2>/dev/null || true
  ip tuntap add dev "tapprov$v" mode tap && ip link set "tapprov$v" master brprov up
  qemu-system-x86_64 -name "cfy-prov-$v" -machine q35,accel=kvm -cpu host -smp 2 -m 2560 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=tapprov$v,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=$mac" \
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

log "setup scripts"
api POST /cluster/join-tokens '{"script":true,"name":"cloud","maxUses":2,"expiresInMinutes":1440}' | jq -r .script > "$WORK/script-cloud.sh"
api POST /cluster/join-tokens '{"script":true,"name":"baremetal","maxUses":-1,"requireApproval":true}' | jq -r .script > "$WORK/script-bm.sh"
head -3 "$WORK/script-cloud.sh"; wc -c "$WORK/script-cloud.sh"
[ "$(wc -c < "$WORK/script-cloud.sh")" -lt 10000 ] || fail "script over 10,000 characters"

log "server B: setup script as cloud-init user data; server C: plain boot"
boot b "$WORK/script-cloud.sh"
boot c
wait_ssh c
vmssh c 'cloud-init status --wait >/dev/null 2>&1 || true'

log "server C: run the approval script like an installer would (no start), then reboot"
ip_c=$(vmip c)
scp $SSHO -q "$WORK/script-bm.sh" root@"$ip_c":/root/setup.sh
vmssh c 'CLOUDIFY_SETUP_NO_START=1 sh /root/setup.sh' || fail "script exit status on C"
vmssh c 'systemctl is-enabled cloudify-setup.service && ! systemctl is-active -q cloudify-setup.service && [ ! -e /usr/local/bin/cloudifyd ]' || fail "C: service should be enabled but not started yet"
vmssh c 'reboot' || true
sleep 10
wait_ssh c

log "waiting for B to join by itself"
for i in $(seq 1 150); do
  n=$(api GET /nodes | jq '[.nodes[]|select(.online)]|length')
  [ "$n" -ge 2 ] && break; sleep 4
done
[ "$n" -ge 2 ] || fail "B did not join"
api GET /nodes | jq -r '.nodes[]|"\(.name) online=\(.online)"'
vmssh b 'tail -n 3 /var/log/cloudify-setup.log; systemctl is-enabled cloudify-setup.service 2>/dev/null || echo "setup service disabled after success"'

log "C waits for approval"
for i in $(seq 1 150); do
  pend=$(api GET /cluster/join-requests | jq '.requests|length')
  [ "$pend" -ge 1 ] && break; sleep 4
done
[ "$pend" -ge 1 ] || fail "C never asked to join"
api GET /cluster/join-requests | jq -c '.requests[]|{id,name,ip,os,tokenName}'
[ "$(api GET /nodes | jq '.nodes|length')" = 2 ] || fail "C joined before approval"
CID=$(api GET /cluster/join-requests | jq -r '.requests[0].id')
api POST "/cluster/join-requests/$CID/approve" >/dev/null
for i in $(seq 1 60); do
  n=$(api GET /nodes | jq '[.nodes[]|select(.online)]|length')
  [ "$n" -ge 3 ] && break; sleep 3
done
[ "$n" -ge 3 ] || fail "C did not join after approval"
api GET /nodes | jq -r '.nodes[]|"\(.name) online=\(.online)"'

log "token accounting"
api GET /cluster/join-tokens | jq -c '.tokens[]|select(.script)|{name,uses,maxUses,nodes,active}'
[ "$(api GET /cluster/join-tokens | jq '[.tokens[]|select(.name=="cloud")][0].uses')" = 1 ] || fail "cloud script use count"

log "PASS: setup script works as cloud-init user data and from an installer (first boot, with approval)"
