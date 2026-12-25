#!/usr/bin/env zsh
# ur.app, made and signed (DESIGN.md §4.10, D-CORE-12), for build-ur-macos.sh, which packs it by itself. Sourced; the
# caller sets here (build/all), VERSION_BASE, VERSION_RELEASE and MACOS_PROFILES_INSTALL_DIR, and has err_exit on.
#
# SPDX-License-Identifier: MPL-2.0

UR_MACOS_PROFILE_NAME="ur Download"

# The installed `ur Download` profile, unexpired, or nothing; run.sh proves at its start that it was issued for
# the Developer ID Application identity (macos_require_direct_profiles). $1 is a scratch directory.
ur_macos_profile () {
    local candidate expires
    for candidate in "$MACOS_PROFILES_INSTALL_DIR"/*.provisionprofile(N); do
        security cms -D -i "$candidate" > "$1/profile.plist" 2>/dev/null || continue
        [[ "$(plutil -extract Name raw -o - "$1/profile.plist" 2>/dev/null)" == "$UR_MACOS_PROFILE_NAME" ]] || continue
        expires=$(plutil -extract ExpirationDate raw -o - "$1/profile.plist" 2>/dev/null) || continue
        [[ "$expires" > "$(date -u +%Y-%m-%dT%H:%M:%SZ)" ]] || continue
        print -r -- "$candidate"
        return
    done
}

# ur_macos_bundle <ur.app> <ur> <ur-engine, or ''> <identity> <profile> <ur-go-tool> <ur-go-library.zip> — the bundle,
# its helpers signed before it and never with --deep, so each keeps its own entitlements. The compiler of Go apps needs
# none, and its library is data: beside ur, in Contents/MacOS, codesign takes signed code alone, so ur looks for it in
# Contents/Resources (DESIGN-COMPUTE §58.3).
ur_macos_bundle () {
    local app="$1" binary="$2" engine="$3" identity="$4" profile="$5" go_tool="$6" go_library="$7" engine_app
    mkdir -p "$app/Contents/MacOS"
    sed -e "s/@VERSION_BASE@/$VERSION_BASE/g" -e "s/@VERSION_RELEASE@/$VERSION_RELEASE/g" \
        "$here/ur/macos/Info.plist" > "$app/Contents/Info.plist"
    cp "$binary" "$app/Contents/MacOS/ur"
    chmod 0755 "$app/Contents/MacOS/ur"
    cp "$profile" "$app/Contents/embedded.provisionprofile"

    if [[ -n "$engine" ]]; then
        engine_app="$app/Contents/Helpers/ur-engine.app"
        mkdir -p "$engine_app/Contents/MacOS"
        sed -e "s/@VERSION_BASE@/$VERSION_BASE/g" -e "s/@VERSION_RELEASE@/$VERSION_RELEASE/g" \
            "$here/ur/macos/ur-engine-Info.plist" > "$engine_app/Contents/Info.plist"
        cp "$engine" "$engine_app/Contents/MacOS/ur-engine"
        chmod 0755 "$engine_app/Contents/MacOS/ur-engine"
        codesign --force --options runtime --timestamp --entitlements "$here/ur/macos/ur-engine.entitlements" \
            --sign "$identity" "$engine_app" || return $?
        codesign --verify --strict --verbose=2 "$engine_app" || return $?
    fi
    mkdir -p "$app/Contents/Helpers" "$app/Contents/Resources"
    cp "$go_library" "$app/Contents/Resources/ur-go-library.zip" || return $?
    chmod 0644 "$app/Contents/Resources/ur-go-library.zip"
    cp "$go_tool" "$app/Contents/Helpers/ur-go-tool" || return $?
    chmod 0755 "$app/Contents/Helpers/ur-go-tool"
    codesign --force --options runtime --timestamp --identifier network.ur.cli.go-tool \
        --sign "$identity" "$app/Contents/Helpers/ur-go-tool" || return $?
    codesign --verify --strict --verbose=2 "$app/Contents/Helpers/ur-go-tool" || return $?
    codesign --force --options runtime --timestamp --entitlements "$here/ur/macos/ur.entitlements" \
        --sign "$identity" "$app" || return $?
    codesign --verify --strict --verbose=2 "$app" || return $?
}
