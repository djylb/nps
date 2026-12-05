#!/usr/bin/env bash
# Builds the Windows 7 packages (*_old.tar.gz) with the Win7-patched Go of
# the build_assets_old job. Every build goes to a directory of its own and
# every executable is checked for its architecture before it is packed, so a
# failed build stops the job instead of packing another build's file.
set -euo pipefail

export GOPROXY=direct

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"
OUT="$(mktemp -d)"
trap 'rm -rf "$OUT"' EXIT

LDFLAGS="-s -w -extldflags -static -X 'github.com/djylb/nps/lib/install.BuildTarget=win7'"

# check_arch fails unless the file $1 is a binary of $2 as file(1) names it.
check_arch() {
  local desc
  desc="$(file -b "$1")"
  if [[ "$desc" != *"$2"* ]]; then
    printf '%s: want %s, got: %s\n' "$1" "$2" "$desc" >&2
    exit 1
  fi
}

# pe_arch is how file(1) names the Windows executables of GOARCH $1.
pe_arch() {
  case "$1" in
    386) echo "PE32 executable" ;;
    amd64) echo "PE32+ executable" ;;
    *) printf 'unknown arch %s\n' "$1" >&2; exit 1 ;;
  esac
}

# build_pack builds cmd $1 (npc or nps) for GOARCH $2 and packs it with the
# files of its package as $3.tar.gz, with the layout of the other packages.
build_pack() {
  local bin="$1" arch="$2" name="$3" dir="$OUT/$3"
  mkdir -p "$dir/conf"
  CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -ldflags "$LDFLAGS" -o "$dir/$bin.exe" "./cmd/$bin"
  check_arch "$dir/$bin.exe" "$(pe_arch "$arch")"
  cp "conf/$bin.conf" "$dir/conf/"
  if [[ "$bin" == nps ]]; then
    mkdir -p "$dir/web"
    cp -R web/views web/static "$dir/web/"
    tar -czvf "$name.tar.gz" -C "$dir" conf/nps.conf web/views web/static nps.exe
  else
    tar -czvf "$name.tar.gz" -C "$dir" npc.exe conf/npc.conf
  fi
}

sudo apt-get update
sudo apt-get install -y gcc-mingw-w64-i686 gcc-multilib file

sdk="$OUT/sdk"
mkdir -p "$sdk"
env GOOS=windows GOARCH=386 CGO_ENABLED=1 CC=i686-w64-mingw32-gcc go build -tags sdk -ldflags "-s -w -extldflags -static" -buildmode=c-shared -o "$sdk/npc_sdk.dll" cmd/npc/sdk.go
check_arch "$sdk/npc_sdk.dll" "PE32 executable"
env GOOS=linux GOARCH=386 CGO_ENABLED=1 CC=gcc go build -tags sdk -ldflags "-s -w -extldflags -static" -buildmode=c-shared -o "$sdk/npc_sdk.so" cmd/npc/sdk.go
check_arch "$sdk/npc_sdk.so" "ELF 32-bit"
tar -czvf npc_sdk_old.tar.gz -C "$sdk" npc_sdk.dll npc_sdk.so npc_sdk.h

build_pack npc 386 windows_386_client_old
build_pack npc amd64 windows_amd64_client_old
build_pack nps amd64 windows_amd64_server_old
build_pack nps 386 windows_386_server_old
