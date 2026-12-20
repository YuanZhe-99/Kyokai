#!/usr/bin/env bash
# Stage one desktop library. Release and signed builds always ask Cargo.
set -euo pipefail
cd "$(dirname "$0")/.."
rt=${1:?Rust target required}
dest=${2:?destination library required}
export PROTOC
PROTOC=${PROTOC:-$(bash scripts/protoc.sh)}
mkdir -p "$(dirname "$dest")"
key=
if [[ -z ${KYOKAI_SIGNING_KEY:-}${MYGO_SIGN:-}${MYGO_UPDATER_PRIVATE_KEY:-} &&
      ( -z ${CI:-} || ${GITHUB_WORKFLOW:-} == CI ) ]]; then
	key=$(go run ./tools/corecache restore "$rt" "$dest") || key=
	if [[ $key == hit ]]; then
		echo "Reused verified core for $rt"
		exit 0
	fi
fi
bash scripts/core-cargo.sh build --release --locked --manifest-path core/Cargo.toml --target "$rt" -p kyokai-core
src="${CARGO_TARGET_DIR:-core/target}/$rt/release/$(basename "$dest")"
cp "$src" "$dest"
if [[ -n $key ]]; then
	go run ./tools/corecache store "$rt" "$dest" "$key" || echo 'Core cache not saved' >&2
fi
