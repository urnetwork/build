#!/usr/bin/env bash
# app-helpers.sh <folder> <os>/<arch>... : what a Linux or Windows app has beside itself, for each target in
# <folder>/<os>/<arch>/. The app runs the sidecar in its own process, and these only while a person uses them
# (sidecar's DESIGN-COMPUTE.md 6.5 and 58.3):
#
#   ur-engine[.exe]   the confined program that runs a local model
#   *.so, *.dll       the engine's library, beside it, on the pins of sidecar's infer_manifest.json (CO-274)
#   go-apps/          the compiler of Go apps as one wasm file, which the app runs itself, and its library: manifest.json,
#                     go-tool.wasm, LICENSE and lib/, the same for every target. No native compiler: none is made
#
# The programs come from sidecar/cli's Makefile and are pure Go, so one host builds them for every target. run.sh makes them once
# for a release and hands them on in UR_HELPER_DIR; build-linux.sh, linux/build-flatpak.sh and build-windows.sh make their
# own without it. The Mac apps have none of these: they run the model and the compiler with the system's own means.
#
# Inputs (env): BUILD_HOME; UR_ENGINE_FILES_DIR, the engine's signed libraries, as build-ur.sh takes them; UR_GO_APPS_DIR, a folder that `make go-apps` wrote (run.sh makes one for the whole release;
# default: made here)
#
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BUILD_HOME="${BUILD_HOME:-$(dirname "$here")}"

helpers_die() { echo "ERROR: $*" >&2; exit 1; }
# shellcheck source=ur/lib.sh
source "$here/ur/lib.sh"

[ "$#" -ge 2 ] || helpers_die "usage: app-helpers.sh <folder> <os>/<arch>..."
folder="$1"; shift

for target in "$@"; do
  case "$target" in
    linux/amd64 | linux/arm64 | windows/amd64 | windows/arm64) ;;
    *) helpers_die "no desktop app takes helpers for $target" ;;
  esac
done

[ -n "${UR_ENGINE_FILES_DIR:-}" ] || helpers_die "set UR_ENGINE_FILES_DIR: an app ships with its local engine (sidecar's DESIGN-COMPUTE.md 6.5)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
echo ">>> ur-engine for $*"
make -C "$BUILD_HOME/sidecar/cli" engine ENGINE_TARGETS="$*" OUT="$work" ENGINE_FILES="$UR_ENGINE_FILES_DIR"
go_apps="${UR_GO_APPS_DIR:-$work}/go-apps"
if [ -z "${UR_GO_APPS_DIR:-}" ]; then
  echo ">>> the compiler and the library of Go apps"
  make -C "$BUILD_HOME/sidecar/cli" go-apps OUT="$work"
fi

for target in "$@"; do
  rm -rf "${folder:?}/$target"
  mkdir -p "$folder/$target/go-apps"
  suffix=''
  case "$target" in windows/*) suffix=.exe ;; esac
  [ -s "$work/$target/ur-engine$suffix" ] || helpers_die "make engine wrote no ur-engine for $target"
  cp "$work/$target/ur-engine$suffix" "$folder/$target/ur-engine$suffix"
  chmod 0755 "$folder/$target/ur-engine$suffix"
  engine_files="$(ur_engine_files "$work/$target")" || exit 1
  for name in $engine_files; do
    cp "$work/$target/$name" "$folder/$target/$name"
    chmod 0644 "$folder/$target/$name"
  done
  for name in manifest.json go-tool.wasm LICENSE; do
    [ -s "$go_apps/$name" ] || helpers_die "$go_apps holds no $name"
    cp "$go_apps/$name" "$folder/$target/go-apps/$name"
  done
  [ -n "$(find "$go_apps/lib" -type f 2>/dev/null)" ] || helpers_die "$go_apps holds no library"
  cp -R "$go_apps/lib" "$folder/$target/go-apps/lib"
  find "$folder/$target/go-apps" -type f -exec chmod 0644 {} +
done
