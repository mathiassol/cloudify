#!/bin/bash
# Migration and game servers on two fresh Ubuntu VMs. Server 2 runs Docker
# (a compose project, a container with a bind mount, and Portainer with a
# stack) before Cloudify joins. Checks: pods still work beside Docker, Docker
# adoption with data, a Portainer stack import, a real Pterodactyl egg (Paper)
# with its install script, console, player count, schedules and stop command,
# a game sub-user, and a panel server import with its files (a stand-in panel).
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/migrate-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-migrate-e2e
NET=192.168.92
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() {
  printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"
  for h in 11 12; do echo "--- $NET.$h"; $SSH root@$NET.$h 'journalctl -u cloudifyd --no-pager -n 25 | grep -v mesh' 2>/dev/null || true; done
  exit 1
}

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
ip link show brmig >/dev/null 2>&1 || ip link add brmig type bridge
ip addr show brmig | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brmig
ip -6 addr show brmig | grep -q "2001:db8:92::1/64" || ip -6 addr add 2001:db8:92::1/64 dev brmig nodad
ip link set brmig up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfymig
delete table ip cfymig
table ip cfymig {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brmig" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brmig" accept; oifname "brmig" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brmig -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brmig -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brmig -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brmig -j ACCEPT 2>/dev/null || true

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
hostname: cfy-mig-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-mig-%s-%s\nlocal-hostname: cfy-mig-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:92:00:0$n"}
    set-name: eth0
    addresses: [$ip/24, "2001:db8:92::1$1/64"]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
}
start() { # start <n>: power on (again)
  local n=$1 dir="$WORK/vm$1" tap="tapmig$1"
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brmig up
  qemu-system-x86_64 -name "cfy-mig-$n" -machine q35,accel=kvm -cpu host -smp 2 -m $([ "$n" = 1 ] && echo 4096 || echo 2560) \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:92:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
plug() { kill -9 "$(cat "$WORK/vm$1/qemu.pid")"; } # pull the plug on <n>
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }
for b in socat curl; do command -v $b >/dev/null || apt-get install -y -qq $b >/dev/null; done

for b in curl; do command -v $b >/dev/null || apt-get install -y -qq $b >/dev/null; done
BASE="http://$NET.11:7080"
err() { "$@" 2>&1 || true; }
EGG_URL=https://raw.githubusercontent.com/pterodactyl/panel/develop/database/Seeders/eggs/minecraft/egg-paper.json

log "booting two servers"
for n in 1 2; do create $n; start $n; done
for n in 1 2; do wait_ssh $NET.1$n; $SSH root@$NET.1$n 'cloud-init status --wait >/dev/null 2>&1 || true'; done

log "server 2 already runs Docker: a compose project, a bind mount and Portainer"
$SSH root@$NET.12 'apt-get update -qq >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker.io docker-compose-v2 >/dev/null && systemctl enable --now docker >/dev/null' || fail "install docker"
cat > "$WORK/shop.yaml" <<'EOF'
services:
  web:
    image: nginx:1.27-alpine
    ports: ["8080:80"]
    volumes: [site:/usr/share/nginx/html]
    restart: unless-stopped
  cache:
    image: redis:7-alpine
    command: ["redis-server", "--appendonly", "yes"]
    volumes: [cachedata:/data]
    restart: unless-stopped
volumes:
  site: {}
  cachedata: {}
EOF
scp -i $WORK/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "$WORK/shop.yaml" root@$NET.12:/root/shop.yaml
$SSH root@$NET.12 'cd /root && docker compose -p shop -f shop.yaml up -d --quiet-pull >/dev/null 2>&1' || fail "compose up"
$SSH root@$NET.12 'docker exec shop-web-1 sh -c "echo hello-from-docker > /usr/share/nginx/html/index.html" && docker exec shop-cache-1 redis-cli set answer 42 >/dev/null && docker exec shop-cache-1 redis-cli save >/dev/null' || fail "seed docker data"
$SSH root@$NET.12 'mkdir -p /srv/box && echo bind-ok > /srv/box/file.txt && docker run -d --name bindbox --restart always -v /srv/box:/data busybox:1.36 sh -c "while true; do sleep 3600; done" >/dev/null' || fail "bindbox"
$SSH root@$NET.12 'docker run -d --name portainer --restart always -p 9000:9000 -v /var/run/docker.sock:/var/run/docker.sock portainer/portainer-ce:2.21.5 >/dev/null' || fail "portainer"
P="http://$NET.12:9000/api"
for i in $(seq 1 60); do curl -s -m 3 "$P/system/status" >/dev/null && break; sleep 2; done
curl -s -m 10 -X POST "$P/users/admin/init" -H 'Content-Type: application/json' -d '{"Username":"admin","Password":"supersecret1234"}' >/dev/null
JWT=$(curl -s -m 10 -X POST "$P/auth" -H 'Content-Type: application/json' -d '{"username":"admin","password":"supersecret1234"}' | jq -r .jwt)
[ -n "$JWT" ] && [ "$JWT" != null ] || fail "portainer login"
EP=$(curl -s -m 10 -X POST "$P/endpoints" -H "Authorization: Bearer $JWT" -F Name=local -F EndpointCreationType=1 | jq -r .Id)
curl -s -m 60 -X POST "$P/stacks/create/standalone/string?endpointId=$EP" -H "Authorization: Bearer $JWT" -H 'Content-Type: application/json' \
  -d '{"Name":"monitor","StackFileContent":"services:\n  whoami:\n    image: traefik/whoami:v1.10.3\n","Env":[{"name":"WHO","value":"portainer"}]}' | jq -e .Id >/dev/null || fail "portainer stack"
PTOKEN=$(curl -s -m 10 -X POST "$P/users/1/tokens" -H "Authorization: Bearer $JWT" -H 'Content-Type: application/json' -d '{"password":"supersecret1234","description":"cloudify"}' | jq -r .rawAPIKey)
[ -n "$PTOKEN" ] && [ "$PTOKEN" != null ] || fail "portainer token"
$SSH root@$NET.12 'docker ps --format "{{.Names}}"' | sort | tr '\n' ' '; echo

log "install and join"
$SSH root@$NET.11 "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install 1"
$SSH root@$NET.11 "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup"
TOKEN=$($SSH root@$NET.11 cat /root/token)
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "$BASE" --token "$TOKEN" --name owner >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join 2 (beside Docker)"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=cfy-mig-1; N2=cfy-mig-2
$CLI nodes ls

log "pods work beside Docker"
$CLI pods create probe --image traefik/whoami:v1.10.3 --node $N2 -p 80 >/dev/null || fail "probe"
$CLI pods wait probe --timeout 5m >/dev/null || fail "probe did not start beside Docker"
$CLI endpoints add probe.e2e.test --pod probe --port 80 >/dev/null || fail "probe endpoint"
ok=""
for i in $(seq 1 20); do ok=$(curl -s -m 5 -H "Host: probe.e2e.test" "http://$NET.12:7080/" | sed -n 's/^Hostname: //p'); [ "$ok" = probe ] && break; sleep 2; done
[ "$ok" = probe ] || fail "a pod on the Docker server is not reachable (Docker's firewall?)"
$CLI pods create egress --image alpine:3.20 --node $N2 --command "sleep 3600" >/dev/null || fail "egress pod"
$CLI pods wait egress --timeout 3m >/dev/null || fail "egress pod did not start"
$CLI exec egress -- nc -z -w 5 $NET.11 7080 || fail "a pod on the Docker server cannot reach out (Docker's FORWARD policy?)"
$CLI -y pods rm egress >/dev/null || fail "remove the egress pod"

log "adopt Docker containers with their data"
$CLI migrate docker ls --node $N2
$CLI migrate docker ls --node $N2 --json | jq -e '.containers[] | select(.name=="shop-web-1") | .project == "shop" and (.publish[0].public == 8080)' >/dev/null || fail "scan"
$CLI migrate docker adopt shop-web-1 shop-cache-1 bindbox --node $N2 --domain e2e.test || fail "adopt"
for p in shop-web-1 shop-cache-1 bindbox; do $CLI pods wait $p --timeout 5m >/dev/null || { $CLI pods get $p; fail "$p did not start"; }; done
out=""
for i in $(seq 1 30); do out=$(curl -s -m 5 "http://$NET.12:8080/" || true); [ "$out" = hello-from-docker ] && break; sleep 2; done
[ "$out" = hello-from-docker ] || fail "the adopted site answered '$out' on port 8080"
[ "$($CLI exec shop-cache-1 -- redis-cli get answer 2>/dev/null)" = 42 ] || fail "redis data did not come along"
[ "$($CLI exec bindbox -- cat /data/file.txt 2>/dev/null)" = bind-ok ] || fail "bind-mounted folder did not come along"
$CLI api GET /pods/shop-web-1 | jq -e '.pod.project == "shop" and (.pod.aliases | index("web"))' >/dev/null || fail "compose project or service name lost"
[ "$($CLI exec shop-web-1 -- sh -c 'nslookup cache >/dev/null 2>&1 && echo yes')" = yes ] || fail "services do not find each other by name"
$SSH root@$NET.12 'docker inspect -f "{{.State.Running}} {{.HostConfig.RestartPolicy.Name}}" shop-web-1' | grep -q "^false no$" || fail "the Docker container still runs or restarts"

log "import a Portainer stack"
$CLI migrate platform scan portainer --url "http://$NET.12:9000" --token "$PTOKEN" || fail "portainer scan"
SID=$($CLI migrate platform scan portainer --url "http://$NET.12:9000" --token "$PTOKEN" --json | jq -r '.apps[] | select(.name=="monitor") | .id')
$CLI migrate platform import portainer --url "http://$NET.12:9000" --token "$PTOKEN" --app "$SID" || fail "portainer import"
for i in $(seq 1 60); do [ "$($CLI api GET /projects/monitor 2>/dev/null | jq '[.project.pods[] | select(.status.phase=="running")] | length')" -ge 1 ] && break; sleep 3; done
[ "$($CLI api GET /projects/monitor | jq '[.project.pods[] | select(.status.phase=="running")] | length')" -ge 1 ] || fail "the Portainer stack is not running here"

log "a Pterodactyl egg: Paper, with its install script"
$CLI migrate egg "$EGG_URL" || fail "egg import"
$CLI deploy egg-paper --name mc --node $N1 --set port=25565 --set memory=1536 --set eula=true >/dev/null || fail "deploy egg-paper"
for i in $(seq 1 120); do $CLI logs mc -n 400 2>/dev/null | grep -q 'Done (' && break; sleep 5; done
$CLI logs mc -n 400 | grep -q 'Done (' || { $CLI logs mc -n 60; fail "Paper did not start (install script or startup)"; }
$CLI logs mc -n 2000 | grep -q 'Installed' || fail "no install step in the logs"
pl=""
for i in $(seq 1 30); do pl=$($CLI api GET /pods/mc | jq -r '.pod.players | "\(.online)/\(.max)"' 2>/dev/null); [ "$pl" = 0/20 ] && break; sleep 3; done
[ "$pl" = 0/20 ] || fail "player count: $pl"

log "console, schedules, stop command, sub-user"
$CLI console mc say e2e-hello >/dev/null || fail "console"
for i in $(seq 1 20); do $CLI logs mc -n 50 | grep -q 'e2e-hello' && break; sleep 1; done
$CLI logs mc -n 50 | grep -q 'e2e-hello' || fail "the console command did not reach the server"
$CLI schedules add mc --name announce --cron "@hourly" --console "say scheduled-hello" >/dev/null || fail "schedule"
$CLI schedules run mc/announce >/dev/null || fail "run schedule"
for i in $(seq 1 20); do $CLI logs mc -n 50 | grep -q 'scheduled-hello' && break; sleep 1; done
$CLI logs mc -n 50 | grep -q 'scheduled-hello' || fail "the scheduled console command did not arrive"
$CLI api POST /users --data '{"username":"gamer","password":"correct-horse-9","grants":[{"action":"pods.view","resource":"pod:mc"},{"action":"pods.logs","resource":"pod:mc"},{"action":"pods.console","resource":"pod:mc"},{"action":"pods.power","resource":"pod:mc"}]}' >/dev/null || fail "sub-user"
GT=$(python3 "$REPO/test/e2e/teams_helper.py" token "$BASE" gamer correct-horse-9) || fail "gamer token"
as_gamer() { CLOUDIFY_URL=$BASE CLOUDIFY_TOKEN=$GT "$CLI" "$@"; }
as_gamer console mc say from-gamer >/dev/null || fail "sub-user console"
err as_gamer pods edit mc --memory 512 | grep -qi "permission\|forbidden" || fail "a sub-user changed settings"
err as_gamer exec mc -- id | grep -qi "permission\|forbidden" || fail "a sub-user opened a shell"
as_gamer pods stop mc >/dev/null || fail "sub-user stop"
for i in $(seq 1 60); do [ "$($CLI api GET /pods/mc | jq -r .pod.status.phase)" = stopped ] && break; sleep 2; done
$CLI logs mc -n 80 | grep -q 'Stopping server' || { $CLI logs mc -n 30; fail "the stop command was not typed (no clean shutdown)"; }

log "a panel server with its files (stand-in panel)"
python3 "$REPO/test/e2e/fake_panel.py" $NET.1 9100 & PANEL=$!
lab_on_exit 'kill $PANEL 2>/dev/null'
sleep 1
$CLI migrate pterodactyl scan --url "http://$NET.1:9100" --app-key ptla_e2e || fail "panel scan"
$CLI migrate pterodactyl import --url "http://$NET.1:9100" --app-key ptla_e2e --client-key ptlc_e2e --server 5=oldworld --node $N2 --stop-source --start --follow || fail "panel import"
$CLI pods wait oldworld --timeout 5m >/dev/null || { $CLI pods get oldworld; fail "the imported server did not start"; }
for i in $(seq 1 30); do $CLI logs oldworld -n 20 2>/dev/null | grep -q panel-data-ok && break; sleep 2; done
$CLI logs oldworld -n 20 | grep -q panel-data-ok || { $CLI logs oldworld -n 20; fail "the imported files are not there"; }
$CLI api GET /pods/oldworld | jq -e '.pod.user == "988:988" and .pod.console' >/dev/null || fail "imported server runs as the wrong user"
own=$($SSH root@$NET.12 'stat -c %u:%g /var/lib/cloudify/pods/oldworld/volumes/data/world /var/lib/cloudify/pods/oldworld/volumes/data/data.txt' | sort -u)
[ "$own" = "988:988" ] || fail "imported files and folders keep the panel's owner (got: $own)"

printf '\n\033[1;32mmigrate e2e passed\033[0m\n'
