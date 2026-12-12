#!/bin/bash
# Teams and automation on two fresh Ubuntu VMs: project permissions and
# project secrets, the audit export, personal notification guards, single
# sign-on through a real OpenID Connect provider (Dex, as a pod), the MCP
# server, project files (export, apply, prune), GitOps from an SSH Git
# server pod, and the Terraform provider with the real terraform CLI.
#
# Run as root on a Linux host with KVM (e.g. WSL2): bash test/e2e/teams-e2e.sh <repo-dir>
# Needs dist/test-channel (bash test/e2e/build-test-releases.sh).
set -euo pipefail
REPO="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
WORK=/root/cfy-teams-e2e
NET=192.168.91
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
ip link show brteam >/dev/null 2>&1 || ip link add brteam type bridge
ip addr show brteam | grep "$NET.1/24" >/dev/null || ip addr add "$NET.1/24" dev brteam
ip -6 addr show brteam | grep "2001:db8:91::1/64" >/dev/null || ip -6 addr add 2001:db8:91::1/64 dev brteam nodad
ip link set brteam up
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<EOF
table ip cfyteam
delete table ip cfyteam
table ip cfyteam {
  chain cpost { type nat hook postrouting priority srcnat; policy accept; ip saddr $NET.0/24 oifname != "brteam" masquerade; }
  chain cfwd { type filter hook forward priority filter - 10; policy accept; iifname "brteam" accept; oifname "brteam" ct state established,related accept; }
}
EOF
iptables -C FORWARD -i brteam -j ACCEPT 2>/dev/null || iptables -I FORWARD -i brteam -j ACCEPT 2>/dev/null || true
iptables -C FORWARD -o brteam -j ACCEPT 2>/dev/null || iptables -I FORWARD -o brteam -j ACCEPT 2>/dev/null || true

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
hostname: cfy-team-$n
disable_root: false
users:
  - name: root
    ssh_authorized_keys: ["$(cat $WORK/id_ed25519.pub)"]
EOF
  printf 'instance-id: cfy-team-%s-%s\nlocal-hostname: cfy-team-%s\n' "$n" "$RANDOM" "$n" > "$dir/meta-data"
  cat > "$dir/network-config" <<EOF
version: 2
ethernets:
  eth0:
    match: {macaddress: "52:54:00:91:00:0$n"}
    set-name: eth0
    addresses: [$ip/24, "2001:db8:91::1$1/64"]
    routes: [{to: default, via: $NET.1}]
    nameservers: {addresses: [1.1.1.1, 8.8.8.8]}
EOF
  (cd "$dir" && genisoimage -quiet -output seed.iso -volid cidata -joliet -rock user-data meta-data network-config)
}
start() { # start <n>: power on (again)
  local n=$1 dir="$WORK/vm$1" tap="tapteam$1"
  ip link del "$tap" 2>/dev/null || true
  ip tuntap add dev "$tap" mode tap && ip link set "$tap" master brteam up
  qemu-system-x86_64 -name "cfy-team-$n" -machine q35,accel=kvm -cpu host -smp 2 -m 2560 \
    -drive "file=$dir/disk.qcow2,if=virtio" -drive "file=$dir/seed.iso,if=virtio,format=raw" \
    -netdev "tap,id=n0,ifname=$tap,script=no,downscript=no" -device "virtio-net-pci,netdev=n0,mac=52:54:00:91:00:0$n" \
    -display none -serial "file:$dir/console.log" -pidfile "$dir/qemu.pid" -daemonize
}
plug() { kill -9 "$(cat "$WORK/vm$1/qemu.pid")"; } # pull the plug on <n>
wait_ssh() { for i in $(seq 1 90); do $SSH root@"$1" true 2>/dev/null && return 0; sleep 2; done; fail "ssh to $1"; }
for b in socat curl; do command -v $b >/dev/null || apt-get install -y -qq $b >/dev/null; done

for b in curl unzip git; do command -v $b >/dev/null || apt-get install -y -qq $b >/dev/null; done
HELP="python3 $REPO/test/e2e/teams_helper.py"
BASE="http://$NET.11:7080"

log "booting two servers"
for n in 1 2; do create $n; start $n; done
for n in 1 2; do wait_ssh $NET.1$n; $SSH root@$NET.1$n 'cloud-init status --wait >/dev/null 2>&1 || true'; done

log "install and join"
$SSH root@$NET.11 "curl -fsSL http://$NET.1:8000/install.sh | CLOUDIFY_URL=http://$NET.1:8000 CLOUDIFY_EXTRA_KEYS=$TESTPUB CLOUDIFY_NO_SETUP=1 bash" >/dev/null || fail "install 1"
$SSH root@$NET.11 "CLOUDIFY_EXTRA_KEYS=$TESTPUB cloudifyd setup --owner admin:supersecret123 --listen 0.0.0.0:7080 --token-file /root/token" >/dev/null || fail "setup"
TOKEN=$($SSH root@$NET.11 cat /root/token)
export CLOUDIFY_CONFIG="$WORK/cli.json"; rm -f "$CLOUDIFY_CONFIG"
for i in $(seq 1 30); do $CLI login "$BASE" --token "$TOKEN" --name owner >/dev/null 2>&1 && break; sleep 2; done
JOIN=$($CLI nodes add --json | jq -r .command)
$SSH root@$NET.12 "$JOIN" >/dev/null || fail "join 2"
for i in $(seq 1 60); do [ "$($CLI nodes ls --json | jq '[.nodes[]|select(.online)]|length')" = 2 ] && break; sleep 2; done
N1=cfy-team-1; N2=cfy-team-2
$CLI nodes ls
err() { "$@" 2>&1 || true; }
as_ann() { CLOUDIFY_URL=$BASE CLOUDIFY_TOKEN=$ANN "$CLI" "$@"; }

log "project permissions"
$CLI projects create shop --env production --env staging >/dev/null || fail "create project"
$CLI pods create web --image traefik/whoami:v1.10.3 --project shop --env-name production -p 80 >/dev/null || fail "create web"
$CLI pods create solo --image busybox:1.36 --command "sleep 1d" >/dev/null || fail "create solo"
$CLI api POST /users --data '{"username":"ann","password":"correct-horse-9"}' >/dev/null || fail "create ann"
ANN=$($HELP token $BASE ann correct-horse-9) || fail "ann's token"
[ -n "$ANN" ] || fail "no token for ann"
[ "$(as_ann pods ls --json | jq '.pods | length')" = 0 ] || fail "ann sees pods before she has access"
$CLI projects share shop ann --env staging --level developer >/dev/null || fail "share staging"
$CLI projects access shop | grep "ann.*staging.*developer" >/dev/null || { $CLI projects access shop; fail "access list"; }
as_ann pods create api --image traefik/whoami:v1.10.3 --project shop --env-name staging -p 80 >/dev/null || fail "ann could not create a staging pod"
err as_ann pods create api2 --image traefik/whoami:v1.10.3 --project shop --env-name production | grep -qi "permission\|forbidden" || fail "ann created a production pod"
err as_ann pods create loose --image busybox:1.36 | grep -qi "permission\|forbidden" || fail "ann created a pod outside the project"
[ "$(as_ann pods ls --json | jq -r '[.pods[].name] | sort | join(",")')" = "api" ] || fail "ann sees the wrong pods: $(as_ann pods ls --json | jq -c '[.pods[].name]')"
err as_ann pods rm api -y | grep -qi "permission\|forbidden" || fail "a developer deleted a pod"
err as_ann projects share shop ann --level admin | grep -qi "may not\|forbidden" || fail "ann raised her own access"
as_ann projects ls --json | jq -e '.projects[] | select(.id=="shop")' >/dev/null || fail "ann does not see the project"

log "project secrets"
echo -n "staging-key" | $CLI secrets set STRIPE_KEY --scope project --target shop/staging >/dev/null || fail "project secret"
echo -n "global-key" | $CLI secrets set STRIPE_KEY --scope global >/dev/null || fail "global secret"
$CLI pods edit api --secret STRIPE_KEY >/dev/null || fail "use the secret"
$CLI pods wait api --timeout 5m >/dev/null || fail "api did not start"
$CLI pods create box --image busybox:1.36 --project shop --env-name production --command "sleep 1d" --secret STRIPE_KEY >/dev/null || fail "box"
$CLI pods wait box --timeout 5m >/dev/null || fail "box did not start"
for i in $(seq 1 20); do v=$($CLI exec box -- printenv STRIPE_KEY 2>/dev/null || true); [ "$v" = global-key ] && break; sleep 2; done
[ "$v" = global-key ] || fail "production pod got '$v'"
as_ann secrets ls --json | jq -e '[.secrets[].scope] == ["project"]' >/dev/null || fail "ann sees secrets outside her environment: $(as_ann secrets ls --json | jq -c '[.secrets[].id]')"

log "audit export"
$CLI audit --since 1h --format csv -o "$WORK/audit.csv" 2>/dev/null || fail "audit export"
grep -q "project.access" "$WORK/audit.csv" || fail "audit export misses the share"
head -1 "$WORK/audit.csv" | grep "^time,actor,action" >/dev/null || fail "csv header"
[ "$($CLI audit --target project:shop --json | jq '.entries | length')" -ge 1 ] || fail "audit filter by project"

log "personal notifications stay on the internet"
err as_ann notify mine add webhook --url https://$NET.1:9/hook | grep "not a public address" >/dev/null || fail "a personal webhook reached a private address"
[ "$(as_ann notify mine ls --json | jq '.channels | length')" = 0 ] || fail "the failed channel was kept"

log "single sign-on with Dex"
cat > "$WORK/dex.json" <<EOF
{"name":"dex","image":"ghcr.io/dexidp/dex:v2.41.1","entrypoint":["/usr/local/bin/dex"],"args":["serve","/etc/dex/config.yaml"],
 "ports":[{"port":5556}],
 "files":[{"path":"/etc/dex/config.yaml","content":"issuer: http://$NET.12:5556/dex\nstorage: {type: memory}\nweb: {http: 0.0.0.0:5556}\nenablePasswordDB: true\noauth2: {skipApprovalScreen: true}\nstaticClients:\n- id: cloudify\n  secret: dexsecret\n  name: Cloudify\n  redirectURIs: ['$BASE/api/v1/auth/sso/dex/callback']\nstaticPasswords:\n- email: dora@example.com\n  hash: \"\$2a\$10\$2b2cU8CPhOTaGrs1HRQuAueS7JTT5ZHsHSzYiFPm1leZck7Mc8T4W\"\n  username: dora\n  userID: 08a8684b-db88-4b73-90a9-3cd1661f5466\n"}]}
EOF
$CLI pods create dex -f "$WORK/dex.json" --node $N2 >/dev/null || fail "create dex"
$CLI pods wait dex --timeout 5m >/dev/null || { $CLI logs dex -n 30; fail "dex did not start"; }
$CLI endpoints add dex.test --kind tcp --pod dex --port 5556 --public-port 5556 >/dev/null || fail "dex endpoint"
for i in $(seq 1 30); do curl -sf -m 5 http://$NET.12:5556/dex/.well-known/openid-configuration >/dev/null && break; sleep 2; done
ROLE=$($CLI api POST /roles --data '{"name":"sso-viewer","grants":[{"action":"nodes.view","resource":"*"}]}' | jq -r .role.id)
$CLI sso set dex --name Dex --issuer http://$NET.12:5556/dex --client-id cloudify --client-secret dexsecret --auto-create --role "*=$ROLE" >/dev/null || fail "sso set"
curl -s $BASE/api/v1/auth/sso | jq -e '.providers[] | select(.id=="dex")' >/dev/null || fail "dex not on the sign-in page"
ME=$($HELP sso $BASE dex dora@example.com password) || fail "sign-in through dex"
echo "$ME" | jq -e '.user.username == "dora" and (.grants | map(.action) | index("nodes.view"))' >/dev/null || fail "SSO account: $ME"
$HELP sso $BASE dex dora@example.com wrong 2>/dev/null && fail "a wrong password got through"

log "MCP server"
OUT=$(CLOUDIFY_URL=$BASE CLOUDIFY_TOKEN=$ANN $HELP mcp "$CLI") || fail "mcp session"
echo "$OUT" | jq -e '.tools > 20 and .has_pods_rm and (.pods_ls | contains("\"api\"")) and (.pods_ls | contains("\"web\"") | not) and .nodes_ls_error' >/dev/null || fail "mcp as ann: $OUT"
OUT=$(CLOUDIFY_URL=$BASE CLOUDIFY_TOKEN=$ANN $HELP mcp "$CLI" --read-only) || fail "mcp read-only"
echo "$OUT" | jq -e '.has_pods_rm | not' >/dev/null || fail "read-only mcp offers pods_rm"

log "project files: export, apply, prune"
$CLI projects export shop -o "$WORK/shop.yaml" || fail "export"
grep -q "STRIPE_KEY" "$WORK/shop.yaml" || fail "export lists no secret names"
$CLI apply -f "$WORK/shop.yaml" --dry-run | grep "Nothing to change" >/dev/null || { $CLI apply -f "$WORK/shop.yaml" --dry-run; fail "a fresh export is not in sync"; }
sed -i 's#image: traefik/whoami:v1.10.3#image: traefik/whoami:v1.11.0#' "$WORK/shop.yaml"
$CLI apply -f "$WORK/shop.yaml" --dry-run | grep "~ pod web" >/dev/null || fail "plan misses the image change"
$CLI apply -f "$WORK/shop.yaml" >/dev/null || fail "apply"
[ "$($CLI api GET /pods/web | jq -r .pod.image)" = traefik/whoami:v1.11.0 ] || fail "image not applied"
# A staging developer applies the same file: only staging may change.
$CLI --json projects export shop -o "$WORK/shop-ann.json" 2>/dev/null || fail "json export"
python3 - "$WORK" <<'PY'
import json, sys
w = sys.argv[1]; d = json.load(open(w + "/shop-ann.json"))
for p in d["pods"]:
    if p["name"] == "api":
        p["description"] = "changed by ann"
json.dump(d, open(w + "/shop-ann.json", "w"))
for p in d["pods"]:
    if p["name"] == "web":
        p["image"] = "traefik/whoami:v1.10.3"
json.dump(d, open(w + "/shop-ann2.json", "w"))
PY
as_ann apply -f "$WORK/shop-ann.json" >/dev/null || fail "ann could not apply a staging change"
[ "$($CLI api GET /pods/api | jq -r .pod.description)" = "changed by ann" ] || fail "ann's change not applied"
err as_ann apply -f "$WORK/shop-ann2.json" | grep -qi "may not change pod web" || fail "ann changed production through a file"
# Prune: box leaves the file (edited as JSON).
$CLI --json projects export shop -o "$WORK/shop.json" 2>/dev/null || fail "json export"
python3 - "$WORK/shop.json" <<'PY'
import json, sys
p = sys.argv[1]; d = json.load(open(p))
d["pods"] = [x for x in d["pods"] if x["name"] != "box"]
json.dump(d, open(p, "w"))
PY
$CLI apply -f "$WORK/shop.json" --prune --dry-run | grep -- "- pod box" >/dev/null || fail "prune plan"
$CLI -y apply -f "$WORK/shop.json" --prune >/dev/null || fail "prune"
$CLI api GET /pods/box >/dev/null 2>&1 && fail "box survived the prune"

log "GitOps from an SSH Git server"
cat > "$WORK/gitops.yaml" <<EOF
project: gitops
environments: [production]
pods:
  - name: g-web
    image: traefik/whoami:v1.10.3
    ports: [{port: 80}]
EOF
python3 - "$WORK" <<'PY'
import json, sys
w = sys.argv[1]
script = """set -e
apk add --no-cache openssh-server git >/dev/null
ssh-keygen -A >/dev/null
echo /usr/bin/git-shell >> /etc/shells
adduser -D -s /usr/bin/git-shell git && sed -i 's/^git:!/git:*/' /etc/shadow
mkdir -p /home/git/.ssh /home/git/me && touch /home/git/.ssh/authorized_keys
git init -q --bare -b main /home/git/me/infra.git
git clone -q /home/git/me/infra.git /tmp/w && cp /seed/cloudify.yaml /tmp/w/ && cd /tmp/w
git -c user.name=e2e -c user.email=e2e@x add . && git -c user.name=e2e -c user.email=e2e@x commit -qm first && git push -q origin main
chown -R git:git /home/git && chmod 700 /home/git/.ssh
exec /usr/sbin/sshd -D -e
"""
spec = {"name": "gitsrv", "image": "alpine:3.20", "command": ["/bin/sh", "-c", script], "ports": [{"port": 22}],
        "files": [{"path": "/seed/cloudify.yaml", "content": open(w + "/gitops.yaml").read()}]}
json.dump(spec, open(w + "/gitsrv.json", "w"))
PY
$CLI pods create gitsrv -f "$WORK/gitsrv.json" --node $N1 >/dev/null || fail "create gitsrv"
$CLI pods wait gitsrv --timeout 5m >/dev/null || fail "gitsrv did not start"
GITIP=$($CLI api GET /pods/gitsrv | jq -r .pod.status.ip)
for i in $(seq 1 30); do $CLI exec gitsrv -- sh -c 'pgrep sshd' >/dev/null 2>&1 && break; sleep 2; done
KEY=$($CLI repos add infra git@$GITIP:me/infra.git --auth ssh --kind config --node $N1 --no-deploy --json | jq -r .repo.publicKey)
[ -n "$KEY" ] && [ "$KEY" != null ] || fail "no deploy key"
$CLI exec gitsrv -- sh -c "echo '$KEY' >> /home/git/.ssh/authorized_keys" || fail "add deploy key"
$CLI repos deploy infra --follow || { $CLI repos logs infra; fail "gitops deploy"; }
$CLI pods wait g-web --timeout 5m >/dev/null || fail "g-web from the repository did not start"
$CLI exec gitsrv -- sh -c 'git config --global --add safe.directory "*" && cd /tmp/w && sed -i "s#v1.10.3#v1.11.0#" cloudify.yaml && git -c user.name=e2e -c user.email=e2e@x commit -qam second && git push -q origin main' || fail "push"
$CLI repos deploy infra --follow >/dev/null || { $CLI repos logs infra; fail "second gitops deploy"; }
[ "$($CLI api GET /pods/g-web | jq -r .pod.image)" = traefik/whoami:v1.11.0 ] || fail "the pushed change was not applied"

log "Terraform provider"
TFV=1.10.5
if [ ! -x "$WORK/terraform" ]; then
  curl -fsSL -o "$WORK/tf.zip" "https://releases.hashicorp.com/terraform/$TFV/terraform_${TFV}_linux_amd64.zip"
  unzip -oq "$WORK/tf.zip" -d "$WORK" terraform
fi
mkdir -p "$WORK/tfplugins" "$WORK/tf"
(cd "$REPO/terraform" && PATH=$PATH:/usr/local/go/bin go build -o "$WORK/tfplugins/terraform-provider-cloudify" .) || fail "build provider"
cat > "$WORK/terraformrc" <<EOF
provider_installation {
  dev_overrides { "registry.terraform.io/mathiassol/cloudify" = "$WORK/tfplugins" }
  direct {}
}
EOF
cat > "$WORK/tf/tf.cloudify.yaml" <<EOF
project: tf
environments: [production]
pods:
  - name: tf-web
    image: traefik/whoami:v1.10.3
    ports: [{port: 80}]
    secrets: [{name: TF_KEY, env: TF_KEY}]
EOF
cat > "$WORK/tf/main.tf" <<EOF
terraform {
  required_providers {
    cloudify = { source = "mathiassol/cloudify" }
  }
}
variable "token" {
  type      = string
  sensitive = true
}
provider "cloudify" {
  url   = "$BASE"
  token = var.token
}
resource "cloudify_project" "tf" {
  config        = file("tf.cloudify.yaml")
  allow_destroy = false
}
resource "cloudify_secret" "key" {
  name   = "TF_KEY"
  scope  = "project"
  target = "tf"
  value  = "from-terraform"
  depends_on = [cloudify_project.tf]
}
EOF
TF() { (cd "$WORK/tf" && TF_CLI_CONFIG_FILE="$WORK/terraformrc" TF_VAR_token="$TOKEN" TF_IN_AUTOMATION=1 "$WORK/terraform" "$@"); }
TF apply -auto-approve -no-color >"$WORK/tf-apply.log" 2>&1 || { cat "$WORK/tf-apply.log"; fail "terraform apply"; }
$CLI pods wait tf-web --timeout 5m >/dev/null || fail "tf-web did not start"
$CLI secrets ls --scope project --target tf --json | jq -e '.secrets[] | select(.name=="TF_KEY")' >/dev/null || fail "secret from terraform"
set +e; TF plan -detailed-exitcode -no-color >"$WORK/tf-plan.log" 2>&1; rc=$?; set -e
[ $rc = 0 ] || { cat "$WORK/tf-plan.log"; fail "terraform sees changes right after apply ($rc)"; }
$CLI pods edit tf-web --image traefik/whoami:v1.11.0 >/dev/null || fail "change outside terraform"
set +e; TF plan -detailed-exitcode -no-color >"$WORK/tf-plan.log" 2>&1; rc=$?; set -e
[ $rc = 2 ] || { cat "$WORK/tf-plan.log"; fail "terraform missed the drift ($rc)"; }
TF apply -auto-approve -no-color >/dev/null 2>&1 || fail "terraform apply after drift"
[ "$($CLI api GET /pods/tf-web | jq -r .pod.image)" = traefik/whoami:v1.10.3 ] || fail "drift not undone"
TF destroy -auto-approve -no-color >"$WORK/tf-destroy.log" 2>&1 && fail "destroy without allow_destroy"
grep -q "allow_destroy" "$WORK/tf-destroy.log" || { cat "$WORK/tf-destroy.log"; fail "destroy refusal"; }
sed -i 's#allow_destroy = false#allow_destroy = true#' "$WORK/tf/main.tf"
TF apply -auto-approve -no-color >/dev/null 2>&1 || fail "apply allow_destroy"
TF destroy -auto-approve -no-color >"$WORK/tf-destroy.log" 2>&1 || { cat "$WORK/tf-destroy.log"; fail "terraform destroy"; }
$CLI api GET /projects/tf >/dev/null 2>&1 && fail "project survived terraform destroy"

printf '\n\033[1;32mteams e2e passed\033[0m\n'
