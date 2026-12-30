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

# ur_macos_bundle <ur.app> <ur> <ur-engine, or ''> <ur-tun-helper, or ''> <identity> <profile> [<the engine's library>...]
# — the bundle, its helpers signed before it and never with --deep, so each keeps its own entitlements. ur-tun-helper, the
# root program that opens ur tun's tunnel (DESIGN.md §17.11.1), takes none: ur copies it out of the bundle to root's folder,
# after a password, where its signature has to name it by itself. The engine's libraries go beside ur-engine in its own
# bundle, which the App Sandbox lets it read (DESIGN-COMPUTE §6.5, CO-274). They were signed before ur was built, which holds
# their SHA-256: signing one here would change it, so each is compared after the bundle is signed.
ur_macos_bundle () {
    local app="$1" binary="$2" engine="$3" tun_helper="$4" identity="$5" profile="$6" engine_app library
    shift 6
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
        for library in "$@"; do
            cp "$library" "$engine_app/Contents/MacOS/${library:t}"
            chmod 0644 "$engine_app/Contents/MacOS/${library:t}"
            codesign --verify --strict --verbose=2 "$library" || return $?
        done
        codesign --force --options runtime --timestamp --entitlements "$here/ur/macos/ur-engine.entitlements" \
            --sign "$identity" "$engine_app" || return $?
        codesign --verify --strict --verbose=2 "$engine_app" || return $?
        for library in "$@"; do
            cmp "$library" "$engine_app/Contents/MacOS/${library:t}" || return $?
        done
    fi
    if [[ -n "$tun_helper" ]]; then
        cp "$tun_helper" "$app/Contents/MacOS/ur-tun-helper"
        chmod 0755 "$app/Contents/MacOS/ur-tun-helper"
        codesign --force --options runtime --timestamp --identifier network.ur.tun-helper \
            --sign "$identity" "$app/Contents/MacOS/ur-tun-helper" || return $?
        codesign --verify --strict --verbose=2 "$app/Contents/MacOS/ur-tun-helper" || return $?
    fi
    codesign --force --options runtime --timestamp --entitlements "$here/ur/macos/ur.entitlements" \
        --sign "$identity" "$app" || return $?
    codesign --verify --strict --verbose=2 "$app" || return $?
}
