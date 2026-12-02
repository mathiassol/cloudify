#!/bin/sh
# Cloudify installer.
#
#   Fresh server:  curl -fsSL https://get.cloudify.sh | sudo sh       (or the GitHub raw URL)
#   Join cluster:  curl -fsSL https://<console>/join/<token> | sudo sh  (generated in the console)
#
# Environment (all optional):
#   CLOUDIFY_URL, CLOUDIFY_JOIN_TOKEN, CLOUDIFY_CA_FP, CLOUDIFY_PEERS  set by join scripts
#   CLOUDIFY_LOCAL_DIR   install binaries from a local directory (testing)
#   CLOUDIFY_VERSION     release tag to install (default: latest)
#   CLOUDIFY_REPO        GitHub repo (default: mathiassol/cloudify)
#   CLOUDIFY_NO_SETUP=1  install only, do not start the setup wizard
set -eu

REPO="${CLOUDIFY_REPO:-mathiassol/cloudify}"
CFY_VERSION="${CLOUDIFY_VERSION:-latest}"
LIB=/usr/local/lib/cloudify
BIN=/usr/local/bin

if [ -t 1 ]; then B="$(printf '\033[1m')"; D="$(printf '\033[2m')"; A="$(printf '\033[38;5;105m')"; R="$(printf '\033[0m')"; else B=""; D=""; A=""; R=""; fi
step() { printf '%s›%s %s\n' "$A" "$R" "$*"; }
info() { printf '  %s%s%s\n' "$D" "$*" "$R"; }
fail() { printf '\n%sCloudify install failed:%s %s\n' "$B" "$R" "$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || fail "run as root (pipe into 'sudo sh')"
command -v systemctl >/dev/null 2>&1 || fail "systemd is required"
[ -r /etc/os-release ] || fail "unsupported OS (no /etc/os-release)"
# Read os-release in a subshell: it defines VERSION, ID, ... which must not leak into this script.
OS_ID=$(. /etc/os-release; echo "${ID:-}"); OS_LIKE=$(. /etc/os-release; echo "${ID_LIKE:-}"); OS_NAME=$(. /etc/os-release; echo "${PRETTY_NAME:-unknown}")
case "$OS_ID" in
  ubuntu|debian) ;;
  *) case " $OS_LIKE " in *" debian "*|*" ubuntu "*) ;; *) fail "Cloudify supports Ubuntu 22.04+ and Debian 12+ (found $OS_NAME)";; esac;;
esac
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64; QEMU=qemu-system-x86 ;;
  aarch64|arm64) ARCH=arm64; QEMU=qemu-system-arm ;;
  *) fail "unsupported CPU architecture $(uname -m)" ;;
esac

printf '\n%s  Cloudify%s  %sdeployment platform for your own servers%s\n\n' "$B" "$R" "$D" "$R"
if [ -n "${CLOUDIFY_JOIN_TOKEN:-}" ]; then info "Joining the cluster at ${CLOUDIFY_URL:-?}"; fi

export DEBIAN_FRONTEND=noninteractive
step "Installing system packages"
apt-get update -qq >/dev/null
apt-get install -y -qq ca-certificates curl gnupg iproute2 nftables iptables containerd runc \
  "$QEMU" qemu-utils genisoimage >/dev/null || fail "apt-get install failed"

step "Installing gVisor (sandboxed pods)"
if ! command -v runsc >/dev/null 2>&1; then
  if curl -fsSL https://gvisor.dev/archive.key | gpg --batch --yes --dearmor -o /usr/share/keyrings/gvisor-archive-keyring.gpg 2>/dev/null; then
    echo "deb [arch=$ARCH signed-by=/usr/share/keyrings/gvisor-archive-keyring.gpg] https://storage.googleapis.com/gvisor/releases release main" > /etc/apt/sources.list.d/gvisor.list
    apt-get update -qq >/dev/null && apt-get install -y -qq runsc >/dev/null || info "gVisor unavailable; sandboxed pods disabled"
  else
    info "gVisor unavailable; sandboxed pods disabled"
  fi
fi

step "Installing cloudflared (Cloudflare Tunnel)"
if ! command -v cloudflared >/dev/null 2>&1; then
  curl -fsSL "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-$ARCH" -o "$BIN/cloudflared" \
    && chmod 0755 "$BIN/cloudflared" || fail "could not download cloudflared"
fi

step "Preparing the host"
systemctl enable --now containerd >/dev/null 2>&1 || true
modprobe kvm_intel 2>/dev/null || modprobe kvm_amd 2>/dev/null || true
modprobe tun 2>/dev/null || true
printf 'net.ipv4.ip_forward=1\n' > /etc/sysctl.d/90-cloudify.conf
sysctl -q -p /etc/sysctl.d/90-cloudify.conf >/dev/null 2>&1 || true
mkdir -p "$LIB/dist" /etc/cloudify /var/lib/cloudify
chmod 0700 /var/lib/cloudify

fetch() { # fetch <name> <dest>
  if [ -n "${CLOUDIFY_LOCAL_DIR:-}" ]; then cp "$CLOUDIFY_LOCAL_DIR/$1" "$2"
  elif [ -n "${CLOUDIFY_URL:-}" ]; then curl -fsSL "$CLOUDIFY_URL/dl/$1" -o "$2"
  elif [ "$CFY_VERSION" = latest ]; then curl -fsSL "https://github.com/$REPO/releases/latest/download/$1" -o "$2"
  else curl -fsSL "https://github.com/$REPO/releases/download/v${CFY_VERSION#v}/$1" -o "$2"; fi
}

step "Installing Cloudify"
fetch "cloudifyd-linux-$ARCH" "$BIN/cloudifyd.new" || fail "could not download cloudifyd"
chmod 0755 "$BIN/cloudifyd.new" && mv "$BIN/cloudifyd.new" "$BIN/cloudifyd"
fetch "cloudify-linux-$ARCH" "$BIN/cloudify.new" && chmod 0755 "$BIN/cloudify.new" && mv "$BIN/cloudify.new" "$BIN/cloudify" || info "CLI download skipped"
# CLI builds for every platform, served by this node at /dl/ so laptops can install the CLI.
for f in cloudify-linux-amd64 cloudify-linux-arm64 cloudify-darwin-amd64 cloudify-darwin-arm64 cloudify-windows-amd64.exe cloudify-windows-arm64.exe cloudifyd-linux-amd64 cloudifyd-linux-arm64; do
  fetch "$f" "$LIB/dist/$f" 2>/dev/null || rm -f "$LIB/dist/$f"
done
cp "$BIN/cloudifyd" "$LIB/dist/cloudifyd-linux-$ARCH" 2>/dev/null || true

cat > /etc/systemd/system/cloudifyd.service <<'UNIT'
[Unit]
Description=Cloudify node daemon
After=network-online.target containerd.service
Wants=network-online.target containerd.service

[Service]
ExecStart=/usr/local/bin/cloudifyd run
Restart=always
RestartSec=3
LimitNOFILE=1048576
KillMode=mixed

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload

if [ -n "${CLOUDIFY_JOIN_TOKEN:-}" ]; then
  step "Joining the cluster"
  "$BIN/cloudifyd" join --url "${CLOUDIFY_URL:-}" --token "$CLOUDIFY_JOIN_TOKEN" --ca-fp "${CLOUDIFY_CA_FP:-}" --peers "${CLOUDIFY_PEERS:-}" --listen "${CLOUDIFY_LISTEN:-}" || fail "join failed"
  systemctl enable --now cloudifyd >/dev/null 2>&1
  printf '\n%sThis server is now part of your Cloudify cluster.%s\n' "$B" "$R"
  info "It is an equal peer: if any server goes offline, the rest keep running."
  exit 0
fi

if [ "${CLOUDIFY_NO_SETUP:-}" = 1 ]; then
  printf '\nInstalled. Run %scloudifyd setup%s to configure this server.\n' "$B" "$R"
  exit 0
fi
if [ -f /etc/cloudify/cloudifyd.json ]; then
  step "Existing installation found — restarting"
  systemctl enable --now cloudifyd >/dev/null 2>&1; systemctl restart cloudifyd
  exit 0
fi
# Hand the terminal to the interactive setup wizard (stdin is the curl pipe).
exec "$BIN/cloudifyd" setup </dev/tty
