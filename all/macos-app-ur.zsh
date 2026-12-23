#!/usr/bin/env zsh
# Puts ur into the direct-download macOS app: <app>/Contents/Helpers/ur.app, which the app has the system open so
# its sidecar screens find a daemon (sidecar DESIGN.md 18.4; apple network/Shared/Services/BundledUrStarter.swift).
# run.sh calls it on the exported URnetwork.app, before that is notarized.
#
#   1. ur for both architectures by sidecar/cli's `make build`, joined with lipo, since the app is universal; and
#      ur-engine for arm64 alone, as in ur's own release: macOS on Intel gets remote models only.
#   2. ur.app by the recipe of ur's own release (ur/macos/bundle.zsh): network.ur.cli, the `ur Download` profile,
#      and entitlements that claim the app's group, without which the sandboxed app cannot reach the daemon.
#   3. The app signed again around it: new nested code breaks the seal the export made. Its identifier and
#      entitlements stay as exported. Its extensions are not touched. Then codesign --verify --deep --strict.
#
# The App Store build never gets one: every program in it must be sandboxed, and ur cannot be.
#
# Usage: macos-app-ur.zsh <URnetwork.app>
# Inputs (env): BUILD_HOME, EXTERNAL_WARP_VERSION; and optionally
#   UR_BIN_DIR                   a built ur, <dir>/darwin/<arch>/ur and darwin/arm64/ur-engine (default: built here)
#   UR_APPLICATION_IDENTITY      the Developer ID Application identity's SHA-1 (default: the keychains')
#   MACOS_PROFILES_INSTALL_DIR   where Xcode keeps profiles (default: Xcode's own)
#
# SPDX-License-Identifier: MPL-2.0

emulate -R zsh
setopt err_exit pipe_fail no_unset

here="${0:A:h}"
source "$here/ur/macos/bundle.zsh"

app_ur_die () {
    print -u2 -- "ERROR: $*"
    exit 1
}

app="${1:-}"
[[ -f "$app/Contents/Info.plist" ]] || app_ur_die "no app at '$app'"
for variable in BUILD_HOME EXTERNAL_WARP_VERSION; do
    [[ -n "${(P)variable:-}" ]] || app_ur_die "set $variable (run.sh does)"
done
VERSION_BASE="${EXTERNAL_WARP_VERSION%-*}"
VERSION_RELEASE="${EXTERNAL_WARP_VERSION##*-}"
MACOS_PROFILES_INSTALL_DIR="${MACOS_PROFILES_INSTALL_DIR:-$HOME/Library/Developer/Xcode/UserData/Provisioning Profiles}"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

identity="${UR_APPLICATION_IDENTITY:-}"
if [[ -z "$identity" ]]; then
    identity=$(security find-identity -v -p codesigning | grep "Developer ID Application" | head -n 1 | awk '{ print $2 }') || true
fi
[[ -n "$identity" ]] || app_ur_die "no 'Developer ID Application' identity in the signing keychains, so ur.app cannot be signed (REMOTEBUILD.md)"
profile="$(ur_macos_profile "$work")"
[[ -n "$profile" ]] || app_ur_die "no unexpired \"$UR_MACOS_PROFILE_NAME\" profile in $MACOS_PROFILES_INSTALL_DIR, so ur.app has none to embed"

if [[ -z "${UR_BIN_DIR:-}" ]]; then
    UR_BIN_DIR="$work/bin"
    make -C "$BUILD_HOME/sidecar/cli" build TARGETS="darwin/amd64 darwin/arm64" OUT="$UR_BIN_DIR"
    make -C "$BUILD_HOME/sidecar/cli" engine ENGINE_TARGETS=darwin/arm64 OUT="$UR_BIN_DIR"
fi
for name in darwin/amd64/ur darwin/arm64/ur darwin/arm64/ur-engine; do
    [[ -s "$UR_BIN_DIR/$name" ]] || app_ur_die "no $name at $UR_BIN_DIR"
done
lipo -create -output "$work/ur" "$UR_BIN_DIR/darwin/amd64/ur" "$UR_BIN_DIR/darwin/arm64/ur"

print -r -- ">>> ur.app for $app"
rm -rf "$app/Contents/Helpers/ur.app"
mkdir -p "$app/Contents/Helpers"
ur_macos_bundle "$app/Contents/Helpers/ur.app" "$work/ur" "$UR_BIN_DIR/darwin/arm64/ur-engine" "$identity" "$profile"
codesign --force --options runtime --timestamp --preserve-metadata=identifier,entitlements --sign "$identity" "$app"
codesign --verify --deep --strict --verbose=2 "$app"
