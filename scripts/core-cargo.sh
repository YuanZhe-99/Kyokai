#!/usr/bin/env bash
# Run Cargo from the repo root. Only the Windows build of easytier-proto
# needs a patch. Keep the published source, Cargo cache and workspace lock intact.
set -euo pipefail
cd "$(dirname "$0")/.."
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) ;;
  *) exec cargo "$@" ;;
esac

# Require protoc and the standard imports before compiling any build scripts.
protoc=${PROTOC:-$(bash scripts/protoc.sh)}
exe=$(cygpath -u "$protoc")
include=${PROTOC_INCLUDE:-$(dirname "$(dirname "$exe")")/include}
include=$(cygpath -u "$include")
if [[ ! -x "$exe" || ! -f "$include/google/protobuf/descriptor.proto" ]]; then
  echo 'Missing protoc or its standard includes. Run scripts/protoc.sh.' >&2
  exit 1
fi
export PROTOC PROTOC_INCLUDE
PROTOC=$(cygpath -aw "$exe")
PROTOC_INCLUDE=$(cygpath -aw "$include")

# Materialize only the reviewed protocol crate from Cargo's pinned Git object.
# An upstream change must get a fresh review before the build adapter applies.
rev=0d9c52b169dc2112687ddefcf571cd01d383193c
if ! grep -Fq "EasyTier/EasyTier?rev=$rev#$rev" core/Cargo.lock; then
  echo 'EasyTier revision changed. Review the protoc adapter before updating its pin.' >&2
  exit 1
fi
cargo tree --manifest-path core/Cargo.toml --locked -p kyokai-core --depth 0 >/dev/null
home=$(cygpath -u "${CARGO_HOME:-$HOME/.cargo}")
source_dir=
for checkout in "$home"/git/checkouts/easytier-*/"${rev:0:7}"*; do
  if [[ -d "$checkout" ]] && [[ $(git -C "$checkout" rev-parse HEAD) == "$rev" ]]; then
    source_dir=$checkout
    break
  fi
done
if [[ -z ${source_dir:-} ]]; then
  echo 'No pinned EasyTier Git checkout. Using the original locked build.' >&2
  exec cargo "$@"
fi

mkdir -p build
tmp=$(mktemp -d build/proto.XXXXXXXX)
trap 'rm -rf "$tmp"' EXIT
git -c core.autocrlf=false -C "$source_dir" archive "$rev" Cargo.toml LICENSE easytier-proto | tar -xf - -C "$tmp"
proto="$tmp/easytier-proto"
# Only the protocol crate uses this temporary workspace's dependency versions.
sed -i '/^members = \[/,/^default-members = /c\members = ["easytier-proto"]' "$tmp/Cargo.toml"
sed -i '/^\[target.*\.build-dependencies\]$/,/^$/d' "$proto/Cargo.toml"
# The pinned build script's Windows preamble does nothing beyond locating or
# downloading protoc. Both paths are already supplied above.
sed -i '/^#\[cfg(target_os = "windows")\]/,/^    ensure_protoc_for_windows();$/c\fn main() -> anyhow::Result<()> {\n    println!("cargo:rerun-if-env-changed=PROTOC");\n    println!("cargo:rerun-if-env-changed=PROTOC_INCLUDE");' "$proto/build/main.rs"

# Cargo 1.97+ can keep a derived lock outside the source tree. Resolve the
# one path change offline from the pinned lock, then enforce it for the build.
dir=build/et-proto
if ! diff -qr --no-dereference "$tmp" "$dir" >/dev/null 2>&1; then
  rm -rf "$dir"
  mv "$tmp" "$dir"
  tmp=$(mktemp -d build/proto.XXXXXXXX)
fi
cp core/Cargo.lock "$tmp/Cargo.lock"
export CARGO_RESOLVER_LOCKFILE_PATH
CARGO_RESOLVER_LOCKFILE_PATH=$(cygpath -aw "$tmp/Cargo.lock")
patch='patch."https://github.com/EasyTier/EasyTier".easytier-proto.path="build/et-proto/easytier-proto"'
cargo --config "$patch" tree --offline --manifest-path core/Cargo.toml -p kyokai-core --depth 0 >/dev/null
# External subcommands such as Clippy only forward options after the subcommand.
subcommand=$1
shift
cargo "$subcommand" --config "$patch" "$@"
