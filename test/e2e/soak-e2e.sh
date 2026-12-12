#!/bin/bash
# Soak test across "sites": three servers with WAN-like latency and a little
# packet loss between them, kept busy for DURATION seconds with churn (pods
# created and deleted, restarts, moves, edits, daemon restarts, a server cut
# off and healed, database writes) while a client keeps requesting an
# endpoint. Samples each daemon's memory, threads, open files and store size,
# and checks at the end:
#   - every server online and all three agree on the pods (state converged);
#   - nothing lost: the database has every row written, no temporary pods left;
#   - the endpoint answered at least 99% of requests;
#   - no daemon grew without bound (memory, open files) after the warm-up.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/soak-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh). About 8 GB RAM.
# Environment: DURATION (seconds, default 7200), DELAY (one-way ms, default 15).
set -uo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-soak-e2e
NET=192.168.96
DURATION="${DURATION:-7200}"
DELAY="${DELAY:-15}"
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
modprobe sch_netem 2>/dev/null || true
[ -e /dev/kvm ] || fail "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh tc; do command -v $b >/dev/null || fail "need $b"; done
for n in 1 2 3; do [ -f "$WORK/vm$n/qemu.pid" ] && kill -9 "$(cat "$WORK/vm$n/qemu.pid")" 2>/dev/null || true; done
[ -f "$WORK/http.pid" ] && kill "$(cat "$WORK/http.pid")" 2>/dev/null || true
sleep 1
ip link show brsoak >/dev/null 2>&1 || ip link add brsoak type bridge
ip addr show brsoak | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brsoak
ip link set brsoak up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfysoak
delete table ip cfysoak
table ip cfysoak {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brsoak" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brsoak" accept; oifname "brsoak" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brsoak -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brsoak -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brsoak -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brsoak -j ACCEPT 2>/dev/null || true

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
  printf '#cloud-config\nhostname: cfy-soak-%s\ndisable_root: false\nusers:\n  - name: root\n    ssh_authorized_keys: ["%s"]\n' "$n" "$(cat $WORK/id_ed25519.pub)" > "$dir/user-data"
  printf 'instance-id: cfy-soak-%s-%s\nlocal-hostname: cfy-soak-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:96:00:0$n"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip link del "tapsoak$n" 2>/dev/null || true
  ip tuntap add dev "tapsoak$n" mode tap && ip link set "tapsoak$n" master brsoak up
  qemu-system-x86_64 -name "cfy-soak-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 2560 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=tapsoak$n,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:96:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }
# Sites: every server's traffic is delayed (and a little is lost) on its way in.
wan() { tc qdisc replace dev "tapsoak$1" root netem delay ${DELAY}ms 3ms loss 0.2%; }
cut() { tc qdisc replace dev "tapsoak$1" root netem loss 100%; }

log "three servers"
for n in 1 2 3; do boot $n; done
for n in 1 2 3; do wait_ssh $NET.1$n; $SSH root@$NET.1$n 'cloud-init status --wait >/dev/null 2>&1 || true'; done
for n in 1 2 3; do $SSH root@$NET.1$n "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install $n"; done
$SSH root@$NET.11 "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:soak-pass-123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup"
TOKEN=$($SSH root@$NET.11 cat /root/token)
BASE="http://$NET.11:7080"
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "$BASE" --token "$TOKEN" --name owner >/dev/null 2>&1 && break; sleep 2; done
for n in 2 3; do JOIN=$($CLI nodes add --json | jq -r .command); $SSH root@$NET.1$n "$JOIN" >/dev/null || fail "join $n"; done
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 3 ] && break; sleep 2; done
N=($($CLI nodes ls --json | jq -r '.nodes[].name' | sort))
[ ${#N[@]} = 3 ] || fail "three servers online"
for n in 1 2 3; do wan $n; done
log "sites: ${DELAY}ms each way, 0.2% loss"

log "workload"
$CLI pods create db --image postgres:17-alpine --env POSTGRES_PASSWORD=soak12345678 -v pgdata:/var/lib/postgresql/data --node "${N[0]}" >/dev/null || fail "db"
$CLI pods create web --image traefik/whoami:v1.10.3 -p 80 --replicas 3 >/dev/null || fail "web"
for p in db web; do $CLI pods wait $p --timeout 10m >/dev/null || fail "$p did not start"; done
$CLI endpoints add web.soak.test --pod web --port 80 >/dev/null || fail "endpoint"
for i in $(seq 1 60); do $CLI exec db -- psql -U postgres -tAc 'select 1' >/dev/null 2>&1 && break; sleep 3; done
$CLI exec db -- psql -U postgres -c 'create table t (n int)' >/dev/null || fail "table"
$CLI snapshots schedule db --every 1 >/dev/null 2>&1 || true

# A client that never stops: one request a second to the first server's edge.
cat > "$WORK/client.sh" <<EOF
while :; do
  if curl -s -m 5 -H "Host: web.soak.test" "$BASE/" | grep -q '^Hostname:'; then echo ok; else echo fail; fi
  sleep 1
done >> "$WORK/client.log"
EOF
: > "$WORK/client.log"; setsid bash "$WORK/client.sh" >/dev/null 2>&1 & CLIENT=$!
lab_on_exit 'kill $CLIENT 2>/dev/null'

sample() { # sample <label>: one CSV line per server
  for n in 1 2 3; do
    $SSH root@$NET.1$n 'p=$(systemctl show -p MainPID --value cloudifyd); [ "$p" -gt 0 ] || exit 0
      echo "$(cat /proc/$p/status | awk "/VmRSS/{print \$2}"),$(ls /proc/$p/task | wc -l),$(ls /proc/$p/fd | wc -l),$(du -sk /var/lib/cloudify/*.db 2>/dev/null | awk "{s+=\$1} END {print s}")"' 2>/dev/null \
      | sed "s/^/$(date +%s),$1,$n,/" >> "$WORK/samples.csv"
  done
}
echo "time,label,server,rss_kb,threads,fds,db_kb" > "$WORK/samples.csv"
WRITES=0
write_rows() { $CLI exec db -- psql -U postgres -c "insert into t select generate_series(1,100)" >/dev/null 2>&1 && WRITES=$((WRITES + 100)); }

log "churn for ${DURATION}s"
START=$(date +%s); NEXT_SAMPLE=0; I=0; WARM=""
while [ $(( $(date +%s) - START )) -lt "$DURATION" ]; do
  now=$(( $(date +%s) - START ))
  if [ $now -ge $NEXT_SAMPLE ]; then sample "t$now"; NEXT_SAMPLE=$((NEXT_SAMPLE + 300)); fi
  [ -z "$WARM" ] && [ $now -ge 900 ] && WARM=$(date +%s)
  I=$((I + 1))
  case $((RANDOM % 8)) in
    0) $CLI pods create "tmp$I" --image busybox:1.36 --command "sleep 600" --node "${N[$((RANDOM % 3))]}" >/dev/null 2>&1
       $CLI pods wait "tmp$I" --timeout 3m >/dev/null 2>&1; $CLI -y pods rm "tmp$I" >/dev/null 2>&1 ;;
    1) $CLI pods restart web >/dev/null 2>&1 ;;
    2) $CLI pods edit web -e "SOAK=$I" >/dev/null 2>&1 ;;
    3) write_rows ;;
    4) # move the database to another server and back later
       cur=$($CLI pods get db --json 2>/dev/null | jq -r '.pod.nodeName // .nodeName // empty')
       to=$(printf '%s\n' "${N[@]}" | grep -vx "$cur" | shuf -n1)
       [ -n "$to" ] && $CLI -y pods move db "$to" >/dev/null 2>&1 ;;
    5) # restart a daemon
       $SSH root@$NET.1$((RANDOM % 3 + 1)) 'systemctl restart cloudifyd' >/dev/null 2>&1 ;;
    6) # cut server 3 off for 90 seconds, then heal
       if [ $((I % 4)) = 0 ]; then cut 3; sleep 90; wan 3; fi ;;
    7) write_rows ;;
  esac
  sleep $((20 + RANDOM % 20))
done
sample end

log "settle"
for n in 1 2 3; do wan $n; done
sleep 120
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 3 ] && break; sleep 5; done
[ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 3 ] || fail "not every server is online"
$CLI pods wait db --timeout 10m >/dev/null || fail "db not running at the end"

log "checks"
# Every server answers with the same pods (names and servers).
views=()
for n in 1 2 3; do
  views+=("$(curl -fsS -H "Authorization: Bearer $TOKEN" "http://$NET.1$n:7080/api/v1/pods" 2>/dev/null | jq -c '[.pods[] | {name, node: (.nodeName // .node // "")}] | sort_by(.name)')")
done
for i in $(seq 1 30); do
  [ "${views[0]}" = "${views[1]}" ] && [ "${views[1]}" = "${views[2]}" ] && break
  sleep 10; views=()
  for n in 1 2 3; do views+=("$(curl -fsS -H "Authorization: Bearer $TOKEN" "http://$NET.1$n:7080/api/v1/pods" 2>/dev/null | jq -c '[.pods[] | {name, node: (.nodeName // .node // "")}] | sort_by(.name)')"); done
done
[ "${views[0]}" = "${views[1]}" ] && [ "${views[1]}" = "${views[2]}" ] || { printf '%s\n' "${views[@]}"; fail "servers disagree on the pods"; }
left=$(echo "${views[0]}" | jq -r '.[].name' | grep -c '^tmp' || true)
[ "$left" = 0 ] || fail "$left temporary pods left behind"
rows=$($CLI exec db -- psql -U postgres -tAc 'select count(*) from t' 2>/dev/null | tr -d '[:space:]')
[ "$rows" = "$WRITES" ] || fail "database has $rows rows, $WRITES were written"
ok=$(grep -c '^ok' "$WORK/client.log"); bad=$(grep -c '^fail' "$WORK/client.log")
rate=$(awk -v o="$ok" -v b="$bad" 'BEGIN {printf "%.2f", 100*o/(o+b)}')
echo "endpoint: $ok ok, $bad failed ($rate%)"
awk -v r="$rate" 'BEGIN {exit !(r >= 99)}' || fail "the endpoint answered only $rate% of requests"
# Growth after the warm-up: memory at most +50% and +150 MB, open files at most +100.
python3 - "$WORK/samples.csv" "${WARM:-0}" <<'PY' || fail "a daemon kept growing (see samples.csv)"
import csv, sys
rows = list(csv.DictReader(open(sys.argv[1])))
warm = int(sys.argv[2])
bad = False
for s in "123":
    r = [x for x in rows if x["server"] == s and x["rss_kb"]]
    base = [x for x in r if int(x["time"]) >= warm][:1] or r[:1]
    if not base or len(r) < 2:
        continue
    b, e = base[0], r[-1]
    rss0, rss1 = int(b["rss_kb"]), int(e["rss_kb"])
    fd0, fd1 = int(b["fds"]), int(e["fds"])
    print(f"server {s}: memory {rss0//1024} -> {rss1//1024} MB, threads {b['threads']} -> {e['threads']}, open files {fd0} -> {fd1}, store {b['db_kb']} -> {e['db_kb']} KB")
    if rss1 > rss0 * 1.5 and rss1 - rss0 > 150 * 1024:
        print(f"  memory grew too much"); bad = True
    if fd1 - fd0 > 100:
        print(f"  open files grew too much"); bad = True
sys.exit(1 if bad else 0)
PY
echo "churn steps: $I, rows written: $WRITES"
printf '\n\033[1;32msoak e2e passed\033[0m\n'
