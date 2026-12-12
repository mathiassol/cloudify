#!/bin/bash
# Compose import on two fresh Ubuntu VMs: Gitea (from its docs) and Nextcloud
# (its official example) run from their own compose files, with no edits.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/compose-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-compose-e2e
NET=192.168.70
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
ip link show brcmp >/dev/null 2>&1 || ip link add brcmp type bridge
ip addr show brcmp | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brcmp
ip link set brcmp up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfycmp
delete table ip cfycmp
table ip cfycmp {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brcmp" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brcmp" accept; oifname "brcmp" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brcmp -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brcmp -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brcmp -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brcmp -j ACCEPT 2>/dev/null || true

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
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapcmp$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-cmp-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-cmp-%s-%s\nlocal-hostname: cfy-cmp-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:70:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brcmp up
  qemu-system-x86_64 -name "cfy-cmp-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 4096 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:70:00:0$n" \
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
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name cmp >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self)|.name')
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')
$CLI nodes ls


log "Gitea from its documentation (server + PostgreSQL)"
APPS="$WORK/apps"; rm -rf "$APPS"; mkdir -p "$APPS/gitea" "$APPS/nextcloud"
cp "$REPO/internal/compose/testdata/gitea.yml" "$APPS/gitea/compose.yaml"
$CLI -y compose up -f "$APPS/gitea/compose.yaml" -p git || fail "compose up gitea"
$CLI compose show git
for i in $(seq 1 120); do
  out=$($CLI exec git-server -- wget -qO- http://127.0.0.1:3000/api/healthz 2>/dev/null || true)
  echo "$out" | grep -q '"status": *"pass"' && break; sleep 5
done
echo "$out" | head -20
echo "$out" | grep -q '"status": *"pass"' || { $CLI logs git-server -n 40; fail "gitea is not healthy"; }
# Gitea waits on its web installer, so check the database link from inside it.
$CLI exec git-server -- sh -c 'getent hosts db && nc -z -w3 db 5432' || fail "gitea cannot reach db:5432 by name"
echo "Gitea runs and reaches its database by the name db"

log "Nextcloud from its official example (MariaDB, Redis, app and cron sharing a volume)"
cp "$REPO/internal/compose/testdata/nextcloud.yml" "$APPS/nextcloud/compose.yaml"
cp "$REPO/internal/compose/testdata/nextcloud.db.env" "$APPS/nextcloud/db.env"
$CLI compose preview -f "$APPS/nextcloud/compose.yaml" -p cloud --var MYSQL_ROOT_PASSWORD=rootpw123 --var MYSQL_PASSWORD=ncpw12345 || fail "preview nextcloud"
$CLI -y compose up -f "$APPS/nextcloud/compose.yaml" -p cloud --var MYSQL_ROOT_PASSWORD=rootpw123 --var MYSQL_PASSWORD=ncpw12345 || fail "compose up nextcloud"
for p in cloud-db cloud-redis cloud-app cloud-cron; do $CLI pods wait $p --timeout 10m >/dev/null || { $CLI compose show cloud; fail "$p did not start"; }; done
$CLI compose show cloud
[ "$($CLI pods get cloud-cron --json | jq -r .node)" = "$($CLI pods get cloud-app --json | jq -r .node)" ] || fail "cron is not on the same server as app (shared volume)"
for i in $(seq 1 60); do $CLI exec cloud-app -- test -f /var/www/html/occ 2>/dev/null && break; sleep 5; done
inst=""
for i in $(seq 1 30); do
  inst=$($CLI exec cloud-app -- su -s /bin/sh www-data -c "php occ maintenance:install --database mysql --database-host db --database-name nextcloud --database-user nextcloud --database-pass ncpw12345 --admin-user admin --admin-pass adminpass123" 2>&1 || true)
  echo "$inst" | grep -qi "installed\|already" && break
  sleep 5
done
echo "$inst" | tail -3
echo "$inst" | grep -qi "installed\|already" || fail "nextcloud did not install against MariaDB"
$CLI exec cloud-app -- curl -s http://127.0.0.1/status.php | tee /dev/stderr | grep -q '"installed":true' || fail "nextcloud status"
$CLI exec cloud-cron -- test -f /var/www/html/config/config.php || fail "cron does not see the shared volume"
$CLI exec cloud-app -- su -s /bin/sh www-data -c "php occ config:system:get memcache.locking" >/dev/null 2>&1 || true
echo "Nextcloud installed against MariaDB; cron sees the same files"

log "apply again with a change: only the changed service restarts"
sed -i 's/MARIADB_AUTO_UPGRADE=1/MARIADB_AUTO_UPGRADE=0/' "$APPS/nextcloud/compose.yaml"
out=$($CLI -y compose up -f "$APPS/nextcloud/compose.yaml" -p cloud --var MYSQL_ROOT_PASSWORD=rootpw123 --var MYSQL_PASSWORD=ncpw12345)
echo "$out" | tail -2
echo "$out" | grep -q "1 restart" || fail "expected exactly one restart: $out"

log "remove a stack with its pods"
$CLI -y compose down git --delete-pods || fail "compose down"
sleep 20
$CLI pods ls | grep -q '^git-' && fail "gitea pods still there"

log "PASS: Gitea and Nextcloud run from their own compose files with no edits"
