# Lab housekeeping for the e2e scripts. Sourced in "host prep", after WORK is
# set:   . "$REPO/test/e2e/lab.sh"; lab_begin
#
# lab_begin cleans idle labs (lab-clean.sh), then arranges for this lab's VM
# disks to be removed when the script ends successfully. A failed run keeps
# them for debugging (lab-clean.sh removes them once idle). KEEP=1 keeps them
# after a successful run too. Use lab_on_exit 'cmd' instead of trap ... EXIT.
LAB_CLEAN="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lab-clean.sh"
LAB_EXIT=()
lab_on_exit() { LAB_EXIT+=("$1"); }
lab_exit() {
  local rc=$? c
  for c in "${LAB_EXIT[@]}"; do eval "$c" || true; done
  if [ "$rc" = 0 ] && [ "${KEEP:-}" != 1 ]; then bash "$LAB_CLEAN" --quiet --done "$WORK" || true; fi
  return "$rc"
}
lab_begin() {
  bash "$LAB_CLEAN" --quiet || true
  trap lab_exit EXIT
}
