#!/bin/bash
# Point-in-time database restore on one fresh Ubuntu VM: PostgreSQL and
# MariaDB keep their change logs at a backup destination between backups,
# and each is restored to a moment between two inserts, keeping the first and
# losing the second.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/pitr-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-pitr-e2e
NET=192.168.89
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() {
  printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"
  for h in 11; do echo "--- $NET.$h"; $SSH root@$NET.$h 'journalctl -u cloudifyd --no-pager -n 25 | grep -v mesh' 2>/dev/null || true; done
  exit 1
}

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
[ -e /dev/kvm ] || fail "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh; do command -v $b >/dev/null || NEED=1; done
[ -z "${NEED:-}" ] || apt-get install -y -qq qemu-system-x86 qemu-utils genisoimage python3 jq openssh-client >/dev/null
for n in 1; do [ -f "$WORK/vm$n/qemu.pid" ] && kill -9 "$(cat "$WORK/vm$n/qemu.pid")" 2>/dev/null || true; done
[ -f "$WORK/http.pid" ] && kill "$(cat "$WORK/http.pid")" 2>/dev/null || true
sleep 1
ip link show brpitr >/dev/null 2>&1 || ip link add brpitr type bridge
ip addr show brpitr | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brpitr
ip link set brpitr up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfypitr
delete table ip cfypitr
table ip cfypitr {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brpitr" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brpitr" accept; oifname "brpitr" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brpitr -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brpitr -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brpitr -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brpitr -j ACCEPT 2>/dev/null || true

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

create() { # create <n>: a fresh disk and cloud-init seed
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-pitr-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-pitr-%s-%s\nlocal-hostname: cfy-pitr-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:89:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
}
start() { # start <n>: power on (again)
  local n=$1 dir="$WORK/vm$1" tap="tappitr$1"
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brpitr up
  qemu-system-x86_64 -name "cfy-pitr-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 4096 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:89:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
plug() { kill -9 "$(cat "$WORK/vm$1/qemu.pid")"; } # pull the plug on <n>
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }

log "booting a server"
create 1; start 1
wait_ssh $NET.11; $SSH root@$NET.11 'cloud-init status --wait >/dev/null 2>&1 || true'

log "install"
$SSH root@$NET.11 "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install"
$SSH root@$NET.11 "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup"
TOKEN=$($SSH root@$NET.11 cat /root/token)
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name pitr >/dev/null 2>&1 && break; sleep 2; done
$CLI backups destinations add here --type local --path /var/backups/cloudify >/dev/null || fail "destination"
pitr() { $CLI api GET "/pods/$1/backup" | jq -r ".pointInTime.$2 // empty"; }
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
# wait_shipped <pod> <time>: until the change log reaches past the time.
wait_shipped() {
  for i in $(seq 1 60); do
    s=$(pitr "$1" shippedAt); [ -n "$s" ] && [ "$(date -d "$s" +%s)" -gt "$(date -d "$2" +%s)" ] && return 0; sleep 5
  done
  $CLI api GET "/pods/$1/backup" | jq .pointInTime; fail "the change log of $1 never reached $2"
}
wait_active() {
  for i in $(seq 1 60); do [ "$(pitr "$1" active)" = true ] && return 0; sleep 5; done
  $CLI api GET "/pods/$1/backup" | jq .pointInTime; fail "point-in-time restore did not turn on for $1"
}

log "PostgreSQL"
$CLI pods create pg --image postgres:16-alpine -e POSTGRES_PASSWORD=pw12345678 -v pgdata:/var/lib/postgresql/data >/dev/null || fail "create pg"
$CLI pods wait pg --timeout 5m >/dev/null || fail "pg did not start"
psql() { $CLI exec pg -- psql -U postgres -tAc "$1"; }
for i in $(seq 1 40); do psql "create table if not exists t(phase text)" >/dev/null 2>&1 && break; sleep 3; done
psql "insert into t select 'a' from generate_series(1,100)" >/dev/null || fail "phase a"
$CLI backups enable pg --to here --point-in-time | tee /dev/stderr | grep -q "Point-in-time" || fail "enable pg"
wait_active pg
$CLI pods wait pg --timeout 3m >/dev/null || fail "pg did not come back after turning archiving on"
$CLI backups run pg --wait || fail "backup pg"
for i in $(seq 1 20); do psql "select 1" >/dev/null 2>&1 && break; sleep 2; done
psql "insert into t select 'b' from generate_series(1,200)" >/dev/null || fail "phase b"
sleep 5; T1=$(now); sleep 5
psql "insert into t select 'c' from generate_series(1,300)" >/dev/null || fail "phase c"
AFTER=$(now)
wait_shipped pg "$AFTER"
$CLI -y backups restore pg --to-time "$T1" || fail "restore pg to $T1"
for i in $(seq 1 30); do psql "select 1" >/dev/null 2>&1 && break; sleep 2; done
got=$(psql "select phase || count(*) from t group by phase order by phase" | tr '\n' ' ')
echo "pg after restoring to $T1: $got"
[ "$got" = "a100 b200 " ] || fail "pg restored to the wrong moment ($got)"
psql "insert into t values ('d')" >/dev/null || fail "pg is not writable after the restore"
err() { "$@" 2>&1 || true; }
err $CLI -y backups restore pg --to-time "2020-01-01T00:00:00Z" | grep -qi "no backup" || fail "a time before every backup was accepted"

log "MariaDB"
$CLI pods create maria --image mariadb:11 -e MARIADB_ROOT_PASSWORD=pw12345678 -v data:/var/lib/mysql >/dev/null || fail "create maria"
$CLI pods wait maria --timeout 5m >/dev/null || fail "maria did not start"
sql() { $CLI exec maria -- mariadb -uroot -ppw12345678 -N -e "$1"; }
for i in $(seq 1 40); do sql "create database if not exists x; create table if not exists x.t(phase varchar(4))" >/dev/null 2>&1 && break; sleep 3; done
sql "insert into x.t select 'a' from x.seq_1_to_100" >/dev/null || fail "maria phase a"
$CLI backups enable maria --to here --point-in-time >/dev/null || fail "enable maria"
wait_active maria
$CLI pods wait maria --timeout 3m >/dev/null || fail "maria did not come back with binary logging"
for i in $(seq 1 30); do sql "select 1" >/dev/null 2>&1 && break; sleep 2; done
$CLI backups run maria --wait || fail "backup maria"
sql "insert into x.t select 'b' from x.seq_1_to_200" >/dev/null || fail "maria phase b"
sleep 5; T2=$(now); sleep 5
sql "insert into x.t select 'c' from x.seq_1_to_300" >/dev/null || fail "maria phase c"
AFTER=$(now)
wait_shipped maria "$AFTER"
$CLI -y backups restore maria --to-time "$T2" || fail "restore maria to $T2"
for i in $(seq 1 30); do sql "select 1" >/dev/null 2>&1 && break; sleep 2; done
got=$(sql "select concat(phase, count(*)) from x.t group by phase order by phase" | tr '\n' ' ')
echo "maria after restoring to $T2: $got"
[ "$got" = "a100 b200 " ] || fail "maria restored to the wrong moment ($got)"

printf '\n\033[1;32mpoint-in-time restore e2e passed\033[0m\n'
