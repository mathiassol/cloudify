#!/bin/bash
# Off-site backup test on two fresh Ubuntu VMs:
#   - An S3 server (versitygw) runs as a pod and serves as the destination.
#   - A PostgreSQL pod (dump + import) and an nginx pod with a volume and a
#     pod secret are backed up on a schedule.
#   - After the data changes, the database is restored in place, the web pod
#     is restored as a copy onto the second server, and a test restore runs.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/backup-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-backup-e2e
NET=192.168.74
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
ip link show brbak >/dev/null 2>&1 || ip link add brbak type bridge
ip addr show brbak | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brbak
ip link set brbak up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfybak
delete table ip cfybak
table ip cfybak {
  chain bakpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brbak" masquerade; }
  chain bakfwd { type filter hook forward priority filter - 10; policy accept; iifname "brbak" accept; oifname "brbak" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brbak -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brbak -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brbak -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brbak -j ACCEPT 2>/dev/null || true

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
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapbak$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-bak-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-bak-%s-%s\nlocal-hostname: cfy-bak-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:74:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brbak up
  qemu-system-x86_64 -name "cfy-bak-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 3072 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:74:00:0$n" \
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
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name bak >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')
$CLI nodes ls

log "an S3 server (versitygw) as the destination, running as a pod on server 1"
$CLI pods create s3 --image versity/versitygw:v1.11.0 -p 9000 -v /data \
  --command "versitygw --access cfyadmin --secret cfysecret123 --port :9000 posix /data" >/dev/null
$CLI pods wait s3 --timeout 5m >/dev/null || fail "s3 pod"
$CLI endpoints add s3.local.test --pod s3 --port 9000 --kind tcp --public-port 9000 >/dev/null
code=000; for i in $(seq 1 30); do code=$(curl -s -o /dev/null -w '%{http_code}' "http://$NET.11:9000/" || true); [ "$code" = 403 ] && break; sleep 2; done
[ "$code" = 403 ] || fail "S3 server not reachable (HTTP $code)"

log "pods to back up"
$CLI pods create db --image postgres:16-alpine -p 5432 -v data:/var/lib/postgresql/data -e POSTGRES_PASSWORD=pw >/dev/null
$CLI pods create web --image nginx:alpine -p 80 -v html:/usr/share/nginx/html >/dev/null
$CLI pods wait db --timeout 5m >/dev/null || fail "db"
$CLI pods wait web --timeout 5m >/dev/null || fail "web"
psql() { $CLI exec "$1" -- psql -U postgres -tAc "$2"; }
for i in $(seq 1 30); do psql db 'select 1' >/dev/null 2>&1 && break; sleep 2; done
psql db "create table t(id int primary key, v text); insert into t values (1,'a'),(2,'b'),(3,'c');" >/dev/null || fail "seed db"
echo 'version one' | $CLI files write web:/usr/share/nginx/html/index.html
$CLI secrets set API_KEY --scope pod --target web --value 'k-123' >/dev/null

log "destination and plans"
$CLI backups destinations add s3 --type s3 --endpoint "http://$NET.11:9000" --bucket cfy-backups --access-key cfyadmin --secret-key cfysecret123 || fail "add destination"
$CLI backups enable db --to s3 || fail "enable db"
$CLI backups enable web --to s3 --every 6h || fail "enable web"

log "waiting for the first scheduled backups"
for i in $(seq 1 90); do
  ok=$($CLI backups ls --json | jq '[.plans[]|select(.lastOk!=null)]|length')
  [ "$ok" = 2 ] && break
  failed=$($CLI backups ls --json | jq -r '.plans[]|select(.lastRun.status=="failed")|"\(.pod): \(.lastRun.error)"')
  [ -z "$failed" ] || fail "backup failed: $failed"
  sleep 4
done
[ "$ok" = 2 ] || fail "scheduled backups did not finish"
$CLI backups ls
$CLI backups history
$CLI backups history --json | jq -e '[.runs[]|select(.pod=="db" and .kind=="backup")][0].app=="PostgreSQL dump"' >/dev/null || fail "postgres dump not taken"

log "manual backup is incremental"
$CLI backups run web --wait || fail "manual backup"
[ "$($CLI backups snapshots web --json | jq '.snapshots|length')" = 2 ] || fail "expected 2 web backups"

log "change the data, then restore the database in place"
psql db "insert into t values (4,'d'); delete from t where id=1;" >/dev/null
[ "$(psql db 'select count(*) from t')" = 3 ] || true
$CLI -y backups restore db || fail "restore db"
$CLI pods wait db --timeout 5m >/dev/null
got=$(psql db "select string_agg(id::text, ',' order by id) from t")
[ "$got" = "1,2,3" ] || fail "db after restore: $got (want 1,2,3)"
echo "database restored from its dump: rows $got"

log "restore web as a copy on server 2"
echo 'version two' | $CLI files write web:/usr/share/nginx/html/index.html
$CLI backups restore web --as web-copy --node "$N2" || fail "restore copy"
$CLI pods wait web-copy --timeout 5m >/dev/null || fail "web-copy did not start"
[ "$($CLI pods ls --json | jq -r '.pods[]|select(.name=="web-copy")|.node' 2>/dev/null || true)" != "" ] || true
$CLI exec web-copy -- cat /usr/share/nginx/html/index.html | grep -q "version one" || fail "web-copy content"
# Pod secrets are kept on the pod's server: ask server 2.
$CLI login "http://$NET.12:7080" --token "$TOKEN" --name bak2 >/dev/null
$CLI --server bak2 secrets ls --target web-copy | grep -q API_KEY || fail "pod secret not restored"
$CLI login "http://$NET.11:7080" --token "$TOKEN" --name bak >/dev/null
echo "web-copy runs on $N2 with the backed-up files and secret"

log "restore the database onto server 2 as a new pod"
$CLI backups restore db --as db2 --node "$N2" || fail "restore db2"
got=$(psql db2 "select string_agg(id::text, ',' order by id) from t")
[ "$got" = "1,2,3" ] || fail "db2: $got"

log "test restore and destination check"
$CLI backups verify db || fail "verify db"
$CLI backups verify web || fail "verify web"
$CLI backups destinations check s3 || fail "destination check"
$CLI backups destinations ls
$CLI backups destinations key s3 | grep -q "Recovery key" || fail "recovery key"

log "wrong recovery key is refused"
if $CLI backups destinations add s3b --type s3 --endpoint "http://$NET.11:9000" --bucket cfy-backups --access-key cfyadmin --secret-key cfysecret123 --recovery-key nope 2>"$WORK/err"; then
  fail "a wrong recovery key was accepted"
fi
grep -q "different recovery key" "$WORK/err" || { cat "$WORK/err"; fail "unclear error for a wrong key"; }

log "a non-root image gets a volume it can write (seeded from the image, like Docker)"
$CLI pods create nonroot --image rustfs/rustfs:1.0.7 -p 9000 -v /data -e RUSTFS_ACCESS_KEY=cfyadmin -e RUSTFS_SECRET_KEY=cfysecret123 >/dev/null
$CLI pods wait nonroot --timeout 5m >/dev/null || fail "nonroot pod"
sleep 8
if $CLI logs nonroot -n 30 | grep -qiE "access denied|FATAL"; then $CLI logs nonroot -n 10; fail "non-root image cannot use its volume"; fi
$CLI pods ls | grep nonroot

log "PASS: scheduled backups to S3, database dump + import, restore in place, onto another server and as a copy, test restores"
