#!/bin/bash
# Cluster disaster recovery on fresh Ubuntu VMs:
#   s: a separate Cloudify server running an S3 server (stands in for
#      off-site storage such as Backblaze B2).
#   a: the cluster. It gets a PostgreSQL pod with data, a pod secret and a
#      backup plan to S3, stores its recovery file there, and also exports one
#      with a passphrase. Then it is destroyed.
#   c: a fresh server rebuilds the cluster from S3 + the recovery key
#      (cloudifyd recover); old access tokens work; the database comes back
#      from its backup.
#   d: a fresh server rebuilds from the downloaded file (setup --restore).
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/recovery-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-recovery-e2e
NET=192.168.72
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
for v in a c d s; do [ -f "$WORK/vm$v/qemu.pid" ] && kill -9 "$(cat "$WORK/vm$v/qemu.pid")" 2>/dev/null || true; done
[ -f "$WORK/http.pid" ] && kill "$(cat "$WORK/http.pid")" 2>/dev/null || true
sleep 1
ip link show brrec >/dev/null 2>&1 || ip link add brrec type bridge
ip addr show brrec | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brrec
ip link set brrec up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyrec
delete table ip cfyrec
table ip cfyrec {
  chain rpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brrec" masquerade; }
  chain rfwd { type filter hook forward priority filter - 10; policy accept; iifname "brrec" accept; oifname "brrec" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brrec -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brrec -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brrec -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brrec -j ACCEPT 2>/dev/null || true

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
vmip() { case $1 in a) echo $NET.11;; b) echo $NET.12;; c) echo $NET.13;; d) echo $NET.14;; s) echo $NET.19;; esac; }
vmssh() { local v=$1; shift; ssh $SSHO root@"$(vmip $v)" "$@"; }

boot() { # boot <vm> [extra user-data script]
  local v=$1 script=${2:-} dir="$WORK/vm$1" ip mac n
  ip=$(vmip $v); n=$(( $(printf '%d' "'$v") - 96 )); mac=$(printf "52:54:00:72:00:%02x" $n)
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 20G
  local cc
  cc=$(printf '#cloud-config\nhostname: rec-%s\ndisable_root: false\nusers:\n  - name: root\n    ssh_authorized_keys: ["%s"]\n' "$v" "$(cat $WORK/id_ed25519.pub)")
  if [ -n "$script" ]; then
    # Multi-part user data: our cloud-config plus the provider script.
    { printf 'Content-Type: multipart/mixed; boundary="CFYBOUNDARY"\nMIME-Version: 1.0\n\n'
      printf -- '--CFYBOUNDARY\nContent-Type: text/cloud-config\n\n%s\n\n' "$cc"
      printf -- '--CFYBOUNDARY\nContent-Type: text/x-shellscript\n\n'; cat "$script"; printf '\n--CFYBOUNDARY--\n'
    } > "$dir/user-data"
  else
    printf '%s\n' "$cc" > "$dir/user-data"
  fi
  printf 'instance-id: rec-%s-%s\nlocal-hostname: rec-%s\n' "$v" "$RANDOM" "$v" > "$dir/meta-data"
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
  ip link del "taprec$v" 2>/dev/null || true
  ip tuntap add dev "taprec$v" mode tap && ip link set "taprec$v" master brrec up
  qemu-system-x86_64 -name "cfy-rec-$v" -machine q35,accel=kvm -cpu host -smp 2 -m 2560 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=taprec$v,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=$mac" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 120); do vmssh $1 true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }

install() { # install <vm>
  vmssh $1 'cloud-init status --wait >/dev/null 2>&1 || true'
  vmssh $1 "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install on $1"
}
CLI="$CH/dl/cloudify-linux-amd64"; chmod +x "$CLI"
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
api_up() { for i in $(seq 1 60); do curl -fsS "http://$(vmip $1):7080/api/v1/healthz" >/dev/null 2>&1 && return 0; sleep 2; done; fail "Cloudify not up on $1"; }
psql() { $CLI exec "$1" -- psql -U postgres -tAc "$2"; }

log "boot the storage server and the cluster"
boot s; boot a
wait_ssh s; wait_ssh a
install s; install a

log "storage server: an S3 server pod on port 9000"
vmssh s "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner store:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup s"
STOK=$(vmssh s cat /root/token); api_up s
$CLI login "http://$(vmip s):7080" --token "$STOK" --name storage >/dev/null
$CLI --server storage pods create s3 --image versity/versitygw:v1.11.0 -p 9000 -v /data \
  --command "versitygw --access cfyadmin --secret cfysecret123 --port :9000 posix /data" >/dev/null
$CLI --server storage pods wait s3 --timeout 5m >/dev/null || fail "s3 pod"
$CLI --server storage endpoints add s3.local.test --pod s3 --port 9000 --kind tcp --public-port 9000 >/dev/null
S3="http://$(vmip s):9000"
for i in $(seq 1 30); do [ "$(curl -s -o /dev/null -w '%{http_code}' $S3/ || true)" = 403 ] && break; sleep 2; done

log "cluster A: data, a secret, a backup and a recovery file"
vmssh a "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup a"
TOKEN=$(vmssh a cat /root/token); api_up a
$CLI login "http://$(vmip a):7080" --token "$TOKEN" --name a >/dev/null
$CLI pods create db --image postgres:16-alpine -p 5432 -v data:/var/lib/postgresql/data -e POSTGRES_PASSWORD=pw >/dev/null
$CLI pods wait db --timeout 5m >/dev/null || fail "db"
for i in $(seq 1 30); do psql db 'select 1' >/dev/null 2>&1 && break; sleep 2; done
psql db "create table t(v text); insert into t values ('survived');" >/dev/null || fail "seed"
$CLI secrets set API_KEY --scope pod --target db --value 'k-777' >/dev/null
$CLI backups destinations add offsite --type s3 --endpoint "$S3" --bucket cfy --access-key cfyadmin --secret-key cfysecret123 >/dev/null || fail "destination"
KEY=$($CLI backups destinations key offsite --json | jq -r .recoveryKey)
[ ${#KEY} -ge 20 ] || fail "no recovery key"
$CLI backups enable db --to offsite >/dev/null
for i in $(seq 1 60); do [ "$($CLI backups ls --json | jq '[.plans[]|select(.lastOk!=null)]|length')" = 1 ] && break; sleep 3; done
[ "$($CLI backups ls --json | jq '[.plans[]|select(.lastOk!=null)]|length')" = 1 ] || fail "backup of db"
DEST=$($CLI backups destinations ls --json | jq -r '.destinations[0].id')
curl -fsS -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{}' "http://$(vmip a):7080/api/v1/backups/destinations/$DEST/cluster-state" >/dev/null || fail "store recovery file"
echo 'a long passphrase for the test' > "$WORK/pass"
rm -f "$WORK/cluster.cfy"
$CLI system recovery-file -o "$WORK/cluster.cfy" --passphrase-file "$WORK/pass" || fail "download recovery file"
head -c 20 "$WORK/cluster.cfy"; echo

log "DESTROY cluster A"
kill -9 "$(cat $WORK/vma/qemu.pid)"

log "server C: rebuild from the S3 destination with the recovery key"
boot c; wait_ssh c; install c
vmssh c "printf '%s\n' '$KEY' | cloudifyd recover --type s3 --endpoint $S3 --bucket cfy --access-key cfyadmin --secret-key cfysecret123 --recovery-key - --listen 0.0.0.0:7080" || fail "recover"
api_up c
$CLI login "http://$(vmip c):7080" --token "$TOKEN" --name c >/dev/null || fail "the old access token does not work on the rebuilt cluster"
$CLI --server c users ls | grep -q admin || fail "users not restored"
$CLI --server c pods ls | grep -q '^db' || fail "pods not restored"
$CLI --server c backups destinations ls | grep offsite | grep -q ok || { $CLI --server c backups destinations ls; fail "destination not usable"; }
$CLI --server c nodes ls
log "bring the database back from its backup"
$CLI --server c -y backups restore db || fail "restore db on C"
$CLI --server c pods wait db --timeout 5m >/dev/null
got=$($CLI --server c exec db -- psql -U postgres -tAc "select v from t")
[ "$got" = survived ] || fail "data on C: $got"
$CLI --server c secrets ls --target db | grep -q API_KEY || fail "pod secret not restored"
echo "cluster rebuilt on C; database and secret are back"

log "server D: rebuild from the downloaded file"
boot d; wait_ssh d; install d
scp $SSHO -q "$WORK/cluster.cfy" "$WORK/pass" root@$(vmip d):/root/
vmssh d "echo 'wrong passphrase here' > /root/bad; cloudifyd setup --restore /root/cluster.cfy --passphrase-file /root/bad --no-start" && fail "a wrong passphrase was accepted"
vmssh d "cloudifyd setup --restore /root/cluster.cfy --passphrase-file /root/pass --listen 0.0.0.0:7080" || fail "setup --restore"
api_up d
$CLI login "http://$(vmip d):7080" --token "$TOKEN" --name d >/dev/null || fail "old token on D"
$CLI --server d pods ls | grep -q '^db' || fail "pods on D"

log "PASS: a lost cluster is rebuilt from off-site storage or a recovery file, with its accounts, settings and data"
