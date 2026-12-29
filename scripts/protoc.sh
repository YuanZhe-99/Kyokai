#!/usr/bin/env bash
# Prints the path of a verified protoc for EasyTier's build, downloading the
# pinned release into build/tools once. Use: export PROTOC=$(scripts/protoc.sh)
# EasyTier would otherwise fetch an unverified release candidate on Windows.
set -euo pipefail

version=37.1
case "$(uname -s)-$(uname -m)" in
  MINGW*|MSYS*|CYGWIN*) asset=win64; sha=45c8ba4bd45cee831504da9a1bd410e5c50e3a48bf658553de5586071e7640c0; exe=protoc.exe ;;
  Darwin-arm64) asset=osx-aarch_64; sha=54960dc0dd71d714d653ec2050bd3f3b0e8393f4c3f174dffc89445e5cee601f; exe=protoc ;;
  Darwin-x86_64) asset=osx-x86_64; sha=47eb86a5ea0eed207916b81534774ab046036a66c2678cc3c2310c41cda9c2ed; exe=protoc ;;
  Linux-x86_64) asset=linux-x86_64; sha=46f17ec11a31c78aee697c1e588924b8a3c85d72ffbd10690f6b617a331e4bd8; exe=protoc ;;
  Linux-aarch64) asset=linux-aarch_64; sha=9a7af4dd2e1fbfd72d84cf8c98733198d0aae28966871e57dca5e90236cc7462; exe=protoc ;;
  *) echo "protoc.sh: no pinned protoc for $(uname -s)-$(uname -m)" >&2; exit 1 ;;
esac

root="$(cd "$(dirname "$0")/.." && pwd)"
dir="$root/build/tools/protoc-$version-$asset"
if [ ! -x "$dir/bin/$exe" ]; then
  zip="$root/build/tools/protoc-$version-$asset.zip"
  mkdir -p "$root/build/tools"
  curl -fsSL --retry 5 --retry-all-errors -o "$zip" "https://github.com/protocolbuffers/protobuf/releases/download/v$version/protoc-$version-$asset.zip"
  got=$( (sha256sum "$zip" 2>/dev/null || shasum -a 256 "$zip") | cut -d' ' -f1)
  if [ "$got" != "$sha" ]; then
    rm -f "$zip"
    echo "protoc.sh: checksum mismatch for protoc-$version-$asset.zip" >&2
    exit 1
  fi
  rm -rf "$dir" && mkdir -p "$dir"
  if command -v unzip >/dev/null 2>&1; then
    unzip -q "$zip" -d "$dir"
  elif [ "$asset" = win64 ] && command -v powershell.exe >/dev/null 2>&1; then
    # GitHub's Windows runners provide PowerShell but do not provide unzip.
    zip_win=$(cygpath -aw "$zip")
    dir_win=$(cygpath -aw "$dir")
    powershell.exe -NoProfile -NonInteractive -Command "Expand-Archive -LiteralPath '$zip_win' -DestinationPath '$dir_win' -Force"
  elif [ "$asset" = win64 ] && command -v tar >/dev/null 2>&1; then
    tar -xf "$zip" -C "$dir"
  else
    echo "protoc.sh: unzip is required to extract protoc-$version-$asset.zip" >&2
    exit 1
  fi
  rm -f "$zip"
  chmod +x "$dir/bin/$exe"
fi
path="$dir/bin/$exe"
command -v cygpath > /dev/null && path=$(cygpath -w "$path")
echo "$path"
