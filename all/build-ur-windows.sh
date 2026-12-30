#!/usr/bin/env bash
# The Windows zips of ur's release (DESIGN.md §4.10; REPO-M1-03; plan-REPO-small-readings #12). ur.exe,
# ur-engine.exe, the local engine's helper (DESIGN-COMPUTE §6.5; INFER-M11-05), and ur-tun-helper.exe, the
# program that opens ur tun's tunnel (DESIGN.md §17.11.1), for amd64 and arm64, go to the build VM (build/all/windows's helpers), where ur/windows/sign-ur.ps1 signs each with the
# Authenticode certificate behind the VM's URN_SIGN_THUMBPRINT and verifies it (signtool verify /pa /all).
# Then each ur-<version>-windows-<arch>.zip holds the signed ur.exe, git-remote-ur.exe and
# git-credential-ur.exe copied from it, the signed ur-engine.exe with the engine's .dll beside it, the signed
# ur-tun-helper.exe, wintun.dll with its license text, LICENSE, NOTICE and README.txt. The engine's .dll was signed before ur
# was built, which holds its SHA-256 (DESIGN-COMPUTE §6.5, CO-274): the VM verifies its signature and leaves it as it is.
#
# Signing is the gate (owner decision 77): unlike windows/app/build.ps1, which skips signing when no
# thumbprint is set, this fails. The copies are made only after signing, so all five exes are the signed bytes,
# and SHA256SUMS comes later still, since a signature changes the file. wintun.dll is its makers', signed by
# them and unchanged (owner decision 1722 of sidecar's DESIGN.md): ur tun and its helper hold it to its hash.
#
# Inputs (env), set by build-ur.sh: UR_BIN_DIR, OUT_DIR, BUILD_HOME, EXTERNAL_WARP_VERSION,
# GO_MOD_VERSION, SOURCE_DATE_EPOCH, URARCHIVE; and the VM's, as build-windows.sh takes them.
#
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=ur/lib.sh
source "$here/ur/lib.sh"
for variable in UR_BIN_DIR OUT_DIR BUILD_HOME EXTERNAL_WARP_VERSION GO_MOD_VERSION SOURCE_DATE_EPOCH URARCHIVE; do
  [ -n "${!variable:-}" ] || ur_die "set $variable (build-ur.sh does)"
done
sidecar_module="$(ur_sidecar_module)"
for arch in amd64 arm64; do
  for name in ur ur-engine ur-tun-helper; do
    [ -s "$UR_BIN_DIR/windows/$arch/$name.exe" ] || ur_die "no windows/$arch $name.exe at $UR_BIN_DIR/windows/$arch/$name.exe"
  done
  ur_engine_files "$UR_BIN_DIR/windows/$arch" > /dev/null || exit 1
done

# shellcheck source=windows/lib.sh
source "$here/windows/lib.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
ur_wintun "$work"
trap 'win_shutdown_vm; rm -rf "$work"' EXIT
win_init
echo ">>> booting the Windows VM to sign ur.exe, ur-engine.exe and ur-tun-helper.exe"
win_boot_vm
win_wait_ssh || ur_die "the Windows VM's ssh did not come up"

guest="C:/Windows/Temp/ur-sign"
win_ssh "powershell -NoProfile -Command \"if (-not \$env:URN_SIGN_THUMBPRINT) { exit 3 }; New-Item -ItemType Directory -Force -Path '$guest/amd64','$guest/arm64' | Out-Null\"" ||
  ur_die "the build VM has no URN_SIGN_THUMBPRINT, and ur is never released unsigned (owner decision 77; EXT-2)"
win_scp_to "$here/ur/windows/sign-ur.ps1" "$guest/sign-ur.ps1"
for arch in amd64 arm64; do
  for name in ur ur-engine ur-tun-helper; do
    win_scp_to "$UR_BIN_DIR/windows/$arch/$name.exe" "$guest/$arch/$name.exe"
  done
  for name in $(ur_engine_files "$UR_BIN_DIR/windows/$arch"); do
    win_scp_to "$UR_BIN_DIR/windows/$arch/$name" "$guest/$arch/$name"
  done
done
win_ssh "powershell -NoProfile -ExecutionPolicy Bypass -File $guest/sign-ur.ps1 -Directory $guest" ||
  ur_die "sign-ur.ps1 did not sign and verify ur.exe, ur-engine.exe and ur-tun-helper.exe, or the engine's .dll came unsigned"

for arch in amd64 arm64; do
  mkdir -p "$work/$arch"
  for name in ur ur-engine ur-tun-helper; do
    win_scp_from "$guest/$arch/$name.exe" "$work/$arch/$name.exe"
    [ -s "$work/$arch/$name.exe" ] || ur_die "no signed $name.exe came back for $arch"
    # an Authenticode signature is part of the file, so signed bytes differ from the built ones
    if cmp -s "$work/$arch/$name.exe" "$UR_BIN_DIR/windows/$arch/$name.exe"; then
      ur_die "the $name.exe that came back for $arch is the unsigned one"
    fi
  done
  # git finds each helper on PATH by its name, and a zip holds no link
  for helper in git-remote-ur git-credential-ur; do
    cp "$work/$arch/ur.exe" "$work/$arch/$helper.exe"
  done
  library_entries=()
  for library in $(ur_engine_files "$UR_BIN_DIR/windows/$arch"); do
    library_entries+=("$library=$UR_BIN_DIR/windows/$arch/$library")
  done
  name="ur-$EXTERNAL_WARP_VERSION-windows-$arch.zip"
  rm -f "$OUT_DIR/$name"
  "$URARCHIVE" zip -o "$OUT_DIR/$name" -mtime "$SOURCE_DATE_EPOCH" \
    "ur.exe=$work/$arch/ur.exe" "git-remote-ur.exe=$work/$arch/git-remote-ur.exe" \
    "git-credential-ur.exe=$work/$arch/git-credential-ur.exe" "ur-engine.exe=$work/$arch/ur-engine.exe" \
    "${library_entries[@]}" \
    "ur-tun-helper.exe=$work/$arch/ur-tun-helper.exe" "wintun.dll=$work/wintun/bin/$arch/wintun.dll" \
    "wintun-license.txt=$work/wintun/LICENSE.txt" \
    "LICENSE=$sidecar_module/LICENSE" "NOTICE=$sidecar_module/NOTICE" "README.txt=$here/ur/windows/README.txt"
  echo ">>> $name"
done
