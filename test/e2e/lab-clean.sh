#!/bin/bash
# Lab janitor for the e2e scripts: keeps the lab host from filling its disk.
#
#   bash test/e2e/lab-clean.sh              clean idle labs (default)
#   bash test/e2e/lab-clean.sh --done DIR   clean one lab now (its VMs are stopped)
#   bash test/e2e/lab-clean.sh --all        stop every lab VM and clean every lab
#   options: --quiet, --age HOURS (idle time before a lab is cleaned, default 2)
#
# A lab is a /root/cfy-* folder with a VM base image. Cleaning keeps only the
# base images (shared through hard links in /root/cfy-cache, so each is stored
# once) and the SSH key; VM disks, logs and copies go. A lab with running VMs
# is left alone unless nothing in it changed for a day (a failed run left for
# debugging that nobody came back to). Go's build and module caches are
# capped. Only Cloudify's own lab folders are touched.
set -u
ROOT=/root
CACHE=$ROOT/cfy-cache/images
AGE=2 QUIET="" MODE=idle ONE=""
while [ $# -gt 0 ]; do
  case $1 in
    --quiet) QUIET=1 ;;
    --age) AGE=$2; shift ;;
    --done) MODE=done; ONE=$2; shift ;;
    --all) MODE=all ;;
    *) echo "usage: $0 [--quiet] [--age HOURS] [--done DIR | --all]" >&2; exit 2 ;;
  esac
  shift
done
say() { [ -n "$QUIET" ] || echo "$*"; }
used() { df -Pk / | awk 'NR==2 {print $3}'; }
BEFORE=$(used)
mkdir -p "$CACHE"

is_lab() { # a Cloudify lab folder (never anything else under /root)
  case $(basename "$1") in cfy-cache|cfy-src) return 1 ;; cfy-*) ;; *) return 1 ;; esac
  [ -d "$1" ] && [ -n "$(find "$1" -maxdepth 2 -name '*.img' -print -quit 2>/dev/null)" ]
}
vm_pids() { # pids of QEMU processes that use files in lab $1
  local p
  for p in $(pgrep -f "qemu-system" 2>/dev/null); do
    tr '\0' ' ' < /proc/$p/cmdline 2>/dev/null | grep -q -- "$1/" && echo "$p"
  done
}
recent() { # anything in $1 changed in the last $2 minutes
  [ -n "$(find "$1" -maxdepth 3 -newermt "-$2 minutes" -print -quit 2>/dev/null)" ]
}
share_images() { # store each base image once: hard link it to the cache
  local f key c
  for f in "$1"/*.img "$1"/images/*.img; do
    [ -f "$f" ] || continue
    key="$(basename "$f")-$(stat -c %s "$f")"
    c="$CACHE/$key"
    if [ ! -e "$c" ]; then ln "$f" "$c" 2>/dev/null || cp --reflink=auto "$f" "$c"
    elif [ ! "$f" -ef "$c" ] && cmp -s "$f" "$c"; then ln -f "$c" "$f"
    fi
  done
}
clean_lab() { # clean_lab DIR: stop its VMs and helpers, keep base images and keys
  local d=$1 p
  for p in $(vm_pids "$d"); do kill -9 "$p" 2>/dev/null; done
  for p in "$d"/http.pid "$d"/registry.pid; do [ -f "$p" ] && kill "$(cat "$p")" 2>/dev/null; done
  share_images "$d"
  find "$d" -mindepth 1 -maxdepth 1 \
    ! -name '*.img' ! -name images ! -name 'id_ed25519' ! -name 'id_ed25519.pub' \
    -exec rm -rf {} + 2>/dev/null
  [ -d "$d/images" ] && find "$d/images" -mindepth 1 ! -name '*.img' -exec rm -rf {} + 2>/dev/null
  say "cleaned $d"
}

case $MODE in
  done) is_lab "$ONE" && clean_lab "$ONE" ;;
  all|idle)
    for d in "$ROOT"/cfy-*; do
      is_lab "$d" || continue
      if [ "$MODE" = all ]; then clean_lab "$d"; continue; fi
      if [ -n "$(vm_pids "$d")" ]; then
        recent "$d" 1440 && { say "running: $d"; continue; }
        say "VMs untouched for a day: $d"
      elif recent "$d" $((AGE * 60)); then
        say "in use: $d"; continue
      fi
      clean_lab "$d"
    done ;;
esac

if [ "$MODE" != done ]; then
  # Copies of the source and old CLIs/logs left by lab runs.
  find "$ROOT" -maxdepth 1 \( -name 'cfy-src-*' -o -name 'cfy-cli-*' -o -name 'cfy-lt' \) -mmin +$((AGE * 60)) -exec rm -rf {} + 2>/dev/null
  find "$ROOT" -maxdepth 1 -name '*-build.log' -mtime +1 -delete 2>/dev/null
  # Base images nobody links any more, or older than 30 days (refetched fresh).
  for c in "$CACHE"/*; do
    [ -f "$c" ] || continue
    if [ "$(stat -c %h "$c")" -le 1 ]; then rm -f "$c"
    elif [ -n "$(find "$c" -mtime +30 -print)" ]; then
      key=$(basename "$c"); name=${key%-*}
      for f in "$ROOT"/cfy-*/"$name" "$ROOT"/cfy-*/images/"$name"; do [ "$f" -ef "$c" ] && rm -f "$f"; done
      rm -f "$c"
    fi
  done
  # Go caches: build cache over 5 GB, module cache over 5 GB.
  GO=$(command -v go || echo /usr/local/go/bin/go)
  if [ -x "$GO" ]; then
    gb=$(du -sm "$($GO env GOCACHE 2>/dev/null)" 2>/dev/null | cut -f1)
    [ "${gb:-0}" -gt 5120 ] && "$GO" clean -cache && say "go build cache cleared (${gb} MB)"
    gm=$(du -sm "$($GO env GOMODCACHE 2>/dev/null)" 2>/dev/null | cut -f1)
    [ "${gm:-0}" -gt 5120 ] && "$GO" clean -modcache && say "go module cache cleared (${gm} MB)"
  fi
fi
# Hand freed blocks back to Windows (shrinks a sparse WSL disk).
fstrim / >/dev/null 2>&1 || true
say "freed $(( (BEFORE - $(used)) / 1048576 )) GB"
