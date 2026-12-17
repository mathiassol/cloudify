#!/bin/bash
# Master key rotation on three servers: removing a server rotates the key; old
# sessions stop working, new ones work; secrets open on every server (also after
# a pod restart and a daemon restart); a server that joins afterwards reads
# everything; a manual rotation works the same way.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/rotation-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh). About 7 GB RAM.
set -uo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-rot-e2e
NET=192.168.97
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m%s ==> %s\033[0m\n' "$(date +%T)" "$*"; }
fail() {
  printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"
  for h in 11 12 13; do echo "--- $NET.$h"; $SSH root@$NET.$h 'journalctl -u cloudifyd --no-pager -n 30 | grep -v mesh' 2>/dev/null || true; done
  exit 1
}

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
[ -e /dev/kvm ] || fail "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh; do command -v $b >/dev/null || fail "need $b"; done
for n in 1 2 3; do [ -f "$WORK/vm$n/qemu.pid" ] && kill -9 "$(cat "$WORK/vm$n/qemu.pid")" 2>/dev/null || true; done
[ -f "$WORK/http.pid" ] && kill "$(cat "$WORK/http.pid")" 2>/dev/null || true
sleep 1
ip link show brrot >/dev/null 2>&1 || ip link add brrot type bridge
ip addr show brrot | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brrot
ip link set brrot up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyrot
delete table ip cfyrot
table ip cfyrot {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brrot" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brrot" accept; oifname "brrot" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brrot -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brrot -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brrot -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brrot -j ACCEPT 2>/dev/null || true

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

boot() {
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  printf '#cloud-config\nhostname: cfy-rot-%s\ndisable_root: false\nusers:\n  - name: root\n    ssh_authorized_keys: ["%s"]\n' "$n" "$(cat $WORK/id_ed25519.pub)" > "$dir/user-data"
  printf 'instance-id: cfy-rot-%s-%s\nlocal-hostname: cfy-rot-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:97:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "taprot$n" 2>/dev/null || true
  ip tuntap add dev "taprot$n" mode tap && ip link set "taprot$n" master brrot up
  qemu-system-x86_64 -name "cfy-rot-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 2048 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=taprot$n,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:97:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }

st() { $CLI system rotate-keys --status --json 2>/dev/null | jq -r "$1"; }
wait_done() { # wait_done <generation>
  for i in $(seq 1 90); do
    [ "$(st '.keys.phase')" = done ] && [ "$(st '.keys.generation')" -ge "$1" ] && [ "$(st '.keys.resealed')" = true ] && return 0
    sleep 4
  done
  $CLI system rotate-keys --status 2>&1 | tail -15; return 1
}
reveal_on() { # reveal_on <server ip>: the secret's value through that server
  CLOUDIFY_URL="http://$1:7080" CLOUDIFY_TOKEN="$TOKEN" $CLI secrets reveal "$SID" 2>/dev/null | tr -d '\r'
}
me_status() { curl -s -o /dev/null -w '%{http_code}' -b "$1" "$BASE/api/v1/auth/me"; }
login_cookie() { # login_cookie <file>: sign in as ann, keep the session cookie
  curl -s -c "$1" -H 'X-Cloudify: 1' -H 'Content-Type: application/json' -X POST "$BASE/api/v1/auth/login" \
    -d '{"username":"ann","password":"rotation-pass-ann-1"}' -o /dev/null -w '%{http_code}'
}

log "three servers"
for n in 1 2 3; do boot $n; done
for n in 1 2 3; do wait_ssh $NET.1$n; $SSH root@$NET.1$n 'cloud-init status --wait >/dev/null 2>&1 || true'; done
for n in 1 2 3; do $SSH root@$NET.1$n "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install $n"; done
$SSH root@$NET.11 "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:rotation-pass-123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup"
TOKEN=$($SSH root@$NET.11 cat /root/token)
BASE="http://$NET.11:7080"
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "$BASE" --token "$TOKEN" --name owner >/dev/null 2>&1 && break; sleep 2; done
for n in 2 3; do JOIN=$($CLI nodes add --json | jq -r .command); $SSH root@$NET.1$n "$JOIN" >/dev/null || fail "join $n"; done
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 3 ] && break; sleep 2; done
[ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 3 ] || fail "three servers online"
N2=$($CLI nodes ls --json | jq -r '.nodes[] | select(.addresses[]? | startswith("'$NET'.12")) | .name' | head -1)
N3=$($CLI nodes ls --json | jq -r '.nodes[] | select(.addresses[]? | startswith("'$NET'.13")) | .name' | head -1)
[ -n "$N2" ] && [ -n "$N3" ] || { $CLI nodes ls; fail "find servers 2 and 3"; }
[ "$(st '.keys.generation')" = 1 ] || fail "a new cluster starts at key generation 1"

log "a secret, a pod using it, a signed-in user"
$CLI secrets set ROT_SECRET --value rotation-secret-1 >/dev/null || fail "secret"
SID=$($CLI secrets ls --json | jq -r '[.. | objects | select(.name? == "ROT_SECRET") | .id][0]')
$CLI pods create app --image busybox:1.36 --command "sleep 3600" --secret ROT_SECRET --node "$N2" >/dev/null || fail "pod"
$CLI pods wait app --timeout 5m >/dev/null || fail "pod start"
$CLI exec app -- sh -c 'echo $ROT_SECRET' | grep -q rotation-secret-1 || fail "pod gets the secret"
$CLI api POST /users --data '{"username":"ann","password":"rotation-pass-ann-1","grants":[{"action":"pods.view","resource":"*"}]}' >/dev/null || fail "user"
[ "$(login_cookie "$WORK/old.cookies")" = 200 ] || fail "ann signs in"
[ "$(me_status "$WORK/old.cookies")" = 200 ] || fail "ann's session works"
for ip in $NET.11 $NET.12 $NET.13; do [ "$(reveal_on $ip)" = rotation-secret-1 ] || fail "secret through $ip before rotation"; done

log "remove server 3: the key rotates"
kill -9 "$(cat "$WORK/vm3/qemu.pid")"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq --arg n "$N3" '[.nodes[]|select(.name==$n and .online)]|length')" = 0 ] && break; sleep 3; done
$CLI -y nodes rm "$N3" >/dev/null || fail "remove server 3"
wait_done 2 || fail "rotation after removing a server did not finish"
echo "generation $(st '.keys.generation'), resealed $(st '.keys.reseal | tostring')"

log "after the rotation"
[ "$(me_status "$WORK/old.cookies")" = 401 ] || fail "a session from before the rotation still works ($(me_status "$WORK/old.cookies"))"
[ "$(login_cookie "$WORK/new.cookies")" = 200 ] && [ "$(me_status "$WORK/new.cookies")" = 200 ] || fail "signing in again"
for ip in $NET.11 $NET.12; do [ "$(reveal_on $ip)" = rotation-secret-1 ] || fail "secret through $ip after rotation"; done
$CLI pods restart app >/dev/null; $CLI pods wait app --timeout 3m >/dev/null || fail "pod restart"
$CLI exec app -- sh -c 'echo $ROT_SECRET' | grep -q rotation-secret-1 || fail "pod gets the secret after rotation"
$SSH root@$NET.12 'systemctl restart cloudifyd'
for i in $(seq 1 40); do [ "$(reveal_on $NET.12)" = rotation-secret-1 ] && break; sleep 3; done
[ "$(reveal_on $NET.12)" = rotation-secret-1 ] || fail "secret through server 2 after its daemon restarts"

log "a new server joins after the rotation"
boot 3; wait_ssh $NET.13; $SSH root@$NET.13 'cloud-init status --wait >/dev/null 2>&1 || true'
$SSH root@$NET.13 "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install 3 again"
JOIN=$($CLI nodes add --json | jq -r .command); $SSH root@$NET.13 "$JOIN" >/dev/null || fail "join the new server"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 3 ] && break; sleep 2; done
for i in $(seq 1 40); do [ "$(reveal_on $NET.13)" = rotation-secret-1 ] && break; sleep 3; done
[ "$(reveal_on $NET.13)" = rotation-secret-1 ] || fail "the new server cannot open the secret"

log "a manual rotation"
$CLI -y system rotate-keys >/dev/null || fail "start a manual rotation"
wait_done 3 || fail "manual rotation did not finish"
for ip in $NET.11 $NET.12 $NET.13; do [ "$(reveal_on $ip)" = rotation-secret-1 ] || fail "secret through $ip after the manual rotation"; done
[ "$(me_status "$WORK/new.cookies")" = 401 ] || fail "a session from before the manual rotation still works"

printf '\n\033[1;32mrotation e2e passed\033[0m\n'
