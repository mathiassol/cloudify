#!/bin/bash
# Cross-site mesh test: two fresh Ubuntu VMs at two "sites", each behind its
# own NAT router (network namespaces doing masquerade, like home routers).
# The sites have no route to each other's LANs and site B forwards no ports.
#
#   site A: 192.168.81.0/24 --NAT-- 100.64.0.2 \
#                                               +-- "internet" 100.64.0.0/24 (host .1)
#   site B: 192.168.82.0/24 --NAT-- 100.64.0.3 /
#
# The host plays the internet: install files, a STUN server, and a TLS reverse
# proxy standing in for Cloudflare in front of server 1 (relay-a.mesh.test).
# Site A forwards TCP 7080 only (the "console URL" the join command uses).
#
# Checks: the join works through the console URL alone; the mesh hole-punches
# a direct path across both NATs; the cluster replicates over it; with direct
# UDP blocked the mesh falls back to the relay and replication keeps working;
# unblocking upgrades back to direct.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/mesh-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-mesh-e2e
INET=100.64.0
mkdir -p "$WORK/www/dl"
log() { printf '\n\033[1;35m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[1;31mFAIL: %s\033[0m\n' "$*"; diag; exit 1; }
diag() {
  for s in a b; do
    echo "--- server $s mesh status"; vmssh $s "curl -s -H 'Authorization: Bearer $TOKEN' http://127.0.0.1:7080/api/v1/mesh" 2>/dev/null || true
    echo; echo "--- server $s log (mesh)"; vmssh $s "journalctl -u cloudifyd --no-pager | grep -i mesh | tail -20" 2>/dev/null || true
  done
}
TOKEN=""

log "host prep"
. "$REPO/test/e2e/lab.sh"; lab_begin
modprobe kvm_amd 2>/dev/null || modprobe kvm_intel 2>/dev/null || true
modprobe tun || true
[ -e /dev/kvm ] || fail "/dev/kvm missing"
for b in qemu-system-x86_64 genisoimage python3 jq ssh openssl; do command -v $b >/dev/null || NEED=1; done
[ -z "${NEED:-}" ] || apt-get install -y -qq qemu-system-x86 qemu-utils genisoimage python3 jq openssh-client openssl >/dev/null

# Clean up a previous run.
for s in a b; do
  [ -f "$WORK/vm$s/qemu.pid" ] && kill -9 "$(cat "$WORK/vm$s/qemu.pid")" 2>/dev/null || true
  ip netns del "r$s" 2>/dev/null || true
  ip link del "v$s" 2>/dev/null || true
done
[ -f "$WORK/helpers.pid" ] && kill $(cat "$WORK/helpers.pid") 2>/dev/null || true
sleep 1

# The "internet".
ip link show brinet >/dev/null 2>&1 || ip link add brinet type bridge
ip addr show brinet | grep -q "$INET.1/24" || ip addr add "$INET.1/24" dev brinet
ip link set brinet up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfymesh-e2e
delete table ip cfymesh-e2e
table ip cfymesh-e2e {
  chain e2epost { type nat hook postrouting priority srcnat; policy accept; ip saddr $INET.0/24 oifname != "brinet" masquerade; }
  chain e2efwd { type filter hook forward priority filter - 10; policy accept; iifname "brinet" accept; oifname "brinet" ct state established,related accept; }
}
EOF
# Docker-style FORWARD DROP policies would block the sites' internet access.
iptables -C FORWARD -i brinet -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brinet -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brinet -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brinet -j ACCEPT 2>/dev/null || true

site() { # site <a|b> <wan-ip> <lan-prefix>
  local s=$1 wan=$2 lan=$3 ns="r$1"
  ip netns add $ns
  ip link add "v$s" type veth peer name wan
  ip link set "v$s" master brinet up
  ip link set wan netns $ns
  ip -n $ns addr add "$wan/24" dev wan
  ip -n $ns link set wan up
  ip -n $ns link set lo up
  ip -n $ns route add default via $INET.1
  ip -n $ns link add brlan type bridge
  ip -n $ns addr add "$lan.1/24" dev brlan
  ip -n $ns link set brlan up
  ip netns exec $ns sysctl -qw net.ipv4.ip_forward=1
  ip netns exec $ns nft -f - <<EOF
table ip nat {
  chain e2epost { type nat hook postrouting priority srcnat; policy accept; oifname "wan" masquerade; }
  chain e2epre { type nat hook prerouting priority dstnat; policy accept; }
}
table ip filter {
  chain e2efwd {
    type filter hook forward priority filter; policy drop;
    iifname "brlan" accept
    ct state established,related accept
    ct status dnat accept
  }
  # Like a home router: unsolicited traffic to the router itself is dropped
  # (before conntrack confirms it, so it leaves no state behind).
  chain e2ein {
    type filter hook input priority filter; policy accept;
    iifname "wan" ct state established,related accept
    iifname "wan" drop
  }
}
EOF
}
site a $INET.2 192.168.81
site b $INET.3 192.168.82
# Site A publishes its console (TCP 7080) like a port forward or tunnel would.
ip netns exec ra nft add rule ip nat e2epre iifname wan tcp dport 7080 dnat to 192.168.81.11:7080

log "internet services: install files, STUN, TLS relay proxy"
CH="$REPO/dist/test-channel"
[ -f "$CH/dl/manifest.json" ] || fail "run test/e2e/build-test-releases.sh first"
cp "$REPO/scripts/install.sh" "$WORK/www/install.sh"
cp "$CH"/dl/* "$WORK/www/dl/"
TESTPUB=$(cat "$CH/test-key.pub")
cd "$WORK"
openssl ecparam -name prime256v1 -genkey -noout -out ca.key 2>/dev/null
openssl req -x509 -new -key ca.key -subj /CN=cloudify-mesh-test-ca -days 2 -out ca.crt 2>/dev/null
openssl ecparam -name prime256v1 -genkey -noout -out relay.key 2>/dev/null
openssl req -new -key relay.key -subj /CN=relay-a.mesh.test -out relay.csr 2>/dev/null
printf 'subjectAltName=DNS:relay-a.mesh.test\n' > relay.ext
openssl x509 -req -in relay.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 2 -extfile relay.ext -out relay.crt 2>/dev/null
cat > stun.py <<'EOF'
import socket, struct, sys
M = 0x2112A442
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.bind((sys.argv[1], 3478))
while True:
    d, (ip, port) = s.recvfrom(1500)
    if len(d) < 20 or struct.unpack("!H", d[:2])[0] != 1:
        continue
    xip = struct.unpack("!I", socket.inet_aton(ip))[0] ^ M
    attr = struct.pack("!HHBBHI", 0x20, 8, 0, 1, port ^ (M >> 16), xip)
    s.sendto(struct.pack("!HHI", 0x0101, len(attr), M) + d[8:20] + attr, (ip, port))
EOF
cat > relayproxy.py <<'EOF'
# TLS-terminating TCP proxy: stands in for Cloudflare in front of server 1.
import asyncio, ssl, sys
listen, target = sys.argv[1], sys.argv[2]
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain("relay.crt", "relay.key")
async def pipe(r, w):
    try:
        while (b := await r.read(65536)):
            w.write(b); await w.drain()
    except Exception:
        pass
    finally:
        w.close()
async def handle(cr, cw):
    th, tp = target.rsplit(":", 1)
    try:
        ur, uw = await asyncio.open_connection(th, int(tp))
    except Exception:
        cw.close(); return
    await asyncio.gather(pipe(cr, uw), pipe(ur, cw))
async def main():
    h, p = listen.rsplit(":", 1)
    srv = await asyncio.start_server(handle, h, int(p), ssl=ctx)
    async with srv:
        await srv.serve_forever()
asyncio.run(main())
EOF
(cd "$WORK/www" && setsid python3 -m http.server 8000 --bind $INET.1 >/dev/null 2>&1 & echo $! >> "$WORK/helpers.pid")
setsid python3 stun.py $INET.1 >"$WORK/stun.log" 2>&1 & echo $! >> "$WORK/helpers.pid"
setsid python3 relayproxy.py $INET.1:443 $INET.2:7080 >"$WORK/relay.log" 2>&1 & echo $! >> "$WORK/helpers.pid"

[ -f "$WORK/noble.img" ] || cp /root/cfy-e2e/noble.img "$WORK/noble.img" 2>/dev/null || curl -fsSL -o "$WORK/noble.img" https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img
[ -f "$WORK/id_ed25519" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_ed25519"
SSHO="-i $WORK/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5"
vmip() { [ "$1" = a ] && echo 192.168.81.11 || echo 192.168.82.11; }
vmssh() { local s=$1; shift; ip netns exec "r$s" ssh $SSHO root@"$(vmip $s)" "$@"; }

boot() { # boot <a|b>
  local s=$1 ip lan dir="$WORK/vm$1" mac
  ip=$(vmip $s); lan=${ip%.*}; mac="52:54:00:88:00:0$([ $s = a ] && echo 1 || echo 2)"
  rm -rf "$dir"; mkdir -p "$dir"
  qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/noble.img" "$dir/disk.qcow2" 20G
  cat > "$dir/user-data" <<EOF
#cloud-config
hostname: site-$s
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-mesh-%s-%s\nlocal-hostname: site-%s\n' "$s" "$RANDOM" "$s" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "$mac"}
    set-name: eth0
    addresses: [$ip/24]
    routes: [{to: default, via: $lan.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
  ip netns exec "r$s" ip tuntap add dev tap0 mode tap
  ip netns exec "r$s" ip link set tap0 master brlan up
  ip netns exec "r$s" qemu-system-x86_64 -name "cfy-mesh-$s" -machine q35,accel=kvm -cpu host -smp 2 -m 3072 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=tap0,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=$mac" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
wait_ssh() { for i in $(seq 1 90); do vmssh $1 true 2>/dev/null && return 0; sleep 2; done; fail "ssh to site $1"; }

log "booting one server per site"
boot a; boot b
wait_ssh a; wait_ssh b
for s in a b; do
  vmssh $s 'cloud-init status --wait >/dev/null 2>&1 || true'
  # Point STUN at the test internet and trust the stand-in relay certificate.
  vmssh $s "mkdir -p /etc/systemd/system/cloudifyd.service.d && printf '[Service]\nEnvironment=CLOUDIFY_STUN=$INET.1:3478\n' > /etc/systemd/system/cloudifyd.service.d/stun.conf"
  ip netns exec "r$s" scp $SSHO -q "$WORK/ca.crt" root@"$(vmip $s)":/usr/local/share/ca-certificates/cloudify-mesh-test.crt
  vmssh $s "update-ca-certificates >/dev/null 2>&1; echo '$INET.1 relay-a.mesh.test' >> /etc/hosts"
done
vmssh b "ping -c1 -W2 192.168.81.11 >/dev/null 2>&1" && fail "site B can reach site A's LAN directly (topology broken)"
echo "sites isolated: site B cannot reach site A's LAN"

log "server A: install + setup (relay host relay-a.mesh.test)"
vmssh a "curl -fsSL http://$INET.1:8000/install.sh | CLOUDIFY_URL=http://$INET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install on A"
vmssh a "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup A"
vmssh a "jq '.meshRelayHost=\"relay-a.mesh.test\"' /etc/cloudify/cloudifyd.json > /tmp/c && mv /tmp/c /etc/cloudify/cloudifyd.json && systemctl daemon-reload && systemctl restart cloudifyd"
TOKEN=$(vmssh a cat /root/token)
api() { # api <site> <method> <path> [json]
  vmssh $1 "curl -fsS -X $2 -H 'Authorization: Bearer $TOKEN' -H 'Content-Type: application/json' ${4:+-d '$4'} http://127.0.0.1:7080/api/v1$3"
}
for i in $(seq 1 60); do api a GET /mesh 2>/dev/null | jq -e '.status=="up"' >/dev/null 2>&1 && break; sleep 2; done
api a GET /mesh | jq -c '{status, publicAddr, meshIp}' || fail "mesh status on A"
for i in $(seq 1 30); do api a GET /nodes | jq -e '.nodes[0].meshEndpoints|map(startswith("100.64.0.2:"))|any' >/dev/null 2>&1 && break; sleep 2; done
api a GET /nodes | jq -c '.nodes[0]|{meshEndpoints, relayHost}'

log "server B: join through A's console URL only"
JOIN=$(curl -fsS -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{}' "http://$INET.2:7080/api/v1/cluster/join-tokens" | jq -r .command)
echo "$JOIN"
JOIN="${JOIN/sudo bash/bash}"
vmssh b "export CLOUDIFY_STUN=$INET.1:3478; $JOIN" || fail "join"

log "direct path across both NATs (hole punching)"
nodeB=""
for i in $(seq 1 60); do
  P=$(api a GET /nodes 2>/dev/null | jq -r '.nodes[]|select(.self|not)|.peer.path // ""')
  C=$(api a GET /nodes 2>/dev/null | jq -r '.nodes[]|select(.self|not)|.peer.connected // false')
  [ "$P" = direct-internet ] && [ "$C" = true ] && break
  sleep 2
done
api a GET /mesh | jq -c '.peers[]|{name, path, via, rttMs}'
api b GET /mesh | jq -c '.peers[]|{name, path, via, rttMs}'
[ "$P" = direct-internet ] || fail "expected a direct internet path, got '$P'"
[ "$C" = true ] || fail "cluster link A->B not connected over the mesh"
echo "direct WireGuard path through both NATs: OK"

log "replication across sites"
api a PUT /secrets '{"name":"MESH_TEST","value":"over-the-mesh","scope":"global"}' >/dev/null || fail "create secret on A"
for i in $(seq 1 30); do api b GET /secrets 2>/dev/null | grep -q MESH_TEST && break; sleep 1; done
api b GET /secrets | grep -q MESH_TEST || fail "secret did not replicate to B"
echo "A -> B replication: OK"

log "block direct UDP between the sites: relay fallback"
ip netns exec rb nft add table ip block
ip netns exec rb nft add chain ip block e2efwd '{ type filter hook forward priority filter - 1; policy accept; }'
ip netns exec rb nft add rule ip block e2efwd ip daddr $INET.2 udp dport != 53 drop
ip netns exec rb nft add rule ip block e2efwd ip saddr $INET.2 meta l4proto udp drop
for i in $(seq 1 60); do
  P=$(api a GET /nodes 2>/dev/null | jq -r '.nodes[]|select(.self|not)|.peer.path // ""')
  PB=$(api b GET /nodes 2>/dev/null | jq -r '.nodes[]|select(.self|not)|.peer.path // ""')
  [ "$P" = relay ] && [ "$PB" = relay ] && break
  sleep 2
done
api b GET /mesh | jq -c '.peers[]|{name, path, relayHost}'
[ "$P" = relay ] && [ "$PB" = relay ] || fail "expected relay path on both sides, got A='$P' B='$PB'"
api a PUT /secrets '{"name":"MESH_RELAY","value":"via-relay","scope":"global"}' >/dev/null
for i in $(seq 1 45); do api b GET /secrets 2>/dev/null | grep -q MESH_RELAY && break; sleep 1; done
api b GET /secrets | grep -q MESH_RELAY || fail "replication over the relay"
grep -c . "$WORK/relay.log" >/dev/null || true
echo "relay fallback carries the cluster: OK"

log "unblock: path upgrades back to direct"
ip netns exec rb nft delete table ip block
for i in $(seq 1 60); do
  P=$(api a GET /nodes 2>/dev/null | jq -r '.nodes[]|select(.self|not)|.peer.path // ""')
  [ "$P" = direct-internet ] && break
  sleep 2
done
[ "$P" = direct-internet ] || fail "did not return to direct, got '$P'"
api a GET /mesh | jq -c '.peers[]|{name, path, via, rttMs}'

log "PASS — cross-NAT join, hole-punched direct mesh, replication, relay fallback and recovery all work"
