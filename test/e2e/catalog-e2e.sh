#!/bin/bash
# The app catalog on two fresh Ubuntu VMs: every built-in app deploys from the
# catalog and becomes healthy by its own declared health check.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/catalog-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-catalog-e2e
NET=192.168.84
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
ip link show brcat >/dev/null 2>&1 || ip link add brcat type bridge
ip addr show brcat | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brcat
ip link set brcat up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfycat
delete table ip cfycat
table ip cfycat {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brcat" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brcat" accept; oifname "brcat" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brcat -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brcat -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brcat -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brcat -j ACCEPT 2>/dev/null || true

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
  local n=$1 ip="$NET.1$1" dir="$WORK/vm$1" tap="tapcat$1"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 40G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-cat-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-cat-%s-%s\nlocal-hostname: cfy-cat-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:84:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brcat up
  qemu-system-x86_64 -name "cfy-cat-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 6144 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:84:00:0$n" \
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
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name cat >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self)|.name')
N2=$($CLI nodes ls --json | jq -r '.nodes[]|select(.self|not)|.name')
$CLI nodes ls

# Apps to try (all but the heaviest by default): APPS="vaultwarden gitea" to narrow.
APPS="${APPS:-vaultwarden uptime-kuma gitea grafana memos ntfy gotify linkding navidrome syncthing wikijs freshrss n8n audiobookshelf mealie actual wordpress jellyfin ghost paperless-ngx stirling-pdf home-assistant nextcloud}"
log "the catalog lists the built-in apps"
n=$($CLI apps ls --json | jq '[.apps[] | select(.source=="builtin" and (.error // "") == "")] | length')
[ "$n" -ge 20 ] || fail "only $n valid built-in apps"
$CLI apps ls | head -5 || true

healthy() { # healthy <project>: every pod running, and healthy where it has a check
  $CLI api GET /pods 2>/dev/null | jq -e --arg p "$1-" '[.pods[] | select(.name | startswith($p))] as $ps | ($ps | length) > 0 and
    all($ps[]; .status.phase == "running" and (.healthCheck == null or .health.status == "healthy"))' >/dev/null
}
ok=(); bad=()
i=0
for app in $APPS; do
  i=$((i+1)); node=$([ $((i % 2)) = 0 ] && echo "$N2" || echo "$N1")
  log "$app"
  extra=()
  [ "$app" = ghost ] && extra=(--var URL=http://ghost.lab)
  [ "$app" = vaultwarden ] && extra=(--var DOMAIN=http://vault.lab)
  if ! $CLI -y apps deploy "$app" -p "$app" --node "$node" "${extra[@]}" >"$WORK/$app.deploy.log" 2>&1; then
    tail -5 "$WORK/$app.deploy.log"; bad+=("$app: deploy failed"); continue
  fi
  t0=$(date +%s); state=timeout
  while [ $(( $(date +%s) - t0 )) -lt 900 ]; do
    if healthy "$app"; then state=healthy; break; fi
    sleep 10
  done
  took=$(( $(date +%s) - t0 ))
  if [ "$state" = healthy ]; then
    ok+=("$app (${took}s)"); echo "healthy after ${took}s"
  else
    bad+=("$app: not healthy after ${took}s")
    $CLI compose show "$app" || true
    for p in $($CLI compose show "$app" --json | jq -r '.pods[].pod'); do echo "--- $p"; $CLI logs "$p" -n 15 2>&1 | tail -15; done
  fi
  $CLI -y compose down "$app" --delete-pods >/dev/null 2>&1 || true
  for k in $(seq 1 30); do $CLI pods ls --json | jq -e --arg a "$app-" '[.pods[] | select(.name | startswith($a))] | length == 0' >/dev/null && break; sleep 3; done
done

log "results"
printf '  ok: %s\n' "${ok[@]}"
[ ${#bad[@]} = 0 ] || { printf '  FAILED: %s\n' "${bad[@]}"; fail "${#bad[@]} apps did not come up"; }
log "PASS: ${#ok[@]} catalog apps deploy and become healthy"
