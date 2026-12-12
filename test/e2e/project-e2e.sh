#!/bin/bash
# Project networks on two fresh Ubuntu VMs: pods of one project environment
# reach each other by name on the same server and across servers; pods
# outside the project, and other environments, cannot reach them; project
# pods still resolve public names; shared variables reach the pods; an
# environment can be copied.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/project-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-project-e2e
NET=192.168.71
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"; $CLI backups history 2>/dev/null || true; $SSH root@$NET.11 'journalctl -u cloudifyd --no-pager -n 40 | grep -i backup' 2>/dev/null || true; exit 1; }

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
ip link show brproj >/dev/null 2>&1 || ip link add brproj type bridge
ip addr show brproj | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brproj
ip link set brproj up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyproj
delete table ip cfyproj
table ip cfyproj {
  chain ppost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brproj" masquerade; }
  chain pfwd { type filter hook forward priority filter - 10; policy accept; iifname "brproj" accept; oifname "brproj" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brproj -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brproj -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brproj -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brproj -j ACCEPT 2>/dev/null || true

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
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapproj$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-proj-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-proj-%s-%s\nlocal-hostname: cfy-proj-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:71:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brproj up
  qemu-system-x86_64 -name "cfy-proj-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 3072 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:71:00:0$n" \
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
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name proj >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self)|.name')
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')
$CLI nodes ls

log "a project with two environments"
$CLI projects create shop --env production --env staging || fail "create project"
R=redis:7-alpine
mk() { $CLI pods create "$@" >/dev/null || fail "create $1"; }
mk shop-db --image $R -p 6379 --project shop --alias db --node "$N1"
mk shop-web --image $R --command "sleep infinity" --project shop --alias web --node "$N2"
mk shop-web2 --image $R --command "sleep infinity" --project shop --alias web2 --node "$N1"
mk shop-db-staging --image $R -p 6379 --project shop --env-name staging --alias db --node "$N2"
mk loner --image $R --command "sleep infinity" --node "$N1"
for p in shop-db shop-web shop-web2 shop-db-staging loner; do $CLI pods wait $p --timeout 5m >/dev/null || fail "$p did not start"; done
ip() { $CLI pods get "$1" --json | jq -r .status.ip; }
DB=$(ip shop-db); DBS=$(ip shop-db-staging)
echo "shop-db=$DB shop-db-staging=$DBS"
$CLI projects show shop

log "names and reachability inside the environment"
sleep 5
got=$($CLI exec shop-web -- getent hosts db | awk '{print $1}')
[ "$got" = "$DB" ] || fail "db from shop-web resolved to '$got', want $DB"
$CLI exec shop-web -- redis-cli -h db ping | grep -q PONG || fail "shop-web (server 2) cannot reach db (server 1)"
$CLI exec shop-web2 -- redis-cli -h db.shop.internal ping | grep -q PONG || fail "shop-web2 cannot reach db on the same server"
$CLI exec shop-db -- redis-cli -h web2 -p 6379 ping >/dev/null 2>&1 || true   # web2 runs no redis; resolving is enough:
$CLI exec shop-db -- getent hosts web2 | grep -q . || fail "db cannot resolve web2"
echo "names resolve and connections work, same server and across servers"

log "public DNS still works for project pods"
$CLI exec shop-web -- getent hosts cloudflare.com | grep -q . || fail "project pod cannot resolve public names"

log "isolation"
if $CLI exec loner -- timeout 4 redis-cli -h "$DB" ping 2>/dev/null | grep -q PONG; then fail "a pod outside the project reached shop-db"; fi
if $CLI exec shop-web -- timeout 4 redis-cli -h "$DBS" ping 2>/dev/null | grep -q PONG; then fail "production reached the staging db"; fi
$CLI exec shop-web -- getent hosts db | grep -q "$DBS" && fail "production resolved db to the staging pod"
$CLI exec shop-db-staging -- getent hosts db | grep -q "$DBS" || fail "staging db does not resolve its own alias"
echo "pods outside the project and other environments are kept out"

log "shared variables"
$CLI projects set shop GREETING=hello || fail "set variables"
for i in $(seq 1 60); do v=$($CLI exec shop-web -- printenv GREETING 2>/dev/null || true); [ "$v" = hello ] && break; sleep 3; done
[ "$v" = hello ] || fail "shared variable not in shop-web ($v)"

log "copy an environment"
$CLI projects env add shop preview --from production || fail "copy environment"
for p in shop-db-preview shop-web-preview; do $CLI pods wait $p --timeout 5m >/dev/null || fail "$p"; done
sleep 3
$CLI exec shop-web-preview -- redis-cli -h db ping | grep -q PONG || fail "preview web cannot reach preview db"
[ "$($CLI exec shop-web-preview -- getent hosts db | awk '{print $1}')" = "$(ip shop-db-preview)" ] || fail "preview db alias points elsewhere"

log "PASS: project networks connect their own pods by name across servers and keep everything else out"
