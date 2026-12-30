#!/usr/bin/env bash
# engine-check.sh <folder> : makes a folder that says on a Mac or a Windows computer whether the release's local engine runs
# there, and how fast (sidecar's DESIGN-COMPUTE §6.5). No build host has a Mac with an Intel processor or Windows on ARM, so
# a person carries the folder there and starts one file. It needs no account, no signing certificate and no Go:
#
#   macOS     zsh engine-check.zsh
#   Windows   powershell -ExecutionPolicy Bypass -File engine-check.ps1
#
# Each writes engine-check-<os>-<arch>.txt in the folder: yes or no first, then what was measured. The engine is in the folder
# (CO-274). They download the smaller model (2.5 GB) from its publisher, or take it from `-from <folder>`.
#
# Pure Go, so any host makes it. The folder must not be there.
#
# Inputs (env): UR_ENGINE_FILES_DIR, the engine's signed libraries, as build-ur.sh takes them; BUILD_HOME (default: this
# script's parent folder); GO, MAKE (default: go, make)
#
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BUILD_HOME="${BUILD_HOME:-$(dirname "$here")}"
# shellcheck source=ur/lib.sh
source "$here/ur/lib.sh"
GO="${GO:-go}"
MAKE="${MAKE:-make}"
targets="darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"

[ "$#" -eq 1 ] || ur_die "usage: engine-check.sh <folder>"
[ ! -e "$1" ] || ur_die "$1 is there already"
[ -n "${UR_ENGINE_FILES_DIR:-}" ] || ur_die "set UR_ENGINE_FILES_DIR: the check runs the release's own engine"
mkdir -p "$1"
folder="$(cd "$1" && pwd)"

# the root module is above cli in development and in its year's folder beside it on a release branch
module="$BUILD_HOME/sidecar"
for candidate in "$BUILD_HOME"/sidecar/v*/; do
  [ ! -d "${candidate}cmd/enginecheck" ] || module="${candidate%/}"
done
[ -d "$module/cmd/enginecheck" ] || ur_die "no cmd/enginecheck in $BUILD_HOME/sidecar"

"$MAKE" -C "$BUILD_HOME/sidecar/cli" engine ENGINE_TARGETS="$targets" OUT="$folder" GO="$GO" ENGINE_FILES="$UR_ENGINE_FILES_DIR"
for target in $targets; do
  suffix=''
  case "$target" in windows/*) suffix=.exe ;; esac
  echo "enginecheck $target"
  (cd "$module" && env GOFLAGS=-mod=readonly GOWORK=off CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}" GOEXPERIMENT=greenteagc \
    "$GO" build -trimpath -ldflags "-w -s" -o "$folder/$target/enginecheck$suffix" ./cmd/enginecheck)
  for name in ur-engine enginecheck; do
    [ -s "$folder/$target/$name$suffix" ] || ur_die "no $name for $target"
  done
  ur_engine_files "$folder/$target" > /dev/null || exit 1
done
cp "$here/ur/macos/engine-check.zsh" "$here/ur/macos/ur-engine-Info.plist" "$here/ur/macos/ur-engine.entitlements" \
  "$here/ur/windows/engine-check.ps1" "$folder/"
echo ">>> $folder"
