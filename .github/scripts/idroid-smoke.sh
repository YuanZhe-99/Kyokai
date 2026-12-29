#!/usr/bin/env bash
# Run one compiled Darwin test in a provisioned, disposable iDroid guest.
# The operator supplies the authorized root and matching ikernel.
set -euo pipefail
[[ ${MYGO_APPLE_LAB_APPROVED:-} == true && ${RUNNER_ENVIRONMENT:-} == self-hosted ]]
[[ ${GITHUB_REF:-} == refs/heads/main && $(uname -sm) == 'Linux aarch64' ]]
[[ $1 == "$RUNNER_TEMP"/darwin.????????/smoke && -f $1 && $2 =~ ^Test[A-Za-z0-9]+$ ]]
lab=/opt/mygo-lab
root=$lab/guest/root
launcher=.github/owngoal/scripts/run-xcodebuild-linux.sh
kernel=$lab/guest/build-ikernel/ikernel
[[ -x $kernel && -f $launcher && ! -L $launcher && -d $root/work ]]
[[ ${LAUNCHER_SHA256:-} =~ ^[0-9a-f]{64}$ ]]
# Check the job's private copy against the digest captured before verification.
install -m 755 "$launcher" "${1%/*}/launcher"
launcher=${1%/*}/launcher
echo "$LAUNCHER_SHA256  $launcher" | sha256sum -c -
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
