#!/usr/bin/env bash
# Build ur's release artifacts (DESIGN.md §4.10; REPO-M1-01 to REPO-M1-03): the 14 files of
# all/ur/artifacts.txt, for darwin, linux and windows on amd64 and arm64.
#
#   1. The compiler and the library of Go apps, by `make go-apps`, then ur for the six targets with both inside, by
#      sidecar/cli's `make build` (DESIGN-COMPUTE §58.3): CGO_ENABLED=0 -trimpath,
#      GOEXPERIMENT=greenteagc, -ldflags "-w -s" (plan-REPO-small-readings #13); and ur-engine, the local
#      engine's helper, by `make engine` with the same flags and the ur_engine tag, for the same six
#      targets (DESIGN-COMPUTE §6.5, Appendix D's §4.10 row; INFER-M11-05). It puts the engine's library beside each
#      ur-engine, from UR_ENGINE_FILES_DIR and only on the pins of infer_manifest.json (CO-274). And ur-tun-helper, the root
#      program of ur tun, by `make tun-helper` for the same six (DESIGN.md §17.11.1).
#   2. Each binary must keep cli's gVisor fork and connect's sctp fork, read by go version -m: the
#      release fixture strips every replace and cannot see this (reading 3).
#      ur-tun-helper links neither.
#   3. sidecar's TestHygieneReleaseBinary over all eighteen, the row that refuses a release leg built with
#      sidecar_testhooks.
#   4. This host's ur runs --version, and on a release tree prints the release's version, and it has the compiler.
#   5. The Linux .tar.gz of each arch: ur, git-remote-ur and git-credential-ur as links to it, ur-engine and its
#      library, ur-tun-helper, LICENSE and NOTICE.
#   6. build-ur-macos.sh: the notarized ur.app's .tar.gz and .pkg (REPO-M1-02).
#   7. build-ur-linux.sh: the .deb, .rpm and .pkg.tar.zst (REPO-M1-03).
#   8. build-ur-windows.sh: the signed .zip (REPO-M1-03).
#   9. OUT_DIR then holds exactly the table's 14 names.
#
# git-remote-ur and git-credential-ur are links to ur in every tar and package and copies in the Windows
# zip, since git finds them on PATH and ur dispatches on argv[0]. Archives come from all/urarchive, sorted, owned by 0:0 and
# stamped with SOURCE_DATE_EPOCH, the sidecar commit's time. Reproducible builds are a goal, not a gate
# (R-REPO-7).
#
# This is run.sh's ur step, as a script so it also runs standalone against the local branches as they
# stand, as build-linux.sh does: nothing here pulls, checks out or edits a source.
#
# Inputs (env):
#   BUILD_HOME             build home (default: this script's parent dir)
#   EXTERNAL_WARP_VERSION  release version, e.g. 2026.11.6-1234567 (default: from the v<version>
#                          branch of $BUILD_HOME/sidecar)
#   WARP_VERSION           internal version (default: EXTERNAL_WARP_VERSION with its last '-' a '+')
#   OUT_DIR                where the artifacts land; this script's earlier ones in it are removed
#                          first, so a caller never picks up a stale one
#                          (default: ${BUILD_OUT:-$BUILD_HOME/out}/ur)
#   UR_ENGINE_FILES_DIR    the local engine's libraries, <os>/<arch>/<file>, each signed for its platform before
#                          infer_manifest.json pinned it, since a signature changes the file; nothing here signs one
#   GO, MAKE               the go and make to run (default: go, make)
#   UR_GO_APPS_DIR         what `make go-apps` wrote, for a release that has it already (default: made here)
#   URARCHIVE              a built all/urarchive (default: built here)
#   The platform scripts' own inputs: see build-ur-macos.sh and build-ur-windows.sh.
#
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export BUILD_HOME="${BUILD_HOME:-$(dirname "$here")}"
# shellcheck source=ur/lib.sh
source "$here/ur/lib.sh"
ur_versions
OUT_DIR="${OUT_DIR:-${BUILD_OUT:-$BUILD_HOME/out}/ur}"
export OUT_DIR
GO="${GO:-go}"
MAKE="${MAKE:-make}"
[ -n "${UR_ENGINE_FILES_DIR:-}" ] || ur_die "set UR_ENGINE_FILES_DIR: ur ships with its local engine (sidecar's DESIGN-COMPUTE §6.5)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$OUT_DIR"
names=()
while IFS= read -r name; do
  names+=("$name")
done < <(ur_artifact_names "$EXTERNAL_WARP_VERSION")
[ "${#names[@]}" -eq 14 ] || ur_die "all/ur/artifacts.txt names ${#names[@]} artifacts, and §4.10's six targets make 14"
for name in "${names[@]}"; do
  rm -f "$OUT_DIR/$name"
done

ur_source_date_epoch
ur_urarchive "$work"
sidecar_module="$(ur_sidecar_module)"
for document in LICENSE NOTICE; do
  [ -s "$sidecar_module/$document" ] || ur_die "$sidecar_module/$document is missing"
done

echo ">>> ur $EXTERNAL_WARP_VERSION for six targets, SOURCE_DATE_EPOCH $SOURCE_DATE_EPOCH"
go_apps="${UR_GO_APPS_DIR:-$work/bin}"
if [ -z "${UR_GO_APPS_DIR:-}" ]; then
  echo ">>> the compiler and the library of Go apps"
  "$MAKE" -C "$BUILD_HOME/sidecar/cli" go-apps OUT="$go_apps" GO="$GO"
fi
"$MAKE" -C "$BUILD_HOME/sidecar/cli" build OUT="$work/bin" GO="$GO" GO_APPS="$go_apps"
echo ">>> ur-engine for the six targets"
"$MAKE" -C "$BUILD_HOME/sidecar/cli" engine OUT="$work/bin" GO="$GO" ENGINE_FILES="$UR_ENGINE_FILES_DIR"
echo ">>> ur-tun-helper for the six targets"
"$MAKE" -C "$BUILD_HOME/sidecar/cli" tun-helper OUT="$work/bin" GO="$GO"

binaries=()
for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  binary="$work/bin/$target/ur"
  engine="$work/bin/$target/ur-engine"
  case "$target" in windows/*) binary="$binary.exe" engine="$engine.exe" ;; esac
  [ -s "$binary" ] || ur_die "make build wrote no ur for $target at $binary"
  [ -s "$engine" ] || ur_die "make engine wrote no ur-engine for $target at $engine"
  ur_engine_files "$work/bin/$target" > /dev/null || exit 1
  binaries+=("$binary" "$engine")
done

# go version -m prints each replaced module's => line after its dep line. cli's gVisor is the urnetwork
# fork, a version on a release tree or the sibling checkout in development; sctp is connect's
# directory on both.
for binary in "${binaries[@]}"; do
  info="$("$GO" version -m "$binary")" || ur_die "go version -m $binary failed"
  printf '%s\n' "$info" | awk '
    $1 == "dep" && $2 == "gvisor.dev/gvisor" { want = 1; next }
    want && $1 == "=>" && ($2 == "github.com/urnetwork/gvisor" || $2 ~ /^(\.|\/).*\/gvisor$/) { found = 1 }
    { want = 0 }
    END { exit !found }' || ur_die "$binary does not link cli's gVisor fork (go version -m shows no => to it)"
  printf '%s\n' "$info" | awk '
    $1 == "dep" && $2 == "github.com/pion/sctp" { want = 1; next }
    want && $1 == "=>" && $2 ~ /^(\.|\/).*\/connect\/sctp$/ { found = 1 }
    { want = 0 }
    END { exit !found }' || ur_die "$binary does not link connect's sctp fork (go version -m shows no => to connect/sctp)"
done

for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  helper="$work/bin/$target/ur-tun-helper"
  case "$target" in windows/*) helper="$helper.exe" ;; esac
  [ -s "$helper" ] || ur_die "make tun-helper wrote no ur-tun-helper for $target"
  binaries+=("$helper")
done

echo ">>> TestHygieneReleaseBinary over the ${#binaries[@]}"
if ! (cd "$sidecar_module/check" &&
  # it builds one more ur, as this host's go does by itself, which takes a busy host longer than go test's own ten minutes
  RELEASE_BINARIES="${binaries[*]}" GOFLAGS= GOWORK=off GOTOOLCHAIN=local \
    "$GO" test -count=1 -timeout 60m -v -tags sidecar_check -run '^TestHygieneReleaseBinary$' .) > "$work/hygiene.log" 2>&1; then
  cat "$work/hygiene.log" >&2
  ur_die "TestHygieneReleaseBinary refused a release binary"
fi
grep -q -- '--- PASS: TestHygieneReleaseBinary' "$work/hygiene.log" ||
  { cat "$work/hygiene.log" >&2; ur_die "TestHygieneReleaseBinary did not run"; }

case "$(uname -s)/$(uname -m)" in
  Darwin/arm64) host_target=darwin/arm64 ;;
  Darwin/x86_64) host_target=darwin/amd64 ;;
  Linux/x86_64) host_target=linux/amd64 ;;
  Linux/aarch64 | Linux/arm64) host_target=linux/arm64 ;;
  *) ur_die "this host, $(uname -s)/$(uname -m), runs none of the six targets" ;;
esac
version_line="$("$work/bin/$host_target/ur" --version)" || ur_die "ur --version failed on $host_target"
case "$version_line" in
  "ur "*) ;;
  *) ur_die "ur --version printed $version_line" ;;
esac
if [ "$sidecar_module" != "$BUILD_HOME/sidecar" ] && [ "$version_line" != "ur $WARP_VERSION" ]; then
  ur_die "the release's ur prints $version_line, not ur $WARP_VERSION: the Version sed did not reach it"
fi
# a folder that isn't there: a ur with the compiler inside answers about the folder
go_answer="$("$work/bin/$host_target/ur" go build "$work/no-such-folder" 2>&1)" || true
case "$go_answer" in
  *"came without the Go compiler"*) ur_die "ur for $host_target was built without the compiler of Go apps" ;;
esac
echo ">>> $host_target: $version_line"

for arch in amd64 arm64; do
  library_entries=()
  for name in $(ur_engine_files "$work/bin/linux/$arch"); do
    library_entries+=("$name=$work/bin/linux/$arch/$name")
  done
  "$URARCHIVE" tar -o "$OUT_DIR/ur-$EXTERNAL_WARP_VERSION-linux-$arch.tar.gz" -mtime "$SOURCE_DATE_EPOCH" \
    "ur=$work/bin/linux/$arch/ur" "git-remote-ur@ur" "git-credential-ur@ur" "ur-engine=$work/bin/linux/$arch/ur-engine" \
    "ur-tun-helper=$work/bin/linux/$arch/ur-tun-helper" \
    "${library_entries[@]}" \
    "LICENSE=$sidecar_module/LICENSE" "NOTICE=$sidecar_module/NOTICE"
done

export UR_BIN_DIR="$work/bin"
"$here/build-ur-macos.sh"
"$here/build-ur-linux.sh"
"$here/build-ur-windows.sh"

for name in "${names[@]}"; do
  [ -s "$OUT_DIR/$name" ] || ur_die "$OUT_DIR/$name is missing or empty"
done
for written in "$OUT_DIR"/*; do
  [ -e "$written" ] || continue
  found=0
  for name in "${names[@]}"; do
    [ "$(basename "$written")" = "$name" ] && found=1
  done
  [ "$found" = 1 ] || ur_die "$written is not one of all/ur/artifacts.txt's names"
done
echo ">>> ur's ${#names[@]} artifacts in $OUT_DIR"
