#!/usr/bin/env bash
# Build the URnetwork Windows cgo SDK + MSI by booting a LOCAL QEMU ARM Windows
# VM (the image built by Packer / setup.sh) on the Apple-Silicon build host and
# running windows/build-sdk.ps1 (native cgo SDK) then windows/app/build.ps1 over
# ssh. Replaces the remote WINDOWS_BUILD_HOST ssh flow with a local, HVF VM.
#
# Each run boots a copy-on-write OVERLAY of the base image, so the base stays
# pristine. The VM lifecycle helpers are shared with setup.sh via lib.sh.
# Called by build/all/build-windows.sh (run.sh's windows build part).
#
# Inputs (env):
#   BUILD_HOME  the build server's local build dir (all repos, on their correct
#               branches) — rsync'd into the VM at $WIN_DIR so it builds the exact
#               local state, exactly like the Linux container's bind mount
#   OUT_DIR     where to copy the resulting .msi files
#   VERSION     release version, EXTERNAL_WARP_VERSION (passed to build.ps1)
#   SDK_VERSION WARP_VERSION, baked into the SDK DLL (passed to build-sdk.ps1)
#   UR_HELPER_DIR  what the MSIs have beside the app, at <dir>/windows/<arch>/:
#               ur-engine.exe and go-apps/ (build-windows.sh makes
#               them). Required: build.ps1 only warns without them
#   WINDOWS_BUILD_ARCHITECTURES
#               amd64, arm64, or amd64,arm64 (default)
#   WINDOWS_BUILD_SKIP_CONTRACT_TESTS
#               1 when a separate unit harness already owns the build contracts
#   WIN_DIR     (optional) build root inside the VM (default C:/build/urnetwork)
#   IMAGE       (optional) base qcow2 (default output/windows-arm64.qcow2)
#   SSH_KEY     (optional) private key matching the image's authorized key
#   SSH_PORT    (optional) host port forwarded to the VM's :22 (default 2222)
#
# SPDX-License-Identifier: MPL-2.0
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$here/lib.sh"
# shellcheck source=build-plan.sh
source "$here/build-plan.sh"
# shellcheck source=../ur/lib.sh
source "$here/../ur/lib.sh"

: "${BUILD_HOME:?set BUILD_HOME}"
: "${OUT_DIR:?set OUT_DIR}"
: "${VERSION:?set VERSION}"           # EXTERNAL_WARP_VERSION, for the app/MSI
: "${SDK_VERSION:?set SDK_VERSION}"   # WARP_VERSION, baked into the SDK DLL

win_windows_build_plan
echo ">>> Windows build architectures: $WIN_BUILD_ARCHITECTURES"
if [ "$WIN_BUILD_SKIP_CONTRACT_TESTS" = 1 ]; then
  echo ">>> Windows build boundary unit tests: skipped by explicit caller request"
else
  echo ">>> validating Windows build boundary contracts"
  (cd "$here" && go test ./...)
fi

win_init
expected_go_version="$(win_sdk_go_version "$BUILD_HOME/sdk/cgo/go.mod")" \
  || win_die "cannot determine the SDK Go version"

win_assert_image_ready "$expected_go_version" \
  || win_die "Windows image readiness failed"
mkdir -p "$OUT_DIR"

trap win_shutdown_vm EXIT

echo ">>> booting the Windows VM (headless) on ssh port $SSH_PORT — watch: open vnc://127.0.0.1:$WIN_VNC_PORT (pw 'windows')"
win_boot_vm
echo ">>> waiting for the VM ssh service"
if ! win_wait_ssh; then
  # Grab what the VM was showing before the EXIT trap tears it down, so a
  # headless failure is diagnosable later (same as the install path).
  mkdir -p "$here/output"
  win_mon "$WIN_MON_SOCK" "screendump $here/output/build-fail.ppm"
  win_die "VM ssh did not come up — last screen saved to $here/output/build-fail.ppm"
fi

echo ">>> enforcing + verifying hermetic Windows guest policy"
win_prepare_hermetic_guest \
  || win_die "could not disable Windows auto-servicing; refusing to start an interruptible release build"

echo ">>> verifying the Windows guest has SDK Go $expected_go_version"
win_assert_guest_go_version "$expected_go_version" \
  || win_die "Windows base image toolchain is stale"

echo ">>> verifying the Windows guest has CMake for zxing-cpp"
win_assert_guest_cmake \
  || win_die "Windows base image toolchain is stale"

echo ">>> syncing the build home ($BUILD_HOME) into the VM at $WIN_DIR"
# rsync the build server's whole local tree (all repos, already on the correct
# branches from run.sh) into the VM — no clone, no GitHub, no ssh key.
win_sync_source "$BUILD_HOME"

if [ "$WIN_BUILD_SKIP_CONTRACT_TESTS" != 1 ]; then
  echo ">>> validating Windows acceptance helper contracts in the guest"
  guest_contract_dir="C:/Windows/Temp/urnetwork-build-contracts"
  win_ssh "powershell -NoProfile -Command \"New-Item -ItemType Directory -Force -Path '$guest_contract_dir' | Out-Null\""
  win_scp_to "$BUILD_HOME/all/acceptance/run-windows-lib.ps1" \
    "$guest_contract_dir/run-windows-lib.ps1"
  win_scp_to "$BUILD_HOME/all/acceptance/run-windows-lib.test.ps1" \
    "$guest_contract_dir/run-windows-lib.test.ps1"
  win_ssh "powershell -NoProfile -ExecutionPolicy Bypass -File $guest_contract_dir/run-windows-lib.test.ps1 -Fixture $WIN_DIR/windows/app/installer/Package.wxs"
fi

# The cgo SDK builds natively in the VM now (Go + llvm-mingw, provisioned into
# the image), replacing the old macOS cross-build. build-sdk.ps1 writes the zip
# to sdk/cgo/build/ inside the VM; pull it back so run.sh uploads it as the
# URnetworkSdkWindows artifact (the app build below consumes it in place).
sdk_zip_vm="$WIN_DIR/sdk/cgo/build/URnetworkSdkWindows.zip"
echo ">>> building the cgo SDK in the VM (build-sdk.ps1)"
win_ssh "powershell -ExecutionPolicy Bypass -File $WIN_DIR/windows/build-sdk.ps1 -Version $SDK_VERSION -SdkDir $WIN_DIR/sdk/cgo $WIN_BUILD_SDK_POWERSHELL_ARGUMENTS"

echo ">>> retrieving the SDK zip -> sdk/cgo/build/"
mkdir -p "$BUILD_HOME/sdk/cgo/build"
win_scp_from "$sdk_zip_vm" "$BUILD_HOME/sdk/cgo/build/URnetworkSdkWindows.zip"

helper_arguments=""
for a in ${WIN_BUILD_ARCHITECTURES//,/ }; do
  helpers="${UR_HELPER_DIR:?UR_HELPER_DIR is not set}/windows/$a"
  [ -s "$helpers/ur-engine.exe" ] || { echo "ERROR: no $helpers/ur-engine.exe for the $a MSI" >&2; exit 1; }
  # a folder for each, with the engine's library beside it, which build.ps1 takes from there
  engine_files="$(ur_engine_files "$helpers")" || exit 1
  win_ssh "powershell -NoProfile -Command \"if (Test-Path '$WIN_DIR/ur-engine/$a') { Remove-Item -Recurse -Force '$WIN_DIR/ur-engine/$a' }; New-Item -ItemType Directory -Force '$WIN_DIR/ur-engine/$a' | Out-Null\""
  for name in ur-engine.exe $engine_files; do
    win_scp_to "$helpers/$name" "$WIN_DIR/ur-engine/$a/$name"
  done
  case "$a" in
    amd64) helper_arguments="$helper_arguments -UrEngine $WIN_DIR/ur-engine/$a/ur-engine.exe" ;;
    arm64) helper_arguments="$helper_arguments -UrEngineArm64 $WIN_DIR/ur-engine/$a/ur-engine.exe" ;;
  esac
  # one folder for both MSIs: the files don't depend on the processor
  case "$helper_arguments" in *" -GoApps "*) continue ;; esac
  [ -s "$helpers/go-apps/go-tool.wasm" ] || { echo "ERROR: no $helpers/go-apps for the MSIs" >&2; exit 1; }
  win_ssh "powershell -NoProfile -Command \"if (Test-Path '$WIN_DIR/go-apps') { Remove-Item -Recurse -Force '$WIN_DIR/go-apps' }\""
  win_scp_folder_to "$helpers/go-apps" "$WIN_DIR/go-apps"
  helper_arguments="$helper_arguments -GoApps $WIN_DIR/go-apps"
done

echo ">>> building the MSI (build.ps1, with split-tunnel driver)"
# -IncludeDriver builds driver/SplitTunnel.vcxproj (SplitTunnel.sys) and harvests it
# into the MSI. build.ps1 installs the WDK MSBuild toolset (from the WDK.vsix) on
# demand and copies the .sys into $bin for WiX. See windows/app/build.ps1.
win_ssh "powershell -ExecutionPolicy Bypass -File $WIN_DIR/windows/app/build.ps1 -Version $VERSION -SdkZip $sdk_zip_vm -IncludeDriver $helper_arguments $WIN_BUILD_APP_POWERSHELL_ARGUMENTS"

echo ">>> retrieving MSIs"
win_scp_from "$WIN_DIR/windows/app/build/out/*.msi" "$OUT_DIR/"
win_windows_verify_msi_outputs "$OUT_DIR" "$VERSION"

echo ">>> windows MSIs -> $(ls "$OUT_DIR"/*.msi | xargs -n1 basename | tr '\n' ' ')"
