#!/bin/bash
# Upgrades from every earlier release: for each published version, a fresh VM
# installs that release from GitHub (its own installer, binaries and signature),
# gets some state with that version's own CLI, then updates through its own
# updater to the current source (built here as the next version, signed with
# a throwaway test key the old server is told to trust). Checks afterwards
# that everything that was there still works.
#
# Run as root on a Linux host with KVM (e.g. WSL2):
#   bash test/e2e/upgrade-e2e.sh <repo-dir>
# Environment:
#   VERSIONS  space-separated versions to start from (default: every release)
#   JOBS      VMs at a time (default 2; each takes 3 GB)
set -uo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-upgrade-e2e
NET=192.168.95
JOBS="${JOBS:-2}"
mkdir -p "$WORK/www/releases" "$WORK/cli" "$WORK/runs"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
die() { printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"; exit 1; }
export PATH=$PATH:/usr/local/go/bin

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
[ -e /dev/kvm ] || die "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh curl go; do command -v $b >/dev/null || die "need $b"; done
for p in $(pgrep -f "qemu-system-x86_64 -name cfy-upg-"); do kill -9 $p; done
[ -f "$WORK/http.pid" ] && kill "$(cat "$WORK/http.pid")" 2>/dev/null || true
ip link show brupg >/dev/null 2>&1 || ip link add brupg type bridge
ip addr show brupg | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brupg
ip link set brupg up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyupg
delete table ip cfyupg
table ip cfyupg {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brupg" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brupg" accept; oifname "brupg" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brupg -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brupg -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brupg -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brupg -j ACCEPT 2>/dev/null || true
[ -f "$WORK/noble.img" ] || curl -fsSL -o "$WORK/noble.img" https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img || die "image"
[ -f "$WORK/id_ed25519" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_ed25519"
SSH="ssh -i $WORK/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -o ServerAliveInterval=5 -o ServerAliveCountMax=6"

log "releases"
ALL=$(curl -fsSL "https://api.github.com/repos/mathiassol/cloudify/releases?per_page=100" | jq -r '.[] | select(.draft|not) | select(.prerelease|not) | .tag_name' | sed 's/^v//' | sort -V)
[ -n "$ALL" ] || die "could not list releases"
VERSIONS="${VERSIONS:-$ALL}"
NEWEST=$(printf '%s\n' $ALL | tail -1)
NEXT=$(echo "$NEWEST" | awk -F. '{printf "%d.%d.%d", $1, $2, $3+1}')
echo "from: $(echo $VERSIONS | wc -w) versions ($(echo $VERSIONS | awk '{print $1}') .. $(echo $VERSIONS | awk '{print $NF}')); to: $NEXT (this source)"

log "build $NEXT from this source (test key)"
cd "$REPO"
KEY="$WORK/test-key"
go run ./tools/release keygen "$KEY" > "$WORK/test-key.pub" || die "keygen"
TESTPUB=$(cat "$WORK/test-key.pub")
cat > "$WORK/notes.yaml" <<EOF
priority: normal
security: false
summary: "Upgrade test build"
impact:
  pods: none
EOF
rm -rf dist/cloudify*-linux-* dist/manifest.json*
CLOUDIFY_TARGETS=linux-amd64 CLOUDIFY_RELEASE_KEY_FILE="$KEY" go run ./tools/release build "v$NEXT" >/dev/null || die "build"
CLOUDIFY_TARGETS=linux-amd64 go run ./tools/release manifest "v$NEXT" "$WORK/notes.yaml" || die "manifest"
CLOUDIFY_RELEASE_KEY_FILE="$KEY" CLOUDIFY_SKIP_EMBEDDED_CHECK=1 go run ./tools/release sign || die "sign"
mkdir -p "$WORK/www/releases/$NEXT"
cp dist/manifest.json dist/manifest.json.sig dist/cloudifyd-linux-amd64 dist/cloudify-linux-amd64 "$WORK/www/releases/$NEXT/"
echo "{\"releases\":[\"$NEXT\"]}" > "$WORK/www/releases/index.json"
NEWCLI="$WORK/cli/cloudify-$NEXT"; cp dist/cloudify-linux-amd64 "$NEWCLI"; chmod +x "$NEWCLI"
(cd "$WORK/www" && setsid python3 -m http.server 8000 --bind $NET.1 >/dev/null 2>&1 & echo $! > "$WORK/http.pid")

boot() { # boot <slot>: fresh VM at $NET.1<slot>
  local n=$1 dir="$WORK/vm$1" ip="$NET.1$1"
  [ -f "$dir/qemu.pid" ] && kill -9 "$(cat "$dir/qemu.pid")" 2>/dev/null
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 20G
  printf '#cloud-config\nhostname: cfy-upg-%s\ndisable_root: false\nusers:\n  - name: root\n    ssh_authorized_keys: ["%s"]\n' "$n" "$(cat $WORK/id_ed25519.pub)" > "$dir/user-data"
  printf 'instance-id: cfy-upg-%s-%s\nlocal-hostname: cfy-upg-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:95:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "tapupg$n" 2>/dev/null || true
  ip tuntap add dev "tapupg$n" mode tap && ip link set "tapupg$n" master brupg up
  qemu-system-x86_64 -name "cfy-upg-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 3072 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=tapupg$n,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:95:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}

# upgrade_from <version> <slot>: the whole test for one starting version.
# Prints its own log; the last line is PASS/FAIL/SKIP <version>: detail.
upgrade_from() {
  local V=$1 n=$2 ip="$NET.1$2" seeded=() missing=()
  local base="http://$ip:7080" cfg="$WORK/runs/$V.json"
  local OLD="$WORK/cli/cloudify-$V"
  result() { echo "$1 $V: $2"; }
  ssh_() { $SSH root@$ip "$@"; }
  [ -s "$OLD" ] || { curl -fsSL -o "$OLD" "https://github.com/mathiassol/cloudify/releases/download/v$V/cloudify-linux-amd64" && chmod +x "$OLD"; } || { result SKIP "no CLI download"; return; }
  old() { CLOUDIFY_CONFIG="$cfg" "$OLD" "$@"; }
  new() { CLOUDIFY_CONFIG="$cfg" "$NEWCLI" "$@"; }
  try() { local what=$1; shift; if "$@" >/dev/null 2>&1; then seeded+=("$what"); else missing+=("$what"); fi; }
  boot $n
  local i; for i in $(seq 1 120); do ssh_ true 2>/dev/null && break; sleep 2; done
  ssh_ true 2>/dev/null || { result FAIL "VM did not boot"; return; }
  ssh_ 'cloud-init status --wait >/dev/null 2>&1 || true'

  echo "install $V"
  # Each release's own installer; 0.1.0 had none as a release file, so it is
  # installed by the next release's installer, pinned to 0.1.0.
  local rel=https://github.com/mathiassol/cloudify/releases/download
  ssh_ "set -e; curl -fsSL -o /root/install.sh $rel/v$V/install.sh || curl -fsSL -o /root/install.sh $rel/v0.1.1/install.sh
    CLOUDIFY_VERSION=$V CLOUDIFY_NO_SETUP=1 bash /root/install.sh" > "$WORK/runs/$V-install.log" 2>&1 \
    || { tail -5 "$WORK/runs/$V-install.log"; result FAIL "install of $V"; return; }
  ssh_ "cloudifyd setup --owner admin:upgrade-pass-1 --listen 0.0.0.0:7080 --token-file /root/token" > "$WORK/runs/$V-setup.log" 2>&1 \
    || { tail -5 "$WORK/runs/$V-setup.log"; result FAIL "setup of $V"; return; }
  local tok; tok=$(ssh_ cat /root/token)
  for i in $(seq 1 30); do old login "$base" --token "$tok" --name up >/dev/null 2>&1 && break; sleep 2; done
  # Point the old server's updater at the channel with this source (test key).
  ssh_ "python3 - <<'PY'
import json
p='/etc/cloudify/cloudifyd.json'
c=json.load(open(p))
c['updateUrl']='http://$NET.1:8000/releases'
c['updateKeys']=sorted(set(c.get('updateKeys') or [])|{'$TESTPUB'})
json.dump(c,open(p,'w'),indent=2)
PY
systemctl restart cloudifyd" || { result FAIL "configure the update channel"; return; }
  for i in $(seq 1 60); do old pods ls >/dev/null 2>&1 && break; sleep 2; done

  echo "seed state with the $V CLI"
  try pod old pods create web --image nginx:1.27-alpine -p 80 -v site:/usr/share/nginx/html
  for i in $(seq 1 100); do old pods ls 2>/dev/null | grep -E '^web +running' >/dev/null && break; sleep 3; done
  try data old exec web -- sh -c 'echo upgrade-data-ok > /usr/share/nginx/html/index.html'
  try endpoint old endpoints add web.upgrade.test --pod web --port 80
  try secret old secrets set API_KEY --value upgrade-secret-1
  try user curl -fsS -H "Authorization: Bearer $tok" -H 'Content-Type: application/json' -X POST "$base/api/v1/users" -d '{"username":"ann","password":"upgrade-pass-ann-1","grants":[{"action":"pods.view","resource":"pod:web"}]}'
  try project old projects create shop
  try schedule old schedules add web --name nightly --cron "0 4 * * *" --restart
  try snapshot old snapshots take web
  # Snapshots finish in the background: wait until the old version lists it,
  # so a missing one afterwards is the update's fault.
  for i in $(seq 1 40); do old snapshots ls web 2>/dev/null | grep -q ' ago' && break; sleep 3; done
  old snapshots ls web > "$WORK/runs/$V-snapshots-before.txt" 2>&1
  echo "seeded: ${seeded[*]:-none}; not available in $V: ${missing[*]:-none}"

  echo "update $V -> $NEXT"
  curl -fsS -H "Authorization: Bearer $tok" -H 'Content-Type: application/json' -X POST "$base/api/v1/system/update" -d "{\"version\":\"$NEXT\"}" > "$WORK/runs/$V-update.json" 2>&1 \
    || { cat "$WORK/runs/$V-update.json"; result FAIL "start the update"; return; }
  local ver=""
  for i in $(seq 1 120); do
    ver=$(curl -fsS -H "Authorization: Bearer $tok" "$base/api/v1/system/version" 2>/dev/null | jq -r '.version // empty' | sed 's/^v//')
    [ "$ver" = "$NEXT" ] && break; sleep 3
  done
  [ "$ver" = "$NEXT" ] || { ssh_ 'journalctl -u cloudifyd --no-pager -n 20' | tail -20; result FAIL "still on ${ver:-?} after the update"; return; }

  echo "check with the $NEXT CLI"
  local bad=()
  for i in $(seq 1 40); do new pods ls 2>/dev/null | grep -E '^web +running' >/dev/null && break; sleep 3; done
  has() { [[ " ${seeded[*]} " == *" $1 "* ]]; }
  if has pod; then new pods ls 2>/dev/null | grep -E '^web +running' >/dev/null || bad+=("pod not running"); fi
  if has data; then new exec web -- cat /usr/share/nginx/html/index.html 2>/dev/null | grep -q upgrade-data-ok || bad+=("volume data"); fi
  if has endpoint; then
    local okep=""; for i in $(seq 1 20); do curl -s -m 5 -H "Host: web.upgrade.test" "$base/" | grep -q upgrade-data-ok && okep=1 && break; sleep 2; done
    [ -n "$okep" ] || bad+=("endpoint")
  fi
  if has secret; then new secrets ls 2>/dev/null | grep -q API_KEY || bad+=("secret listed")
    local sid; sid=$(new secrets ls --json 2>/dev/null | jq -r '[.. | objects | select(.name? == "API_KEY") | .id][0] // empty')
    [ -n "$sid" ] && { new secrets reveal "$sid" 2>/dev/null | grep -q upgrade-secret-1 || bad+=("secret value"); }
  fi
  if has user; then curl -fsS -H 'X-Cloudify: 1' -H 'Content-Type: application/json' -X POST "$base/api/v1/auth/login" -d '{"username":"ann","password":"upgrade-pass-ann-1"}' 2>/dev/null | grep -q '"ok"' || bad+=("user sign-in"); fi
  if has project; then new projects ls 2>/dev/null | grep -q shop || bad+=("project"); fi
  if has schedule; then new schedules ls 2>/dev/null | grep -q nightly || bad+=("schedule"); fi
  if has snapshot; then new snapshots ls web > "$WORK/runs/$V-snapshots-after.txt" 2>&1; grep -q ' ago' "$WORK/runs/$V-snapshots-after.txt" || bad+=("snapshot"); fi
  new pods create fresh --image busybox:1.36 --command "sleep 3600" >/dev/null 2>&1 || bad+=("create a pod")
  for i in $(seq 1 60); do new pods ls 2>/dev/null | grep -E '^fresh +running' >/dev/null && break; sleep 3; done
  new pods ls 2>/dev/null | grep -E '^fresh +running' >/dev/null || bad+=("new pod running")
  # A restart of the daemon on the new version must come back cleanly.
  ssh_ 'systemctl restart cloudifyd' >/dev/null 2>&1
  for i in $(seq 1 60); do new pods ls >/dev/null 2>&1 && break; sleep 2; done
  new pods ls 2>/dev/null | grep -E '^web +running' >/dev/null || { has pod && bad+=("pod after a daemon restart"); }
  if [ ${#bad[@]} -eq 0 ]; then result PASS "checked ${seeded[*]:-nothing extra}"; else result FAIL "${bad[*]}"; fi
}

log "upgrade each version (JOBS=$JOBS)"
: > "$WORK/results.txt"
queue=($VERSIONS); slot=0; pids=()
run_one() { local V=$1 s=$2; upgrade_from "$V" "$s" > "$WORK/runs/$V.log" 2>&1; tail -1 "$WORK/runs/$V.log"; [ -f "$WORK/vm$s/qemu.pid" ] && kill -9 "$(cat "$WORK/vm$s/qemu.pid")" 2>/dev/null; }
declare -A busy
for V in "${queue[@]}"; do
  while :; do
    for s in $(seq 1 "$JOBS"); do
      if [ -z "${busy[$s]:-}" ] || ! kill -0 "${busy[$s]}" 2>/dev/null; then
        run_one "$V" "$s" | tee -a "$WORK/results.txt" & busy[$s]=$!; continue 3
      fi
    done
    sleep 5
  done
done
wait
kill "$(cat "$WORK/http.pid")" 2>/dev/null || true

log "results (to $NEXT)"
sort -V -k2 "$WORK/results.txt" | uniq
if grep -q '^FAIL' "$WORK/results.txt"; then printf '\n\033[1;31mupgrade e2e failed\033[0m\n'; exit 1; fi
printf '\n\033[1;32mupgrade e2e passed\033[0m\n'
