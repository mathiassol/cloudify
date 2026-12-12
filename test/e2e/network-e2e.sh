#!/bin/bash
# Networking on two fresh Ubuntu VMs: endpoint options (paths, redirects,
# wildcards, passwords, allowlists, headers), HTTPS without Cloudflare with
# certificates from a local ACME CA (Pebble), UDP relayed by another server,
# endpoints over IPv6, and a registry as a cluster service that pods and
# image pulls reach from any server.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/network-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-network-e2e
NET=192.168.90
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
ip link show brnet >/dev/null 2>&1 || ip link add brnet type bridge
ip addr show brnet | grep -q "$NET.1/24" || ip addr add "$NET.1/24" dev brnet
ip -6 addr show brnet | grep -q "2001:db8:90::1/64" || ip -6 addr add 2001:db8:90::1/64 dev brnet nodad
ip link set brnet up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfynet
delete table ip cfynet
table ip cfynet {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brnet" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brnet" accept; oifname "brnet" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brnet -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brnet -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brnet -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brnet -j ACCEPT 2>/dev/null || true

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
hostname: cfy-net-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-net-%s-%s\nlocal-hostname: cfy-net-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:90:00:0$n"}
    set-name: eth0
    addresses: [$ip/24, "2001:db8:90::1$1/64"]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
}
start() { # start <n>: power on (again)
  local n=$1 dir="$WORK/vm$1" tap="tapnet$1"
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brnet up
  qemu-system-x86_64 -name "cfy-net-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 2560 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:90:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
plug() { kill -9 "$(cat "$WORK/vm$1/qemu.pid")"; } # pull the plug on <n>
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }
for b in socat curl; do command -v $b >/dev/null || apt-get install -y -qq $b >/dev/null; done

log "a local ACME CA (Pebble)"
PV=v2.10.3
mkdir -p "$WORK/pebble"
if [ ! -f "$WORK/pebble/pebble.minica.pem" ]; then
  for t in pebble pebble-challtestsrv; do
    curl -fsSL "https://github.com/letsencrypt/pebble/releases/download/$PV/$t-linux-amd64.tar.gz" | tar -xz -C "$WORK/pebble"
  done
  for f in test/certs/localhost/cert.pem test/certs/localhost/key.pem test/certs/pebble.minica.pem; do
    curl -fsSL "https://raw.githubusercontent.com/letsencrypt/pebble/$PV/$f" -o "$WORK/pebble/$(basename $f)"
  done
fi
PEBBLE=$(find "$WORK/pebble" -type f -name pebble | head -1); CHALL=$(find "$WORK/pebble" -type f -name pebble-challtestsrv | head -1)
chmod +x "$PEBBLE" "$CHALL" 2>/dev/null || true
[ -x "$PEBBLE" ] && [ -x "$CHALL" ] || fail "pebble binaries"
printf '{"pebble": {"listenAddress": "0.0.0.0:14000", "managementListenAddress": "0.0.0.0:15000", "certificate": "%s", "privateKey": "%s", "httpPort": 80, "tlsPort": 443, "ocspResponderURL": "", "externalAccountBindingRequired": false}}\n' \
  "$WORK/pebble/cert.pem" "$WORK/pebble/key.pem" > "$WORK/pebble/config.json"
[ -f "$WORK/pebble.pids" ] && kill $(cat "$WORK/pebble.pids") 2>/dev/null || true
setsid "$CHALL" -defaultIPv4 $NET.11 -defaultIPv6 "" -dnsserver "$NET.1:8053" -http01 "" -https01 "" -tlsalpn01 "" -doh "" -management "$NET.1:8055" >"$WORK/pebble/chall.log" 2>&1 &
echo $! > "$WORK/pebble.pids"
PEBBLE_VA_NOSLEEP=1 setsid "$PEBBLE" -config "$WORK/pebble/config.json" -dnsserver "$NET.1:8053" >"$WORK/pebble/pebble.log" 2>&1 &
echo $! >> "$WORK/pebble.pids"
sleep 2
curl -sk https://127.0.0.1:14000/dir | grep -q newOrder || { tail "$WORK/pebble/pebble.log" "$WORK/pebble/chall.log"; fail "pebble not up"; }

log "booting two servers"
for n in 1 2; do create $n; start $n; done
for n in 1 2; do wait_ssh $NET.1$n; $SSH root@$NET.1$n 'cloud-init status --wait >/dev/null 2>&1 || true'; done

log "install and join"
$SSH root@$NET.11 "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install 1"
# Trust the test CA for ACME, and find it by name (its certificate is for "pebble").
scp -i $WORK/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "$WORK/pebble/pebble.minica.pem" root@$NET.11:/etc/cloudify-pebble.pem
$SSH root@$NET.11 "echo '$NET.1 pebble' >> /etc/hosts; mkdir -p /etc/systemd/system/cloudifyd.service.d; printf '[Service]\nEnvironment=CLOUDIFY_ACME_CA=/etc/cloudify-pebble.pem\n' > /etc/systemd/system/cloudifyd.service.d/acme.conf; systemctl daemon-reload"
$SSH root@$NET.11 "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup"
TOKEN=$($SSH root@$NET.11 cat /root/token)
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "http://$NET.11:7080" --token "$TOKEN" --name net >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join 2"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=cfy-net-1; N2=cfy-net-2
ID1=$($CLI nodes ls --json | jq -r --arg n $N1 '.nodes[]|select(.name==$n)|.id')
$CLI nodes ls
err() { "$@" 2>&1 || true; }
# host_of <server n> <host> [path] [curl args...]: the whoami answer's Hostname.
host_of() { curl -s -m 8 -H "Host: $2" "${@:4}" "http://$NET.1$1:7080${3:-/}" | sed -n 's/^Hostname: //p' || true; }
code_of() { curl -s -m 8 -o /dev/null -w '%{http_code}' -H "Host: $2" "${@:4}" "http://$NET.1$1:7080${3:-/}" || true; }

log "pods"
for p in web api; do $CLI pods create $p --image traefik/whoami:v1.10.3 --node $N1 -p 80 >/dev/null || fail "create $p"; done
for p in web api; do $CLI pods wait $p --timeout 5m >/dev/null || fail "$p did not start"; done

log "paths, redirects, wildcards"
$CLI endpoints add shop.test --pod web --port 80 >/dev/null || fail "shop.test"
$CLI endpoints add shop.test --pod api --port 80 --path /api --strip-path >/dev/null || fail "shop.test/api"
err $CLI endpoints add shop.test --pod api --port 80 --path /api | grep -qi "already published" || fail "duplicate path accepted"
$CLI endpoints add www.shop.test --redirect https://shop.test >/dev/null || fail "redirect"
$CLI endpoints add '*.apps.test' --pod web --port 80 >/dev/null || fail "wildcard"
$CLI endpoints add pr-1.apps.test --pod api --port 80 >/dev/null || fail "host under wildcard"
for i in $(seq 1 15); do [ "$(host_of 2 pr-1.apps.test)" = api ] && break; sleep 1; done # replication
for s in 1 2; do # server 2 relays to the pods on server 1
  [ "$(host_of $s shop.test /)" = web ] || fail "shop.test/ via server $s"
  [ "$(host_of $s shop.test /api/orders)" = api ] || fail "shop.test/api via server $s"
  [ "$(host_of $s other.apps.test)" = web ] || fail "wildcard via server $s"
  [ "$(host_of $s pr-1.apps.test)" = api ] || fail "host under wildcard via server $s"
done
curl -s -H "Host: shop.test" "http://$NET.11:7080/api/orders" | grep -q "GET /orders" || fail "path not stripped"
loc=$(curl -s -o /dev/null -w '%{redirect_url}' -H "Host: www.shop.test" "http://$NET.11:7080/a?b=1")
[ "$loc" = "https://shop.test/a?b=1" ] || fail "redirect went to $loc"

log "password, allowlist, headers"
echo "correct horse" | $CLI endpoints set shop.test --user ann --password-stdin >/dev/null || fail "set password"
[ "$(code_of 1 shop.test /)" = 401 ] || fail "no password let in"
[ "$(host_of 1 shop.test / -u 'ann:correct horse')" = web ] || fail "password refused"
[ "$(code_of 1 shop.test / -u ann:wrong)" = 401 ] || fail "wrong password let in"
$CLI endpoints set shop.test/api --allow-ip 10.9.9.9 >/dev/null || fail "allowlist"
[ "$(code_of 1 shop.test /api/x)" = 403 ] || fail "allowlist let the host in"
$CLI endpoints set shop.test/api --allow-ip $NET.0/24 >/dev/null || fail "allowlist 2"
[ "$(host_of 1 shop.test /api/x)" = api ] || fail "allowlist kept the host out"
$CLI endpoints set shop.test --header X-Cloudify-Test=yes >/dev/null || fail "header"
curl -s -D - -o /dev/null -u 'ann:correct horse' -H "Host: shop.test" "http://$NET.11:7080/" | grep -qi "^x-cloudify-test: yes" || fail "header missing"
$CLI endpoints ls

log "HTTPS without Cloudflare (Pebble issues the certificate)"
$CLI api PUT /edge/direct --data "{\"enabled\": true, \"directory\": \"https://pebble:14000/dir\", \"servers\": [\"$ID1\"]}" >/dev/null || fail "turn direct on"
for i in $(seq 1 30); do [ "$($CLI api GET /edge/direct | jq -r .here.listening)" = true ] && break; sleep 2; done
$CLI api GET /edge/direct | jq -c .here
$CLI endpoints add site.test --pod web --port 80 || fail "direct endpoint"
$CLI endpoints ls --json | jq -e '.endpoints[] | select(.host=="site.test") | .mode == "direct"' >/dev/null || fail "site.test not direct"
curl -sk https://127.0.0.1:15000/roots/0 > "$WORK/pebble-root.pem"
out=""
for i in $(seq 1 10); do
  out=$(curl -s -m 20 --cacert "$WORK/pebble-root.pem" --resolve site.test:443:$NET.11 https://site.test/ || true)
  echo "$out" | grep -q "Hostname: web" && break; sleep 3
done
echo "$out" | grep -q "Hostname: web" || { tail -20 "$WORK/pebble/pebble.log"; fail "no valid HTTPS answer for site.test"; }
loc=$(curl -s -o /dev/null -w '%{http_code} %{redirect_url}' --resolve site.test:80:$NET.11 http://site.test/x)
[ "$loc" = "301 https://site.test/x" ] || fail "http on port 80 answered $loc"
[ "$(curl -s -o /dev/null -w '%{http_code}' -k --resolve nothing.test:443:$NET.11 https://nothing.test/ || true)" != 200 ] || fail "certificate for an unknown name"

log "UDP through another server, and IPv6"
$CLI pods create echo --image alpine/socat:1.8.0.3 --node $N1 --command "socat UDP4-RECVFROM:9000,fork EXEC:cat" >/dev/null || fail "create echo"
$CLI pods wait echo --timeout 5m >/dev/null || fail "echo did not start"
$CLI endpoints add udp.test --kind udp --pod echo --port 9000 --public-port 19000 >/dev/null || fail "udp endpoint"
r=""
for i in $(seq 1 20); do r=$(echo ping-direct | socat -t2 - UDP4:$NET.11:19000 || true); [ "$r" = ping-direct ] && break; sleep 2; done
[ "$r" = ping-direct ] || fail "UDP on the pod's server answered '$r'"
for i in $(seq 1 20); do r=$(echo ping-relay | socat -t2 - UDP4:$NET.12:19000 || true); [ "$r" = ping-relay ] && break; sleep 2; done
[ "$r" = ping-relay ] || fail "UDP relayed by the other server answered '$r'"
$CLI nodes ls --json | jq -e --arg n $N1 '.nodes[]|select(.name==$n)|.publicIpv6 == "2001:db8:90::11"' >/dev/null || fail "IPv6 not detected"
$CLI endpoints add tcp.test --kind tcp --pod web --port 80 --public-port 18080 >/dev/null || fail "tcp endpoint"
for i in $(seq 1 20); do curl -s -m 5 "http://$NET.11:18080/" | grep -q "Hostname: web" && break; sleep 2; done
for i in $(seq 1 10); do curl -s -m 5 "http://[2001:db8:90::11]:18080/" | grep -q "Hostname: web" && break; sleep 2; done
curl -s -m 5 "http://[2001:db8:90::11]:18080/" | grep -q "Hostname: web" || fail "TCP endpoint over IPv6"

log "a registry as a cluster service"
$CLI pods create reg --image registry:2 --node $N1 -v data:/var/lib/registry --cluster-service >/dev/null || fail "create reg"
$CLI pods wait reg --timeout 5m >/dev/null || fail "reg did not start"
# A pod outside any project, on the other server, finds it by name too.
$CLI pods create probe --image busybox:1.36 --node $N2 --command "sh -c 'while ! wget -qO- -T 5 http://reg.cluster.internal:5000/v2/; do sleep 2; done; echo; echo reached-registry; sleep 1d'" >/dev/null || fail "create probe"
$CLI pods wait probe --timeout 5m >/dev/null || fail "probe did not start"
for i in $(seq 1 30); do $CLI logs probe -n 20 2>/dev/null | grep -q reached-registry && break; sleep 2; done
$CLI logs probe -n 20 | grep -q reached-registry || { $CLI logs probe -n 5; fail "a pod outside a project could not reach the cluster service"; }
printf 'services:\n  copy:\n    image: gcr.io/go-containerregistry/crane:v0.20.3\n    command: ["copy", "--insecure", "busybox:1.36", "reg.cluster.internal:5000/busybox:1.36"]\n    restart: "no"\n' > "$WORK/copy.yaml"
$CLI -y compose up -f "$WORK/copy.yaml" -p tools --node $N2 >/dev/null || fail "compose up copier"
ph=""
for i in $(seq 1 60); do
  ph=$($CLI api GET /pods/tools-copy | jq -r '.pod.status.phase + " " + ((.pod.status.exitCode // 0)|tostring)')
  [ "$ph" = "exited 0" ] && break; sleep 3
done
[ "$ph" = "exited 0" ] || { $CLI logs tools-copy -n 20; fail "a pod on another server could not push to the cluster registry ($ph)"; }
$CLI -y registries add reg.cluster.internal:5000 --insecure >/dev/null || fail "add cluster registry"
$CLI pods create fromreg --image reg.cluster.internal:5000/busybox:1.36 --node $N2 --command "sleep 1d" >/dev/null || fail "create fromreg"
$CLI pods wait fromreg --timeout 5m >/dev/null || { $CLI pods get fromreg; fail "server 2 could not pull from the cluster registry"; }

printf '\n\033[1;32mnetwork e2e passed\033[0m\n'
