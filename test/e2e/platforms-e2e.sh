#!/bin/bash
# Verified platforms: installs Cloudify with the one-line installer on each
# supported OS image, one fresh VM at a time, and checks on each:
#   install and setup, a container pod with a volume and an HTTP endpoint,
#   a gVisor sandbox pod, data surviving a pod restart and a server reboot,
#   and an update to a newer release (pods keep running).
#
# Run as root on a Linux host (e.g. WSL2 or a CI runner):
#   bash test/e2e/platforms-e2e.sh <repo-dir>
# Environment:
#   DISTROS   default "debian12 debian13 ubuntu2204 ubuntu2404"
#   ARCH      amd64 (default) or arm64. Without KVM for that architecture the VM
#             is emulated (much slower; timeouts grow).
#   CHANNEL   local (default): dist/test-channel from build-test-releases.sh,
#             updating 0.1.0 -> 0.1.1. For arm64 build it with
#             CLOUDIFY_TEST_TARGETS=linux-amd64,linux-arm64.
#             github: the real releases: installs FROM, updates to TO (both
#             published versions), checking the real signatures.
#   FROM, TO  versions for CHANNEL=github.
#   KEEP_FAILED=1  stop at the first failed distro and leave its server running.
set -uo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-platforms-e2e
NET=192.168.94
DISTROS="${DISTROS:-debian12 debian13 ubuntu2204 ubuntu2404}"
ARCH="${ARCH:-amd64}"
CHANNEL="${CHANNEL:-local}"
MIRROR=""
mkdir -p "$WORK/www/dl" "$WORK/images"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
die() { printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"; exit 1; }

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
need=""
for b in genisoimage python3 jq ssh curl qemu-img; do command -v $b >/dev/null || need=1; done
if [ "$ARCH" = arm64 ]; then
  command -v qemu-system-aarch64 >/dev/null && [ -f /usr/share/qemu-efi-aarch64/QEMU_EFI.fd ] || need=1
  PKGS="qemu-system-arm qemu-efi-aarch64"
else
  command -v qemu-system-x86_64 >/dev/null || need=1
  PKGS="qemu-system-x86"
fi
[ -z "$need" ] || { apt-get update -qq >/dev/null; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq $PKGS qemu-utils genisoimage python3 jq openssh-client curl >/dev/null; } || die "host packages"
HOSTARCH=$(uname -m)
SLOW=1
if [ "$ARCH" = amd64 ] && [ "$HOSTARCH" = x86_64 ] && [ -e /dev/kvm ]; then SLOW=0; fi
if [ "$ARCH" = arm64 ] && [ "$HOSTARCH" = aarch64 ] && [ -e /dev/kvm ]; then SLOW=0; fi
[ $SLOW = 1 ] && echo "no KVM for $ARCH here: emulating (slow)"
T=$((SLOW ? 6 : 1)) # timeout multiplier

[ -f "$WORK/vm/qemu.pid" ] && kill -9 "$(cat "$WORK/vm/qemu.pid")" 2>/dev/null || true
[ -f "$WORK/http.pid" ] && kill "$(cat "$WORK/http.pid")" 2>/dev/null || true
ip link show brplat >/dev/null 2>&1 || ip link add brplat type bridge
ip addr show brplat | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brplat
ip link set brplat up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyplat
delete table ip cfyplat
table ip cfyplat {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brplat" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brplat" accept; oifname "brplat" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brplat -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brplat -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brplat -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brplat -j ACCEPT 2>/dev/null || true

# The CLI runs here, on the host.
case "$HOSTARCH" in x86_64) HCLI=amd64;; aarch64) HCLI=arm64;; *) die "host arch $HOSTARCH";; esac
if [ "$CHANNEL" = local ]; then
  CH="$REPO/dist/test-channel"
  [ -f "$CH/dl/manifest.json" ] || die "run test/e2e/build-test-releases.sh first"
  [ -f "$CH/dl/cloudifyd-linux-$ARCH" ] || die "the test channel has no $ARCH build (CLOUDIFY_TEST_TARGETS)"
  cp "$REPO/scripts/install.sh" "$WORK/www/install.sh"
  cp "$CH"/dl/* "$WORK/www/dl/"
  CLI="$CH/dl/cloudify-linux-$HCLI"
  TESTPUB=$(cat "$CH/test-key.pub")
  (cd "$WORK/www" && setsid python3 -m http.server 8000 --bind $NET.1 >/dev/null 2>&1 & echo $! > "$WORK/http.pid")
  INSTALL="set -o pipefail; curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash"
  SETUP_ENV="CLOUDIFY_EXTRA_KEYS=$TESTPUB"
  FROM=0.1.0; TO=0.1.1
else
  : "${FROM:?FROM=<version> is needed with CHANNEL=github}" "${TO:?TO=<version> is needed with CHANNEL=github}"
  FROM=${FROM#v}; TO=${TO#v}
  CLI="$WORK/cloudify"
  curl -fsSL -o "$CLI" "https://github.com/mathiassol/cloudify/releases/download/v$TO/cloudify-linux-$HCLI" || die "download the CLI"
  INSTALL="set -o pipefail; curl -fsSL https://github.com/mathiassol/cloudify/releases/download/v$FROM/install.sh | CLOUDIFY_NO_SETUP=1 bash"
  SETUP_ENV=""
  # The server updates from a local mirror of TO's real, signed release files:
  # GitHub's API allows 60 requests an hour per address, which CI runners
  # share, and releases before 0.1.28 have no fallback. The signature is still
  # checked against the official key.
  mkdir -p "$WORK/www/releases/$TO"
  for f in manifest.json manifest.json.sig "cloudifyd-linux-$ARCH" "cloudify-linux-$ARCH"; do
    curl -fsSL -o "$WORK/www/releases/$TO/$f" "https://github.com/mathiassol/cloudify/releases/download/v$TO/$f" || die "download $f of $TO"
  done
  echo "{\"releases\":[\"$TO\"]}" > "$WORK/www/releases/index.json"
  (cd "$WORK/www" && setsid python3 -m http.server 8000 --bind $NET.1 >/dev/null 2>&1 & echo $! > "$WORK/http.pid")
  MIRROR="http://$NET.1:8000/releases"
fi
chmod +x "$CLI"
[ -f "$WORK/id_ed25519" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_ed25519"
SSH="ssh -i $WORK/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=$((5 * T)) -o ServerAliveInterval=5 -o ServerAliveCountMax=$((6 * T))"
VM=$NET.11
BASE="http://$VM:7080"
export CLOUDIFY_CONFIG="$WORK/cli.json"

image_url() {
  local a=$ARCH
  case $1 in
    debian12) echo "https://cloud.debian.org/images/cloud/bookworm/latest/debian-12-genericcloud-$a.qcow2" ;;
    debian13) echo "https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-$a.qcow2" ;;
    ubuntu2204) echo "https://cloud-images.ubuntu.com/jammy/current/jammy-server-cloudimg-$a.img" ;;
    ubuntu2404) echo "https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-$a.img" ;;
    *) return 1 ;;
  esac
}

boot() { # boot <distro>: a fresh VM from the distro's cloud image
  local d=$1 dir="$WORK/vm" img="$WORK/images/$1-$ARCH.img"
  [ -f "$img" ] || curl -fsSL -o "$img.part" "$(image_url "$d")" && mv -f "$img.part" "$img" 2>/dev/null || [ -f "$img" ] || return 1
  [ -f "$dir/qemu.pid" ] && kill -9 "$(cat "$dir/qemu.pid")" 2>/dev/null
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$img" "$dir/disk.qcow2" 20G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: cfy-plat
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-plat-%s\nlocal-hostname: cfy-plat\n' "$RANDOM" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:94:00:01"}
    set-name: eth0
    addresses: [$VM/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del tapplat 2>/dev/null || true
  ip tuntap add dev tapplat mode tap && ip link set tapplat master brplat up
  local common=(-smp 2 -m 3072 -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw"
    -netdev "tap,id=n0,ifname=tapplat,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:94:00:01"
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize)
  if [ "$ARCH" = arm64 ]; then
    local accel="-accel tcg,thread=multi -cpu max"
    [ $SLOW = 0 ] && accel="-accel kvm -cpu host"
    qemu-system-aarch64 -name cfy-plat -machine virt $accel -bios /usr/share/qemu-efi-aarch64/QEMU_EFI.fd "${common[@]}"
  else
    local accel="-machine q35,accel=kvm -cpu host"
    [ $SLOW = 1 ] && accel="-machine q35,accel=tcg -cpu max"
    qemu-system-x86_64 -name cfy-plat $accel "${common[@]}"
  fi
}
wait_ssh() { for i in $(seq 1 $((150 * T))); do $SSH root@$VM true 2>/dev/null && return 0; sleep 2; done; return 1; }
phase() { "$CLI" pods get "$1" --json 2>/dev/null | jq -r '.pod.status.phase // .status.phase // empty'; }
wait_phase() { # wait_phase <pod> <phase> <seconds>
  for i in $(seq 1 $(($3 * T / 3))); do [ "$(phase "$1")" = "$2" ] && return 0; sleep 3; done
  "$CLI" pods get "$1" 2>&1 | tail -5; return 1
}
web_ok() { # the endpoint answers through the edge
  for i in $(seq 1 $((30 * T))); do curl -s -m 5 -H "Host: web.platform.test" "$BASE/" | grep -q "$1" && return 0; sleep 2; done; return 1
}
running_version() { "$CLI" api GET /system/version 2>/dev/null | jq -r '.version // empty' | sed 's/^v//'; }

RESULTS=()
check_distro() { # runs the checks; returns non-zero at the first failure (printed)
  local d=$1
  step() { printf '  - %s\n' "$*"; }
  bad() { printf '\033[1;31m    %s failed\033[0m\n' "$*"; return 1; }
  step "boot"; boot "$d" || { bad "download or boot"; return 1; }
  wait_ssh || { tail -20 "$WORK/vm/console.log"; bad "ssh"; return 1; }
  $SSH root@$VM 'cloud-init status --wait >/dev/null 2>&1 || true'
  OS=$($SSH root@$VM '. /etc/os-release; echo "$PRETTY_NAME ($(uname -m), kernel $(uname -r))"')
  step "$OS"

  step "install $FROM"
  $SSH root@$VM "$INSTALL" > "$WORK/install-$d.log" 2>&1 || { tail -25 "$WORK/install-$d.log"; bad "install"; return 1; }
  $SSH root@$VM "$SETUP_ENV cloudifyd setup --owner admin:platforms-pass-1 --listen 0.0.0.0:7080 --token-file /root/token" > "$WORK/setup-$d.log" 2>&1 || { tail -15 "$WORK/setup-$d.log"; bad "setup"; return 1; }
  local tok; tok=$($SSH root@$VM cat /root/token)
  rm -f "$CLOUDIFY_CONFIG"
  for i in $(seq 1 $((30 * T))); do "$CLI" login "$BASE" --token "$tok" --name plat >/dev/null 2>&1 && break; sleep 2; done
  "$CLI" nodes ls >/dev/null 2>&1 || bad "login" || return 1
  if [ -n "${MIRROR:-}" ]; then
    $SSH root@$VM "python3 -c 'import json; p=\"/etc/cloudify/cloudifyd.json\"; c=json.load(open(p)); c[\"updateUrl\"]=\"$MIRROR\"; json.dump(c, open(p, \"w\"), indent=2)' && systemctl restart cloudifyd" || bad "point updates at the mirror" || return 1
    for i in $(seq 1 $((30 * T))); do "$CLI" nodes ls >/dev/null 2>&1 && break; sleep 2; done
  fi

  step "container pod with a volume and an endpoint"
  "$CLI" pods create web --image nginx:1.27-alpine -p 80 -v site:/usr/share/nginx/html >/dev/null || { bad "create"; return 1; }
  wait_phase web running 300 || { bad "container pod start"; return 1; }
  "$CLI" exec web -- sh -c 'echo platform-data-ok > /usr/share/nginx/html/index.html' || { bad "exec"; return 1; }
  "$CLI" endpoints add web.platform.test --pod web --port 80 >/dev/null 2>&1 || true
  web_ok platform-data-ok || { bad "HTTP endpoint"; return 1; }
  "$CLI" pods restart web >/dev/null && sleep 3 && wait_phase web running 180 || { bad "restart"; return 1; }
  web_ok platform-data-ok || { bad "data after a pod restart"; return 1; }

  if $SSH root@$VM 'command -v runsc' >/dev/null 2>&1; then
    step "gVisor sandbox pod"
    "$CLI" pods create sbx --image busybox:1.36 --isolation sandbox --command "sleep 3600" >/dev/null || { bad "sandbox create"; return 1; }
    wait_phase sbx running 300 || { bad "sandbox start"; return 1; }
    # Capture first: `exec | grep -q` fails under pipefail when grep exits before exec finishes writing.
    local km=""
    for i in 1 2 3 4 5; do km=$("$CLI" exec sbx -- dmesg 2>&1 || true); grep -qi gvisor <<<"$km" && break; sleep $((5 * T)); done
    grep -qi gvisor <<<"$km" || {
      echo "$km" | tail -5
      "$CLI" pods get sbx 2>&1 | tail -15
      $SSH root@$VM 'runsc --version 2>&1 | head -2; containerd --version; journalctl -u containerd --no-pager -n 400 | grep -iE "runsc|gvisor|sandbox|shim" | tail -25' 2>&1
      bad "sandbox runs in gVisor"; return 1
    }
  else
    step "gVisor not installed on $d (the installer could not add it): sandbox pods unavailable"
  fi

  step "reboot the server"
  $SSH root@$VM 'systemctl reboot' >/dev/null 2>&1 || true
  sleep 10
  wait_ssh || { bad "ssh after reboot"; return 1; }
  for i in $(seq 1 $((60 * T))); do "$CLI" nodes ls >/dev/null 2>&1 && break; sleep 2; done
  wait_phase web running 300 || { bad "pod after reboot"; return 1; }
  web_ok platform-data-ok || { bad "data after a reboot"; return 1; }

  step "update $FROM -> $TO"
  "$CLI" -y system update "$TO" > "$WORK/update-$d.log" 2>&1 || { tail -10 "$WORK/update-$d.log"; bad "update"; return 1; }
  for i in $(seq 1 $((60 * T))); do [ "$(running_version)" = "$TO" ] && break; sleep 3; done
  [ "$(running_version)" = "$TO" ] || { "$CLI" system status 2>&1 | tail -5; bad "running $TO"; return 1; }
  wait_phase web running 120 || { bad "pod after the update"; return 1; }
  web_ok platform-data-ok || { bad "data after the update"; return 1; }
  return 0
}

for d in $DISTROS; do
  image_url "$d" >/dev/null || die "unknown distro $d"
  log "$d ($ARCH)"
  if check_distro "$d"; then RESULTS+=("PASS $d $ARCH: ${OS:-?}"); else
    RESULTS+=("FAIL $d $ARCH: ${OS:-?}")
    # KEEP_FAILED=1: leave the failed server running to look inside (ssh -i $WORK/id_ed25519 root@$VM).
    [ "${KEEP_FAILED:-}" = 1 ] && { echo "kept $d at $VM"; break; }
  fi
  [ -f "$WORK/vm/qemu.pid" ] && kill -9 "$(cat "$WORK/vm/qemu.pid")" 2>/dev/null
  OS=""
done
kill "$(cat "$WORK/http.pid" 2>/dev/null)" 2>/dev/null || true

log "results"
printf '%s\n' "${RESULTS[@]}" | tee "$WORK/results.txt"
if printf '%s\n' "${RESULTS[@]}" | grep -q '^FAIL'; then
  printf '\n\033[1;31mplatforms e2e failed\033[0m\n'; exit 1
fi
printf '\n\033[1;32mplatforms e2e passed\033[0m\n'
