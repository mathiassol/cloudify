#!/bin/sh
# Cloudify installer.
#
#   curl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo bash
#
# Each release ships this script with its version stamped in, so the command
# above always installs the newest release and exactly its binaries. Pin a
# version with .../releases/download/v0.1.0/install.sh. Joining servers get a
# preconfigured copy from their cluster (Nodes -> Add server).
#
# Environment (optional):
#   CLOUDIFY_VERSION     version to install (default: the one stamped below, else latest)
#   CLOUDIFY_NO_SETUP=1  install only; run 'sudo cloudifyd setup' later
#   CLOUDIFY_LOCAL_DIR   install binaries from a local directory (testing)
#   CLOUDIFY_REPO        GitHub repo (default: mathiassol/cloudify)
#   (CLOUDIFY_URL, CLOUDIFY_JOIN_TOKEN, CLOUDIFY_CA_FP, CLOUDIFY_PEERS, CLOUDIFY_LISTEN are set by join scripts)
set -eu

CFY_RELEASE_VERSION=""   # stamped by the release build
REPO="${CLOUDIFY_REPO:-mathiassol/cloudify}"
LIB=/usr/local/lib/cloudify
BIN=/usr/local/bin
DATA=/var/lib/cloudify
LOG=/var/log/cloudify-install.log
TMP=""

# Release signing key (Ed25519). Manifests are verified against it before
# anything is installed.
PUBKEY_PEM='-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEA9JGqSsyvKMl23d2dSEyhZlpWpFyU/1mwGEVOVOpcvSw=
-----END PUBLIC KEY-----'

if [ -t 1 ]; then
  B="$(printf '\033[1m')"; D="$(printf '\033[2m')"; A="$(printf '\033[38;5;105m')"; G="$(printf '\033[38;5;78m')"; Y="$(printf '\033[38;5;179m')"; R="$(printf '\033[0m')"
else B=""; D=""; A=""; G=""; Y=""; R=""; fi
STEP=0; STEPS=6
step() { STEP=$((STEP+1)); printf '\n%s[%d/%d]%s %s%s%s\n' "$A" "$STEP" "$STEPS" "$R" "$B" "$*" "$R"; }
ok()   { printf '      %s✓%s %s\n' "$G" "$R" "$*"; }
info() { printf '      %s%s%s\n' "$D" "$*" "$R"; }
warn() { printf '      %s!%s %s\n' "$Y" "$R" "$*"; }
fail() {
  printf '\n%s✗ Cloudify install failed:%s %s\n' "$B" "$R" "$*" >&2
  if [ -s "$LOG" ]; then printf '\n%sLast lines of %s:%s\n' "$D" "$LOG" "$R" >&2; tail -n 15 "$LOG" >&2; fi
  exit 1
}
cleanup() { [ -n "$TMP" ] && rm -rf "$TMP"; }
trap cleanup EXIT
run() { "$@" >>"$LOG" 2>&1; }   # quiet, logged

# Package management that survives real-world first boots: other package
# managers running (automatic updates, cloud-init), a dpkg run interrupted by
# a reboot during an earlier install, and flaky mirrors.
APT_OPTS="-o DPkg::Lock::Timeout=600 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold"
dpkg_ready() {
  i=0 fixed=""
  while :; do
    if out=$(dpkg --configure -a --force-confdef --force-confold 2>&1); then
      [ -n "$out" ] && printf '%s\n' "$out" >>"$LOG"
      return 0
    fi
    printf '%s\n' "$out" >>"$LOG"
    case "$out" in
      *lock*) ;;
      *)
        # An upgrade cut off halfway leaves packages whose dependencies are
        # at another version (e.g. dbus-daemon newer than libdbus): apt can
        # finish it. Once; then report.
        [ -n "$fixed" ] && return 1
        fixed=1
        # shellcheck disable=SC2086
        run apt-get $APT_OPTS update -q || true
        # A package cut off while unpacking is left "half-installed" and apt
        # refuses everything until it is reinstalled; when its archive is gone
        # too, remove it (unless the system needs it to boot) so the install
        # below puts it back.
        for p in $(dpkg-query -W -f='${db:Status-Abbrev} ${Package}\n' 2>/dev/null | awk '$1 ~ /R/ {print $2}'); do
          # shellcheck disable=SC2086
          run apt-get $APT_OPTS install --reinstall -y -q "$p" && continue
          case "$(dpkg-query -W -f='${Priority}' "$p" 2>/dev/null)" in
            required|important) ;;
            *) run dpkg --remove --force-remove-reinstreq "$p" || true ;;
          esac
        done
        # shellcheck disable=SC2086
        run apt-get $APT_OPTS -f install -y -q || true
        continue ;;
    esac
    i=$((i + 1)); [ "$i" -ge 60 ] && return 1
    [ "$i" = 1 ] && info "waiting for another package manager to finish (e.g. automatic updates)"
    sleep 10
  done
}
apt_get() { # apt_get <args>: retries, repairing dpkg in between
  n=0
  # shellcheck disable=SC2086
  until run apt-get $APT_OPTS "$@"; do
    n=$((n + 1)); [ "$n" -ge 3 ] && return 1
    # A reboot during "apt-get update" leaves half-written package lists
    # ("Unable to parse package file", "package cache file is corrupted");
    # they are only a download cache: fetch them again.
    if [ "$1" = update ]; then
      find /var/lib/apt/lists -maxdepth 1 -type f ! -name lock -delete 2>/dev/null || true
      rm -f /var/cache/apt/*.bin
    fi
    dpkg_ready || true
    # shellcheck disable=SC2086
    run apt-get $APT_OPTS -f install -y -q || true
    sleep 10
  done
}

printf '\n  %sCloudify%s  %sdeploy anything on your own servers%s\n' "$B" "$R" "$D" "$R"
[ -n "${CLOUDIFY_JOIN_TOKEN:-}" ] && printf '  %sJoining the cluster at %s%s\n' "$D" "${CLOUDIFY_URL:-?}" "$R"

# ---------------------------------------------------------------- preflight
step "Checking this server"
[ "$(id -u)" = 0 ] || fail "run as root: curl -fsSL <url> | sudo bash"
: > "$LOG" 2>/dev/null || LOG=/tmp/cloudify-install.log
# English messages in the log whatever the system language.
export LC_ALL=C LANG=C
# One install at a time (e.g. a setup script already running at first boot).
if command -v flock >/dev/null 2>&1; then
  exec 9>/run/cloudify-install.lock
  if ! flock -n 9; then
    info "another Cloudify install is already running on this server (setup script?); waiting for it"
    info "follow it with: tail -f /var/log/cloudify-setup.log"
    flock -w 3600 9 || fail "the other Cloudify install did not finish within an hour"
  fi
fi
command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ] || fail "systemd is required (containers without systemd are not supported)"
[ -r /etc/os-release ] || fail "unsupported OS (no /etc/os-release)"
# Read os-release in a subshell: it defines VERSION, ID, ... which must not leak into this script.
OS_ID=$(. /etc/os-release; echo "${ID:-}")
OS_LIKE=$(. /etc/os-release; echo "${ID_LIKE:-}")
OS_VER=$(. /etc/os-release; echo "${VERSION_ID:-0}")
OS_NAME=$(. /etc/os-release; echo "${PRETTY_NAME:-unknown}")
OS_MAJOR=${OS_VER%%.*}
case "$OS_ID" in
  ubuntu) [ "$OS_MAJOR" -ge 22 ] 2>/dev/null || fail "Ubuntu 22.04 or newer is required (found $OS_NAME)" ;;
  debian) [ "$OS_MAJOR" -ge 12 ] 2>/dev/null || fail "Debian 12 or newer is required (found $OS_NAME)" ;;
  *) case " $OS_LIKE " in
       *" debian "*|*" ubuntu "*) warn "$OS_NAME is not officially supported; continuing as Debian-like" ;;
       *) fail "Cloudify supports Ubuntu 22.04+ and Debian 12+ (found $OS_NAME)" ;;
     esac ;;
esac
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64; QEMU=qemu-system-x86 ;;
  aarch64|arm64) ARCH=arm64; QEMU=qemu-system-arm ;;
  *) fail "unsupported CPU architecture $(uname -m) (amd64 and arm64 are supported)" ;;
esac
ok "$OS_NAME ($ARCH)"
MEM_MB=$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo)
[ "$MEM_MB" -ge 900 ] || fail "at least 1 GB of RAM is required (found ${MEM_MB} MB)"
mkdir -p "$DATA"
FREE_GB=$(df -Pk "$DATA" | awk 'NR==2 {print int($4/1048576)}')
[ "$FREE_GB" -ge 3 ] || fail "at least 3 GB of free disk space is needed in $DATA (found ${FREE_GB} GB)"
ok "$(nproc) CPU threads, $((MEM_MB/1024)) GB RAM, ${FREE_GB} GB free disk"
# Pod memory limits need the cgroup v2 memory controller. Raspberry Pi OS
# (and some other boards) ship with it switched off.
if [ -r /sys/fs/cgroup/cgroup.controllers ]; then
  if ! grep -qw memory /sys/fs/cgroup/cgroup.controllers; then
    CMDLINE=/boot/firmware/cmdline.txt; [ -f "$CMDLINE" ] || CMDLINE=/boot/cmdline.txt
    if [ -f "$CMDLINE" ]; then
      fail "the kernel's memory controller is off (Raspberry Pi OS does this). Add ' cgroup_memory=1 cgroup_enable=memory' to the end of the line in $CMDLINE, reboot, and run this again"
    fi
    fail "the kernel's memory controller is off: boot with cgroup_enable=memory, then run this again"
  fi
else
  fail "this system does not use cgroup v2 (/sys/fs/cgroup/cgroup.controllers is missing); Ubuntu 22.04+ and Debian 12+ use it by default"
fi
PAGE=$(getconf PAGESIZE 2>/dev/null || echo 4096)
[ "$PAGE" = 4096 ] || info "this kernel uses ${PAGE}-byte memory pages: some images (older jemalloc builds) fail to start. On a Raspberry Pi 5, kernel=kernel8.img in config.txt switches to 4K pages"
if [ -e /dev/kvm ] || grep -qE 'vmx|svm' /proc/cpuinfo; then ok "hardware virtualization available (VM pods)"; else info "no hardware virtualization: VM pods disabled, containers work"; fi
if [ -s /etc/cloudify/cloudifyd.json ] && [ "${CLOUDIFY_FORCE:-}" != 1 ]; then
  CUR=$(cloudifyd version 2>/dev/null | awk '{print $2}')
  printf '\n%sCloudify %s is already installed on this server.%s\n' "$B" "${CUR:-?}" "$R"
  printf '  Update it from the console (Settings -> Updates) or with: cloudify system update\n'
  printf '  Reinstall binaries anyway: CLOUDIFY_FORCE=1 (keeps all data)\n\n'
  exit 0
fi

# ---------------------------------------------------------------- packages
step "Installing system packages"
export DEBIAN_FRONTEND=noninteractive
info "containerd, runc, QEMU/KVM, nftables (details in $LOG)"
if ! dpkg_ready; then
  fail "the package manager is in a broken state; run: dpkg --configure -a && apt-get -f install, then try again"
fi
apt_get update -q || fail "apt-get update failed"
apt_get install -y -q ca-certificates curl gnupg openssl iproute2 nftables iptables containerd runc \
  "$QEMU" qemu-utils genisoimage || fail "installing packages failed"
ok "base packages"
# gVisor's containerd shim needs containerd 2 from release 20261005 on (shim
# protocol 3); with containerd 1.x (the distributions' own) stay on the last
# release that works with it. Keep in sync with hardware.GVisorPin.
# containerd 1.6 (Debian 12) cannot start the shim of any current gVisor.
GVISOR_DIST=release
CTRD_VER=$(containerd --version 2>/dev/null | awk '{print $3}' | sed 's/^v//')
case "$CTRD_VER" in
  1.7.*) GVISOR_DIST=20260928 ;;
  0.*|1.[0-6].*) GVISOR_DIST="" ;;
esac
if [ -z "$GVISOR_DIST" ]; then
  warn "sandboxed pods need containerd 1.7 or newer (this server has ${CTRD_VER%%~*}): disabled; containers and VMs work"
elif ! command -v runsc >/dev/null 2>&1; then
  if curl -fsSL https://gvisor.dev/archive.key 2>>"$LOG" | gpg --batch --yes --dearmor -o /usr/share/keyrings/gvisor-archive-keyring.gpg 2>>"$LOG" \
     && echo "deb [arch=$ARCH signed-by=/usr/share/keyrings/gvisor-archive-keyring.gpg] https://storage.googleapis.com/gvisor/releases $GVISOR_DIST main" > /etc/apt/sources.list.d/gvisor.list \
     && apt_get update -q && apt_get install -y -q runsc; then ok "gVisor (sandboxed pods)"
  else warn "gVisor unavailable: sandboxed pods disabled (containers and VMs still work)"; fi
else ok "gVisor (sandboxed pods)"; fi
if ! command -v cloudflared >/dev/null 2>&1; then
  curl -fsSL "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-$ARCH" -o "$BIN/cloudflared" 2>>"$LOG" \
    && chmod 0755 "$BIN/cloudflared" && ok "cloudflared (Cloudflare Tunnel)" || warn "cloudflared download failed: Cloudify will retry later"
else ok "cloudflared (Cloudflare Tunnel)"; fi

# ---------------------------------------------------------------- host
step "Preparing the host"
run systemctl enable --now containerd || fail "could not start containerd"
modprobe kvm_intel 2>/dev/null || modprobe kvm_amd 2>/dev/null || true
modprobe tun 2>/dev/null || true
printf 'net.ipv4.ip_forward=1\n' > /etc/sysctl.d/90-cloudify.conf
run sysctl -p /etc/sysctl.d/90-cloudify.conf || true
mkdir -p "$LIB/dist" /etc/cloudify "$DATA"
chmod 0700 "$DATA"
ok "containerd running, IP forwarding on"

# ---------------------------------------------------------------- download
step "Downloading Cloudify"
TMP=$(mktemp -d)
VERSION_WANTED="${CLOUDIFY_VERSION:-$CFY_RELEASE_VERSION}"
VERSION_WANTED="${VERSION_WANTED#v}"
if [ -z "${CLOUDIFY_URL:-}" ] && [ -z "${CLOUDIFY_LOCAL_DIR:-}" ] && [ -z "$VERSION_WANTED" ]; then
  # Unstamped script (e.g. from the repository): resolve the latest release.
  TAGURL=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest" 2>>"$LOG") || fail "cannot reach GitHub"
  VERSION_WANTED="${TAGURL##*/v}"
  case "$VERSION_WANTED" in ""|*/*) fail "no Cloudify release found at github.com/$REPO" ;; esac
fi
fetch() { # fetch <name> <dest>
  if [ -n "${CLOUDIFY_LOCAL_DIR:-}" ]; then cp "$CLOUDIFY_LOCAL_DIR/$1" "$2"
  elif [ -n "${CLOUDIFY_URL:-}" ]; then curl -fsSL "$CLOUDIFY_URL/dl/$1" -o "$2"
  else curl -fsSL "https://github.com/$REPO/releases/download/v$VERSION_WANTED/$1" -o "$2"; fi
}
# Values from the signed manifest (JSON as written by tools/release:
# "version":"x.y.z" and "assets":{"<name>":{"sha256":"<hex>","size":n}}).
# Whitespace is dropped first, so the layout of the file does not matter;
# quotes inside JSON strings are escaped, so text cannot pose as a key.
manifest_compact() { awk '{ gsub(/[ \t\r]/, ""); printf "%s", $0 }' "$1"; }
manifest_sha() { # manifest_sha <manifest> <asset>
  manifest_compact "$1" | awk -v k="\"$2\":{" '{
    i = index($0, k); if (!i) exit
    o = substr($0, i + length(k)); o = substr(o, 1, index(o, "}") - 1)
    j = index(o, "\"sha256\":\""); if (!j) exit
    s = substr(o, j + 10); print substr(s, 1, index(s, "\"") - 1) }'
}
manifest_version() { # manifest_version <manifest>
  manifest_compact "$1" | awk -v k='"version":"' '{
    i = index($0, k); if (!i) exit
    s = substr($0, i + length(k)); print substr(s, 1, index(s, "\"") - 1) }'
}
fetch "cloudifyd-linux-$ARCH" "$TMP/cloudifyd" 2>>"$LOG" || fail "could not download cloudifyd${VERSION_WANTED:+ $VERSION_WANTED}"
fetch "cloudify-linux-$ARCH" "$TMP/cloudify" 2>>"$LOG" || warn "CLI download failed (install it later with 'cloudify self-update')"
chmod 0755 "$TMP/cloudifyd" "$TMP/cloudify" 2>/dev/null || true
# Verify the signed manifest and every binary's checksum.
VERIFIED=""
if fetch manifest.json "$TMP/manifest.json" 2>>"$LOG" && fetch manifest.json.sig "$TMP/manifest.json.sig" 2>>"$LOG"; then
  printf '%s\n' "$PUBKEY_PEM" > "$TMP/release.pem"
  base64 -d "$TMP/manifest.json.sig" > "$TMP/sig.bin" 2>/dev/null || fail "malformed release signature"
  # Trusted keys: the official key plus any extra keys the cluster trusts
  # (CLOUDIFY_EXTRA_KEYS: base64 Ed25519 keys, set by join scripts of private channels).
  # A raw Ed25519 key becomes PEM by prefixing the fixed SPKI header "MCowBQYDK2VwAyEA".
  for k in ${CLOUDIFY_EXTRA_KEYS:-}; do
    printf -- "-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEA%s
-----END PUBLIC KEY-----
" "$k" > "$TMP/extra-$(printf %s "$k" | cksum | cut -d" " -f1).pem"
  done
  SIGOK=""
  for pem in "$TMP"/release.pem "$TMP"/extra-*.pem; do
    [ -f "$pem" ] || continue
    # OpenSSL 3.0 exits 0 even when verification fails: check the message.
    if openssl pkeyutl -verify -pubin -inkey "$pem" -rawin -in "$TMP/manifest.json" -sigfile "$TMP/sig.bin" 2>&1 | grep -q "Signature Verified Successfully"; then SIGOK=1; break; fi
  done
  if [ -n "$SIGOK" ]; then
    # Each binary must match the manifest's entry for exactly that asset
    # (not any hash in it: another platform's binary, or the one of an old
    # signed release, would otherwise pass), and the manifest must be the
    # requested version.
    for f in cloudifyd cloudify; do
      [ -s "$TMP/$f" ] || continue
      SUM=$(sha256sum "$TMP/$f" | awk '{print $1}')
      WANT=$(manifest_sha "$TMP/manifest.json" "$f-linux-$ARCH")
      [ -n "$WANT" ] && [ "$SUM" = "$WANT" ] || fail "checksum of $f does not match $f-linux-$ARCH in the signed release (download corrupted or tampered)"
    done
    if [ -n "$VERSION_WANTED" ]; then
      MVER=$(manifest_version "$TMP/manifest.json")
      [ "$MVER" = "$VERSION_WANTED" ] || fail "the signed release is version ${MVER:-unknown}, not the requested $VERSION_WANTED"
    fi
    VERIFIED=1
    ok "signature and checksums verified"
  else
    fail "release signature is invalid: refusing to install"
  fi
elif [ -n "${CLOUDIFY_LOCAL_DIR:-}" ]; then
  warn "local test install: signature not checked"
else
  fail "could not download the signed release manifest"
fi
GOT=$("$TMP/cloudifyd" version 2>/dev/null | awk '{print $2}')
[ -n "$GOT" ] || fail "the downloaded cloudifyd does not run on this machine"
ok "Cloudify $GOT"

# ---------------------------------------------------------------- install
step "Installing Cloudify $GOT"
case "$GOT" in
  [0-9]*.[0-9]*.[0-9]*)
    VDIR="$DATA/versions/$GOT"; mkdir -p "$VDIR"
    mv "$TMP/cloudifyd" "$VDIR/cloudifyd"
    [ -s "$TMP/cloudify" ] && mv "$TMP/cloudify" "$VDIR/cloudify"
    [ -n "$VERIFIED" ] && cp "$TMP/manifest.json" "$TMP/manifest.json.sig" "$VDIR/"
    ln -sfn "$VDIR/cloudifyd" "$BIN/cloudifyd"
    [ -s "$VDIR/cloudify" ] && ln -sfn "$VDIR/cloudify" "$BIN/cloudify"
    ok "installed to $VDIR (previous versions are kept for instant rollback)" ;;
  *)
    install -m 0755 "$TMP/cloudifyd" "$BIN/cloudifyd"; [ -s "$TMP/cloudify" ] && install -m 0755 "$TMP/cloudify" "$BIN/cloudify"
    ok "installed development build" ;;
esac
cat > /etc/systemd/system/cloudifyd.service <<'UNIT'
[Unit]
Description=Cloudify node daemon
Documentation=https://github.com/mathiassol/cloudify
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
run systemctl daemon-reload
# Flush to disk now: a crash or a provider reboot right after installing must
# not leave empty unit or binary files behind.
sync
ok "systemd service cloudifyd"

# ---------------------------------------------------------------- configure
step "Setting up"
if [ -n "${CLOUDIFY_JOIN_TOKEN:-}" ]; then
  "$BIN/cloudifyd" join --url "${CLOUDIFY_URL:-}" --token "$CLOUDIFY_JOIN_TOKEN" --ca-fp "${CLOUDIFY_CA_FP:-}" --peers "${CLOUDIFY_PEERS:-}" --listen "${CLOUDIFY_LISTEN:-}" || fail "join failed"
  run systemctl enable --now cloudifyd || fail "could not start cloudifyd"
  sync
  printf '\n%s✓ This server is now part of your Cloudify cluster.%s\n' "$B" "$R"
  info "It is an equal peer: if any server goes offline, the others keep running."
  exit 0
fi
if [ "${CLOUDIFY_NO_SETUP:-}" = 1 ]; then
  printf '\n%s✓ Cloudify %s installed.%s Configure it with:  %ssudo cloudifyd setup%s\n\n' "$B" "$GOT" "$R" "$B" "$R"
  exit 0
fi
# Hand the terminal to the interactive wizard. stdin is the curl pipe, so
# read from the controlling terminal.
if [ -r /dev/tty ] && (exec </dev/tty) 2>/dev/null; then
  exec "$BIN/cloudifyd" setup </dev/tty
fi
printf '\n%s✓ Cloudify %s installed.%s No terminal is attached; finish with:  %ssudo cloudifyd setup%s\n\n' "$B" "$GOT" "$R" "$B" "$R"
