#!/bin/bash
# Private registries on two fresh Ubuntu VMs: a password-protected registry on
# the local network; pods on both servers pull a private image once a login is
# saved, and a pod stuck on a refused pull recovers by itself.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/registry-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-registry-e2e
NET=192.168.76
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"; $SSH root@$NET.11 'journalctl -u cloudifyd --no-pager -n 40' 2>/dev/null || true; exit 1; }

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
[ -e /dev/kvm ] || fail "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh htpasswd; do command -v $b >/dev/null || NEED=1; done
[ -z "${NEED:-}" ] || apt-get install -y -qq qemu-system-x86 qemu-utils genisoimage python3 jq openssh-client apache2-utils >/dev/null
for n in 1 2; do [ -f "$WORK/vm$n/qemu.pid" ] && kill -9 "$(cat "$WORK/vm$n/qemu.pid")" 2>/dev/null || true; done
[ -f "$WORK/http.pid" ] && kill "$(cat "$WORK/http.pid")" 2>/dev/null || true
sleep 1
ip link show brreg >/dev/null 2>&1 || ip link add brreg type bridge
ip addr show brreg | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brreg
ip link set brreg up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyreg
delete table ip cfyreg
table ip cfyreg {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brreg" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brreg" accept; oifname "brreg" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brreg -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brreg -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brreg -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brreg -j ACCEPT 2>/dev/null || true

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
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapreg$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 25G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-reg-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-reg-%s-%s\nlocal-hostname: cfy-reg-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:76:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brreg up
  qemu-system-x86_64 -name "cfy-reg-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 4096 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:76:00:0$n" \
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
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name reg >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self)|.name')
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')
$CLI nodes ls

log "a password-protected registry on the local network (the lab host)"
RV=2.8.3
[ -x "$WORK/registry" ] || { curl -fsSL "https://github.com/distribution/distribution/releases/download/v$RV/registry_${RV}_linux_amd64.tar.gz" | tar -xz -C "$WORK" registry; }
htpasswd -Bbc "$WORK/htpasswd" bot s3cret-pw >/dev/null 2>&1
rm -rf "$WORK/registry-data"
cat > "$WORK/registry.yml" <<YAML
version: 0.1
storage: {filesystem: {rootdirectory: $WORK/registry-data}}
http: {addr: "$NET.1:5000"}
auth: {htpasswd: {realm: lab, path: $WORK/htpasswd}}
YAML
[ -f "$WORK/registry.pid" ] && kill "$(cat "$WORK/registry.pid")" 2>/dev/null || true
(setsid "$WORK/registry" serve "$WORK/registry.yml" >"$WORK/registry.log" 2>&1 & echo $! > "$WORK/registry.pid")
REG="$NET.1:5000"
for i in $(seq 1 20); do curl -s -o /dev/null "http://$REG/v2/" && break; sleep 1; done

log "push a private image into it (skopeo on server 1)"
$SSH root@$NET.11 'command -v skopeo >/dev/null || (apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq skopeo >/dev/null)' || fail "install skopeo"
for i in $(seq 1 10); do
  $SSH root@$NET.11 "skopeo copy -q --dest-tls-verify=false --dest-creds bot:s3cret-pw docker://docker.io/library/busybox:1.36 docker://$REG/team/private:1" && break
  sleep 3
done
$SSH root@$NET.11 "skopeo inspect --tls-verify=false --creds bot:s3cret-pw docker://$REG/team/private:1 >/dev/null" || fail "push did not land"
$SSH root@$NET.11 "skopeo inspect --tls-verify=false docker://$REG/team/private:1 >/dev/null 2>&1" && fail "registry allows anonymous reads"
IMG="$REG/team/private:1"

log "without a login the pull is refused, and the pod says where to add one"
$CLI -y registries add "$REG" --insecure || fail "add plain-HTTP registry without login"
$CLI registries test "$IMG" && fail "anonymous test passed"
$CLI pods create priv1 --image "$IMG" --node "$N1" --command "sleep 1d" >/dev/null || fail "create priv1"
msg=""
for i in $(seq 1 40); do
  msg=$($CLI pods get priv1 --json | jq -r '.status.message // ""')
  echo "$msg" | grep -q "Registries" && break; sleep 3
done
echo "pod says: $msg"
echo "$msg" | grep -q "Registries" || fail "pull error has no hint"

log "a wrong password is caught before saving"
echo "wrong" | $CLI -y registries add "$REG" --insecure -u bot --test "$IMG" && fail "wrong password saved"
$CLI registries ls

log "with the login saved, the waiting pod starts by itself, on both servers"
echo "s3cret-pw" | $CLI -y registries add "$REG" --insecure -u bot --test "$IMG" || fail "add login"
$CLI registries ls
$CLI registries ls --json | grep -q s3cret && fail "secret visible in the API"
$CLI registries test "$IMG" || fail "stored login test"
$CLI pods wait priv1 --timeout 5m >/dev/null || { $CLI pods get priv1; fail "priv1 did not recover"; }
$CLI exec priv1 -- busybox | head -1
$CLI pods create priv2 --image "$IMG" --node "$N2" --command "sleep 1d" >/dev/null || fail "create priv2"
$CLI pods wait priv2 --timeout 5m >/dev/null || { $CLI pods get priv2; fail "priv2 on the second server did not pull"; }
for ip in $NET.11 $NET.12; do
  n=$($SSH root@$ip 'journalctl -u cloudifyd --no-pager | grep -c s3cret-pw || true')
  [ "$n" = 0 ] || fail "secret leaked into the log on $ip"
done

log "removing the login stops new pulls"
$CLI -y registries rm "$REG" || fail "rm"
$CLI registries test "$IMG" && fail "test passed after removal"

kill "$(cat "$WORK/registry.pid")" 2>/dev/null || true
log "PASS: private registry logins work on every server"
