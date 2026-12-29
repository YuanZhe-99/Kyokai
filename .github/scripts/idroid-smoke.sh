#!/usr/bin/env bash
# Run one compiled Darwin test in a provisioned, disposable iDroid guest.
# The operator supplies the authorized root, ikernel and pinned upstream launcher.
set -euo pipefail
[[ ${MYGO_APPLE_LAB_APPROVED:-} == true && ${RUNNER_ENVIRONMENT:-} == self-hosted ]]
[[ ${GITHUB_REF:-} == refs/heads/main && $(uname -sm) == 'Linux aarch64' ]]
[[ $1 == "$RUNNER_TEMP"/darwin.????????/smoke && -f $1 && $2 =~ ^Test[A-Za-z0-9]+$ ]]
lab=/opt/mygo-lab
root=$lab/guest/root
launcher=$lab/bin/run-xcodebuild-linux.sh
kernel=$lab/guest/build-ikernel/ikernel
[[ -x $kernel && -x $launcher && -d $root/work ]]
# owngoal-dev/xcodebuild-linux-action-arm64 v1.3.0, with LF line endings.
echo "5a42139c2c9698262e3c404c4022c2c0a6bf9a2dba5fd58a90a8690da999b425  $launcher" | sha256sum -c -
# The launcher uses fixed /work/run.* paths. Fail if this guest is busy.
exec 9>"$lab/guest/launch.lock"
flock -n 9
work=$(mktemp -d "$root/work/probe.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
install -m 755 "$1" "$work/smoke"
start=$SECONDS
env -i PATH=/usr/bin:/bin IDROID_WAIT_NETWORK=0 "$launcher" \
  --root "$root" --ikernel "$kernel" --timeout 240 --log "${1%/*}/launchd.log" \
  -- "/work/${work##*/}/smoke" -test.v -test.run "^$2$" -test.timeout=60s | tee "${1%/*}/guest.log"
# A Go test binary can exit successfully when a filter matches no tests.
grep -Fq -- "--- PASS: $2 (" "${1%/*}/guest.log"
echo "iDroid boot and $2 passed in $((SECONDS-start))s. Guest image preparation excluded." >> "$GITHUB_STEP_SUMMARY"
